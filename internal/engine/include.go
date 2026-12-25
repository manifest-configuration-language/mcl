package engine

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	semtypes "github.com/manifest-configuration-language/mcl/internal/types"
)

func evaluateInclude(decl *ImportDeclaration, state *EvaluationState, bundle *RuntimeBundle) error {
	loader := state.loader
	if loader == nil {
		return errors.New("include requires file-based evaluation")
	}
	path, err := loader.resolveImport(state.SourcePath, decl.ModulePath)
	if err != nil {
		return sourceDiagnostic(state.SourcePath, decl.ModulePathSpan, err)
	}
	if loader.graph.isActive(path) {
		return sourceDiagnostic(state.SourcePath, decl.ModulePathSpan, fmt.Errorf("include cycle through %q", path))
	}
	if loader.targetFiles[path] {
		return sourceDiagnostic(state.SourcePath, decl.ModulePathSpan, fmt.Errorf("duplicate include of %q", path))
	}
	if loader.included == nil {
		loader.included = make(map[string]bool)
	}
	if loader.included[path] {
		return sourceDiagnostic(state.SourcePath, decl.ModulePathSpan, fmt.Errorf("duplicate include of %q", path))
	}
	loader.included[path] = true
	if decl.Name != "" {
		if _, exists := state.Environment[decl.Name]; exists {
			return sourceDiagnostic(state.SourcePath, decl.NameSpan, fmt.Errorf("%q is already defined", decl.Name))
		}
	}
	inputs := make(map[string]RuntimeValue)
	if decl.Inputs != nil {
		expression, supported, err := typedExpressionFromExpr(decl.Inputs, state)
		if err != nil {
			return err
		}
		if !supported {
			return sourceDiagnostic(state.SourcePath, decl.Inputs.ExprSpan(), errors.New("invalid include parameter map"))
		}
		params, err := evaluateRuntimeExpression(expression, state)
		if err != nil {
			return err
		}
		for _, param := range params.Map {
			if param.KeyExpression != nil {
				return errors.New("include parameter names cannot be deferred")
			}
			inputs[param.Key] = param.Value
		}
	}
	isDir, err := loader.files.isDir(path)
	if err != nil {
		return sourceDiagnostic(state.SourcePath, decl.ModulePathSpan, err)
	}
	if isDir {
		return evaluateDirectoryInclude(decl, path, inputs, loader, state, bundle)
	}
	exported, fragment, local, err := loader.evaluateModule(path, true, inputs)
	if err != nil {
		return err
	}
	bundle.Artifacts = append(bundle.Artifacts, fragment.Artifacts...)
	bundle.PendingChecks = append(bundle.PendingChecks, fragment.PendingChecks...)
	bundle.PendingValidations = append(bundle.PendingValidations, fragment.PendingValidations...)
	if decl.Name == "" {
		return nil
	}
	if err := state.Allocations.consume(1 + len(exported)); err != nil {
		return err
	}
	alias := RuntimeValue{Value: runtimeValueData{Kind: Map, SourcePath: state.SourcePath, Span: decl.NameSpan}, Map: exported}
	state.Environment[decl.Name] = alias
	state.StaticTypes[decl.Name] = moduleExportAnalysis(exported, local)
	return nil
}

