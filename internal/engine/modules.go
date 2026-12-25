package engine

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/manifest-configuration-language/mcl/internal/dependency"
	"github.com/manifest-configuration-language/mcl/internal/project"
	"github.com/manifest-configuration-language/mcl/internal/syntax"
)

const maxMCLSourceBytes = syntax.MaxSourceBytes

const (
	maxProjectMCLFiles    = project.MaxSourceFiles
	maxProjectMCLBytes    = project.MaxSourceTotal
	projectConfigFileName = project.ConfigFileName
)

// EvaluationOptionsはMCL評価全体に適用する実行オプションを保持します。
type EvaluationOptions struct {
	AllowNondeterministicOutput bool
	DisableHelmSourceMapping    bool
	// CacheDirectory shares digest-addressed dependencies between project evaluations. It must be absolute and requires an OS-backed project filesystem; empty keeps the project-local cache.
	CacheDirectory string
	// CacheMaxBytes limits the total size in bytes of cached dependencies under CacheDirectory (or the project cache); non-positive values fall back to MCL_CACHE_MAX_BYTES or the 1 GiB default.
	CacheMaxBytes          int64
	KubernetesVersion      string
	ParameterSources       map[string]ParameterSource
	GitCredentialProvider  GitCredentialProvider
	OCICredentialProvider  OCICredentialProvider
	HTTPCredentialProvider HTTPCredentialProvider
}

type GitCredentials struct {
	Username string
	Password string
}

type GitCredentialProvider func(context.Context, string) (GitCredentials, error)

// OCICredentials contains authentication credentials for an OCI Helm registry.
type OCICredentials struct {
	Username     string
	Password     string
	RefreshToken string
	AccessToken  string
}

// OCICredentialProvider retrieves credentials for a specific OCI registry host.
type OCICredentialProvider func(context.Context, string) (OCICredentials, error)

// HTTPCredentials contains authentication credentials for a private HTTPS dependency source.
type HTTPCredentials struct {
	Username    string
	Password    string
	BearerToken string
}

// HTTPCredentialProvider retrieves credentials for a specific HTTPS dependency URL.
type HTTPCredentialProvider func(context.Context, string) (HTTPCredentials, error)

type moduleLoader struct {
	included                  map[string]bool
	targetFiles               map[string]bool
	includeInputs             map[string]RuntimeValue
	skipUnknownParameterCheck bool
	//nolint:containedctx // Contextはモジュール評価とAdapter呼び出しの間で共有します。
	ctx                         context.Context
	root                        string
	files                       *projectFilesystem
	graph                       *moduleGraph
	entry                       string
	entryText                   string
	hasEntryText                bool
	dependencies                *dependency.Lock
	operation                   string
	allowNondeterministicOutput bool
	disableHelmSourceMapping    bool
	kubernetesVersion           string
	parameters                  map[string]jsontext.Value
	parameterSources            map[string]ParameterSource
	overlays                    map[string]string
	textImports                 map[string]string
	textBytes                   int64
	session                     *EvaluationSession
	projectSession              *ProjectSession
	crdSchemas                  map[customResourceDefinitionKey]crdVersionSchema
}

func runtimeBundleToBundle(runtimeBundle RuntimeBundle) (Bundle, error) {
	bundle := Bundle{Artifacts: make([]Artifact, len(runtimeBundle.Artifacts))}
	for index, artifact := range runtimeBundle.Artifacts {
		value, err := runtimeValueToValue(artifact.Value)
		if err != nil {
			return Bundle{}, fmt.Errorf("emitted value %d: %w", index+1, err)
		}
		bundle.Artifacts[index] = Artifact{Value: value, Lifecycle: artifact.Lifecycle}
	}

	return bundle, nil
}

// ResolveImportPath resolves an imported module inside its project root.
func ResolveImportPath(importer, modulePath string) (string, error) {
	return project.ResolveImportPath(importer, modulePath)
}

type DependentMCLSourceIndex = project.DependentMCLSourceIndex

type DependentMCLFileChange = project.DependentMCLFileChange

func DependentMCLSources(target string, workspaceRoots []string, overlays map[string]string) (map[string]string, error) {
	return project.DependentMCLSources(target, workspaceRoots, overlays)
}

func DependentMCLSourcesForProjectFS(projectRoot, targetPath string, files fs.FS) (map[string]string, error) {
	return project.DependentMCLSourcesForProjectFS(projectRoot, targetPath, files)
}

// DiscoverProjectRoot finds the closest enclosing directory containing mcl.toml.
func DiscoverProjectRoot(directory string) (string, error) {
	return discoverProjectRoot(directory)
}

func discoverProjectRoot(directory string) (string, error) {
	return project.DiscoverRoot(directory)
}

func (loader *moduleLoader) evaluateRuntime(path string, entry bool) ([]RuntimeEntry, *RuntimeBundle, *EvaluationState, error) {
	return loader.evaluateModule(path, entry, nil)
}

