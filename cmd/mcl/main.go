package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/manifest-configuration-language/mcl/internal/app"
	"github.com/manifest-configuration-language/mcl/internal/lsp"
	sourcepkg "github.com/manifest-configuration-language/mcl/internal/source"
	"github.com/manifest-configuration-language/mcl/internal/sourceindex"
	"github.com/manifest-configuration-language/mcl/pkg/mcl"
	"github.com/rivo/uniseg"
	"github.com/spf13/cobra"
)

// 診断元のパスが不明なときに表示する文字列。
const unknownPath = "<unknown>"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		diagnostics := sourcepkg.CollectDiagnostics(err)
		if len(diagnostics) == 0 {
			fmt.Fprintln(os.Stderr, "mcl:", err)
		}
		sources := make(map[string]indexedSource)
		for _, diagnostic := range diagnostics {
			printSourceDiagnostic(diagnostic, sources)
		}
		fmt.Fprintln(os.Stderr, "Run 'mcl help' to see available commands and flags.")
		os.Exit(1)
	}
}

func sourceDiagnosticWithPath(err error, path string) error {
	diagnostic, ok := mcl.SourceDiagnosticFromError(err)
	if !ok || diagnostic.Path != "" {
		return err
	}
	diagnostic.Path = path

	return diagnostic
}

type indexedSource struct {
	content []byte
	index   *sourceindex.Index
}

func printSourceDiagnostic(diagnostic mcl.SourceDiagnosticError, sources map[string]indexedSource) {
	writeSourceDiagnostic(os.Stderr, diagnostic, sources)
}

func writeSourceDiagnostic(writer io.Writer, diagnostic mcl.SourceDiagnosticError, sources map[string]indexedSource) {
	path := diagnostic.Path
	if path == "" {
		path = unknownPath
	}
	location := fmt.Sprintf("%s: %d", path, diagnostic.Span.Start)
	source, err := indexedDiagnosticSource(diagnostic.Path, sources)
	if err == nil && diagnostic.Span.Start >= 0 {
		line, column, lineText := sourceLineAtIndex(source.index, source.content, diagnostic.Span.Start)
		location = fmt.Sprintf("%s:%d:%d", path, line, column)
		fmt.Fprintf(writer, "  %s: %s: %s\n", location, diagnostic.Code, diagnostic.DisplayMessage())
		if !diagnostic.OmitSourceSnippet {
			printSourceLine(writer, line, column, lineText)
		}
	} else {
		fmt.Fprintf(writer, "  %s: %s: %s\n", location, diagnostic.Code, diagnostic.DisplayMessage())
	}
	for _, related := range diagnostic.Related {
		relatedPath := related.Path
		if relatedPath == "" {
			relatedPath = unknownPath
		}
		relatedLocation := fmt.Sprintf("%s: %d", relatedPath, related.Span.Start)
		relatedSource, err := indexedDiagnosticSource(related.Path, sources)
		if err == nil && related.Span.Start >= 0 {
			line, column, lineText := sourceLineAtIndex(relatedSource.index, relatedSource.content, related.Span.Start)
			relatedLocation = fmt.Sprintf("%s:%d:%d", relatedPath, line, column)
			fmt.Fprintf(writer, "  related: %s: %s\n", relatedLocation, related.Message)
			if !diagnostic.OmitSourceSnippet {
				printSourceLine(writer, line, column, lineText)
			}
		} else {
			fmt.Fprintf(writer, "  related: %s: %s\n", relatedLocation, related.Message)
		}
	}
}

func indexedDiagnosticSource(path string, cache map[string]indexedSource) (indexedSource, error) {
	if source, exists := cache[path]; exists {
		return source, nil
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return indexedSource{}, err
	}
	source := indexedSource{content: content, index: sourceindex.New(string(content))}
	cache[path] = source

	return source, nil
}

func sourceLineAt(source []byte, offset int) (int, int, string) {
	index := sourceindex.New(string(source))

	return sourceLineAtIndex(index, source, offset)
}

func sourceLineAtIndex(index *sourceindex.Index, source []byte, offset int) (int, int, string) {
	line, lineStart, lineEnd := index.LineAt(offset)
	lineText := source[lineStart:lineEnd]
	prefixWidth := len(fmt.Sprintf("    %d | ", line))
	column := terminalColumn(lineText[:min(offset-lineStart, len(lineText))], prefixWidth) - prefixWidth + 1

	return line, column, string(lineText)
}