func evaluateDirectoryInclude(decl *ImportDeclaration, dir string, inputs map[string]RuntimeValue, loader *moduleLoader, state *EvaluationState, bundle *RuntimeBundle) error {
	files, err := loader.files.listMCLFiles(dir, loader.overlays)
	if err != nil {
		return sourceDiagnostic(state.SourcePath, decl.ModulePathSpan, err)
	}
	if len(files) == 0 {
		return sourceDiagnostic(state.SourcePath, decl.ModulePathSpan, fmt.Errorf("no .mcl files in %q", dir))
	}
	if err := loader.graph.enter(dir); err != nil {
		return sourceDiagnostic(state.SourcePath, decl.ModulePathSpan, err)
	}
	defer loader.graph.leave(dir)

	subTargetFiles := make(map[string]bool, len(files))
	for _, file := range files {
		if loader.included[file] || loader.targetFiles[file] {
			return sourceDiagnostic(state.SourcePath, decl.ModulePathSpan, fmt.Errorf("duplicate include of %q", file))
		}
		loader.included[file] = true
		subTargetFiles[file] = true
	}
	subSession := newProjectSession()
	subSession.analysis = loader.projectSession.analysis
	subLoader := &moduleLoader{
		included:                    loader.included,
		targetFiles:                 subTargetFiles,
		includeInputs:               inputs,
		skipUnknownParameterCheck:   true,
		ctx:                         loader.ctx,
		root:                        loader.root,
		files:                       loader.files,
		graph:                       loader.graph,
		dependencies:                loader.dependencies,
		operation:                   loader.operation,
		allowNondeterministicOutput: loader.allowNondeterministicOutput,
		disableHelmSourceMapping:    loader.disableHelmSourceMapping,
		kubernetesVersion:           loader.kubernetesVersion,
		overlays:                    loader.overlays,
		textImports:                 loader.textImports,
		textBytes:                   loader.textBytes,
		session:                     loader.session,
		projectSession:              subSession,
		crdSchemas:                  loader.crdSchemas,
	}
	declaredParams := make(map[string]struct{})
	var exported []RuntimeEntry
	exportedKeys := make(map[string]string)
	var exportFields []TypeField
	for _, file := range files {
		fileExports, fragment, local, err := subLoader.evaluateModule(file, true, nil)
		if err != nil {
			return err
		}
		maps.Copy(declaredParams, local.declaredParameters)
		bundle.Artifacts = append(bundle.Artifacts, fragment.Artifacts...)
		bundle.PendingChecks = append(bundle.PendingChecks, fragment.PendingChecks...)
		bundle.PendingValidations = append(bundle.PendingValidations, fragment.PendingValidations...)
		if decl.Name != "" && len(fileExports) > 0 {
			fileAnalysis := moduleExportAnalysis(fileExports, local)
			for i, member := range fileExports {
				if prev, exists := exportedKeys[member.Key]; exists {
					return sourceDiagnostic(state.SourcePath, decl.NameSpan, fmt.Errorf("included directory %q exports %q from both %q and %q", dir, member.Key, prev, file))
				}
				exportedKeys[member.Key] = file
				exported = append(exported, member)
				if i < len(fileAnalysis.Type.Fields) {
					exportFields = append(exportFields, fileAnalysis.Type.Fields[i])
				}
			}
		}
	}
	if subSession.operationDependent {
		loader.projectSession.operationDependent = true
	}
	for _, name := range slices.Sorted(maps.Keys(inputs)) {
		if _, exists := declaredParams[name]; !exists {
			return fmt.Errorf("unknown parameter %q", name)
		}
	}
	if decl.Name == "" {
		return nil
	}
	if err := state.Allocations.consume(1 + len(exported)); err != nil {
		return err
	}
	alias := RuntimeValue{Value: runtimeValueData{Kind: Map, SourcePath: state.SourcePath, Span: decl.NameSpan}, Map: exported}
	state.Environment[decl.Name] = alias
	state.StaticTypes[decl.Name] = TypeAnalysis{Type: ResolvedType{Name: typeMap, Fields: exportFields}}
	return nil
}

// Preserve each module's declared interface. Re-inferring solely from runtime
// data erases the generic key type of a Map, the element type of an empty List,
// deferred refs and scoped aliases in exported function signatures.
func moduleExportAnalysis(exported []RuntimeEntry, local *EvaluationState) TypeAnalysis {
	inferred, _ := inferRuntimeValueStaticType(RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: exported})
	for i, member := range exported {
		if static, ok := local.StaticTypes[member.Key]; ok {
			inferred.Type.Fields[i].Type = expandStaticTypeAliases(semtypes.Clone(static.Type), local.Types, local.moduleAnalysis(), make(map[string]bool))
		}
	}
	return inferred
}
