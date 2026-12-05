package engine

import (
	"errors"
	"fmt"
	"slices"

	semtypes "github.com/manifest-configuration-language/mcl/internal/types"
)

func typedOperatorFromToken(token string) (typedOperator, bool) {
	switch token {
	case "==":
		return typedOperatorEqual, true
	case "!=":
		return typedOperatorNotEqual, true
	case "<":
		return typedOperatorLess, true
	case "<=":
		return typedOperatorLessEqual, true
	case ">":
		return typedOperatorGreater, true
	case ">=":
		return typedOperatorGreaterEqual, true
	case "+":
		return typedOperatorAdd, true
	case "-":
		return typedOperatorSubtract, true
	case "*":
		return typedOperatorMultiply, true
	case "/":
		return typedOperatorDivide, true
	case "%":
		return typedOperatorModulo, true
	case operatorAnd:
		return typedOperatorAnd, true
	case operatorOr:
		return typedOperatorOr, true
	case "??":
		return typedOperatorCoalesce, true
	case "in":
		return typedOperatorIn, true
	default:
		return 0, false
	}
}

func (operator typedOperator) token() string {
	switch operator {
	case typedOperatorEqual:
		return "=="
	case typedOperatorNotEqual:
		return "!="
	case typedOperatorLess:
		return "<"
	case typedOperatorLessEqual:
		return "<="
	case typedOperatorGreater:
		return ">"
	case typedOperatorGreaterEqual:
		return ">="
	case typedOperatorAdd:
		return "+"
	case typedOperatorSubtract:
		return "-"
	case typedOperatorMultiply:
		return "*"
	case typedOperatorDivide:
		return "/"
	case typedOperatorModulo:
		return "%"
	case typedOperatorAnd:
		return operatorAnd
	case typedOperatorOr:
		return operatorOr
	case typedOperatorCoalesce:
		return "??"
	case typedOperatorIn:
		return "in"
	default:
		return ""
	}
}

func isBooleanResultOperator(operator typedOperator) bool {
	return isBooleanComparisonOperator(operator) || isLogicalOperator(operator)
}

func isBooleanComparisonOperator(operator typedOperator) bool {
	return operator == typedOperatorEqual || operator == typedOperatorNotEqual || operator == typedOperatorIn || isOrderedComparisonOperator(operator)
}

func isLogicalOperator(operator typedOperator) bool {
	return operator == typedOperatorAnd || operator == typedOperatorOr
}

func isArithmeticOperator(operator typedOperator) bool {
	return operator == typedOperatorAdd || operator == typedOperatorSubtract || operator == typedOperatorMultiply || operator == typedOperatorDivide || operator == typedOperatorModulo
}

func isOrderedComparisonOperator(operator typedOperator) bool {
	return operator == typedOperatorLess || operator == typedOperatorLessEqual || operator == typedOperatorGreater || operator == typedOperatorGreaterEqual
}

type staticBinaryCheckRequest struct {
	operator    typedOperator
	left        ResolvedType
	leftKnown   bool
	right       ResolvedType
	rightKnown  bool
	sameOperand bool
	types       map[string]ResolvedType
}

type staticBinaryCheckResult struct {
	resultType ResolvedType
	known      bool
}

func sameStaticBinaryReference(left, right Expr, bindings map[string]TypeAnalysis) bool {
	if !isStaticNarrowingTarget(left) || !isStaticNarrowingTarget(right) {
		return false
	}
	leftName, rightName := staticNarrowingName(left), staticNarrowingName(right)
	if leftName == "" || leftName != rightName {
		return false
	}
	switch left.(type) {
	case *ReferenceExpr:
		if _, isRef := right.(*ReferenceExpr); !isRef {
			return false
		}
	case *OptionalReferenceExpr:
		if _, isOpt := right.(*OptionalReferenceExpr); !isOpt {
			return false
		}
	default:
		return false
	}
	_, resolved := bindings[referenceRoot(leftName)]

	return resolved
}

