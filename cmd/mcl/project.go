package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
	"github.com/spf13/cobra"
)

func enableProjectCommands(root *cobra.Command) {
	root.AddCommand(&cobra.Command{Use: "entries", Short: "List declarative project targets without evaluation"})
	for _, cmd := range root.Commands() {
		name := cmd.Name()
		switch name {
		case "check", "lint", "fetch", "update", "render", "diff", "entries":
		default:
			continue
		}
		f := cmd.Flags()
		f.Bool("all", false, "use project inventory instead of explicit entry paths")
		f.String("variant", "", "select a declared project variant")
		if name != "diff" {
			f.String("project-dir", "", "explicit directory containing mcl.toml")
		}
		if name != "entries" {
			f.Int("jobs", 0, "maximum concurrent project evaluations (default: available CPUs)")
		}
		if name == "diff" || name == "entries" {
			f.String("format", "text", "output format: text or json")
		}
		if name == "diff" {
			f.String("from", "", "base project directory")
			f.String("to", "", "head project directory")
		}
		singleArgs, singleRun := cmd.Args, cmd.RunE
		cmd.Args = func(c *cobra.Command, args []string) error {
			all, _ := c.Flags().GetBool("all")
			if all {
				if len(args) != 0 {
					return errors.New("--all cannot be combined with entry paths")
				}
				for _, flag := range []string{"parameter", "parameter-file", "phase", "kubernetes-version", "allow-nondeterministic-output"} {
					if c.Flags().Changed(flag) {
						return fmt.Errorf("--%s cannot override the project inventory with --all", flag)
					}
				}
				return nil
			}
			if name == "entries" {
				return errors.New("entries requires --all")
			}
			for _, flag := range []string{"variant", "project-dir", "jobs", "from", "to"} {
				if c.Flags().Changed(flag) {
					return fmt.Errorf("--%s requires --all", flag)
				}
			}
			if name == "diff" && c.Flags().Changed("format") {
				return errors.New("--format requires diff --all")
			}
			if singleArgs != nil {
				return singleArgs(c, args)
			}
			return nil
		}
		cmd.RunE = func(c *cobra.Command, args []string) error {
			all, _ := c.Flags().GetBool("all")
			if !all {
				return singleRun(c, args)
			}
			return projectCommand(c.Context(), c)
		}
	}
}

func projectCommand(ctx context.Context, c *cobra.Command) error {
	flags := c.Flags()
	name := c.Name()
	directory, _ := flags.GetString("project-dir")
	variant, _ := flags.GetString("variant")
	jobs, _ := flags.GetInt("jobs")
	if flags.Changed("jobs") && jobs < 1 {
		return errors.New("--jobs requires a positive integer")
	}
	format, _ := flags.GetString("format")
	defaultFormat := "text"
	if name == "render" {
		defaultFormat = "yaml"
	}
	if format != "" && format != "json" && format != defaultFormat {
		return fmt.Errorf("unsupported project format %q", format)
	}
	if name == "entries" {
		entries, err := mcl.ProjectEntries(directory)
		if err != nil {
			return err
		}
		if variant != "" {
			entries = slices.DeleteFunc(entries, func(e mcl.ProjectEntry) bool { return e.Variant != variant })
		}
		if len(entries) == 0 {
			return errors.New("no matching project entries")
		}
		if format == "json" {
			return writeProjectJSON(c, entries)
		}
		for _, e := range entries {
			data, err := json.Marshal(e.Parameters, json.Deterministic(true))
			if err != nil {
				return err
			}
			fmt.Fprintf(c.OutOrStdout(), "%s\t%s\t%s\t%s\n", e.Path, e.Variant, e.Group, data)
		}
		return nil
	}
	op := "create"
	if flags.Changed("operation") {
		if name == "update" || name == "fetch" {
			operations, _ := flags.GetStringArray("operation")
			if len(operations) != 1 {
				return errors.New("--all accepts at most one explicit operation")
			}
			op = operations[0]
		} else {
			op, _ = flags.GetString("operation")
		}
	}
	req := mcl.ProjectRequest{Directory: directory, Variant: variant, Jobs: jobs, Operation: mcl.Operation(op)}
	if name == "diff" {
		from, _ := flags.GetString("from")
		to, _ := flags.GetString("to")
		if from == "" || to == "" {
			return errors.New("diff --all requires --from and --to project directories")
		}
		req.DependencyMode = mcl.DependencyModeLockedFetch
		changes, err := mcl.DiffProjects(ctx, from, to, req)
		if err != nil {
			return err
		}
		if format == "json" {
			return writeProjectJSON(c, changes)
		}
		for _, change := range changes {
			warning := ""
			if change.ProtectedDeletion {
				warning = " [data / deletion protection]"
			}
			fmt.Fprintf(c.OutOrStdout(), "%s/%s %s %s %s -> %s %s%s\n", change.Variant, change.Group, change.Change, change.Identity, change.OldOwner, change.NewOwner, strings.Join(change.Fields, ", "), warning)
		}
		return nil
	}
	if name == "update" {
		return mcl.UpdateProject(ctx, req)
	}
	if name == "fetch" {
		if locked, _ := flags.GetBool("locked"); !locked {
			return errors.New("fetch requires --locked")
		}
		req.DependencyMode = mcl.DependencyModeLockedFetch
	}
	output, _ := flags.GetString("output-dir")
	redactSecrets, _ := flags.GetBool("redact-secrets")
	if name == "render" && output == "" {
		return errors.New("render --all requires --output-dir")
	}
	results, err := mcl.EvaluateProject(ctx, req, name == "check")
	if err != nil {
		return err
	}
	switch name {
	case "render":
		return renderProject(output, format, op, results, redactSecrets)
	case "lint":
		paths := map[string]bool{}
		for _, res := range results {
			for _, file := range res.ReadFiles {
				if filepath.Ext(file) == ".mcl" {
					paths[filepath.Join(res.ProjectRoot, filepath.FromSlash(file))] = true
				}
			}
		}
		deny, _ := flags.GetBool("deny-warnings")
		return lintFiles(deny, slices.Sorted(maps.Keys(paths)))
	default:
		for _, res := range results {
			slices.Sort(res.Warnings)
			for _, warning := range slices.Compact(res.Warnings) {
				fmt.Fprintf(c.ErrOrStderr(), "%s (%s): %s\n", res.Entry.Path, res.Entry.Variant, warning)
			}
		}
		return nil
	}
}