func printSourceLine(writer io.Writer, line, column int, text string) {
	prefix := fmt.Sprintf("    %d | ", line)
	fmt.Fprintf(writer, "%s%s\n", prefix, text)
	fmt.Fprintf(writer, "%s%s^\n", strings.Repeat(" ", len(prefix)-2)+"| ", strings.Repeat(" ", max(column-1, 0)))
}

func terminalColumn(text []byte, initialColumn int) int {
	column := initialColumn
	for len(text) > 0 {
		tab := bytes.IndexByte(text, '\t')
		if tab < 0 {
			return column + uniseg.StringWidth(string(text))
		}
		column += uniseg.StringWidth(string(text[:tab]))
		column += 8 - column%8
		text = text[tab+1:]
	}

	return column
}

func run(ctx context.Context, args []string) error {
	if len(args) > 0 && (args[0] == "--version" || args[0] == "-version") {
		args = append([]string{"version"}, args[1:]...)
	}

	return newRootCommand(args).ExecuteContext(ctx) //nolint:contextcheck // Cobra propagates ctx to each RunE via command.Context(), not through the constructor.
}

func newRootCommand(args []string) *cobra.Command {
	root := &cobra.Command{
		Use:           "mcl",
		Short:         "Manifest Configuration Language CLI",
		SilenceErrors: true,
		SilenceUsage:  true,
		CompletionOptions: cobra.CompletionOptions{
			DisableDefaultCmd: true,
		},
		RunE: func(_ *cobra.Command, _ []string) error {
			return usageError()
		},
	}
	root.AddCommand(newRenderCommand(), newCheckCommand(), newExplainCommand(), newDiffCommand(), newLintCommand(), newFormatCommand())
	root.AddCommand(newUpdateCommand(), newFetchCommand(), newLSPCommand(), newVersionCommand())
	root.AddCommand(newCompletionCommand())
	root.AddCommand(newReferenceCommand())
	enableProjectCommands(root)
	root.AddCommand(newExportCommand())
	root.SetArgs(args)

	return root
}

func newCompletionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "completion <bash|zsh|fish|powershell>",
		Short: "Generate shell completion scripts",
		Long: "Generate a completion script for the specified shell. Supported shells are bash, zsh, fish, and powershell.\n\n" +
			"Examples:\n" +
			"  mcl completion bash > mcl-completion.bash\n" +
			"  source <(mcl completion bash)",
		Args: func(_ *cobra.Command, args []string) error {
			if len(args) != 1 {
				return errors.New("completion requires one shell: bash, zsh, fish, or powershell")
			}
			switch args[0] {
			case "bash", "zsh", "fish", "powershell":
				return nil
			default:
				return fmt.Errorf("unsupported shell %q: expected bash, zsh, fish, or powershell", args[0])
			}
		},
		RunE: func(command *cobra.Command, args []string) error {
			output := command.OutOrStdout()
			switch args[0] {
			case "bash":
				return command.Root().GenBashCompletionV2(output, true)
			case "zsh":
				return command.Root().GenZshCompletion(output)
			case "fish":
				return command.Root().GenFishCompletion(output, true)
			case "powershell":
				return command.Root().GenPowerShellCompletionWithDesc(output)
			default:
				return fmt.Errorf("unsupported shell %q", args[0])
			}
		},
	}
}

func newRenderCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "render [path]",
		Short: "Render Kubernetes resources",
		Long:  "Render one lifecycle phase or operation from a directory (default: .) or an MCL file. --operation and --phase cannot be combined. --operation requires --output-dir.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			target := "."
			if len(args) == 1 {
				target = args[0]
			}
			phase, _ := command.Flags().GetString("phase")
			operation, _ := command.Flags().GetString("operation")
			outputDir, _ := command.Flags().GetString("output-dir")
			format, _ := command.Flags().GetString("format")
			redactSecrets, _ := command.Flags().GetBool("redact-secrets")
			parameters, sources, allowNondeterministicOutput, err := commandEvaluationInputs(command)
			if err != nil {
				return err
			}

			return renderCommand(command.Context(), target, phase, operation, outputDir, format, redactSecrets, parameters, command.OutOrStdout(), commandEvaluationOptions(command, allowNondeterministicOutput, sources))
		},
	}
	command.Flags().String("phase", "", "lifecycle phase to render")
	command.Flags().String("operation", "", "operation to render")
	command.Flags().String("output-dir", "", "directory for operation output files")
	command.Flags().String("format", "yaml", "output format (yaml or json)")
	command.Flags().Bool("redact-secrets", false, "drop Secret documents and remove data and stringData from nested Secrets")
	addEvaluationInputFlags(command)
	addKubernetesVersionFlag(command)

	return command
}

func newCheckCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "check [path]",
		Short: "Validate rendered resources",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			target := "."
			if len(args) == 1 {
				target = args[0]
			}
			operation, _ := command.Flags().GetString("operation")
			parameters, sources, allowNondeterministicOutput, err := commandEvaluationInputs(command)
			if err != nil {
				return err
			}

			return checkCommand(command.Context(), target, operation, parameters, commandEvaluationOptions(command, allowNondeterministicOutput, sources))
		},
	}
	command.Flags().String("operation", "", "operation to check")
	addEvaluationInputFlags(command)
	addKubernetesVersionFlag(command)

	return command
}

func newExplainCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "explain [path]",
		Short: "Explain a resource field and its source",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			target := "."
			if len(args) == 1 {
				target = args[0]
			}
			apiVersion, _ := command.Flags().GetString("api-version")
			kind, _ := command.Flags().GetString("kind")
			name, _ := command.Flags().GetString("name")
			namespace, _ := command.Flags().GetString("namespace")
			phase, _ := command.Flags().GetString("phase")
			operation, _ := command.Flags().GetString("operation")
			path, _ := command.Flags().GetString("path")
			parameters, sources, allowNondeterministicOutput, err := commandEvaluationInputs(command)
			if err != nil {
				return err
			}

			return explainCommand(command.Context(), command.OutOrStdout(), target, apiVersion, kind, name, namespace, phase, operation, path, parameters, commandEvaluationOptions(command, allowNondeterministicOutput, sources))
		},
	}
	command.Flags().String("api-version", "", "Kubernetes API version (required)")
	command.Flags().String("kind", "", "Kubernetes resource kind (required)")
	command.Flags().String("name", "", "Kubernetes resource name (required)")
	command.Flags().String("namespace", "", "Kubernetes namespace")
	command.Flags().String("phase", "main", "lifecycle phase to inspect")
	command.Flags().String("operation", "", "operation to inspect")
	command.Flags().String("path", "", "JSON Pointer within the resource")
	addEvaluationInputFlags(command)
	addKubernetesVersionFlag(command)

	return command
}

func newDiffCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "diff <before> <after>",
		Short: "Compare rendered resources",
		Args:  exactArgs(2, "diff requires before and after paths"),
		RunE: func(command *cobra.Command, args []string) error {
			operation, _ := command.Flags().GetString("operation")
			parameters, sources, allowNondeterministicOutput, err := commandEvaluationInputs(command)
			if err != nil {
				return err
			}

			return diffCommand(command.Context(), args[0], args[1], operation, parameters, commandEvaluationOptions(command, allowNondeterministicOutput, sources))
		},
	}
	command.Flags().String("operation", "", "operation to compare")
	addEvaluationInputFlags(command)
	addKubernetesVersionFlag(command)

	return command
}

func newLintCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "lint [path...]",
		Short: "Report source diagnostics",
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) == 0 {
				args = []string{"."}
			}
			denyWarnings, _ := command.Flags().GetBool("deny-warnings")

			return lintFiles(denyWarnings, args)
		},
	}
	command.Flags().Bool("deny-warnings", false, "return an error when warnings are found")

	return command
}

func newFormatCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "fmt [path]",
		Short: "Format MCL source files",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			target := "."
			if len(args) == 1 {
				target = args[0]
			}
			write, _ := command.Flags().GetBool("write")
			check, _ := command.Flags().GetBool("check")

			return formatSources(target, write, check)
		},
	}
	command.Flags().BoolP("write", "w", false, "write formatted source to the input file")
	command.Flags().Bool("check", false, "return an error when source is not formatted")
	command.MarkFlagsMutuallyExclusive("write", "check")

	return command
}

const dependencyInputsHelp = "Directories recursively discover directories containing .mcl files. All inputs must share one project root."

func newUpdateCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "update [path...]",
		Short: "Update external dependencies and lock data",
		Long:  "Replace mcl.lock with the union of dependencies across all inputs. " + dependencyInputsHelp,
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) == 0 {
				args = []string{"."}
			}
			request, err := commandDependencyRequest(command, args)
			if err != nil {
				return err
			}
			return mcl.UpdateLock(command.Context(), request)
		},
	}
	command.Flags().StringArray("operation", nil, "lifecycle operation to update locks for; may be repeated (defaults to all operations)")
	addEvaluationInputFlags(command)
	addKubernetesVersionFlag(command)
	return command
}

func newFetchCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "fetch [path...]",
		Short: "Fetch dependencies recorded in mcl.lock",
		Long:  "Fetch only dependencies recorded in mcl.lock. " + dependencyInputsHelp,
		RunE: func(command *cobra.Command, args []string) error {
			if len(args) == 0 {
				args = []string{"."}
			}
			locked, _ := command.Flags().GetBool("locked")
			if !locked {
				return errors.New("fetch requires --locked")
			}
			request, err := commandDependencyRequest(command, args)
			if err != nil {
				return err
			}
			return mcl.FetchLocked(command.Context(), request)
		},
	}
	command.Flags().Bool("locked", false, "fetch only dependencies already recorded in mcl.lock")
	command.Flags().StringArray("operation", nil, "lifecycle operation to evaluate while fetching; may be repeated")
	addEvaluationInputFlags(command)
	addKubernetesVersionFlag(command)
	return command
}

func commandDependencyRequest(command *cobra.Command, paths []string) (mcl.DependencyRequest, error) {
	operationFlags, _ := command.Flags().GetStringArray("operation")
	operations := make([]mcl.Operation, 0, len(operationFlags))
	for _, operation := range operationFlags {
		operations = append(operations, mcl.Operation(operation))
	}
	parameters, sources, allowNondeterministicOutput, err := commandEvaluationInputs(command)
	if err != nil {
		return mcl.DependencyRequest{}, err
	}
	return mcl.DependencyRequest{
		Paths:      paths,
		Operations: operations,
		Parameters: parameters,
		Options:    commandEvaluationOptions(command, allowNondeterministicOutput, sources),
	}, nil
}

func newLSPCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "lsp",
		Short: "Start the Language Server Protocol server",
		Args:  exactArgs(0, "lsp does not accept arguments"),
		RunE: func(_ *cobra.Command, _ []string) error {
			return lsp.Run(os.Stdin, os.Stdout)
		},
	}
}

func newVersionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print build version information",
		Args:  exactArgs(0, "version does not accept arguments"),
		Run: func(_ *cobra.Command, _ []string) {
			identity := mcl.CurrentBuildIdentity()
			revision := identity.Revision
			if revision == "" {
				revision = "unknown"
			}
			modified := identity.Modified
			if modified == "" {
				modified = "unknown"
			}
			fmt.Fprintf(os.Stdout, "mcl %s (revision %s, modified %s, lock %d)\n", mcl.ToolchainVersion, revision, modified, mcl.LockFormatVersion)
		},
	}
}

func exactArgs(count int, message string) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != count {
			return errors.New(message)
		}

		return nil
	}
}

func parseParameters(values []string) (map[string]jsontext.Value, error) {
	parameters := make(map[string]jsontext.Value, len(values))
	for _, value := range values {
		name, parameterValue, found := strings.Cut(value, "=")
		if !found || name == "" {
			return nil, fmt.Errorf("invalid parameter %q; expected name=<JSON value>", value)
		}
		if _, exists := parameters[name]; exists {
			return nil, fmt.Errorf("parameter %q was provided more than once", name)
		}
		jsonValue := jsontext.Value(parameterValue)
		if !jsonValue.IsValid() {
			return nil, fmt.Errorf("invalid JSON value for parameter %q", name)
		}
		parameters[name] = jsonValue.Clone()
	}

	return parameters, nil
}

func addEvaluationInputFlags(command *cobra.Command) {
	command.Flags().StringArray("parameter", nil, "runtime parameter in name=<JSON value> form; may be repeated and strings must be quoted")
	command.Flags().StringArray("parameter-file", nil, "JSON object containing runtime parameters; may be repeated")
	command.Flags().Bool("allow-nondeterministic-output", false, "allow nondeterministic Helm output")
}

func commandEvaluationInputs(command *cobra.Command) (map[string]jsontext.Value, map[string]mcl.ParameterSource, bool, error) {
	parameterValues, _ := command.Flags().GetStringArray("parameter")
	parameterFiles, _ := command.Flags().GetStringArray("parameter-file")
	allowNondeterministicOutput, _ := command.Flags().GetBool("allow-nondeterministic-output")
	parameters, sources, err := parseParameterInputs(parameterValues, parameterFiles)

	return parameters, sources, allowNondeterministicOutput, err
}

