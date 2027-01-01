package engine

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/sync/errgroup"
)

// ProjectRequest selects one complete project or a named variant. Updates are
// explicit and never combined with check, render or locked fetch.
type ProjectRequest struct {
	Directory      string
	Variant        string
	Jobs           int
	Operation      Operation
	Options        EvaluationOptions
	DependencyMode DependencyMode
}

type ProjectResult struct {
	Entry ProjectEntry
	EvaluationResult
	Warnings []string
}

// UpdateProject resolves the dependency and schema union before saving one lock.
func UpdateProject(ctx context.Context, req ProjectRequest) error {
	_, err := runProject(ctx, req, true, false)
	return err
}

// EvaluateProject evaluates the declared inventory with bounded parallelism.
// Check additionally validates ownership, references and variant-scoped rules.
func EvaluateProject(ctx context.Context, req ProjectRequest, check bool) ([]ProjectResult, error) {
	return runProject(ctx, req, false, check)
}

type projectScope struct{ variant, group string }

func (e ProjectEntry) scope() projectScope { return projectScope{e.Variant, e.Group} }

func (c *projectConfig) target(t preparedEvaluationTarget, parameters map[string]jsontext.Value) (ProjectEntry, error) {
	if len(c.Project.Entries) == 0 {
		return ProjectEntry{Group: steadyGroup, Parameters: parameters}, nil
	}
	rel, err := t.files.relativePath(t.entry)
	if err != nil {
		return ProjectEntry{}, err
	}
	var selected ProjectEntry
	matched := false
	for _, d := range c.Project.Entries {
		if !d.matcher.Match(rel) {
			continue
		}
		matched = true
		candidates, err := c.expand(t.files, d, rel, t.isDir)
		if err != nil {
			return ProjectEntry{}, err
		}
		for _, e := range candidates {
			if !maps.EqualFunc(e.Parameters, parameters, func(a, b jsontext.Value) bool {
				a, b = a.Clone(), b.Clone()
				return a.Canonicalize() == nil && b.Canonicalize() == nil && bytes.Equal(a, b)
			}) {
				continue
			}
			if selected.Path != "" {
				return ProjectEntry{}, fmt.Errorf("ambiguous target %q; select unique variant parameters", rel)
			}
			selected = e
		}
	}
	if !matched {
		return ProjectEntry{Path: rel, Group: steadyGroup, Parameters: parameters}, nil
	}
	if selected.Path == "" {
		return ProjectEntry{}, fmt.Errorf("%s: parameters do not match a declared project variant", rel)
	}
	return selected, nil
}

func projectParallel(ctx context.Context, jobs, n int, fn func(context.Context, int) error) error {
	g, work := errgroup.WithContext(ctx)
	g.SetLimit(jobs)
	for i := range n {
		if work.Err() != nil {
			break
		}
		g.Go(func() error { return fn(ctx, i) })
	}
	return g.Wait()
}

