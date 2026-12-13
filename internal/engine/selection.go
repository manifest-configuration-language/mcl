package engine

import (
	"fmt"
	"strings"
)

func declaredOptionals(name string, bindings map[string]TypeAnalysis, types map[string]ResolvedType) []bool {
	root, path, _ := strings.Cut(name, ".")
	if path == "" {
		return nil
	}
	current := bindings[root].Type
	var flags []bool
	for index, field := range strings.Split(path, ".") {
		next, known, found, optional := staticField(current, field, types, make(map[string]bool))
		if !known || !found {
			break
		}
		if optional {
			flags = append(flags, make([]bool, index+1-len(flags))...)
			flags[index] = true
		}
		current = next
	}
	return flags
}

func hasOptionalSelector(expr Expr) bool {
	for {
		index, ok := expr.(*IndexExpr)
		if !ok {
			return false
		}
		if index.Optional {
			return true
		}
		expr = index.Base
	}
}

func selectionType(base, key ResolvedType, types map[string]ResolvedType, name string, constant, optional, chain bool) (ResolvedType, bool, error) {
	if base.Name == typeNode && len(base.Arguments) == 1 {
		return selectionType(base.Arguments[0], key, types, name, constant, optional, chain)
	}
	if optional && !staticIndexKeyIs(key, typeString, types) {
		return ResolvedType{}, false, fmt.Errorf("optional key must be String, got %s", staticTypeName(key))
	}
	if base.Name == typeNull && (chain || optional) {
		return base, true, nil
	}
	if len(base.Options) > 0 {
		result := ResolvedType{Name: typeNever}
		for _, opt := range base.Options {
			t, known := resolveStaticAlias(opt, types, make(map[string]bool))
			if !known {
				return ResolvedType{}, false, nil
			}
			typ, ok, err := selectionType(t, key, types, name, constant, optional, chain)
			if err != nil || !ok {
				return ResolvedType{}, false, err
			}
			result = joinStaticTypes(result, typ)
		}
		return result, true, nil
	}
	if optional && base.Name != typeAny && !isStaticMapType(base, types) {
		return ResolvedType{}, false, fmt.Errorf("optional selection requires a Map, got %s", staticTypeName(base))
	}
	if constant && base.Fields != nil && !base.OpenRecord && base.Element == nil {
		for _, field := range base.Fields {
			if field.Name == name {
				if !staticIndexKeyIs(key, typeString, types) {
					return ResolvedType{}, false, fmt.Errorf("map key must be String")
				}
				typ := field.Type
				if field.Optional || optional || chain {
					typ = joinStaticTypes(typ, ResolvedType{Name: typeNull})
				}
				return typ, true, nil
			}
		}
		if optional {
			return ResolvedType{Name: typeNull}, true, nil
		}
	}
	typ, known, err := staticIndexExprTypeWithConstant(base, key, types, name, constant)
	if err == nil && known && (optional || chain) {
		typ = joinStaticTypes(typ, ResolvedType{Name: typeNull})
	}
	return typ, known, err
}

func skipSelection(base RuntimeValue, optional, chain bool) bool {
	return chain && base.shortCircuited || optional && runtimeNodeContents(base).Kind() == Null
}

func missingSelection(base RuntimeValue, path string, span SourceSpan) RuntimeValue {
	return runtimeValueWithExpressionSources(RuntimeValue{Value: runtimeValueData{Kind: Null}, shortCircuited: true}, path, span, base)
}

func selectValue(base, key RuntimeValue, optional, optionalField bool) (RuntimeValue, error) {
	contents := runtimeNodeContents(base)
	if optional && contents.Kind() != Map {
		return RuntimeValue{}, typeDiagnostic(fmt.Errorf("optional selection requires Map, got %s", kindName(contents.Kind())))
	}
	if (optional || optionalField) && contents.Kind() == Map && key.Kind() == String {
		if _, found := contents.MapLookup(key.TextValue()); !found {
			return RuntimeValue{Value: runtimeValueData{Kind: Null}, shortCircuited: optional}, nil
		}
	}
	selected, err := applyRuntimeIndexAccess(base, key)
	selected.shortCircuited = false
	return selected, err
}

// Keep decoded keys together with the per-segment source locations throughout
// static analysis, eager evaluation and deferred reference resolution.
type removalKey struct {
	name string
	span SourceSpan
}

func (k removalKey) failure(err error) error {
	return sourceDiagnostic("", k.span, typeDiagnostic(err))
}

func removalPaths(expr *RemovalExpr) [][]removalKey {
	paths := make([][]removalKey, len(expr.Paths))
	for i, path := range expr.Paths {
		paths[i] = make([]removalKey, len(path))
		for j, name := range path {
			span := expr.Span
			if i < len(expr.KeySpans) && j < len(expr.KeySpans[i]) {
				span = expr.KeySpans[i][j]
			} else if i < len(expr.PathSpans) {
				span = expr.PathSpans[i]
			}
			paths[i][j] = removalKey{name: name, span: span}
		}
	}
	return paths
}

func referenceFieldSpan(span SourceSpan, name, rest, field string, spans []SourceSpan, depth int) SourceSpan {
	if depth < len(spans) {
		return spans[depth]
	}
	if span.End-span.Start != len(name) {
		return span
	}
	start := span.Start + len(name) - len(rest)
	return SourceSpan{Start: start, End: start + len(field)}
}