func (loader *moduleLoader) evaluateModule(path string, entry bool, inputs map[string]RuntimeValue) ([]RuntimeEntry, *RuntimeBundle, *EvaluationState, error) {
	if loader.ctx == nil {
		loader.ctx = context.Background()
	}
	if loader.files == nil {
		loader.files = newOSProjectFilesystem(loader.root)
	}
	if loader.projectSession == nil {
		loader.projectSession = newProjectSession()
	}
	if err := loader.ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	if loader.session == nil {
		loader.session = &EvaluationSession{}
	}
	if loader.session.Budget == nil {
		loader.session.Budget = &functionBudget{ctx: loader.ctx}
	} else if loader.session.Budget.ctx == nil {
		loader.session.Budget.ctx = loader.ctx
	}
	if loader.session.Allocations == nil {
		loader.session.Allocations = &runtimeAllocationBudget{}
	}
	inTargetSet := entry || loader.targetFiles[path]
	effectiveInputs := inputs
	if effectiveInputs == nil && inTargetSet && loader.includeInputs != nil {
		effectiveInputs = loader.includeInputs
	}
	useCache := inputs == nil
	if useCache {
		if cached, ok := loader.projectSession.evaluated[path]; ok && (cached.inTargetSet || !inTargetSet) {
			if entry {
				return slices.Clone(cached.exports), cached.bundle, cached.state, nil
			}
			return slices.Clone(cached.exports), &RuntimeBundle{}, cached.state, nil
		}
	}
	if loader.graph == nil {
		loader.graph = &moduleGraph{root: loader.root, files: loader.files}
	}
	if err := loader.graph.enter(path); err != nil {
		return nil, nil, nil, err
	}
	defer loader.graph.leave(path)
	var source string
	if (loader.hasEntryText || loader.entryText != "") && path == loader.entry {
		source = loader.entryText
	} else if overlaySource, exists := loader.overlays[path]; exists {
		source = overlaySource
	} else {
		data, err := loader.files.readLimitedFile(path)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("read module %q: %w", path, err)
		}
		source = string(data)
	}
	module, err := loader.graph.parse(path, source)
	if err != nil {
		return nil, nil, nil, err
	}
	setModuleASTSourcePath(module, path)
	types, err := collectTypeDefinitionsAST(module)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := loadTypeSchemaFilesWithFilesystem(types, loader.root, path, loader.dependencies, loader.files, loader.projectSession.analysis); err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	moduleContext := &ModuleContext{Context: loader.ctx, ProjectRoot: loader.root, filesystem: loader.files, Dependencies: loader.dependencies, HelmOperation: loader.operation, AllowNondeterministicOutput: loader.allowNondeterministicOutput, DisableHelmSourceMapping: loader.disableHelmSourceMapping, KubernetesVersion: loader.kubernetesVersion, Analysis: loader.projectSession.analysis, CRDSchemas: loader.crdSchemas, operationDependent: &loader.projectSession.operationDependent}
	state := &EvaluationState{
		EvaluationSession:         loader.session,
		Environment:               make(map[string]RuntimeValue),
		StaticTypes:               make(map[string]TypeAnalysis),
		Types:                     types,
		Stack:                     make(map[string]bool),
		SourcePath:                path,
		Module:                    moduleContext,
		skipUnknownParameterCheck: loader.skipUnknownParameterCheck && inTargetSet,
	}
	state.loader = loader
	if effectiveInputs != nil {
		state.includeParameters = effectiveInputs
	} else if inTargetSet {
		state.Parameters = maps.Clone(loader.parameters)
		state.ParameterSources = loader.parameterSources
	}
	for _, node := range module.Nodes {
		declaration, ok := node.(*ImportDeclaration)
		if !ok || declaration.Include {
			continue
		}
		if _, exists := state.Environment[declaration.Name]; exists {
			return nil, nil, nil, fmt.Errorf("%s:%d: %q is already defined", path, declaration.Line, declaration.Name)
		}
		var imported RuntimeValue
		var entries []RuntimeEntry
		if declaration.Text {
			dependency, err := loader.resolveImport(path, declaration.ModulePath)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("%s:%d: %w", path, declaration.Line, err)
			}
			text, err := loader.readTextImport(dependency)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("%s:%d: read imported text %q: %w", path, declaration.Line, declaration.ModulePath, err)
			}
			imported = RuntimeValue{Value: runtimeValueData{Kind: String, Text: text}}
		} else if strings.HasPrefix(declaration.ModulePath, "std:") {
			var exists bool
			entries, exists = standardRuntimeLibrary(declaration.ModulePath)
			if !exists {
				return nil, nil, nil, fmt.Errorf("%s:%d: standard library module %q is not available", path, declaration.Line, declaration.ModulePath)
			}
			for index := range entries {
				if entries[index].Value.Kind() == Function {
					entries[index].Value.Value.SourcePath = path
					entries[index].Value.ModuleContext = moduleContext
				}
			}
		} else {
			dependency, err := loader.resolveImport(path, declaration.ModulePath)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("%s:%d: %w", path, declaration.Line, err)
			}
			entries, _, _, err = loader.evaluateRuntime(dependency, false)
			if err != nil {
				return nil, nil, nil, err
			}
			if cached := loader.projectSession.evaluated[dependency]; cached != nil {
				state.StaticTypes[declaration.Name] = cached.exportType
				for name, typeExpr := range cached.exportedTypes {
					state.Types[declaration.Name+"."+name] = typeExpr
				}
			}
		}
		if err := loader.session.Allocations.consume(len(entries) + 1); err != nil {
			return nil, nil, nil, sourceDiagnostic(path, declaration.Span, err)
		}
		if !declaration.Text {
			imported = RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: entries}
		}
		state.Environment[declaration.Name] = imported
		if _, typed := state.StaticTypes[declaration.Name]; !typed {
			if inferred, known := inferRuntimeValueStaticType(imported); known {
				state.StaticTypes[declaration.Name] = inferred
			}
		}
	}
	if err := validateTypeDefinitionsAST(module, state.Types); err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	declarationValues := 0
	for _, node := range module.Nodes {
		switch node.(type) {
		case *FunctionDeclaration, *RuleDeclaration:
			declarationValues++
		}
	}
	if err := loader.session.Allocations.consume(declarationValues); err != nil {
		return nil, nil, nil, sourceDiagnostic(path, SourceSpan{}, err)
	}
	exports, bundle, err := evaluateModuleASTRuntime(module, state, inTargetSet)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", path, err)
	}
	if bundle == nil {
		bundle = &RuntimeBundle{}
	}
	bundle.PendingChecks = append(bundle.PendingChecks, state.includeChecks...)
	exportedTypes := make(map[string]ResolvedType)
	typeScope := maps.Clone(state.Types)
	scopeID := TypeScopeID(path)
	state.Module.Analysis.registerScope(scopeID, typeScope)
	for _, node := range module.Nodes {
		declaration, ok := node.(*TypeDeclaration)
		if ok && declaration.Exported {
			typeExpr := state.Types[declaration.Name]
			typeExpr.ScopeID = scopeID
			typeExpr = expandStaticTypeAliases(typeExpr, state.Types, state.Module.Analysis, make(map[string]bool))
			exportedTypes[declaration.Name] = typeExpr
		}
	}
	exportType := moduleExportAnalysis(exports, state)
	if useCache {
		loader.projectSession.evaluated[path] = &evaluatedModule{
			exports:        slices.Clone(exports),
			exportedTypes:  exportedTypes,
			exportType:     exportType,
			bundle:         bundle,
			state:          state,
			declaredParams: maps.Clone(state.declaredParameters),
			inTargetSet:    inTargetSet,
		}
		loader.projectSession.runtimeCache[path] = slices.Clone(exports)
		loader.projectSession.runtimeTypes[path] = exportedTypes
		loader.projectSession.runtimeExports[path] = exportType
	}
	if !entry {
		return exports, &RuntimeBundle{}, state, nil
	}

	return exports, bundle, state, nil
}