func writeProjectJSON(c *cobra.Command, v any) error {
	encoded, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return err
	}
	_, err = c.OutOrStdout().Write(append(encoded, '\n'))
	return err
}

func renderProject(output, format, operation string, results []mcl.ProjectResult, redactSecrets bool) error {
	files := make([]mcl.RenderedFile, 0, len(results))
	for _, result := range results {
		e := result.Entry
		variant := e.Variant
		if variant == "" {
			variant = "_default"
		}
		name := filepath.Join(variant, filepath.FromSlash(strings.TrimSuffix(e.Path, ".mcl")))
		plan := mcl.NewBundleOutputPlanForNamespace(result.Bundle, e.Namespace)
		if redactSecrets {
			plan = plan.WithSecretRedaction()
		}
		lifecycle := slices.ContainsFunc(result.Bundle.Artifacts, func(a mcl.Artifact) bool {
			return len(a.Lifecycle.Events) != 1 || a.Lifecycle.Events[0] != "main" || a.Lifecycle.Wait || len(a.Lifecycle.Cleanup) > 0 || a.Lifecycle.Priority != 0 || a.Lifecycle.Identity != ""
		})
		if lifecycle {
			parts, err := plan.RenderOperationWithFormat(operation, format)
			if err != nil {
				return err
			}
			for _, part := range parts {
				if redactSecrets && len(part.Content) == 0 {
					continue
				}
				part.Name = filepath.ToSlash(filepath.Join(name, part.Name))
				files = append(files, part)
			}
			continue
		}
		var body []byte
		var err error
		if format == "json" {
			body, err = plan.RenderPhaseJSON("main")
		} else {
			body, err = plan.RenderPhase("main")
		}
		if err != nil {
			return err
		}
		if redactSecrets && len(body) == 0 {
			continue
		}
		files = append(files, mcl.RenderedFile{Name: filepath.ToSlash(name) + "." + format, Content: body})
	}
	if redactSecrets && len(files) == 0 {
		return errors.New("redaction left no output files to render")
	}
	return writeManagedOutput(output, files, true)
}

func formatSources(name string, write, check bool) error {
	return filepath.WalkDir(name, func(filename string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if filename != name && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if filename == name {
			return formatFile(filename, write, check)
		}
		if !d.Type().IsRegular() || filepath.Ext(filename) != ".mcl" {
			return nil
		}
		return formatFile(filename, write, check)
	})
}
