package engine

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/manifest-configuration-language/mcl/internal/dependency"
	"github.com/manifest-configuration-language/mcl/internal/k8sschema"
	outputpkg "github.com/manifest-configuration-language/mcl/internal/output"
	"github.com/manifest-configuration-language/mcl/internal/project"
)

// Operation selects a Kubernetes lifecycle operation for evaluation or lock updates.
type Operation string

const (
	OperationDefault  Operation = ""
	OperationCreate   Operation = Operation(outputpkg.OperationCreate)
	OperationUpdate   Operation = Operation(outputpkg.OperationUpdate)
	OperationDelete   Operation = Operation(outputpkg.OperationDelete)
	OperationRollback Operation = Operation(outputpkg.OperationRollback)
	OperationVerify   Operation = Operation(outputpkg.OperationVerify)
)

// DependencyMode selects how remote dependencies are resolved during evaluation.
type DependencyMode uint8

const (
	// DependencyModeOffline resolves dependencies exclusively from mcl.lock and the local cache.
	DependencyModeOffline DependencyMode = iota
	// DependencyModeLockedFetch fetches dependencies recorded in mcl.lock on cache miss and verifies their digests without modifying mcl.lock.
	DependencyModeLockedFetch
)

// EvaluationInput identifies the MCL entrypoint and project files to evaluate.
// Supported variants are FileInput and ProjectInput.
//
//sumtype:decl
type EvaluationInput interface {
	isEvaluationInput()
}

// FileInput evaluates an MCL entrypoint on the host OS filesystem.
type FileInput struct {
	Path     string
	Source   *string
	Overlays map[string]string
}

func (FileInput) isEvaluationInput() {}

// ProjectInput evaluates an MCL entrypoint against an injected root-relative fs.FS.
type ProjectInput struct {
	ProjectRoot string
	Entrypoint  string
	FS          fs.FS
	Source      *string
	Overlays    map[string]string
}

func (ProjectInput) isEvaluationInput() {}

// EvaluationRequest configures a single MCL evaluation.
type EvaluationRequest struct {
	Input          EvaluationInput
	Operation      Operation
	Parameters     map[string]jsontext.Value
	Options        EvaluationOptions
	DependencyMode DependencyMode
}

// EvaluationResult contains the evaluated Bundle, discovered project root, and project-relative files read during evaluation.
type EvaluationResult struct {
	Bundle             Bundle
	ProjectRoot        string
	ReadFiles          []string
	OperationDependent bool
	// WatchCandidates lists missing local inputs without treating them as successfully read.
	WatchCandidates []string
}

// DependencyRequest selects either a single Input or OS Paths in one project.
// Directories recursively discover directories containing regular .mcl files. All targets share
// the same parameters and options but have independent evaluation budgets.
type DependencyRequest struct {
	Paths      []string
	Input      EvaluationInput
	Operations []Operation
	Parameters map[string]jsontext.Value
	Options    EvaluationOptions
}

// UpdateLockRequest is the original name of DependencyRequest.
type UpdateLockRequest = DependencyRequest

type preparedEvaluationTarget struct {
	root         string
	entry        string
	isDir        bool
	entryFiles   []string
	entryText    string
	hasEntryText bool
	overlays     map[string]string
	files        *projectFilesystem
	writer       dependency.AtomicFileWriter
	options      EvaluationOptions
}

var defaultLockUpdateOperations = []Operation{
	OperationCreate,
	OperationUpdate,
	OperationDelete,
	OperationRollback,
	OperationVerify,
}

// Evaluate validates request and evaluates the MCL project under ctx.
func Evaluate(ctx context.Context, request EvaluationRequest) (EvaluationResult, error) {
	if err := validateEvaluationOperation(request.Operation, true); err != nil {
		return EvaluationResult{}, err
	}
	if request.DependencyMode != DependencyModeOffline && request.DependencyMode != DependencyModeLockedFetch {
		return EvaluationResult{}, fmt.Errorf("unsupported dependency mode %d", request.DependencyMode)
	}
	target, err := prepareEvaluationTarget(ctx, request.Input, request.Options, request.DependencyMode, false)
	if err != nil {
		return EvaluationResult{}, err
	}
	dependencies, err := openEvaluationDependencies(ctx, target.root, target.files, target.writer, target.options, request.DependencyMode, false)
	if err != nil {
		return EvaluationResult{ProjectRoot: target.root, ReadFiles: target.files.readPaths(), WatchCandidates: target.files.projectFS.WatchCandidates()}, err
	}

	return evaluatePreparedTarget(ctx, target, request.Operation, request.Parameters, &dependencyEvaluation{lock: dependencies})
}