func (loader *moduleLoader) resolveImport(importer, modulePath string) (string, error) {
	if loader.graph == nil {
		loader.graph = &moduleGraph{root: loader.root, files: loader.files}
	}

	return loader.graph.resolveImport(importer, modulePath)
}

func (loader *moduleLoader) readTextImport(path string) (string, error) {
	if text, exists := loader.textImports[path]; exists {
		return text, nil
	}
	if len(loader.textImports) >= maxProjectMCLFiles {
		return "", fmt.Errorf("project imports more than %d text files", maxProjectMCLFiles)
	}
	data, err := loader.files.readLimitedFile(path)
	if err != nil {
		return "", err
	}
	if loader.textBytes+int64(len(data)) > maxProjectMCLBytes {
		return "", fmt.Errorf("project imported text exceeds the %d-byte limit", maxProjectMCLBytes)
	}
	if !utf8.Valid(data) {
		return "", errors.New("imported text is not valid UTF-8")
	}
	text := string(data)
	if loader.textImports == nil {
		loader.textImports = make(map[string]string)
	}
	loader.textImports[path] = text
	loader.textBytes += int64(len(data))

	return text, nil
}

func setModuleASTSourcePath(module ModuleAST, path string) {
	for _, node := range module.Nodes {
		switch declaration := node.(type) {
		case *ImportDeclaration:
			declaration.SourcePath = path
		case *TypeDeclaration:
			declaration.SourcePath = path
		case *RuleDeclaration:
			declaration.SourcePath = path
			if declaration.Rule != nil {
				for index := range declaration.Rule.Requirements {
					declaration.Rule.Requirements[index].SourcePath = path
				}
			}
		case *FunctionDeclaration:
			declaration.SourcePath = path
		case *LetDeclaration:
			declaration.SourcePath = path
		case *EmitStatement:
			declaration.SourcePath = path
		case *ValidateStatement:
			declaration.SourcePath = path
		}
	}
}
