package engine

import (
	"errors"
	"fmt"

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