func parseParameterInputs(values, paths []string) (map[string]jsontext.Value, map[string]mcl.ParameterSource, error) {
	parameters, err := parseParameters(values)
	if err != nil {
		return nil, nil, err
	}
	sources := make(map[string]mcl.ParameterSource, len(parameters))
	for _, value := range values {
		name, _, _ := strings.Cut(value, "=")
		sources[name] = mcl.ParameterSource{Label: "--parameter " + name}
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, fmt.Errorf("read parameter file %q: %w", path, err)
		}
		fileParameters, fileSources, err := mcl.ParseParameterFile(path, data)
		if err != nil {
			return nil, nil, fmt.Errorf("parse parameter file %q: %w", path, err)
		}
		names := make([]string, 0, len(fileParameters))
		for name := range fileParameters {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			value := fileParameters[name]
			if _, exists := sources[name]; exists {
				return nil, nil, fmt.Errorf("parameter %q was provided more than once by %s and --parameter-file %q", name, sources[name].Label, path)
			}
			if name == "" || !value.IsValid() {
				return nil, nil, fmt.Errorf("parse parameter file %q: invalid parameter %q", path, name)
			}
			parameters[name] = value.Clone()
			sources[name] = fileSources[name]
		}
	}

	return parameters, sources, nil
}

func evaluationOptions(allowNondeterministicOutput bool, sources map[string]mcl.ParameterSource) mcl.EvaluationOptions {
	return mcl.EvaluationOptions{AllowNondeterministicOutput: allowNondeterministicOutput, ParameterSources: sources}
}

func commandEvaluationOptions(command *cobra.Command, allowNondeterministicOutput bool, sources map[string]mcl.ParameterSource) mcl.EvaluationOptions {
	options := evaluationOptions(allowNondeterministicOutput, sources)
	options.KubernetesVersion, _ = command.Flags().GetString("kubernetes-version")

	return options
}

func addKubernetesVersionFlag(command *cobra.Command) {
	command.Flags().String("kubernetes-version", "", "Kubernetes OpenAPI schema version; omit to use the embedded default")
}

func expandLintPaths(paths []string) ([]string, error) {
	expanded := make([]string, 0, len(paths))
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			expanded = append(expanded, p)
			continue
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			return nil, err
		}
		var dirFiles []string
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".mcl") {
				continue
			}
			dirFiles = append(dirFiles, filepath.Join(p, name))
		}
		if len(dirFiles) == 0 {
			return nil, fmt.Errorf("no .mcl files in %q", p)
		}
		expanded = append(expanded, dirFiles...)
	}
	return expanded, nil
}

func lintFiles(denyWarnings bool, paths []string) error {
	resolved, err := expandLintPaths(paths)
	if err != nil {
		return err
	}
	var warnings int
	for _, path := range resolved {
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		module, err := mcl.ParseAST(string(source))
		if err != nil {
			return sourceDiagnosticWithPath(err, path)
		}
		diagnostics := mcl.LintAST(module)
		warnings += len(diagnostics)
		index := sourceindex.New(string(source))
		for _, diagnostic := range diagnostics {
			printLintDiagnostic(path, source, index, diagnostic)
		}
	}
	if denyWarnings && warnings > 0 {
		return fmt.Errorf("lint found %d warning(s)", warnings)
	}

	return nil
}

func lintCommand(args []string) error {
	command := newLintCommand()
	if err := command.ParseFlags(args); err != nil {
		return err
	}
	parsedArgs := command.Flags().Args()
	if command.Args != nil {
		if err := command.Args(command, parsedArgs); err != nil {
			return err
		}
	}

	return command.RunE(command, parsedArgs)
}

func printLintDiagnostic(path string, source []byte, index *sourceindex.Index, diagnostic mcl.Diagnostic) {
	if diagnostic.Span.Start < 0 {
		fmt.Fprintf(os.Stderr, "%s: %d: warning [%s]: %s\n", path, diagnostic.Line, diagnostic.Code, diagnostic.Message)

		return
	}
	line, column, lineText := sourceLineAtIndex(index, source, diagnostic.Span.Start)
	fmt.Fprintf(os.Stderr, "%s:%d:%d: warning [%s]: %s\n", path, line, column, diagnostic.Code, diagnostic.Message)
	printSourceLine(os.Stderr, line, column, lineText)
}

