package engine

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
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

func inferStaticLifecycleAttachBuiltin(arguments []Expr, args []ResolvedType, known []bool, types map[string]ResolvedType) (ResolvedType, bool, error) {
	if len(args) != 2 || !known[0] {
		return ResolvedType{}, false, nil
	}
	if len(arguments) == 2 {
		if err := checkLifecycleLiterals(arguments[1]); err != nil {
			return ResolvedType{}, false, err
		}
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
	if known[1] {
		return manifestMergeShape(args[0], args[1], types), true, nil
	}
	return args[0], true, nil
}

// Retain the resource's known fields and constraints while making newly
// supplied keys available. A list patch is not the resulting list: its
// topology is only available when the resource schema has been selected.
func manifestMergeShape(base, patch ResolvedType, types map[string]ResolvedType) ResolvedType {
	left, known := resolveStaticAlias(base, types, make(map[string]bool))
	if !known {
		return base
	}
	if left.Name == typeNode && len(left.Arguments) == 1 {
		left.Arguments = []ResolvedType{manifestMergeShape(left.Arguments[0], patch, types)}
		return left
	}
	right := patch
	if left.Fields == nil || right.Fields == nil {
		return base
	}
	left.Fields = slices.Clone(left.Fields)
	for _, field := range right.Fields {
		i := slices.IndexFunc(left.Fields, func(old TypeField) bool { return old.Name == field.Name })
		if i < 0 {
			left.Fields = append(left.Fields, field)
			continue
		}
		left.Fields[i].Type = manifestMergeShape(left.Fields[i].Type, field.Type, types)
	}
	return left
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

// Inspect only literal parts of options. Expressions and spreads are
// checked by checkedLifecycle after evaluation, never evaluated here.
func checkLifecycleLiterals(expr Expr) error {
	options, ok := expr.(*MapExpr)
	if !ok {
		return nil
	}
	contract := lifecycleOptionsType()
	for _, entry := range options.Entries {
		if entry.KeyExpr != nil {
			continue
		}
		index := slices.IndexFunc(contract.Fields, func(field TypeField) bool { return field.Name == entry.Key })
		if index < 0 {
			return sourceDiagnostic("", entry.KeySpan, typeDiagnostic(fmt.Errorf("unknown lifecycle option %q", entry.Key)))
		}
		expected := contract.Fields[index].Type
		fail := func(at Expr, msg string) error {
			return sourceDiagnostic("", at.ExprSpan(), typeDiagnostic(fmt.Errorf("lifecycle.attach %s %s", entry.Key, msg)))
		}
		if expected.Name == typeInt {
			if n, literal := entry.Value.(*IntegerExpr); literal {
				if _, err := strconv.ParseInt(n.Value, 10, 64); err != nil {
					return fail(n, "is outside the supported range")
				}
			}
		}
		if expected.Name != typeList {
			continue
		}
		if _, empty := entry.Value.(*EmptyListExpr); empty && entry.Key == "events" {
			return fail(entry.Value, "must be a non-empty List")
		}
		list, ok := entry.Value.(*ListExpr)
		if !ok {
			continue
		}
		earlier := map[string]bool{}
		for i, item := range list.Items {
			if i < len(list.Spreads) && list.Spreads[i] {
				continue
			}
			literal, ok := item.(*StringExpr)
			if !ok {
				switch item.(type) {
				case *IntegerExpr, *DecimalExpr, *BoolExpr, *NullExpr:
					return fail(item, "must contain only Strings")
				}
				continue
			}
			if !slices.ContainsFunc(expected.Element.Options, func(opt ResolvedType) bool { return opt.StringLiteral == literal.Value }) {
				return fail(item, fmt.Sprintf("item %q does not match %s", literal.Value, staticTypeName(*expected.Element)))
			}
			if earlier[literal.Value] {
				return fail(item, fmt.Sprintf("item %q is duplicated", literal.Value))
			}
			earlier[literal.Value] = true
		}
	}
	return nil
}