func removeNullFromResolvedType(typeExpr ResolvedType, types map[string]ResolvedType) (ResolvedType, bool, bool) {
	options, known := flattenStaticTypeOptions(typeExpr, types)
	if !known {
		withoutNull, hasNull := removeNullStaticType(typeExpr)

		return withoutNull, hasNull, false
	}
	hasNull := false
	nonNull := make([]ResolvedType, 0, len(options))
	for _, option := range options {
		if option.Name == typeNull && len(option.Options) == 0 {
			hasNull = true

			continue
		}
		nonNull = append(nonNull, option)
	}
	if len(nonNull) == 0 {
		return ResolvedType{Name: typeNull}, hasNull, true
	}
	result := nonNull[0]
	for _, option := range nonNull[1:] {
		result = joinStaticTypes(result, option)
	}

	return result, hasNull, true
}

func checkStaticBinaryOperator(request staticBinaryCheckRequest) (staticBinaryCheckResult, error) {
	left, leftKnown := request.left, request.leftKnown
	if leftKnown {
		left, leftKnown = resolveStaticAlias(left, request.types, make(map[string]bool))
	}
	right, rightKnown := request.right, request.rightKnown
	if rightKnown {
		right, rightKnown = resolveStaticAlias(right, request.types, make(map[string]bool))
	}
	if request.operator == typedOperatorCoalesce {
		if !leftKnown || containsLambdaTypeVariableType(left) {
			return staticBinaryCheckResult{}, nil
		}
		withoutNull, hasNull, _ := removeNullFromResolvedType(left, request.types)
		if !hasNull {
			return staticBinaryCheckResult{resultType: withoutNull, known: true}, nil
		}
		if withoutNull.Name == typeNull {
			return staticBinaryCheckResult{resultType: right, known: rightKnown}, nil
		}
		if !rightKnown {
			return staticBinaryCheckResult{}, nil
		}

		return staticBinaryCheckResult{resultType: joinStaticTypes(withoutNull, right), known: true}, nil
	}
	if (leftKnown && len(left.Options) > 0) || (rightKnown && len(right.Options) > 0) {
		return checkStaticUnionBinaryOperator(request.operator, left, leftKnown, right, rightKnown, request.sameOperand, request.types)
	}

	return checkStaticBinaryCore(request.operator, left, leftKnown, right, rightKnown, request.types)
}

func checkStaticUnionBinaryOperator(
	operator typedOperator,
	left ResolvedType,
	leftKnown bool,
	right ResolvedType,
	rightKnown bool,
	sameOperand bool,
	types map[string]ResolvedType,
) (staticBinaryCheckResult, error) {
	leftOptions := []ResolvedType{{}}
	if leftKnown {
		var ok bool
		leftOptions, ok = flattenStaticTypeOptions(left, types)
		if !ok {
			return staticBinaryCheckResult{}, nil
		}
	}
	rightOptions := []ResolvedType{{}}
	if rightKnown {
		var ok bool
		rightOptions, ok = flattenStaticTypeOptions(right, types)
		if !ok {
			return staticBinaryCheckResult{}, nil
		}
	}
	correlateSameOperand := sameOperand && leftKnown && rightKnown && semtypes.Equal(left, right) && len(leftOptions) == len(rightOptions)
	var result ResolvedType
	resultKnown := false
	unknownCombination := false
	for leftIndex, leftOption := range leftOptions {
		for rightIndex, rightOption := range rightOptions {
			if correlateSameOperand && leftIndex != rightIndex {
				continue
			}
			checked, err := checkStaticBinaryCore(operator, leftOption, leftKnown, rightOption, rightKnown, types)
			if err != nil {
				return staticBinaryCheckResult{}, err
			}
			if !checked.known {
				unknownCombination = true

				continue
			}
			if !resultKnown {
				result = checked.resultType
				resultKnown = true
			} else {
				result = joinStaticTypes(result, checked.resultType)
			}
		}
	}
	if unknownCombination {
		return staticBinaryCheckResult{}, nil
	}

	return staticBinaryCheckResult{resultType: result, known: staticTypeIsKnown(result)}, nil
}

