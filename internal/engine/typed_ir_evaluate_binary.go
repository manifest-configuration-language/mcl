package engine

import (
	"errors"
	"fmt"
	"slices"
)

func (expression typedExpression) evaluateBinary(context typedEvaluationContext) (RuntimeValue, error) {
	if expression.left == nil || expression.right == nil {
		return RuntimeValue{}, sourceDiagnostic(context.sourcePath, expression.span, errors.New("invalid binary expression"))
	}
	left, err := expression.left.evaluate(context)
	if err != nil {
		return RuntimeValue{}, err
	}
	if left.IsDeferred() && (expression.operator == typedOperatorAnd || expression.operator == typedOperatorOr || expression.operator == typedOperatorCoalesce) {
		rightExpression := newTypedExpressionRef(*expression.right)

		return RuntimeValue{
			Value: runtimeValueData{Kind: Null, Span: expression.span, SourcePath: context.sourcePath},
			Deferred: &typedContinuation{Binary: &typedBinaryContinuation{
				Operator: expression.operator, Left: left, RightExpression: &rightExpression, Frame: context.captureRuntimeFrame(),
			}},
		}, nil
	}
	//nolint:exhaustive // 部分的なKind判定であり、その他の値は後続の共通処理で扱います。
	switch expression.operator {
	case typedOperatorAnd, typedOperatorOr:
		if left.Kind() != Bool {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, expression.span, typeDiagnostic(fmt.Errorf("%s expects Bool operands", expression.operator.token())))
		}
		if expression.operator == typedOperatorAnd && !left.BoolValue() || expression.operator == typedOperatorOr && left.BoolValue() {
			return runtimeValueWithExpressionSources(left, context.sourcePath, expression.span, left), nil
		}
	case typedOperatorCoalesce:
		if left.Kind() != Null {
			return runtimeValueWithExpressionSources(left, context.sourcePath, expression.span, left), nil
		}
	}
	right, err := expression.right.evaluate(context)
	if err != nil {
		return RuntimeValue{}, err
	}
	if binaryOperandsNeedResolution(expression.operator, left, right) {
		return RuntimeValue{
			Value: runtimeValueData{Kind: Null, Span: expression.span, SourcePath: context.sourcePath},
			Deferred: &typedContinuation{Binary: &typedBinaryContinuation{
				Operator: expression.operator, Left: left, Right: right, Frame: context.captureRuntimeFrame(),
			}},
		}, nil
	}
	result, err := applyRuntimeTypedBinary(expression.operator, left, right)
	if err != nil {
		return RuntimeValue{}, sourceDiagnostic(context.sourcePath, expression.span, err)
	}

	if expression.operator == typedOperatorAdd && result.Kind() == String {
		if err := context.allocations.consumeString(len(result.TextValue())); err != nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, expression.span, err)
		}
	}

	return runtimeValueWithExpressionSources(result, context.sourcePath, expression.span, left, right), nil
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