func runProject(ctx context.Context, req ProjectRequest, update, check bool) ([]ProjectResult, error) {
	if ctx == nil || req.Jobs < 0 {
		return nil, errors.New("expected a context and a non-negative job limit")
	}
	if req.DependencyMode != DependencyModeOffline && req.DependencyMode != DependencyModeLockedFetch {
		return nil, errors.New("invalid project dependency mode")
	}
	if err := validateEvaluationOperation(req.Operation, true); err != nil {
		return nil, err
	}
	if req.Operation == OperationDefault {
		req.Operation = OperationCreate
	}
	if req.Jobs == 0 {
		req.Jobs = runtime.GOMAXPROCS(0)
	}
	root, err := ProjectRoot(req.Directory)
	if err != nil {
		return nil, err
	}
	files := newOSProjectFilesystem(root)
	config, err := readProjectConfig(files)
	if err != nil {
		return nil, err
	}
	entries, err := config.entries(files)
	if err != nil {
		return nil, err
	}
	if req.Variant != "" {
		entries = slices.DeleteFunc(entries, func(e ProjectEntry) bool { return e.Variant != req.Variant })
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("no project entries match variant %q", req.Variant)
	}
	lock, err := openEvaluationDependencies(ctx, root, files, nil, req.Options, req.DependencyMode, update)
	if err != nil {
		return nil, err
	}
	if update {
		if err := lock.BeginProjectUpdate(req.Variant != ""); err != nil {
			return nil, err
		}
	} else if !lock.LockFileRead() && req.DependencyMode == DependencyModeLockedFetch {
		return nil, errors.New("project fetch requires mcl.lock; run mcl update --all")
	}
	sources, err := config.schemaSources()
	if err != nil {
		return nil, err
	}
	catalog, err := loadCRDSchemaCatalogSources(ctx, lock, sources, config.Validation.ExternalCRDs)
	if err != nil {
		return nil, err
	}
	pending := make([]*pendingEvaluation, len(entries))
	jobs := req.Jobs
	// The mutable resolver is single-owner. Compilation and validation below
	// are parallel; immutable locked and offline evaluation can run in parallel too.
	if update {
		jobs = 1
	}
	err = projectParallel(ctx, jobs, len(entries), func(ctx context.Context, i int) error {
		entry := entries[i]
		options := req.Options
		if entry.KubernetesVersion != "" {
			options.KubernetesVersion = entry.KubernetesVersion
		}
		entryPath := root
		if entry.Path != "." {
			entryPath = filepath.Join(root, filepath.FromSlash(entry.Path))
		}
		target, err := prepareEvaluationTarget(ctx, FileInput{Path: entryPath}, options, req.DependencyMode, update)
		if err != nil {
			return err
		}
		if target.root != root {
			return fmt.Errorf("entry %q escaped project", entry.Path)
		}
		target.files.recordRead(projectConfigFileName)
		if entry.Inventory != "" {
			target.files.recordRead(entry.Inventory)
		}
		if lock.LockFileRead() {
			target.files.recordRead("mcl.lock")
		}
		pending[i], err = startProjectEvaluation(ctx, target, req.Operation, entry.Parameters, lock)
		if err != nil {
			return fmt.Errorf("evaluate %q (%s): %w", entry.Path, entry.Variant, err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	registry, err := collectProjectSchemas(entries, pending, catalog, lock, req.Variant)
	if err != nil {
		return nil, err
	}
	// Schema collection must complete for every provider before validating
	// consumers. In particular, path ordering is not dependency ordering.
	keepRuntime := check && slices.ContainsFunc(config.Validation.Rules, func(r projectRule) bool { return r.Scope == variantScope })
	results := make([]ProjectResult, len(entries))
	err = projectParallel(ctx, req.Jobs, len(entries), func(ctx context.Context, i int) error {
		p, e := pending[i], entries[i]
		p.loader.ctx = ctx
		p.state.Module.Context = ctx
		p.state.Budget.ctx = ctx
		bundle, err := p.finish(ctx, registry[e.scope()], config.Validation.Rules)
		if err != nil {
			return fmt.Errorf("validate %q (%s): %w", e.Path, e.Variant, err)
		}
		if err := NewBundleOutputPlan(bundle).WithDestinationNamespace(e.Namespace).Validate(); err != nil {
			return fmt.Errorf("validate %q (%s): %w", e.Path, e.Variant, err)
		}
		results[i] = ProjectResult{Entry: e, EvaluationResult: EvaluationResult{Bundle: bundle, ProjectRoot: root, ReadFiles: p.loader.files.readPaths(), WatchCandidates: p.loader.files.projectFS.WatchCandidates()}}
		if !keepRuntime {
			pending[i] = nil
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if check {
		if err := config.checkResources(results); err != nil {
			return nil, err
		}
		if err := config.variantRules(ctx, entries, pending); err != nil {
			return nil, err
		}
	}
	if update {
		if err := lock.Save(); err != nil {
			return nil, err
		}
	}
	return results, nil
}

func (c *projectConfig) variantRules(ctx context.Context, entries []ProjectEntry, items []*pendingEvaluation) error {
	if !slices.ContainsFunc(c.Validation.Rules, func(r projectRule) bool { return r.Scope == variantScope }) {
		return nil
	}
	groups := make(map[projectScope][]RuntimeArtifact)
	for i, e := range entries {
		groups[e.scope()] = append(groups[e.scope()], items[i].runtime.Artifacts...)
	}
	for i, e := range entries {
		if artifacts, ok := groups[e.scope()]; ok {
			if err := items[i].runRules(ctx, variantScope, c.Validation.Rules, artifacts); err != nil {
				return fmt.Errorf("variant %q group %q: %w", e.Variant, e.Group, err)
			}
			delete(groups, e.scope())
		}
	}
	return nil
}

func (p *pendingEvaluation) runRules(ctx context.Context, scope string, rules []projectRule, artifacts []RuntimeArtifact) error {
	for _, r := range rules {
		if r.Scope != scope {
			continue
		}
		module := filepath.Join(p.loader.root, filepath.FromSlash(r.Module))
		// Policy modules have no network-capable resolver. They use the same
		// evaluator and exported Rule values as an ordinary import.
		loader := moduleLoader{ctx: ctx, root: p.loader.root, files: p.loader.files, kubernetesVersion: p.loader.kubernetesVersion, crdSchemas: p.loader.crdSchemas}
		exports, output, state, err := loader.evaluateRuntime(module, false)
		if err != nil {
			return fmt.Errorf("policy %q: %w", r.Module, err)
		}
		if len(output.Artifacts) > 0 {
			return fmt.Errorf("policy module %q must not emit", r.Module)
		}
		idx := slices.IndexFunc(exports, func(e RuntimeEntry) bool { return e.Key == r.Rule && e.Value.Rule != nil })
		if idx < 0 {
			return fmt.Errorf("module %q does not export rule %q", r.Module, r.Rule)
		}
		values := make([]RuntimeValue, len(artifacts))
		for i, artifact := range artifacts {
			values[i] = artifact.Value
			values[i].Value.setLifecycleMetadata(nil)
		}
		value := RuntimeValue{Value: runtimeValueData{Kind: List, SourcePath: module}, List: values}
		validation := RuntimeValidation{Rule: *exports[idx].Value.Rule, Value: value, SourcePath: module, Line: 1}
		// The final output is already resolved. Do not walk it again as if it
		// were a fresh Bundle (that would re-index refs across application owners).
		state.ActiveRules = map[*runtimeRuleIdentity]bool{}
		if err := validateRuntimeRule(validation, state, func(v *RuntimeValue) error { //nolint:contextcheck // The rule evaluation state inherits ctx from the module loader above.
			if !runtimeValueHasDeferred(*v) {
				return nil
			}
			return errors.New("project rules cannot introduce unresolved resource references")
		}); err != nil {
			return fmt.Errorf("policy %s.%s: %w", r.Module, r.Rule, err)
		}
	}
	return nil
}

func projectGroup(version string) string {
	group, _, ok := strings.Cut(version, "/")
	if ok {
		return group
	}
	return ""
}