func diffCommand(ctx context.Context, beforePath, afterPath, operation string, parameters map[string]jsontext.Value, evaluationOptions mcl.EvaluationOptions) error {
	evaluate := func(path string) (mcl.Bundle, error) {
		return evaluateBundle(ctx, path, operation, parameters, evaluationOptions)
	}
	before, err := evaluate(beforePath)
	if err != nil {
		return fmt.Errorf("evaluate before input: %w", err)
	}
	if err := mcl.ValidateBundleOutput(before); err != nil {
		return err
	}
	after, err := evaluate(afterPath)
	if err != nil {
		return fmt.Errorf("evaluate after input: %w", err)
	}
	if err := mcl.ValidateBundleOutput(after); err != nil {
		return err
	}
	changes, err := mcl.DiffBundlesForKubernetesVersion(before, after, evaluationOptions.KubernetesVersion)
	if err != nil {
		return err
	}
	for _, change := range changes {
		switch change.Kind {
		case mcl.BundleResourceAdded:
			fmt.Fprintf(os.Stdout, "resource added: %s\n", change.Resource)
		case mcl.BundleResourceRemoved:
			fmt.Fprintf(os.Stdout, "resource removed: %s\n", change.Resource)
		case mcl.BundleFieldAdded:
			fmt.Fprintf(os.Stdout, "field added: %s%s = %s\n", change.Resource, change.Path, change.After)
		case mcl.BundleFieldRemoved:
			fmt.Fprintf(os.Stdout, "field removed: %s%s = %s\n", change.Resource, change.Path, change.Before)
		case mcl.BundleFieldChanged:
			fmt.Fprintf(os.Stdout, "field changed: %s%s: %s -> %s\n", change.Resource, change.Path, change.Before, change.After)
		case mcl.BundleLifecycleChanged:
			fmt.Fprintf(os.Stdout, "lifecycle changed: %s: %s -> %s\n", change.Resource, change.Before, change.After)
		}
	}

	return nil
}

func checkCommand(ctx context.Context, path, operation string, parameters map[string]jsontext.Value, evaluationOptions mcl.EvaluationOptions) error {
	_, err := (app.EvaluationService{}).Run(ctx, app.EvaluationRequest{
		Input: mcl.FileInput{Path: path}, Operation: app.EvaluationOperationCheck,
		LifecycleOperation: mcl.Operation(operation), Parameters: parameters, Options: evaluationOptions,
	})
	if err != nil {
		return err
	}

	return nil
}

func evaluateBundle(ctx context.Context, path, operation string, parameters map[string]jsontext.Value, evaluationOptions mcl.EvaluationOptions) (mcl.Bundle, error) {
	result, err := (app.EvaluationService{}).Run(ctx, app.EvaluationRequest{
		Input: mcl.FileInput{Path: path}, Operation: app.EvaluationOperationBundle,
		LifecycleOperation: mcl.Operation(operation), Parameters: parameters, Options: evaluationOptions,
	})
	if err != nil {
		return mcl.Bundle{}, err
	}

	return result.Bundle, nil
}

func renderCommand(ctx context.Context, path, phase, operation, outputDir, format string, redactSecrets bool, parameters map[string]jsontext.Value, outputWriter io.Writer, evaluationOptions mcl.EvaluationOptions) error {
	if operation != "" && phase != "" {
		return errors.New("--operation and --phase cannot be used together")
	}
	if operation != "" && outputDir == "" {
		return errors.New("--operation requires --output-dir")
	}
	if operation == "" && outputDir != "" {
		return errors.New("--output-dir requires --operation")
	}
	if format != "yaml" && format != "json" {
		return fmt.Errorf("unsupported output format %q", format)
	}
	bundle, err := evaluateBundle(ctx, path, operation, parameters, evaluationOptions)
	if err != nil {
		return err
	}
	plan := mcl.NewBundleOutputPlan(bundle)
	if redactSecrets {
		plan = plan.WithSecretRedaction()
	}
	if err := plan.Validate(); err != nil {
		return err
	}
	if operation != "" {
		files, err := plan.RenderOperationWithFormat(operation, format)
		if err != nil {
			return err
		}

		return writeOperationFiles(outputDir, files)
	}
	if phase == "" {
		phase = "main"
	}
	var output []byte
	if format == "json" {
		output, err = plan.RenderPhaseJSON(phase)
	} else {
		output, err = plan.RenderPhase(phase)
	}
	if err != nil {
		return err
	}
	_, err = outputWriter.Write(output)

	return err
}