func checkStaticBinaryCore(
	operator typedOperator,
	left ResolvedType,
	leftKnown bool,
	right ResolvedType,
	rightKnown bool,
	types map[string]ResolvedType,
) (staticBinaryCheckResult, error) {
	if isLogicalOperator(operator) {
		for _, operand := range []struct {
			typeExpr ResolvedType
			known    bool
		}{{left, leftKnown}, {right, rightKnown}} {
			if !operand.known {
				continue
			}
			matches, compatible := staticTypeAssignable(operand.typeExpr, ResolvedType{Name: typeBool}, types)
			if compatible && !matches {
				return staticBinaryCheckResult{}, fmt.Errorf("%s expects Bool operands", operator.token())
			}
		}

		return staticBinaryCheckResult{resultType: ResolvedType{Name: typeBool}, known: true}, nil
	}
	if operator == typedOperatorEqual || operator == typedOperatorNotEqual {
		return staticBinaryCheckResult{resultType: ResolvedType{Name: typeBool}, known: true}, nil
	}
	if isOrderedComparisonOperator(operator) {
		if leftKnown && left.Name != typeInt && left.Name != typeDecimal && left.Name != typeString {
			return staticBinaryCheckResult{}, fmt.Errorf("%s values cannot be ordered", staticTypeName(left))
		}
		if rightKnown && right.Name != typeInt && right.Name != typeDecimal && right.Name != typeString {
			return staticBinaryCheckResult{}, fmt.Errorf("%s values cannot be ordered", staticTypeName(right))
		}
		if leftKnown && rightKnown && left.Name != right.Name {
			return staticBinaryCheckResult{}, fmt.Errorf("cannot compare %s with %s", staticTypeName(left), staticTypeName(right))
		}

		return staticBinaryCheckResult{resultType: ResolvedType{Name: typeBool}, known: true}, nil
	}
	if operator == typedOperatorIn {
		if rightKnown {
			isContainer, _ := staticMembershipContainer(right, types)
			if !isContainer {
				return staticBinaryCheckResult{}, fmt.Errorf("in expects a List or Map on the right, got %s", staticTypeName(right))
			}
			if leftKnown {
				container := right
				if container.Name == typeNode && len(container.Arguments) == 1 {
					container = container.Arguments[0]
				}
				switch {
				case container.Name == typeList:
					if container.Element != nil {
						matches, compatible := staticTypeAssignable(left, *container.Element, types)
						if compatible && !matches {
							return staticBinaryCheckResult{}, fmt.Errorf("list membership expects %s, got %s", staticTypeName(*container.Element), staticTypeName(left))
						}
					}
				case container.Name == typeMap || container.Fields != nil || container.OpenRecord:
					matches, compatible := staticTypeAssignable(left, ResolvedType{Name: typeString}, types)
					if compatible && !matches {
						return staticBinaryCheckResult{}, errors.New("map membership expects a String key")
					}
				}
			}
		}

		return staticBinaryCheckResult{resultType: ResolvedType{Name: typeBool}, known: true}, nil
	}
	if operator == typedOperatorAdd {
		if leftKnown && rightKnown {
			switch {
			case left.Name == typeAny && (right.Name == typeString || right.Name == typeInt || right.Name == typeDecimal):
				return staticBinaryCheckResult{resultType: right, known: true}, nil
			case right.Name == typeAny && (left.Name == typeString || left.Name == typeInt || left.Name == typeDecimal):
				return staticBinaryCheckResult{resultType: left, known: true}, nil
			case left.Name == typeAny && right.Name == typeAny:
				return staticBinaryCheckResult{resultType: ResolvedType{Name: typeAny}, known: true}, nil
			}
		}
		if leftKnown && left.Name != typeAny && left.Name != typeString && left.Name != typeInt && left.Name != typeDecimal {
			return staticBinaryCheckResult{}, errors.New("operator + expects two numeric operands of the same type or two String operands")
		}
		if rightKnown && right.Name != typeAny && right.Name != typeString && right.Name != typeInt && right.Name != typeDecimal {
			return staticBinaryCheckResult{}, errors.New("operator + expects two numeric operands of the same type or two String operands")
		}
		if !leftKnown || !rightKnown {
			return staticBinaryCheckResult{}, nil
		}
		if left.Name == right.Name && (left.Name == typeString || left.Name == typeInt || left.Name == typeDecimal) {
			return staticBinaryCheckResult{resultType: ResolvedType{Name: left.Name}, known: true}, nil
		}

		return staticBinaryCheckResult{}, errors.New("operator + expects two numeric operands of the same type or two String operands")
	}
	if isArithmeticOperator(operator) {
		if leftKnown && left.Name != typeInt && left.Name != typeDecimal || rightKnown && right.Name != typeInt && right.Name != typeDecimal {
			return staticBinaryCheckResult{}, fmt.Errorf("operator %s expects numeric operands (Int or Decimal)", operator.token())
		}
		if !leftKnown || !rightKnown {
			return staticBinaryCheckResult{}, nil
		}
		if left.Name != right.Name {
			return staticBinaryCheckResult{}, fmt.Errorf("operator %s expects operands of the same numeric type", operator.token())
		}

		return staticBinaryCheckResult{resultType: ResolvedType{Name: left.Name}, known: true}, nil
	}

	return staticBinaryCheckResult{}, nil
}

