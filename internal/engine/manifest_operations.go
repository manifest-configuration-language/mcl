package engine

import (
	"errors"
	"fmt"
)

func literalAlternatives(values ...string) ResolvedType {
	result := ResolvedType{}
	for _, value := range values {
		result.Options = append(result.Options, ResolvedType{Name: typeString, StringLiteralKnown: true, StringLiteral: value})
	}
	return result
}

func lifecycleEvents() ResolvedType {
	return literalAlternatives(phaseBootstrap, phaseBeforeCreate, phaseAfterCreate, phaseBeforeUpdate, phaseAfterUpdate, phaseBeforeDelete, phaseAfterDelete, phaseBeforeRollback, phaseAfterRollback, phaseVerify)
}

func lifecycleCleanup() ResolvedType {
	return literalAlternatives(cleanupBeforeNextRun, cleanupOnSuccess, cleanupOnFailure)
}

func lifecycleOptionsType() ResolvedType {
	return ResolvedType{Fields: []TypeField{
		{Name: "events", Type: ResolvedType{Name: typeList, Element: new(lifecycleEvents())}},
		{Name: "priority", Type: ResolvedType{Name: typeInt}},
		{Name: "wait", Type: ResolvedType{Name: typeBool}},
		{Name: "cleanup", Type: ResolvedType{Name: typeList, Element: new(lifecycleCleanup())}},
	}}
}

func inferStaticLifecycleAttachBuiltin(_ []Expr, args []ResolvedType, known []bool, types map[string]ResolvedType) (ResolvedType, bool, error) {
	if len(args) != 2 || !known[0] {
		return ResolvedType{}, false, nil
	}
	if known[1] && args[1].Fields != nil {
		expected := lifecycleOptionsType()
		for _, field := range expected.Fields {
			actual, ok, found, _ := staticField(args[1], field.Name, types, make(map[string]bool))
			if ok && !found {
				return ResolvedType{}, false, fmt.Errorf("lifecycle.attach missing field %q", field.Name)
			}
			if field.Type.Name != typeList && ok && found {
				if matches, known := staticTypeAssignable(actual, field.Type, types); known && !matches {
					return ResolvedType{}, false, fmt.Errorf("lifecycle.attach field %q must be %s", field.Name, field.Type.Name)
				}
			}
		}
		if len(args[1].Fields) > len(expected.Fields) {
			return ResolvedType{}, false, errors.New("lifecycle.attach received unknown option")
		}
	}
	return args[0], true, nil
}

func inferManifestMerge(_ []Expr, args []ResolvedType, known []bool, types map[string]ResolvedType) (ResolvedType, bool, error) {
	if len(args) != 2 || !known[0] {
		return ResolvedType{}, false, nil
	}
	for i, t := range args {
		if known[i] && t.Name != typeAny && t.Name != typeNode && !isStaticMapType(t, types) {
			return ResolvedType{}, false, fmt.Errorf("manifest.merge argument %d must be a Map", i+1)
		}
	}
	return args[0], true, nil
}

func mergeManifest(base, patch RuntimeValue, state *EvaluationState) (RuntimeValue, error) {
	if !runtimeHasKubernetesGVK(base) || runtimeMapContents(patch).Kind() != Map {
		return RuntimeValue{}, errors.New("manifest.merge requires a resource with apiVersion and kind and a Map patch")
	}
	annotateRuntimeKubernetesMergeSchema(&base, patch, state.Module)
	if runtimeSchemaType(runtimeMapContents(base)) == nil {
		return RuntimeValue{}, errors.New("manifest.merge requires a registered Kubernetes schema")
	}
	return mergeRuntimeValues(base, patch, state.Budget)
}

// LifecycleOptionFields exposes the same options used by static and runtime checks.
func LifecycleOptionFields() []TypeField { return lifecycleOptionsType().Fields }