func writeOperationFiles(outputDir string, files []mcl.RenderedFile) error {
	return writeManagedOutput(outputDir, files, false)
}

func validOutputName(name string, nested bool) bool {
	return fs.ValidPath(name) && filepath.IsLocal(filepath.FromSlash(name)) && !strings.ContainsAny(name, ":\\") && name != "." && name != operationOutputManifestName && (nested || filepath.Base(name) == name)
}

func writeManagedOutput(outputDir string, files []mcl.RenderedFile, nested bool) error {
	absoluteDir, err := filepath.Abs(outputDir)
	if err != nil {
		return fmt.Errorf("resolve operation output directory: %w", err)
	}
	if info, err := os.Lstat(absoluteDir); err == nil && info.Mode()&os.ModeSymlink != 0 {
		absoluteDir, err = filepath.EvalSymlinks(absoluteDir)
		if err != nil {
			return fmt.Errorf("resolve operation output directory symlink: %w", err)
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect operation output directory: %w", err)
	}
	if filepath.Base(absoluteDir) == string(filepath.Separator) || absoluteDir == filepath.VolumeName(absoluteDir)+string(filepath.Separator) {
		return errors.New("operation output directory cannot be a filesystem root")
	}

	parentDir := filepath.Dir(absoluteDir)
	if err := os.MkdirAll(parentDir, 0o755); err != nil {
		return fmt.Errorf("create operation output parent directory: %w", err)
	}
	stageDir, err := os.MkdirTemp(parentDir, "."+filepath.Base(absoluteDir)+".mcl-")
	if err != nil {
		return fmt.Errorf("create temporary operation output directory: %w", err)
	}
	defer os.RemoveAll(stageDir)
	if err := os.Chmod(stageDir, 0o700); err != nil {
		return fmt.Errorf("set temporary operation output directory permissions: %w", err)
	}

	manifest := operationOutputManifest{}
	seen := make(map[string]struct{}, len(files))
	for _, file := range files {
		if !validOutputName(file.Name, nested) {
			return fmt.Errorf("invalid operation output filename %q", file.Name)
		}
		if _, ok := seen[file.Name]; ok {
			return fmt.Errorf("duplicate operation output filename %q", file.Name)
		}
		seen[file.Name] = struct{}{}
		if nested {
			if err := os.MkdirAll(filepath.Join(stageDir, filepath.Dir(file.Name)), 0700); err != nil {
				return err
			}
		}
		if err := os.WriteFile(filepath.Join(stageDir, file.Name), file.Content, 0o600); err != nil {
			return fmt.Errorf("write operation output file %q: %w", file.Name, err)
		}
		digest := sha256.Sum256(file.Content)
		manifest.Files = append(manifest.Files, operationOutputManifestEntry{Name: file.Name, SHA256: hex.EncodeToString(digest[:])})
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		return fmt.Errorf("encode operation output manifest: %w", err)
	}
	if err := os.WriteFile(filepath.Join(stageDir, operationOutputManifestName), manifestBytes, 0o600); err != nil {
		return fmt.Errorf("write operation output manifest: %w", err)
	}

	backupDir := stageDir + ".previous"
	if _, err := os.Lstat(backupDir); err == nil {
		return errors.New("temporary operation output backup path already exists")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect temporary operation output backup path: %w", err)
	}

	if _, err := os.Lstat(absoluteDir); err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect operation output directory: %w", err)
		}
		if err := os.Rename(stageDir, absoluteDir); err != nil {
			return fmt.Errorf("install operation output directory: %w", err)
		}

		return nil
	}
	info, err := os.Stat(absoluteDir)
	if err != nil {
		return fmt.Errorf("inspect operation output directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("operation output path %q is not a directory", outputDir)
	}
	if err := validateManagedDirectory(absoluteDir, nested); err != nil {
		return err
	}
	if err := os.Rename(absoluteDir, backupDir); err != nil {
		return fmt.Errorf("move previous operation output directory: %w", err)
	}
	if err := os.Rename(stageDir, absoluteDir); err != nil {
		installErr := fmt.Errorf("install operation output directory: %w", err)
		if restoreErr := os.Rename(backupDir, absoluteDir); restoreErr != nil {
			return errors.Join(installErr, fmt.Errorf("restore previous operation output directory: %w", restoreErr))
		}

		return installErr
	}
	if err := os.RemoveAll(backupDir); err != nil {
		return fmt.Errorf("remove previous operation output directory %q after installing new output: %w", backupDir, err)
	}

	return nil
}

