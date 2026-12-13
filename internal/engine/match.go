package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

func matchArmBindings(subject *ReferenceExpr, arm MatchCase, bindings map[string]TypeAnalysis, types map[string]ResolvedType) map[string]TypeAnalysis {
	condition := &BinaryExpr{Left: subject, Operator: "==", Right: &StringExpr{ExprBase: ExprBase{Span: arm.TagSpan}, Value: arm.Tag}}
	return narrowStaticBindings(condition, bindings, types, true)
}

func matchTags(t ResolvedType, types map[string]ResolvedType, tags map[string]bool) error {
	resolved, known := resolveStaticAlias(t, types, make(map[string]bool))
	if known && resolved.Name == typeString && resolved.StringLiteralKnown {
		tags[resolved.StringLiteral] = false
		return nil
	}
	if !known || len(resolved.Options) == 0 {
		return errors.New("match requires a closed union of string literals")
	}
	for _, option := range resolved.Options {
		if err := matchTags(option, types, tags); err != nil {
			return err
		}
	}
	return nil
}

func inferMatch(node *MatchExpr, bindings map[string]TypeAnalysis, types map[string]ResolvedType) (ResolvedType, bool, error) {
	if node.Subject == nil || len(node.Cases) == 0 {
		return ResolvedType{}, false, errors.New("match requires a subject and cases")
	}
	subject, known, err := inferStaticExprType(node.Subject, bindings, types)
	if err != nil || !known {
		return ResolvedType{}, false, err
	}
	tags := make(map[string]bool)
	if err := matchTags(subject, types, tags); err != nil {
		return ResolvedType{}, false, err
	}
	result := ResolvedType{Name: typeNever}
	for _, arm := range node.Cases {
		seen, found := tags[arm.Tag]
		if !found {
			return ResolvedType{}, false, sourceDiagnostic("", arm.TagSpan, fmt.Errorf("unknown match case %q", arm.Tag))
		}
		if seen {
			return ResolvedType{}, false, sourceDiagnostic("", arm.TagSpan, fmt.Errorf("duplicate match case %q", arm.Tag))
		}
		tags[arm.Tag] = true
		branch, known, err := inferStaticExprType(arm.Body, matchArmBindings(node.Subject, arm, bindings, types), types)
		if err != nil {
			return ResolvedType{}, false, fmt.Errorf("case %q: %w", arm.Tag, err)
		}
		if !known {
			return ResolvedType{}, false, fmt.Errorf("cannot infer result of case %q", arm.Tag)
		}
		result = joinStaticTypes(result, branch)
	}
	var missing []string
	for tag, seen := range tags {
		if !seen {
			missing = append(missing, fmt.Sprintf("%q", tag))
		}
	}
	if len(missing) != 0 {
		slices.Sort(missing)
		return ResolvedType{}, false, fmt.Errorf("non-exhaustive match: missing %s", strings.Join(missing, ", "))
	}
	return result, true, nil
}

func lowerMatch(unit *typedUnit, node *MatchExpr, context typedEvaluationContext) (typedNode, bool) {
	t, known, err := context.inferType(node.Subject)
	if !known || err != nil {
		return typedNode{}, false
	}
	id, ok := typeExpressionToUnit(unit, node.Subject, t, context)
	if !ok {
		return typedNode{}, false
	}
	result := typedNode{kind: typedExpressionMatch, condition: childRef(id), span: node.Span}
	for _, arm := range node.Cases {
		child := context
		child.staticTypes = matchArmBindings(node.Subject, arm, context.staticTypes, context.types)
		child.analysis = newTypedAnalysisCache()
		branch, known, err := child.inferType(arm.Body)
		if err != nil || !known {
			return typedNode{}, false
		}
		branchID, ok := typeExpressionToUnit(unit, arm.Body, branch, child)
		if !ok {
			return typedNode{}, false
		}
		result.args = append(result.args, branchID)
		result.paths = append(result.paths, arm.Tag)
	}
	return result, true
}

func matchBranch(node *typedNode, value RuntimeValue) (ExprID, error) {
	if value.Kind() != String {
		return 0, errors.New("match subject must be a String")
	}
	index := slices.Index(node.paths, value.TextValue())
	if index < 0 || index >= len(node.args) {
		return 0, errors.New("match subject is not a declared tag")
	}
	return node.args[index], nil
}