func applyRuntimeTypedBinary(operator typedOperator, left, right RuntimeValue) (RuntimeValue, error) {
	if operator == typedOperatorAnd || operator == typedOperatorOr {
		if right.Kind() != Bool {
			return RuntimeValue{}, typeDiagnostic(fmt.Errorf("%s expects Bool operands", operator.token()))
		}

		return right, nil
	}
	if operator == typedOperatorCoalesce {
		if left.Kind() != Null {
			return left, nil
		}

		return right, nil
	}
	if operator == typedOperatorEqual || operator == typedOperatorNotEqual {
		if err := errors.Join(requireRuntimeComparable(left), requireRuntimeComparable(right)); err != nil {
			return RuntimeValue{}, err
		}
		equal := equalRuntimeValues(left, right)

		return RuntimeValue{Value: runtimeValueData{Kind: Bool, Bool: equal == (operator == typedOperatorEqual)}}, nil
	}
	if operator == typedOperatorIn {
		right = runtimeNodeContents(right)
		switch right.Kind() {
		case List, AdapterBundle:
			items := right.List
			if err := requireRuntimeComparable(left); err != nil {
				return RuntimeValue{}, err
			}
			for _, item := range items {
				if err := requireRuntimeComparable(item); err != nil {
					return RuntimeValue{}, err
				}
			}

			return RuntimeValue{Value: runtimeValueData{Kind: Bool, Bool: slices.ContainsFunc(items, func(item RuntimeValue) bool { return equalRuntimeValues(left, item) })}}, nil
		case Map:
			if left.Kind() != String {
				return RuntimeValue{}, typeDiagnostic(errors.New("map membership expects a String key"))
			}
			_, exists := right.MapLookup(left.TextValue())

			return RuntimeValue{Value: runtimeValueData{Kind: Bool, Bool: exists}}, nil
		default:
			return RuntimeValue{}, typeDiagnostic(fmt.Errorf("in expects a List or Map on the right, got %s", kindName(right.Kind())))
		}
	}
	if isOrderedComparisonOperator(operator) {
		comparison, err := compareValues(left.Metadata(), right.Metadata())
		if err != nil {
			return RuntimeValue{}, err
		}
		var result bool
		//nolint:exhaustive // 部分的なKind判定であり、その他の値は後続の共通処理で扱います。
		switch operator {
		case typedOperatorLess:
			result = comparison < 0
		case typedOperatorLessEqual:
			result = comparison <= 0
		case typedOperatorGreater:
			result = comparison > 0
		case typedOperatorGreaterEqual:
			result = comparison >= 0
		}

		return RuntimeValue{Value: runtimeValueData{Kind: Bool, Bool: result}}, nil
	}
	if operator == typedOperatorAdd && left.Kind() == String && right.Kind() == String {
		if err := checkRuntimeStringSize(int64(len(left.TextValue())) + int64(len(right.TextValue()))); err != nil {
			return RuntimeValue{}, err
		}

		return RuntimeValue{Value: runtimeValueData{Kind: String, Text: left.TextValue() + right.TextValue()}}, nil
	}
	if operator == typedOperatorAdd || isArithmeticOperator(operator) {
		result, err := arithmetic(operator.token(), left.Metadata(), right.Metadata())
		if err != nil {
			return RuntimeValue{}, err
		}

		return RuntimeValue{Value: result}, nil
	}

	return RuntimeValue{}, fmt.Errorf("unsupported operator %q for %s and %s", operator.token(), kindName(left.Kind()), kindName(right.Kind()))
}