const operationOutputManifestName = ".mcl-manifest.json"

type operationOutputManifest struct {
	Files []operationOutputManifestEntry `json:"files"`
}

type operationOutputManifestEntry struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
}

func validateManagedDirectory(directory string, nested bool) error {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return fmt.Errorf("open operation output directory: %w", err)
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return fmt.Errorf("read operation output directory: %w", err)
	}
	if len(entries) == 0 {
		return nil
	}
	manifestInfo, err := root.Lstat(operationOutputManifestName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("refusing to replace non-empty operation output directory without %s", operationOutputManifestName)
		}

		return fmt.Errorf("inspect operation output manifest: %w", err)
	}
	if !manifestInfo.Mode().IsRegular() {
		return errors.New("operation output manifest is not a regular file")
	}
	manifestBytes, err := root.ReadFile(operationOutputManifestName)
	if err != nil {
		return fmt.Errorf("read operation output manifest: %w", err)
	}
	var manifest operationOutputManifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return fmt.Errorf("decode operation output manifest: %w", err)
	}

	managed := map[string]string{operationOutputManifestName: ""}
	for _, file := range manifest.Files {
		if !validOutputName(file.Name, nested) || len(file.SHA256) != sha256.Size*2 {
			return fmt.Errorf("invalid operation output manifest entry %q", file.Name)
		}
		if _, exists := managed[file.Name]; exists {
			return fmt.Errorf("duplicate operation output manifest entry %q", file.Name)
		}
		managed[file.Name] = file.SHA256
	}
	allowedDirs := map[string]bool{}
	for filename := range managed {
		for d := filepath.Dir(filename); d != "."; d = filepath.Dir(d) {
			allowedDirs[filepath.ToSlash(d)] = true
		}
	}
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if name == "." {
			return nil
		}
		if entry.IsDir() && allowedDirs[name] {
			return nil
		}
		wantDigest, exists := managed[name]
		if !exists {
			return fmt.Errorf("refusing to replace operation output directory containing unmanaged file %q", name)
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("managed operation output file %q is not a regular file", name)
		}
		delete(managed, name)
		if name == operationOutputManifestName {
			return nil
		}
		content, err := root.ReadFile(filepath.FromSlash(name))
		if err != nil {
			return fmt.Errorf("read managed operation output file %q: %w", name, err)
		}
		digest := sha256.Sum256(content)
		if hex.EncodeToString(digest[:]) != wantDigest {
			return fmt.Errorf("refusing to replace modified operation output file %q", name)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if len(managed) != 0 {
		return errors.New("refusing to replace incomplete managed operation output directory")
	}
	return nil
}

func formatFile(path string, write, check bool) error {
	source, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	formatted, err := mcl.FormatSource(string(source))
	if err != nil {
		return sourceDiagnosticWithPath(err, path)
	}
	formattedBytes := []byte(formatted)
	if write {
		if err := writeFileAtomically(path, formattedBytes); err != nil {
			return fmt.Errorf("write formatted source: %w", err)
		}

		return nil
	}
	if check {
		if !bytes.Equal(source, formattedBytes) {
			return fmt.Errorf("%s is not formatted", path)
		}

		return nil
	}
	_, err = os.Stdout.Write(formattedBytes)

	return err
}

func writeFileAtomically(path string, content []byte) error {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("resolve input file: %w", err)
	}
	info, err := os.Stat(target)
	if err != nil {
		return fmt.Errorf("inspect input file: %w", err)
	}
	directory := filepath.Dir(target)
	temporary, err := os.CreateTemp(directory, "."+filepath.Base(target)+".mcl-*")
	if err != nil {
		return fmt.Errorf("create temporary formatted file: %w", err)
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(info.Mode().Perm()); err != nil {
		_ = temporary.Close()

		return fmt.Errorf("set formatted file permissions: %w", err)
	}
	if _, err := temporary.Write(content); err != nil {
		_ = temporary.Close()

		return fmt.Errorf("write temporary formatted file: %w", err)
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()

		return fmt.Errorf("sync temporary formatted file: %w", err)
	}
	if err := temporary.Close(); err != nil {
		return fmt.Errorf("close temporary formatted file: %w", err)
	}
	if err := os.Rename(temporaryPath, target); err != nil {
		return fmt.Errorf("replace input file: %w", err)
	}

	return nil
}

func usageError() error {
	return errors.New("invalid command or arguments")
}