// UpdateLock resolves the union of all selected entrypoints and operations,
// replacing mcl.lock only after every evaluation succeeds.
func UpdateLock(ctx context.Context, request UpdateLockRequest) error {
	return evaluateDependencies(ctx, request, true)
}

// FetchLocked populates the cache from mcl.lock without changing the lock.
// With no operations specified, it evaluates the default operation.
func FetchLocked(ctx context.Context, request DependencyRequest) error {
	if len(request.Operations) == 0 {
		request.Operations = []Operation{OperationDefault}
	}
	return evaluateDependencies(ctx, request, false)
}

type dependencyEvaluation struct {
	lock   *dependency.Lock
	update bool
	// Only configured schemas may be shared. registerRuntimeBundleCRDSchemas
	// clones this map before adding CRDs emitted by a particular entrypoint.
	catalog map[customResourceDefinitionKey]crdVersionSchema
}

func evaluateDependencies(ctx context.Context, request DependencyRequest, update bool) error {
	operations, err := normalizeUpdateLockOperations(request.Operations)
	if err != nil {
		return err
	}
	mode := DependencyModeLockedFetch
	if update {
		mode = DependencyModeOffline
	}
	targets, err := dependencyTargets(ctx, request, mode, update)
	if err != nil {
		return err
	}
	first := targets[0]
	lock, err := openEvaluationDependencies(ctx, first.root, first.files, first.writer, first.options, mode, update)
	if err != nil {
		return err
	}
	if update {
		config, err := readProjectConfig(first.files)
		if err != nil {
			return err
		}
		if len(config.Project.Entries) > 0 {
			if err := lock.BeginProjectUpdate(true); err != nil {
				return err
			}
		}
	}
	session := &dependencyEvaluation{lock: lock, update: update}
	for _, target := range targets {
		for _, operation := range operations {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, err := evaluatePreparedTarget(ctx, target, operation, request.Parameters, session); err != nil {
				if len(targets) > 1 {
					return fmt.Errorf("evaluate %q: %w", target.entry, err)
				}
				return err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if update {
		return lock.Save()
	}
	return nil
}

func validateEvaluationOperation(operation Operation, allowDefault bool) error {
	if operation == OperationDefault && allowDefault {
		return nil
	}
	if !validOperation(string(operation)) {
		return fmt.Errorf("unknown operation %q", operation)
	}

	return nil
}

func normalizeUpdateLockOperations(operations []Operation) ([]Operation, error) {
	if len(operations) == 0 {
		return slices.Clone(defaultLockUpdateOperations), nil
	}
	unique := make([]Operation, 0, len(operations))
	seen := make(map[Operation]struct{}, len(operations))
	for _, operation := range operations {
		if err := validateEvaluationOperation(operation, true); err != nil {
			return nil, err
		}
		if _, exists := seen[operation]; exists {
			continue
		}
		seen[operation] = struct{}{}
		unique = append(unique, operation)
	}

	return unique, nil
}

func prepareEvaluationTarget(ctx context.Context, input EvaluationInput, options EvaluationOptions, dependencyMode DependencyMode, forUpdate bool) (preparedEvaluationTarget, error) {
	if ctx == nil {
		return preparedEvaluationTarget{}, errors.New("evaluation context is required")
	}
	if err := ctx.Err(); err != nil {
		return preparedEvaluationTarget{}, err
	}
	version, err := k8sschema.NormalizeKubernetesVersion(options.KubernetesVersion)
	if err != nil {
		return preparedEvaluationTarget{}, err
	}
	options.KubernetesVersion = version
	if options.CacheDirectory != "" && !filepath.IsAbs(options.CacheDirectory) {
		return preparedEvaluationTarget{}, errors.New("dependency cache directory must be absolute")
	}

	switch typed := input.(type) {
	case FileInput:
		return prepareFileEvaluationTarget(typed, options, forUpdate)
	case *FileInput:
		if typed == nil {
			return preparedEvaluationTarget{}, errors.New("evaluation input is required")
		}

		return prepareFileEvaluationTarget(*typed, options, forUpdate)
	case ProjectInput:
		return prepareProjectEvaluationTarget(typed, options, dependencyMode, forUpdate)
	case *ProjectInput:
		if typed == nil {
			return preparedEvaluationTarget{}, errors.New("evaluation input is required")
		}

		return prepareProjectEvaluationTarget(*typed, options, dependencyMode, forUpdate)
	default:
		return preparedEvaluationTarget{}, errors.New("evaluation input must be FileInput or ProjectInput")
	}
}

func prepareFileEvaluationTarget(input FileInput, options EvaluationOptions, forUpdate bool) (preparedEvaluationTarget, error) {
	if input.Path == "" {
		return preparedEvaluationTarget{}, errors.New("file input path is required")
	}
	if forUpdate && (input.Source != nil || len(input.Overlays) > 0) {
		return preparedEvaluationTarget{}, errors.New("lock update does not support source or overlay overrides")
	}
	for overlayPath := range input.Overlays {
		if overlayPath == "" {
			return preparedEvaluationTarget{}, errors.New("overlay path must not be empty")
		}
	}
	absolute, err := filepath.Abs(input.Path)
	if err != nil {
		return preparedEvaluationTarget{}, err
	}
	entry, err := resolveFileEntryPath(absolute, input.Source != nil)
	if err != nil {
		return preparedEvaluationTarget{}, err
	}
	isDir := false
	if input.Source == nil {
		if info, statErr := os.Stat(entry); statErr == nil && info.IsDir() {
			isDir = true
		}
	}
	rootDir := entry
	if !isDir {
		rootDir = filepath.Dir(entry)
	}
	root, err := discoverProjectRoot(rootDir)
	if err != nil {
		return preparedEvaluationTarget{}, err
	}
	files := newOSProjectFilesystem(root)
	canonicalOverlays := make(map[string]string, len(input.Overlays))
	for overlayPath, overlaySource := range input.Overlays {
		absoluteOverlay, err := filepath.Abs(overlayPath)
		if err != nil {
			return preparedEvaluationTarget{}, err
		}
		canonicalOverlay := absoluteOverlay
		if resolved, err := filepath.EvalSymlinks(absoluteOverlay); err == nil {
			canonicalOverlay = resolved
		} else if resolvedDir, dirErr := filepath.EvalSymlinks(filepath.Dir(absoluteOverlay)); dirErr == nil {
			canonicalOverlay = filepath.Join(resolvedDir, filepath.Base(absoluteOverlay))
		}
		if !pathWithin(root, canonicalOverlay) {
			continue
		}
		canonicalOverlays[canonicalOverlay] = overlaySource
	}
	target := preparedEvaluationTarget{
		root:     root,
		entry:    entry,
		isDir:    isDir,
		overlays: canonicalOverlays,
		files:    files,
		options:  options,
	}
	if isDir {
		entryFiles, err := files.listMCLFiles(entry, canonicalOverlays)
		if err != nil {
			return preparedEvaluationTarget{}, err
		}
		if len(entryFiles) == 0 {
			return preparedEvaluationTarget{}, fmt.Errorf("no .mcl files in %q", entry)
		}
		target.entryFiles = entryFiles
	} else {
		target.entryFiles = []string{entry}
		if input.Source != nil {
			target.entryText = *input.Source
			target.hasEntryText = true
		} else if overlaySource, exists := canonicalOverlays[entry]; exists {
			target.entryText = overlaySource
			target.hasEntryText = true
		}
	}

	return target, nil
}

func resolveFileEntryPath(absolute string, allowMissingFile bool) (string, error) {
	canonical, err := filepath.EvalSymlinks(absolute)
	if err == nil {
		return canonical, nil
	}
	if !allowMissingFile || !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}

	return absolute, nil
}

func prepareProjectEvaluationTarget(input ProjectInput, options EvaluationOptions, dependencyMode DependencyMode, forUpdate bool) (preparedEvaluationTarget, error) {
	if !filepath.IsAbs(input.ProjectRoot) {
		return preparedEvaluationTarget{}, fmt.Errorf("project root %q must be absolute", input.ProjectRoot)
	}
	if input.FS == nil {
		return preparedEvaluationTarget{}, errors.New("project filesystem is required")
	}
	entrypoint := input.Entrypoint
	if entrypoint == "" {
		entrypoint = "."
	}
	if entrypoint != "." && !validProjectPath(entrypoint) {
		return preparedEvaluationTarget{}, fmt.Errorf("invalid project entry path %q", input.Entrypoint)
	}
	if options.CacheDirectory != "" {
		return preparedEvaluationTarget{}, errors.New("shared dependency cache requires FileInput")
	}
	var writer dependency.AtomicFileWriter
	if forUpdate {
		if input.Source != nil || len(input.Overlays) > 0 {
			return preparedEvaluationTarget{}, errors.New("lock update does not support source or overlay overrides")
		}
		var ok bool
		writer, ok = input.FS.(dependency.AtomicFileWriter)
		if !ok {
			return preparedEvaluationTarget{}, errors.New("dependency updates require an atomic writable filesystem")
		}
	} else if dependencyMode == DependencyModeLockedFetch {
		var ok bool
		writer, ok = input.FS.(dependency.AtomicFileWriter)
		if !ok {
			return preparedEvaluationTarget{}, errors.New("locked dependency fetches require FileInput or an atomic writable filesystem")
		}
	}
	root := filepath.Clean(input.ProjectRoot)
	entry := root
	if entrypoint != "." {
		entry = filepath.Join(root, filepath.FromSlash(entrypoint))
	}
	canonicalOverlays := make(map[string]string, len(input.Overlays))
	for overlayPath, overlaySource := range input.Overlays {
		if !validProjectPath(overlayPath) {
			return preparedEvaluationTarget{}, fmt.Errorf("invalid project overlay path %q", overlayPath)
		}
		canonicalOverlays[filepath.Join(root, filepath.FromSlash(overlayPath))] = overlaySource
	}
	files := newProjectFilesystem(root, input.FS)
	target := preparedEvaluationTarget{
		root:     root,
		entry:    entry,
		overlays: canonicalOverlays,
		files:    files,
		writer:   writer,
		options:  options,
	}
	if input.Source != nil {
		if entrypoint == "." {
			return preparedEvaluationTarget{}, errors.New("project source override requires a file entrypoint")
		}
		target.entryFiles = []string{entry}
		target.entryText = *input.Source
		target.hasEntryText = true
	} else if overlaySource, exists := canonicalOverlays[entry]; exists {
		target.entryFiles = []string{entry}
		target.entryText = overlaySource
		target.hasEntryText = true
	} else {
		isDir := entrypoint == "."
		if !isDir {
			dirCheck, err := files.isDir(entry)
			if err != nil {
				return preparedEvaluationTarget{}, fmt.Errorf("resolve entry source %q: %w", entry, err)
			}
			isDir = dirCheck
		}
		if isDir {
			target.isDir = true
			entryFiles, err := files.listMCLFiles(entry, canonicalOverlays)
			if err != nil {
				return preparedEvaluationTarget{}, err
			}
			if len(entryFiles) == 0 {
				return preparedEvaluationTarget{}, fmt.Errorf("no .mcl files in %q", entry)
			}
			target.entryFiles = entryFiles
		} else {
			resolved, err := files.resolveReadPath(entry)
			if err != nil {
				return preparedEvaluationTarget{}, fmt.Errorf("resolve entry source %q: %w", entry, err)
			}
			target.entry = resolved
			target.entryFiles = []string{resolved}
		}
	}

	return target, nil
}

func openEvaluationDependencies(ctx context.Context, root string, files *projectFilesystem, writer dependency.AtomicFileWriter, options EvaluationOptions, dependencyMode DependencyMode, forUpdate bool) (*dependency.Lock, error) {
	var dependencies *dependency.Lock
	var err error
	switch {
	case forUpdate && files.osBacked:
		dependencies, err = dependency.OpenUpdate(ctx, root, dependencyToolchainIdentity())
	case forUpdate:
		dependencies, err = dependency.OpenUpdateWithFSAndWriter(ctx, root, dependencyToolchainIdentity(), files.files, writer)
	case dependencyMode == DependencyModeLockedFetch && files.osBacked:
		dependencies, err = dependency.OpenLockedFetch(ctx, root, dependencyToolchainIdentity())
	case dependencyMode == DependencyModeLockedFetch:
		dependencies, err = dependency.OpenLockedFetchWithFSAndWriter(ctx, root, dependencyToolchainIdentity(), files.files, writer)
	case files.osBacked:
		dependencies, err = dependency.Open(ctx, root, false, dependencyToolchainIdentity())
	default:
		dependencies, err = dependency.OpenWithFS(ctx, root, false, dependencyToolchainIdentity(), files.files)
	}
	if err != nil {
		return nil, err
	}
	if dependencies.LockFileRead() {
		files.recordRead("mcl.lock")
	}
	if options.CacheDirectory != "" {
		if err := dependencies.SetCacheDirectory(options.CacheDirectory); err != nil {
			return nil, err
		}
	}
	if options.CacheMaxBytes > 0 {
		dependencies.SetCacheMaxBytes(options.CacheMaxBytes)
	}
	if options.GitCredentialProvider != nil {
		dependencies.SetGitCredentialProvider(func(ctx context.Context, source string) (dependency.GitCredentials, error) {
			credentials, err := options.GitCredentialProvider(ctx, source)

			return dependency.GitCredentials{Username: credentials.Username, Password: credentials.Password}, err
		})
	}
	if options.OCICredentialProvider != nil {
		dependencies.SetOCICredentialProvider(func(ctx context.Context, registry string) (dependency.OCICredentials, error) {
			credentials, err := options.OCICredentialProvider(ctx, registry)

			return dependency.OCICredentials{
				Username:     credentials.Username,
				Password:     credentials.Password,
				RefreshToken: credentials.RefreshToken,
				AccessToken:  credentials.AccessToken,
			}, err
		})
	}
	if options.HTTPCredentialProvider != nil {
		dependencies.SetHTTPCredentialProvider(func(ctx context.Context, source string) (dependency.HTTPCredentials, error) {
			credentials, err := options.HTTPCredentialProvider(ctx, source)

			return dependency.HTTPCredentials{
				Username:    credentials.Username,
				Password:    credentials.Password,
				BearerToken: credentials.BearerToken,
			}, err
		})
	}

	return dependencies, nil
}

func evaluatePreparedTarget(ctx context.Context, target preparedEvaluationTarget, operation Operation, parameters map[string]jsontext.Value, session *dependencyEvaluation) (EvaluationResult, error) {
	resultWithReads := func(err error) (EvaluationResult, error) {
		return EvaluationResult{
			ProjectRoot:     target.root,
			ReadFiles:       target.files.readPaths(),
			WatchCandidates: target.files.projectFS.WatchCandidates(),
		}, err
	}
	config, err := readProjectConfig(target.files)
	if err != nil {
		return resultWithReads(err)
	}
	entry, err := config.target(target, parameters)
	if err != nil {
		return resultWithReads(err)
	}
	if entry.KubernetesVersion != "" {
		target.options.KubernetesVersion = entry.KubernetesVersion
	}
	crdSchemaSources, err := config.schemaSources()
	if err != nil {
		return resultWithReads(err)
	}
	pending, err := startProjectEvaluation(ctx, target, operation, parameters, session.lock)
	if err != nil {
		return resultWithReads(err)
	}
	if session.catalog == nil {
		session.catalog, err = loadCRDSchemaCatalogForRuntimeBundle(ctx, session.lock, crdSchemaSources, config.Validation.ExternalCRDs, pending.runtime, target.options.KubernetesVersion, session.update)
		if err != nil {
			return resultWithReads(err)
		}
	}
	catalog, err := config.entrySchemas(ctx, entry, pending, session.catalog)
	if err != nil {
		return resultWithReads(err)
	}
	bundle, err := pending.finish(ctx, catalog, config.Validation.Rules)
	if err != nil {
		return resultWithReads(err)
	}
	return EvaluationResult{
		Bundle:             bundle,
		ProjectRoot:        target.root,
		ReadFiles:          target.files.readPaths(),
		OperationDependent: pending.loader.projectSession.operationDependent,
		WatchCandidates:    target.files.projectFS.WatchCandidates(),
	}, nil
}

type pendingEvaluation struct {
	loader  *moduleLoader
	runtime *RuntimeBundle
	state   *EvaluationState
}

func startProjectEvaluation(ctx context.Context, target preparedEvaluationTarget, operation Operation, parameters map[string]jsontext.Value, lock *dependency.Lock) (*pendingEvaluation, error) {
	entryFiles := target.entryFiles
	if len(entryFiles) == 0 {
		entryFiles = []string{target.entry}
	}
	entryText := target.entryText
	hasEntryText := target.hasEntryText
	if !target.isDir && !hasEntryText {
		data, err := target.files.readLimitedFile(target.entry)
		if err != nil {
			return nil, fmt.Errorf("read entry source %q: %w", target.entry, err)
		}
		entryText = string(data)
		hasEntryText = true
	}
	targetFiles := make(map[string]bool, len(entryFiles))
	for _, file := range entryFiles {
		targetFiles[file] = true
	}
	loader := moduleLoader{
		targetFiles:                 targetFiles,
		skipUnknownParameterCheck:   len(entryFiles) > 1,
		ctx:                         ctx,
		root:                        target.root,
		files:                       target.files,
		entry:                       target.entry,
		entryText:                   entryText,
		hasEntryText:                hasEntryText,
		dependencies:                lock,
		operation:                   string(operation),
		allowNondeterministicOutput: target.options.AllowNondeterministicOutput,
		disableHelmSourceMapping:    target.options.DisableHelmSourceMapping,
		kubernetesVersion:           target.options.KubernetesVersion,
		parameters:                  maps.Clone(parameters),
		parameterSources:            cloneParameterSources(target.options.ParameterSources),
		overlays:                    target.overlays,
		session:                     &EvaluationSession{Budget: &functionBudget{ctx: ctx}, Allocations: &runtimeAllocationBudget{}},
		projectSession:              newProjectSession(),
	}
	combined := &RuntimeBundle{}
	declaredParams := make(map[string]struct{})
	var lastState *EvaluationState
	for _, file := range entryFiles {
		_, fragment, state, err := loader.evaluateRuntime(file, true)
		if err != nil {
			return nil, err
		}
		maps.Copy(declaredParams, state.declaredParameters)
		combined.Artifacts = append(combined.Artifacts, fragment.Artifacts...)
		combined.PendingChecks = append(combined.PendingChecks, fragment.PendingChecks...)
		combined.PendingValidations = append(combined.PendingValidations, fragment.PendingValidations...)
		lastState = state
	}
	if len(entryFiles) > 1 {
		for _, name := range slices.Sorted(maps.Keys(parameters)) {
			if _, exists := declaredParams[name]; !exists {
				return nil, fmt.Errorf("unknown parameter %q", name)
			}
		}
	}
	return &pendingEvaluation{loader: &loader, runtime: combined, state: lastState}, nil
}

func (p *pendingEvaluation) finish(ctx context.Context, catalog schemaCatalogMap, rules []projectRule) (Bundle, error) {
	runtimeBundle, state := p.runtime, p.state
	crdSchemas, err := registerRuntimeBundleCRDSchemas(ctx, runtimeBundle, catalog)
	if err != nil {
		return Bundle{}, err
	}
	p.loader.crdSchemas = crdSchemas
	if state.Module != nil {
		state.Module.CRDSchemas = crdSchemas
	}
	if err := resolveRuntimeBundle(runtimeBundle, state); err != nil { //nolint:contextcheck // EvaluationState carries the caller's context into adapters.
		return Bundle{}, err
	}
	if err := p.runRules(ctx, entryScope, rules, runtimeBundle.Artifacts); err != nil {
		return Bundle{}, err
	}
	bundle, err := runtimeBundleToBundle(*runtimeBundle)
	if err != nil {
		return Bundle{}, err
	}
	if state.Module != nil {
		bundle.diffSchemas = evaluatedDiffSchemas(bundle.Artifacts, state.Module.CRDSchemas)
		bundle.resourceDescriptors, err = kubernetesResourceDescriptorsFromCRDSchemas(state.Module.CRDSchemas)
		if err != nil {
			return Bundle{}, err
		}
	}
	return bundle, nil
}

func validProjectPath(name string) bool {
	return project.IsValidProjectPath(name)
}
