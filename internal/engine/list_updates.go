package engine

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/manifest-configuration-language/mcl/internal/syntax"
)

// Bind the actual element type when the overlay's source has a statically known
// shape. Dynamic Helm data is checked structurally at the point of selection.
func updateKey(clause syntax.ListUpdate) string {
	return "\x00update:" + strconv.Itoa(clause.VariableSpan.Start)
}

func overlayBindings(base ResolvedType, patch Expr, bindings map[string]TypeAnalysis, types map[string]ResolvedType) map[string]TypeAnalysis {
	result := bindings
	copied := false
	var visit func(ResolvedType, Expr)
	visit = func(current ResolvedType, expr Expr) {
		mapping, ok := expr.(*MapExpr)
		if !ok {
			return
		}
		for _, clause := range mapping.Updates {
			if !copied {
				result = maps.Clone(bindings)
				if result == nil {
					result = map[string]TypeAnalysis{}
				}
				copied = true
			}
			element, ok := staticListElement(current, types)
			if !ok {
				element = ResolvedType{Name: typeAny}
			}
			result[updateKey(clause)] = TypeAnalysis{Type: element}
			visit(element, clause.Body)
		}
		for _, entry := range mapping.Entries {
			if _, nested := entry.Value.(*MapExpr); !nested {
				continue
			}
			field, known, exists, _ := staticField(current, entry.Key, types, make(map[string]bool))
			if !known || !exists {
				field = ResolvedType{Name: typeAny}
			}
			visit(field, entry.Value)
		}
	}
	visit(base, patch)
	return result
}

func updateBindings(clause syntax.ListUpdate, bindings map[string]TypeAnalysis) map[string]TypeAnalysis {
	scope := maps.Clone(bindings)
	if scope == nil {
		scope = make(map[string]TypeAnalysis)
	}
	element, ok := scope[updateKey(clause)]
	if !ok {
		element.Type = ResolvedType{Name: typeAny}
	}
	scope[clause.Variable] = element
	return scope
}

func inferUpdates(mapping *MapExpr, bindings map[string]TypeAnalysis, types map[string]ResolvedType) (ResolvedType, bool, error) {
	for _, clause := range mapping.Updates {
		scope := updateBindings(clause, bindings)
		element := scope[clause.Variable].Type
		if element.Name != typeAny && !isStaticMapType(element, types) && len(element.Options) == 0 {
			return ResolvedType{}, false, typeDiagnostic(errors.New("update expects a List of Maps"))
		}
		predicate, known, err := inferStaticExprType(clause.Predicate, scope, types)
		if err != nil {
			return ResolvedType{}, false, err
		}
		if known && predicate.Name != typeBool && predicate.Name != typeAny {
			return ResolvedType{}, false, sourceDiagnostic("", clause.Predicate.ExprSpan(), typeDiagnostic(errors.New("update predicate must return Bool")))
		}
		if _, _, err := inferStaticExprType(clause.Body, scope, types); err != nil {
			return ResolvedType{}, false, err
		}
	}
	return ResolvedType{Name: typeList, Element: &ResolvedType{Name: typeAny}}, true, nil
}

func typeUpdates(unit *typedUnit, mapping *MapExpr, context typedEvaluationContext) (typedNode, bool) {
	node := typedNode{kind: typedExpressionUpdates, span: mapping.Span, args: make([]ExprID, 0, 2*len(mapping.Updates)), parameters: make([]string, 0, len(mapping.Updates)), paramSpans: make([]SourceSpan, 0, len(mapping.Updates))}
	for _, clause := range mapping.Updates {
		inner := context
		inner.staticTypes = updateBindings(clause, context.staticTypes)
		inner.analysis = newTypedAnalysisCache()
		for _, expr := range []Expr{clause.Predicate, clause.Body} {
			inferred, known, err := inner.inferType(expr)
			if err != nil || !known {
				return typedNode{}, false
			}
			id, ok := typeExpressionToUnit(unit, expr, inferred, inner)
			if !ok {
				return typedNode{}, false
			}
			node.args = append(node.args, id)
		}
		node.parameters = append(node.parameters, clause.Variable)
		node.paramSpans = append(node.paramSpans, clause.Header)
	}
	return node, true
}

type runtimeUpdates struct {
	unit  *typedUnit
	node  *typedNode
	scope typedEvaluationContext
}

func (u *runtimeUpdates) apply(base RuntimeValue) (RuntimeValue, error) {
	if base.Kind() != List && base.Kind() != AdapterBundle {
		return RuntimeValue{}, typeDiagnostic(errors.New("update requires an existing List"))
	}
	if err := u.scope.allocations.consume(len(base.List)); err != nil {
		return RuntimeValue{}, err
	}
	base.List = slices.Clone(base.List)
	for i, name := range u.node.parameters {
		ctx := u.scope
		matched := -1
		for j, item := range base.List {
			if err := ctx.budget.consumeIteration(); err != nil {
				return RuntimeValue{}, err
			}
			ctx.frame = u.scope.frame.childBinding(name, item)
			selected, err := u.unit.evaluate(u.node.args[2*i], ctx)
			if err != nil {
				return RuntimeValue{}, err
			}
			if selected.Kind() != Bool {
				return RuntimeValue{}, sourceDiagnostic(ctx.sourcePath, u.node.paramSpans[i], typeDiagnostic(errors.New("update predicate must return Bool")))
			}
			if selected.BoolValue() {
				if matched >= 0 {
					return RuntimeValue{}, sourceDiagnostic(ctx.sourcePath, u.node.paramSpans[i], errors.New("update matched multiple items, expected exactly one"))
				}
				matched = j
			}
		}
		if matched < 0 {
			return RuntimeValue{}, sourceDiagnostic(ctx.sourcePath, u.node.paramSpans[i], errors.New("update matched no items, expected exactly one"))
		}
		item := base.List[matched]
		if runtimeNodeContents(item).Kind() != Map {
			return RuntimeValue{}, sourceDiagnostic(ctx.sourcePath, u.node.paramSpans[i], typeDiagnostic(errors.New("update requires a Map item")))
		}
		ctx.frame = u.scope.frame.childBinding(name, item)
		patch, err := u.unit.evaluate(u.node.args[2*i+1], ctx)
		if err != nil {
			return RuntimeValue{}, err
		}
		if patch.Kind() != Map {
			return RuntimeValue{}, errors.New("update requires a Map body")
		}
		merged, err := mergeWithPolicy(item, patch, false, ctx.budget)
		if err != nil {
			return RuntimeValue{}, fmt.Errorf("update item %d: %w", matched, err)
		}
		base.List[matched] = merged
	}
	if schema := runtimeSchemaType(base); schema != nil && schema.ListType == "map" && schema.Element != nil && len(schema.ListMapKeys) > 0 {
		if err := validateUniqueListMapKeys(base.List, schema.ListMapKeys, *schema.Element, "updated", u.scope.budget); err != nil {
			return RuntimeValue{}, err
		}
	}
	if err := validateRuntimeInheritedConstraints(base); err != nil {
		return RuntimeValue{}, err
	}
	return base, nil
}
