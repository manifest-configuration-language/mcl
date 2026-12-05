package engine

import (
	"errors"
	"fmt"
	"slices"
)

func (unit *typedUnit) evaluateBinary(node *typedNode, context typedEvaluationContext) (RuntimeValue, error) {
	if !node.left.present || !node.right.present {
		return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("invalid binary expression"))
	}
	left, err := unit.evaluate(node.left.id, context)
	if err != nil {
		return RuntimeValue{}, err
	}
	if left.IsDeferred() && (node.operator == typedOperatorAnd || node.operator == typedOperatorOr || node.operator == typedOperatorCoalesce) {
		rightExpression := typedExpressionRef{Unit: unit, ID: node.right.id}

		return RuntimeValue{
			Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
			Deferred: &typedContinuation{Binary: &typedBinaryContinuation{
				Operator: node.operator, Left: left, RightExpression: &rightExpression, Frame: context.captureRuntimeFrame(),
			}},
		}, nil
	}
	//nolint:exhaustive // 部分的なKind判定であり、その他の値は後続の共通処理で扱います。
	switch node.operator {
	case typedOperatorAnd, typedOperatorOr:
		if left.Kind() != Bool {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, typeDiagnostic(fmt.Errorf("%s expects Bool operands", node.operator.token())))
		}
		if node.operator == typedOperatorAnd && !left.BoolValue() || node.operator == typedOperatorOr && left.BoolValue() {
			return runtimeValueWithExpressionSources(left, context.sourcePath, node.span, left), nil
		}
	case typedOperatorCoalesce:
		if left.Kind() != Null {
			return runtimeValueWithExpressionSources(left, context.sourcePath, node.span, left), nil
		}
	}
	right, err := unit.evaluate(node.right.id, context)
	if err != nil {
		return RuntimeValue{}, err
	}
	if binaryOperandsNeedResolution(node.operator, left, right) {
		return RuntimeValue{
			Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
			Deferred: &typedContinuation{Binary: &typedBinaryContinuation{
				Operator: node.operator, Left: left, Right: right, Frame: context.captureRuntimeFrame(),
			}},
		}, nil
	}
	result, err := applyRuntimeTypedBinary(node.operator, left, right)
	if err != nil {
		return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
	}

	if node.operator == typedOperatorAdd && result.Kind() == String {
		if err := context.allocations.consumeString(len(result.TextValue())); err != nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
		}
	}

	return runtimeValueWithExpressionSources(result, context.sourcePath, node.span, left, right), nil
}

// binaryOperandsNeedResolution reports whether the operator must wait for deferred values
// before it can be applied. Structural comparisons also depend on deferred children.
func binaryOperandsNeedResolution(operator typedOperator, left, right RuntimeValue) bool {
	if left.IsDeferred() || right.IsDeferred() {
		return true
	}
	switch operator {
	case typedOperatorEqual, typedOperatorNotEqual:
		return runtimeValueHasDeferredStructure(left) || runtimeValueHasDeferredStructure(right)
	case typedOperatorIn:
		if right.Kind() == Map {
			return slices.ContainsFunc(right.Map, func(entry RuntimeEntry) bool { return entry.KeyExpression != nil })
		}

		return runtimeValueHasDeferredStructure(left) || runtimeValueHasDeferredStructure(right)
	default:
		return false
	}
}

// runtimeValueHasDeferredStructure is runtimeValueHasDeferred without descending into
// Node contents, because Node equality is decided by identity.
func runtimeValueHasDeferredStructure(value RuntimeValue) bool {
	if value.IsDeferred() {
		return true
	}
	if value.Kind() == Node {
		return false
	}
	if slices.ContainsFunc(value.List, runtimeValueHasDeferredStructure) {
		return true
	}
	for _, entry := range value.Map {
		if entry.KeyExpression != nil || runtimeValueHasDeferredStructure(entry.Value) {
			return true
		}
	}

	return false
}
