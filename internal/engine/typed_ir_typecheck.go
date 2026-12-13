package engine

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	semtypes "github.com/manifest-configuration-language/mcl/internal/types"
)

func typedExpressionFromExpr(expression Expr, state *EvaluationState) (typedExpressionRef, bool, error) {
	if state == nil {
		return typedExpressionRef{}, false, errors.New("evaluation state is nil")
	}
	context := typedEvaluationContextFromState(state)
	analysis, known, err := context.inferAnalysis(expression)
	if err != nil {
		return typedExpressionRef{}, false, sourceDiagnosticPath(context.sourcePath, err)
	}

	return typedExpressionFromAnalysis(expression, analysis, known, context)
}

func typedExpressionFromKnownAnalysis(expression Expr, state *EvaluationState, analysis TypeAnalysis, known bool) (typedExpressionRef, bool, error) {
	if state == nil {
		return typedExpressionRef{}, false, errors.New("evaluation state is nil")
	}

	return typedExpressionFromKnownAnalysisWithStaticTypes(expression, state, analysis, known, state.StaticTypes)
}

func typedExpressionFromKnownAnalysisWithStaticTypes(expression Expr, state *EvaluationState, analysis TypeAnalysis, known bool, staticTypes map[string]TypeAnalysis) (typedExpressionRef, bool, error) {
	if state == nil {
		return typedExpressionRef{}, false, errors.New("evaluation state is nil")
	}
	unit := newTypedUnitWithCapacity(countLoweredExprNodes(expression))
	id, supported, err := lowerExprToUnit(unit, expression, state, analysis, known, staticTypes)
	if err != nil || !supported {
		return typedExpressionRef{}, supported, err
	}

	return typedExpressionRef{Unit: unit, ID: id}, true, nil
}

func lowerExprToUnit(unit *typedUnit, expression Expr, state *EvaluationState, analysis TypeAnalysis, known bool, staticTypes map[string]TypeAnalysis) (ExprID, bool, error) {
	if state == nil {
		return 0, false, errors.New("evaluation state is nil")
	}
	context := typedEvaluationContextFromState(state)
	context.staticTypes = staticTypes
	context.analysis.results[expression] = typedAnalysisResult{analysis: cloneTypeAnalysis(analysis), known: known}

	return lowerAnalysisToUnit(unit, expression, analysis, known, context)
}

func typedEvaluationContextFromState(state *EvaluationState) typedEvaluationContext {
	return typedEvaluationContext{
		runtimeEnv: state.Environment, frame: state.RuntimeFrame, staticTypes: state.StaticTypes, types: state.Types,
		stack: state.Stack, budget: state.Budget, sourcePath: state.SourcePath, module: state.Module,
		analysis: newTypedAnalysisCache(),
	}
}

func typedExpressionFromAnalysis(expression Expr, analysis TypeAnalysis, known bool, context typedEvaluationContext) (typedExpressionRef, bool, error) {
	unit := newTypedUnitWithCapacity(countLoweredExprNodes(expression))
	id, supported, err := lowerAnalysisToUnit(unit, expression, analysis, known, context)
	if err != nil || !supported {
		return typedExpressionRef{}, supported, err
	}

	return typedExpressionRef{Unit: unit, ID: id}, true, nil
}

func lowerAnalysisToUnit(unit *typedUnit, expression Expr, analysis TypeAnalysis, known bool, context typedEvaluationContext) (ExprID, bool, error) {
	inferred := analysis.Type
	if !known {
		if _, isReference := expression.(*ReferenceExpr); !isReference {
			return 0, false, nil
		}
		inferred = ResolvedType{Name: typeAny}
	}
	if err := builtinKubernetesStaticExpressionDiagnostic(expression, context); err != nil {
		return 0, false, err
	}
	id, supported := typeExpressionToUnit(unit, expression, inferred, context)
	if supported {
		facts := analysis.Facts
		if lambda, ok := expression.(*LambdaExpr); ok {
			inference := facts.FunctionInference
			if inference == nil {
				inference = &FunctionInference{Body: lambda.Body, Bindings: maps.Clone(context.staticTypes)}
			} else {
				clonedInference := *inference
				clonedInference.Bindings = maps.Clone(inference.Bindings)
				inference = &clonedInference
			}
			if node, ok := unit.nodePtr(id); ok && node.operand.present {
				inference.TypedBody = typedExpressionRef{Unit: unit, ID: node.operand.id}
			}
			facts.FunctionInference = inference
		}
		unit.setNodeAnalysisFacts(id, facts)
	}

	return id, supported, nil
}

func typeExpression(expression Expr, inferred ResolvedType, contexts ...typedEvaluationContext) (typedExpressionRef, bool) {
	unit := newTypedUnitWithCapacity(countLoweredExprNodes(expression))
	id, ok := typeExpressionToUnit(unit, expression, inferred, contexts...)
	if !ok {
		return typedExpressionRef{}, false
	}

	return typedExpressionRef{Unit: unit, ID: id}, true
}

func countLoweredExprNodes(expression Expr) int {
	if isNilExpr(expression) {
		return 0
	}
	switch node := expression.(type) {
	case *NullExpr, *BoolExpr, *IntegerExpr, *DecimalExpr, *StringExpr, *EmptyListExpr, *EmptyMapExpr, *ReferenceExpr:
		return 1
	case *ListExpr:
		count := 1
		for _, item := range node.Items {
			count += countLoweredExprNodes(item)
		}

		return count
	case *MapExpr:
		count := 1
		for _, entry := range node.Entries {
			if entry.KeyExpr != nil {
				count += countLoweredExprNodes(entry.KeyExpr)
			}
			count += countLoweredExprNodes(entry.Value)
		}

		return count
	case *CallExpr:
		count := 1 + countLoweredExprNodes(node.Callee)
		for _, argument := range node.Arguments {
			count += countLoweredExprNodes(argument)
		}

		return count
	case *BinaryExpr:
		return 1 + countLoweredExprNodes(node.Left) + countLoweredExprNodes(node.Right)
	case *UnaryExpr:
		return 1 + countLoweredExprNodes(node.Operand)
	case *IndexExpr:
		return 1 + countLoweredExprNodes(node.Base) + countLoweredExprNodes(node.Key)
	case *LambdaExpr:
		return 1 + countLoweredExprNodes(node.Body)
	case *DeferredReferenceExpr:
		return 1 + countLoweredExprNodes(node.Target) + countLoweredExprNodes(node.Child)
	case *ConditionalExpr:
		return 1 + countLoweredExprNodes(node.Condition) + countLoweredExprNodes(node.Then) + countLoweredExprNodes(node.Else)
	case *ForExpr:
		return 1 + countLoweredExprNodes(node.Iterable) + countLoweredExprNodes(node.Body)
	case *NodeExpr:
		return 1 + countLoweredExprNodes(node.Body)
	case *OverlayExpr:
		return 1 + countLoweredExprNodes(node.Base) + countLoweredExprNodes(node.Patch)
	case *RemovalExpr:
		return 1 + countLoweredExprNodes(node.Base)
	default:
		return 1
	}
}

func typeExpressionToUnit(unit *typedUnit, expression Expr, inferred ResolvedType, contexts ...typedEvaluationContext) (ExprID, bool) {
	context := typedContext(contexts)
	context.analysis = context.analysisCache()
	typed, supported := lowerTypedNode(unit, expression, inferred, context)
	if !supported {
		return 0, false
	}
	if typed.resolvedType.Name == "" {
		typed.resolvedType = inferred
	}
	if analysis, known, err := context.inferAnalysis(expression); err == nil && known {
		typed.analysisFacts = analysis.Facts
	}

	return unit.addNode(typed), true
}

func lowerTypedNode(unit *typedUnit, expression Expr, inferred ResolvedType, context typedEvaluationContext) (typedNode, bool) {
	switch node := expression.(type) {
	case *EmptyListExpr, *ListExpr:
		return typePrimitiveListExpression(unit, expression, inferred, context)
	case *EmptyMapExpr, *MapExpr:
		return typePrimitiveMapExpression(unit, expression, inferred, context)
	case *IndexExpr:
		return typeRuntimeIndexAccess(unit, node, inferred, context)
	case *MatchExpr:
		return lowerMatch(unit, node, context)
	case *ConditionalExpr:
		return typePrimitiveConditionalExpression(unit, node, inferred, context)
	case *LambdaExpr:
		return typeLambdaExpression(unit, node, inferred, context)
	case *CallExpr:
		return typeCallExpression(unit, node, inferred, context)
	case *BinaryExpr:
		return typeBinaryExpression(unit, node, inferred, context)
	case *DeferredReferenceExpr:
		if node.Target == nil {
			return typedNode{}, false
		}
		arguments := make([]ExprID, 0, 2)
		for _, argument := range []Expr{node.Target, node.Child} {
			if isNilExpr(argument) {
				continue
			}
			argumentType, known, err := context.inferType(argument)
			if err != nil || !known || argumentType.Name != typeNode {
				return typedNode{}, false
			}
			childID, ok := typeExpressionToUnit(unit, argument, argumentType, context)
			if !ok {
				return typedNode{}, false
			}
			arguments = append(arguments, childID)
		}

		return typedNode{kind: typedExpressionDeferredReference, span: node.Span, paths: slices.Clone(node.Path), args: arguments}, true
	case *NodeExpr:
		expectedNode, expectedNodeKnown := resolveStaticAlias(inferred, context.types, make(map[string]bool))
		if expectedNodeKnown && expectedNode.Name == typeNode && len(expectedNode.Arguments) == 1 {
			bodyID, ok := typeExpressionWithInferredExpected(unit, node.Body, expectedNode.Arguments[0], context)
			if !ok {
				return typedNode{}, false
			}

			return typedNode{kind: typedExpressionNode, text: node.Resource, span: node.Span, operand: childRef(bodyID)}, true
		}
		bodyType, known, err := context.inferType(node.Body)
		if err != nil || !known {
			return typedNode{}, false
		}
		bodyID, ok := typeExpressionToUnit(unit, node.Body, bodyType, context)
		if !ok {
			return typedNode{}, false
		}

		return typedNode{kind: typedExpressionNode, text: node.Resource, span: node.Span, operand: childRef(bodyID)}, true
	case *ForExpr:
		return typeForExpression(unit, node, inferred, context)
	case *OverlayExpr:
		return typeOverlayExpression(unit, node, context)
	case *RemovalExpr:
		return typeRemovalExpression(unit, node, context)
	case *ReferenceExpr:
		if node.Name == "" {
			return typedNode{}, false
		}
		return typedNode{kind: typedExpressionReference, span: node.Span, fieldSpans: slices.Clone(node.FieldSpans), text: node.Name, nullableFields: declaredOptionals(node.Name, context.staticTypes, context.types)}, true
	}
	inferredType, ok := typedScalarTypeFromTypeExpr(inferred)
	if !ok {
		return typedNode{}, false
	}
	typed := typedNode{span: expression.ExprSpan()}
	switch node := expression.(type) {
	case *NullExpr:
		if inferredType.kind != typedScalarNull {
			return typedNode{}, false
		}
		typed.kind = typedExpressionNull
	case *BoolExpr:
		if inferredType.kind != typedScalarBool {
			return typedNode{}, false
		}
		typed.kind = typedExpressionBool
		typed.bool = node.Value
	case *IntegerExpr:
		if inferredType.kind != typedScalarInt {
			return typedNode{}, false
		}
		typed.kind = typedExpressionInteger
		typed.text = node.Value
	case *DecimalExpr:
		if inferredType.kind != typedScalarDecimal {
			return typedNode{}, false
		}
		typed.kind = typedExpressionDecimal
		typed.text = node.Value
	case *StringExpr:
		if inferredType.kind != typedScalarString || inferred.StringLiteralKnown && inferred.StringLiteral != node.Value {
			return typedNode{}, false
		}
		typed.kind = typedExpressionString
		typed.text = node.Value
	case *UnaryExpr:
		if inferredType.kind != typedScalarBool || node.Operator != operatorNot {
			return typedNode{}, false
		}
		operandType, known, err := context.inferType(node.Operand)
		if err != nil || !known {
			return typedNode{}, false
		}
		if !staticTypeCompatibility(operandType, ResolvedType{Name: typeBool}, context.types).isAssignable() {
			return typedNode{}, false
		}
		operandID, ok := typeExpressionToUnit(unit, node.Operand, operandType, context)
		if !ok {
			return typedNode{}, false
		}
		typed.kind = typedExpressionNot
		typed.operand = childRef(operandID)
	default:
		return typedNode{}, false
	}

	return typed, true
}

func builtinKubernetesSchemaTypeForNode(body Expr, context typedEvaluationContext) (ResolvedType, bool) {
	if context.module == nil {
		return ResolvedType{}, false
	}
	apiVersion, kind, ok := builtinKubernetesLiteralGVK(body)
	if !ok {
		return ResolvedType{}, false
	}

	return builtinKubernetesSchemaTypeForVersion(context.module.KubernetesVersion, apiVersion, kind)
}

func builtinKubernetesLiteralGVK(body Expr) (string, string, bool) {
	bodyMap, ok := body.(*MapExpr)
	if !ok {
		return "", "", false
	}
	fields := make(map[string]string, 2)
	for _, entry := range bodyMap.Entries {
		if entry.KeyExpr != nil || entry.Key != "apiVersion" && entry.Key != "kind" {
			continue
		}
		value, isString := entry.Value.(*StringExpr)
		if !isString {
			continue
		}
		fields[entry.Key] = value.Value
	}
	apiVersion, hasAPIVersion := fields["apiVersion"]
	kind, hasKind := fields["kind"]
	if !hasAPIVersion || !hasKind {
		return "", "", false
	}

	return apiVersion, kind, true
}

func builtinKubernetesStaticTypeDiagnostic(expression Expr, expected ResolvedType, context typedEvaluationContext, apiVersion, kind string) error {
	return builtinKubernetesStaticTypeDiagnosticAtPath(expression, expected, context, apiVersion, kind, nil)
}

func builtinKubernetesStaticExpressionDiagnostic(expression Expr, context typedEvaluationContext) error {
	var diagnostic error
	WalkExpr(expression, func(expression Expr) {
		if diagnostic != nil {
			return
		}
		node, ok := expression.(*NodeExpr)
		if !ok {
			return
		}
		schemaType, exists := builtinKubernetesSchemaTypeForNode(node.Body, context)
		if !exists {
			return
		}
		apiVersion, kind, _ := builtinKubernetesLiteralGVK(node.Body)
		diagnostic = builtinKubernetesStaticTypeDiagnostic(node.Body, schemaType, context, apiVersion, kind)
	})

	return diagnostic
}

func builtinKubernetesStaticTypeDiagnosticAtPath(expression Expr, expected ResolvedType, context typedEvaluationContext, apiVersion, kind string, path []string) error {
	switch node := expression.(type) {
	case *MapExpr:
		for _, entry := range node.Entries {
			fieldPath := append(slices.Clone(path), entry.Key)
			fieldType, exists := staticMapValueType(expected, entry.Key, entry.KeyExpr == nil, context.types)
			if !exists {
				if entry.KeyExpr == nil {
					return builtinKubernetesStaticSchemaDiagnostic(context, apiVersion, kind, fieldPath, entry.Value.ExprSpan(), "unknown field")
				}

				continue
			}
			if err := builtinKubernetesStaticTypeDiagnosticAtPath(entry.Value, fieldType, context, apiVersion, kind, fieldPath); err != nil {
				return err
			}
		}
	case *ListExpr:
		elementType, isList := staticListElement(expected, context.types)
		if !isList {
			return nil
		}
		for index, item := range node.Items {
			itemPath := append(slices.Clone(path), strconv.Itoa(index))
			if index < len(node.Spreads) && node.Spreads[index] {
				expectedList := ResolvedType{Name: typeList, Element: &elementType}
				if _, isLiteralList := item.(*ListExpr); isLiteralList {
					if err := builtinKubernetesStaticTypeDiagnosticAtPath(item, expectedList, context, apiVersion, kind, itemPath); err != nil {
						return err
					}

					continue
				}
				actual, known, err := context.inferType(item)
				if err != nil {
					return err
				}
				if !known || actual.Name == typeAny {
					continue
				}
				actualElement, isSpreadList := staticListElement(actual, context.types)
				if !isSpreadList {
					return builtinKubernetesStaticSchemaDiagnostic(context, apiVersion, kind, itemPath, item.ExprSpan(), fmt.Sprintf("spread expects List<%s>, got %s", staticTypeName(elementType), staticTypeName(actual)))
				}
				if staticTypeCompatibility(actualElement, elementType, context.types).isDefinitelyIncompatible() {
					return builtinKubernetesStaticSchemaDiagnostic(context, apiVersion, kind, itemPath, item.ExprSpan(), fmt.Sprintf("spread expects List<%s>, got %s", staticTypeName(elementType), staticTypeName(actual)))
				}

				continue
			}
			if err := builtinKubernetesStaticTypeDiagnosticAtPath(item, elementType, context, apiVersion, kind, itemPath); err != nil {
				return err
			}
		}
	case *NodeExpr:
		if expectedNode, known := resolveStaticAlias(expected, context.types, make(map[string]bool)); known && expectedNode.Name == typeNode && len(expectedNode.Arguments) == 1 {
			return builtinKubernetesStaticTypeDiagnosticAtPath(node.Body, expectedNode.Arguments[0], context, apiVersion, kind, path)
		}
	case *StringExpr, *BoolExpr, *IntegerExpr, *DecimalExpr, *NullExpr:
		actual, known, err := context.inferType(expression)
		if err != nil {
			return err
		}
		if !known || actual.Name == typeAny || builtinKubernetesStaticTypeHasDynamicCollection(actual, expected, context.types) {
			return nil
		}
		if staticTypeCompatibility(actual, expected, context.types).isDefinitelyIncompatible() {
			return builtinKubernetesStaticSchemaDiagnostic(context, apiVersion, kind, path, expression.ExprSpan(), fmt.Sprintf("expected %s, got %s", staticTypeName(expected), staticTypeName(actual)))
		}
	default:
		actual, known, err := context.inferType(expression)
		if err != nil {
			return err
		}
		if !known || actual.Name == typeAny || builtinKubernetesStaticTypeHasDynamicCollection(actual, expected, context.types) {
			return nil
		}
		if staticTypeCompatibility(actual, expected, context.types).isDefinitelyIncompatible() {
			return builtinKubernetesStaticSchemaDiagnostic(context, apiVersion, kind, path, expression.ExprSpan(), fmt.Sprintf("expected %s, got %s", staticTypeName(expected), staticTypeName(actual)))
		}
	}

	return nil
}

func builtinKubernetesStaticTypeHasDynamicCollection(actual, expected ResolvedType, types map[string]ResolvedType) bool {
	if !staticTypeContainsAny(actual) {
		return false
	}
	_, actualList := staticListElement(actual, types)
	_, expectedList := staticListElement(expected, types)
	if actualList && expectedList {
		return true
	}

	return isStaticMapType(actual, types) && isStaticMapType(expected, types)
}

func builtinKubernetesStaticSchemaDiagnostic(context typedEvaluationContext, apiVersion, kind string, path []string, span SourceSpan, detail string) error {
	message := fmt.Sprintf("kubernetes resource %s (%s): %s: %s", kind, apiVersion, strings.Join(path, "."), detail)

	return SourceDiagnosticError{Path: context.sourcePath, Code: "MCL-K8S", Message: message, Span: span, Cause: errors.New(detail)}
}

func typeBinaryExpression(unit *typedUnit, node *BinaryExpr, inferred ResolvedType, context typedEvaluationContext) (typedNode, bool) {
	operator, ok := typedOperatorFromToken(node.Operator)
	if !ok {
		return typedNode{}, false
	}
	leftType, leftKnown, err := context.inferType(node.Left)
	if err != nil || !leftKnown {
		return typedNode{}, false
	}
	rightContext := context
	if operator == typedOperatorAnd || operator == typedOperatorOr {
		rightContext.staticTypes = rightOperandBindings(node, context.staticTypes, context.types)
		rightContext.analysis = newTypedAnalysisCache()
	}
	rightType, rightKnown, err := rightContext.inferType(node.Right)
	if err != nil {
		return typedNode{}, false
	}
	if !rightKnown && operator != typedOperatorCoalesce {
		return typedNode{}, false
	}
	if operator == typedOperatorCoalesce {
		leftWithoutNull, hasNull, _ := removeNullFromResolvedType(leftType, context.types)
		if hasNull && leftWithoutNull.Name != typeNull {
			switch node.Right.(type) {
			case *EmptyListExpr:
				if _, isList := staticListElement(leftWithoutNull, context.types); isList {
					rightType = leftWithoutNull
					rightKnown = true
				}
			case *EmptyMapExpr:
				if isStaticMapType(leftWithoutNull, context.types) {
					rightType = leftWithoutNull
					rightKnown = true
				}
			}
		}
	}
	sameOperand := sameStaticBinaryReference(node.Left, node.Right, context.staticTypes)
	checked, err := checkStaticBinaryOperator(staticBinaryCheckRequest{
		operator:    operator,
		left:        leftType,
		leftKnown:   true,
		right:       rightType,
		rightKnown:  rightKnown,
		sameOperand: sameOperand,
		types:       context.types,
	})
	if err != nil || !checked.known {
		return typedNode{}, false
	}
	if staticTypeCompatibility(checked.resultType, inferred, context.types).isDefinitelyIncompatible() {
		return typedNode{}, false
	}
	if !rightKnown {
		rightType = ResolvedType{Name: typeAny}
	}
	leftID, leftOK := typeExpressionToUnit(unit, node.Left, leftType, context)
	if !leftOK {
		return typedNode{}, false
	}
	rightID, rightOK := typeExpressionToUnit(unit, node.Right, rightType, rightContext)
	if !rightOK {
		return typedNode{}, false
	}

	return typedNode{
		kind: typedExpressionBinary, span: node.Span, operator: operator,
		sameBinaryOperand: sameOperand, left: childRef(leftID), right: childRef(rightID),
	}, true
}

func typeLambdaExpression(unit *typedUnit, expression Expr, inferred ResolvedType, context typedEvaluationContext) (typedNode, bool) {
	node, ok := expression.(*LambdaExpr)
	if !ok || node.Body == nil || inferred.Name != typeFunction || len(node.Parameters) != len(inferred.Parameters) {
		return typedNode{}, false
	}
	bindings := maps.Clone(context.staticTypes)
	if bindings == nil {
		bindings = make(map[string]TypeAnalysis)
	}
	parameterTypes := make([]ResolvedType, len(inferred.Parameters))
	for index, parameter := range node.Parameters {
		parameterType := inferred.Parameters[index].Type
		if !staticTypeIsKnown(parameterType) {
			parameterType = ResolvedType{Name: lambdaTypeVariableName(context.sourcePath, expression.ExprSpan(), index)}
		}
		parameterTypes[index] = parameterType
		bindings[parameter] = TypeAnalysis{Type: parameterType}
	}
	scopedContext := context
	scopedContext.staticTypes = bindings
	scopedContext.analysis = newTypedAnalysisCache()
	bodyType, known, err := scopedContext.inferType(node.Body)
	var bodyID ExprID
	if err != nil || !known {
		if !containsLambdaTypeVariable(node.Body, bindings) {
			return typedNode{}, false
		}
		var ok bool
		bodyID, bodyType, ok = typeGenericLambdaBodyToUnit(unit, node.Body, scopedContext)
		if !ok {
			return typedNode{}, false
		}
	} else {
		savedLen := len(unit.nodes)
		var ok bool
		bodyID, ok = typeExpressionToUnit(unit, node.Body, bodyType, scopedContext)
		if !ok && containsLambdaTypeVariable(node.Body, bindings) {
			unit.nodes = unit.nodes[:savedLen]
			bodyID, bodyType, ok = typeGenericLambdaBodyToUnit(unit, node.Body, scopedContext)
		}
		if !ok {
			return typedNode{}, false
		}
	}
	returnType := bodyType
	if inferred.ReturnType != nil && !containsLambdaTypeVariableType(bodyType) {
		if staticTypeCompatibility(bodyType, *inferred.ReturnType, context.types).isDefinitelyIncompatible() {
			return typedNode{}, false
		}
		returnType = *inferred.ReturnType
	}
	resolvedFunctionType := inferred
	resolvedFunctionType.ReturnType = new(returnType)

	return typedNode{
		kind: typedExpressionLambda, span: expression.ExprSpan(), resolvedType: resolvedFunctionType, parameters: slices.Clone(node.Parameters),
		paramSpans: slices.Clone(node.ParameterSpans), operand: childRef(bodyID),
		lambdaTyping: &LambdaTyping{
			ParameterTypes: parameterTypes, ReturnType: new(returnType), TypeScope: maps.Clone(context.staticTypes),
			Types: maps.Clone(context.types), InferenceBody: typedExpressionRef{Unit: unit, ID: bodyID},
		},
	}, true
}

const lambdaTypeVariablePrefix = "\x00mcl.lambda:"

func lambdaTypeVariableName(sourcePath string, span SourceSpan, index int) string {
	return fmt.Sprintf("%s%s:%d:%d:%d", lambdaTypeVariablePrefix, sourcePath, span.Start, span.End, index)
}

func isLambdaTypeVariable(typeExpr ResolvedType) bool {
	return strings.HasPrefix(typeExpr.Name, lambdaTypeVariablePrefix)
}

func containsLambdaTypeVariable(expression Expr, bindings map[string]TypeAnalysis) bool {
	for _, name := range expressionReferences(expression) {
		if isLambdaTypeVariable(bindings[name].Type) {
			return true
		}
	}

	return false
}

func typeGenericLambdaBodyToUnit(unit *typedUnit, expression Expr, context typedEvaluationContext) (ExprID, ResolvedType, bool) {
	inferred, known, err := context.inferType(expression)
	if err == nil && known && !containsLambdaTypeVariable(expression, context.staticTypes) {
		id, ok := typeExpressionToUnit(unit, expression, inferred, context)

		return id, inferred, ok
	}
	switch node := expression.(type) {
	case *ListExpr:
		items := make([]typedNodeItem, 0, len(node.Items))
		var elem ResolvedType
		for index, item := range node.Items {
			itemID, itemType, ok := typeGenericLambdaBodyToUnit(unit, item, context)
			if !ok {
				return 0, ResolvedType{}, false
			}
			spread := index < len(node.Spreads) && node.Spreads[index]
			if spread {
				element, isList := staticListElement(itemType, context.types)
				if !isList {
					return 0, ResolvedType{}, false
				}
				itemType = element
			}
			items = append(items, typedNodeItem{id: itemID, spread: spread})
			elem = joinStaticTypes(elem, itemType)
		}
		if len(items) == 0 {
			elem = ResolvedType{Name: typeAny}
		}
		typ := ResolvedType{Name: typeList, Element: &elem}

		return unit.addNode(typedNode{kind: typedExpressionList, span: node.Span, resolvedType: typ, items: items}), typ, true
	case *EmptyListExpr:
		elem := ResolvedType{Name: typeAny}
		typ := ResolvedType{Name: typeList, Element: &elem}

		return unit.addNode(typedNode{kind: typedExpressionList, span: node.Span, resolvedType: typ}), typ, true
	case *MapExpr:
		entries := make([]typedNodeMapEntry, 0, len(node.Entries))
		fields := make([]TypeField, 0, len(node.Entries))
		for _, entry := range node.Entries {
			if entry.KeyExpr != nil {
				return 0, ResolvedType{}, false
			}
			valueID, valueType, ok := typeGenericLambdaBodyToUnit(unit, entry.Value, context)
			if !ok {
				return 0, ResolvedType{}, false
			}
			entries = append(entries, typedNodeMapEntry{replace: entry.Replace, key: entry.Key, keySpan: entry.KeySpan, value: valueID})
			fields = append(fields, TypeField{Name: entry.Key, NameSpan: entry.KeySpan, Type: valueType})
		}
		typ := ResolvedType{Fields: fields}

		return unit.addNode(typedNode{kind: typedExpressionMap, span: node.Span, resolvedType: typ, entries: entries}), typ, true
	case *UnaryExpr:
		if node.Operator != operatorNot {
			return 0, ResolvedType{}, false
		}
		operandID, _, ok := typeGenericLambdaBodyToUnit(unit, node.Operand, context)
		if !ok || !containsLambdaTypeVariable(node.Operand, context.staticTypes) {
			return 0, ResolvedType{}, false
		}
		typ := ResolvedType{Name: typeBool}

		return unit.addNode(typedNode{kind: typedExpressionNot, span: node.Span, resolvedType: typ, operand: childRef(operandID)}), typ, true
	case *BinaryExpr:
		operator, ok := typedOperatorFromToken(node.Operator)
		if !ok {
			return 0, ResolvedType{}, false
		}
		leftID, leftType, leftOK := typeGenericLambdaBodyToUnit(unit, node.Left, context)
		if !leftOK {
			return 0, ResolvedType{}, false
		}
		rightID, rightType, rightOK := typeGenericLambdaBodyToUnit(unit, node.Right, context)
		if !rightOK || !containsLambdaTypeVariable(expression, context.staticTypes) {
			return 0, ResolvedType{}, false
		}
		typ := ResolvedType{Name: typeAny}
		if isBooleanResultOperator(operator) {
			typ = ResolvedType{Name: typeBool}
		} else if operator == typedOperatorCoalesce {
			typ = joinStaticTypes(leftType, rightType)
		} else if isLambdaTypeVariable(leftType) {
			typ = leftType
		} else if isLambdaTypeVariable(rightType) {
			typ = rightType
		}

		return unit.addNode(typedNode{
			kind: typedExpressionBinary, span: node.Span, resolvedType: typ, operator: operator,
			sameBinaryOperand: sameStaticBinaryReference(node.Left, node.Right, context.staticTypes),
			left:              childRef(leftID), right: childRef(rightID),
		}), typ, true
	case *ConditionalExpr:
		conditionID, _, conditionOK := typeGenericLambdaBodyToUnit(unit, node.Condition, context)
		if !conditionOK {
			return 0, ResolvedType{}, false
		}
		thenID, thenType, thenOK := typeGenericLambdaBodyToUnit(unit, node.Then, context)
		if !thenOK {
			return 0, ResolvedType{}, false
		}
		elseID, elseType, elseOK := typeGenericLambdaBodyToUnit(unit, node.Else, context)
		if !elseOK || !containsLambdaTypeVariable(expression, context.staticTypes) {
			return 0, ResolvedType{}, false
		}
		typ := joinStaticTypes(thenType, elseType)

		return unit.addNode(typedNode{
			kind: typedExpressionConditional, span: node.Span, resolvedType: typ,
			condition: childRef(conditionID), thenBranch: childRef(thenID), elseBranch: childRef(elseID),
		}), typ, true
	case *IndexExpr:
		baseID, _, baseOK := typeGenericLambdaBodyToUnit(unit, node.Base, context)
		if !baseOK {
			return 0, ResolvedType{}, false
		}
		keyID, _, keyOK := typeGenericLambdaBodyToUnit(unit, node.Key, context)
		if !keyOK || !containsLambdaTypeVariable(expression, context.staticTypes) {
			return 0, ResolvedType{}, false
		}
		typ := ResolvedType{Name: typeAny}

		return unit.addNode(typedNode{kind: typedExpressionIndexAccess, optional: node.Optional, chain: hasOptionalSelector(node.Base), span: node.Span, resolvedType: typ, left: childRef(baseID), right: childRef(keyID)}), typ, true
	case *ReferenceExpr:
		root, _, _ := strings.Cut(node.Name, ".")
		variable := context.staticTypes[root].Type
		if node.Name == "" || !isLambdaTypeVariable(variable) {
			return 0, ResolvedType{}, false
		}

		return unit.addNode(typedNode{kind: typedExpressionReference, span: node.Span, fieldSpans: slices.Clone(node.FieldSpans), resolvedType: variable, text: node.Name, genericVariable: variable.Name}), variable, true
	default:
		return 0, ResolvedType{}, false
	}
}

func typeCallExpression(unit *typedUnit, expression Expr, inferred ResolvedType, context typedEvaluationContext) (typedNode, bool) {
	node, ok := expression.(*CallExpr)
	if !ok || node.Callee == nil || len(node.Arguments) == 0 && node.ArgumentNames != nil || len(node.ArgumentNames) != 0 && len(node.ArgumentNames) != len(node.Arguments) {
		return typedNode{}, false
	}
	if reference, isReference := node.Callee.(*ReferenceExpr); isReference {
		if function, found := staticFunctionName(reference.Name, context.staticTypes, context.types); found {
			if item, builtinFunction := builtinByName(function); builtinFunction {
				return typeBuiltinCallExpression(unit, expression, inferred, item, context)
			}
		}
	}
	calleeType, known, err := context.inferType(node.Callee)
	if err != nil || !known {
		return typedNode{}, false
	}
	calleeType, known = resolveStaticAlias(calleeType, context.types, make(map[string]bool))
	if !known {
		return typedNode{}, false
	}
	calleeOptions := calleeType.Options
	if len(calleeOptions) == 0 {
		calleeOptions = []ResolvedType{calleeType}
	}
	var functionType ResolvedType
	resolvedOptions := make([]ResolvedType, len(calleeOptions))
	for index, option := range calleeOptions {
		option, optionKnown := resolveStaticAlias(option, context.types, make(map[string]bool))
		if !optionKnown || option.Name != typeFunction {
			return typedNode{}, false
		}
		resolvedOptions[index] = option
		if index == 0 {
			functionType = option
		}
	}
	resolvedCalleeType := calleeType
	calleeID, ok := typeExpressionToUnit(unit, node.Callee, resolvedCalleeType, context)
	if !ok {
		return typedNode{}, false
	}
	names := slices.Clone(node.ArgumentNames)
	if len(names) == 0 {
		names = make([]string, len(node.Arguments))
	}
	argumentParameters := make([][]int, len(resolvedOptions))
	for optionIndex, option := range resolvedOptions {
		indices, err := bindArguments(option.Parameters, len(node.Arguments), names)
		argumentParameters[optionIndex] = indices
		if err != nil || (optionIndex > 0 && !slices.Equal(argumentParameters[0], indices)) {
			return typedNode{}, false
		}
	}
	arguments := make([]ExprID, len(node.Arguments))
	typeSubstitutions := make([]map[string]ResolvedType, len(resolvedOptions))
	for index := range typeSubstitutions {
		typeSubstitutions[index] = make(map[string]ResolvedType)
	}
	for index, argument := range node.Arguments {
		argumentType, argumentKnown, argumentErr := context.inferType(argument)
		if argumentErr != nil {
			return typedNode{}, false
		}
		if !argumentKnown || func() bool {
			_, ok := argument.(*LambdaExpr)

			return ok
		}() {
			firstParameterIndex := argumentParameters[0][index]
			firstParameter := functionType.Parameters[firstParameterIndex].Type
			for optionIndex, option := range resolvedOptions[1:] {
				parameterIndex := argumentParameters[optionIndex+1][index]
				if !semtypes.Equal(firstParameter, option.Parameters[parameterIndex].Type) {
					return typedNode{}, false
				}
			}
			argumentType, argumentKnown, argumentErr = inferStaticExprCallArgument(argument, firstParameter, context.staticTypes, context.types)
			if argumentErr != nil || !argumentKnown {
				return typedNode{}, false
			}
		}
		for optionIndex, option := range resolvedOptions {
			parameterIndex := argumentParameters[optionIndex][index]
			parameterType := option.Parameters[parameterIndex].Type
			if staticTypeCompatibility(argumentType, parameterType, context.types).isDefinitelyIncompatible() {
				return typedNode{}, false
			}
			if isLambdaTypeVariable(parameterType) {
				typeSubstitutions[optionIndex][parameterType.Name] = argumentType
			}
		}
		arguments[index], ok = typeExpressionToUnit(unit, argument, argumentType, context)
		if !ok {
			return typedNode{}, false
		}
	}
	for index, option := range resolvedOptions {
		if option.ReturnType == nil {
			continue
		}
		returnType := semtypes.Substitute(*option.ReturnType, typeSubstitutions[index])
		if !staticTypeCompatibility(returnType, inferred, context.types).isAssignable() {
			return typedNode{}, false
		}
	}

	return typedNode{
		kind: typedExpressionCall, span: expression.ExprSpan(), callee: childRef(calleeID), args: arguments,
		argNames: slices.Clone(node.ArgumentNames), argSpans: argumentSpans(node),
	}, true
}

func typeBuiltinCallExpression(unit *typedUnit, expression Expr, inferred ResolvedType, item builtin, context typedEvaluationContext) (typedNode, bool) {
	node, ok := expression.(*CallExpr)
	if !ok {
		return typedNode{}, false
	}
	names := slices.Clone(node.ArgumentNames)
	if len(names) == 0 {
		names = make([]string, len(node.Arguments))
	}
	ordered, ok := staticExprFunctionCallArguments(builtinParameters(item), node.Arguments, names)
	if !ok {
		return typedNode{}, false
	}
	calleeType := ResolvedType{Name: typeFunction}
	calleeID, ok := typeExpressionToUnit(unit, node.Callee, calleeType, context)
	if !ok {
		return typedNode{}, false
	}
	arguments := make([]ExprID, len(node.Arguments))
	for index, argument := range node.Arguments {
		if lambda, isLambda := argument.(*LambdaExpr); isLambda && item.inference == builtinInferenceHigherOrder && argument == ordered[len(ordered)-1] {
			// Lower with the same element type used by the higher-order
			// builtin's static analysis, including nested calls and selectors.
			if signature, supported := higherOrderLambdaSignature(ordered, lambda, context); supported {
				saved := len(unit.nodes)
				if id, lowered := typeExpressionToUnit(unit, argument, signature, context); lowered {
					arguments[index] = id
					continue
				}
				unit.nodes = unit.nodes[:saved]
			}
		}
		argumentType, known, err := context.inferType(argument)
		if err != nil || !known {
			return typedNode{}, false
		}
		arguments[index], ok = typeExpressionToUnit(unit, argument, argumentType, context)
		if !ok {
			return typedNode{}, false
		}
	}

	return typedNode{
		kind: typedExpressionCall, span: expression.ExprSpan(), resolvedType: inferred, builtinID: builtinID(item.name),
		callee: childRef(calleeID), args: arguments, argNames: slices.Clone(node.ArgumentNames), argSpans: argumentSpans(node),
	}, true
}

func higherOrderLambdaSignature(ordered []Expr, lambda *LambdaExpr, context typedEvaluationContext) (ResolvedType, bool) {
	if len(ordered) < 2 || len(lambda.Parameters) != len(ordered)-1 {
		return ResolvedType{}, false
	}
	source, known, err := context.inferType(ordered[0])
	if err != nil || !known {
		return ResolvedType{}, false
	}
	element, list := staticListElement(source, context.types)
	if !list {
		if source.Name != typeAny {
			return ResolvedType{}, false
		}
		element = source
	}
	params := make([]FunctionTypeParameter, len(lambda.Parameters))
	for i, name := range lambda.Parameters {
		value := element
		if i == 0 && len(params) == 2 {
			initial, known, err := context.inferType(ordered[1])
			if err != nil || !known {
				return ResolvedType{}, false
			}
			value = initial
		}
		params[i] = FunctionTypeParameter{Name: name, Type: value}
	}
	return ResolvedType{Name: typeFunction, Parameters: params}, true
}

func builtinParameters(item builtin) []FunctionTypeParameter {
	parameters := make([]FunctionTypeParameter, len(item.parameters))
	for index, name := range item.parameters {
		parameters[index] = FunctionTypeParameter{Name: name}
	}

	return parameters
}

func typeForExpression(unit *typedUnit, expression Expr, inferred ResolvedType, context typedEvaluationContext) (typedNode, bool) {
	node, ok := expression.(*ForExpr)
	if !ok || node.Iterable == nil || node.Body == nil || node.Variable == "" {
		return typedNode{}, false
	}
	sourceType, known, err := context.inferType(node.Iterable)
	if err != nil || !known {
		return typedNode{}, false
	}
	elementType, isList := staticListElement(sourceType, context.types)
	if !isList || inferred.Name != typeList || inferred.Element == nil {
		return typedNode{}, false
	}
	bindings := maps.Clone(context.staticTypes)
	if bindings == nil {
		bindings = make(map[string]TypeAnalysis)
	}
	bindings[node.Variable] = TypeAnalysis{Type: elementType}
	bodyID, ok := typeExpressionToUnit(unit, node.Body, *inferred.Element, typedEvaluationContext{
		runtimeEnv: context.runtimeEnv, staticTypes: bindings, types: context.types,
		stack: context.stack, budget: context.budget, sourcePath: context.sourcePath, module: context.module,
	})
	if !ok {
		return typedNode{}, false
	}
	sourceID, ok := typeExpressionToUnit(unit, node.Iterable, sourceType, context)
	if !ok {
		return typedNode{}, false
	}

	return typedNode{kind: typedExpressionFor, span: expression.ExprSpan(), left: childRef(sourceID), thenBranch: childRef(bodyID), loopName: node.Variable}, true
}

func typeOverlayExpression(unit *typedUnit, expression Expr, context typedEvaluationContext) (typedNode, bool) {
	node, ok := expression.(*OverlayExpr)
	if !ok {
		return typedNode{}, false
	}
	leftType, leftKnown, err := context.inferType(node.Base)
	if err != nil || !leftKnown {
		return typedNode{}, false
	}
	patchContext := context
	patchContext.staticTypes = overlayBindings(leftType, node.Patch, context.staticTypes, context.types)
	patchContext.analysis = newTypedAnalysisCache()
	rightType, rightKnown, err := patchContext.inferType(node.Patch)
	if err != nil || !rightKnown {
		return typedNode{}, false
	}
	leftID, ok := typeExpressionToUnit(unit, node.Base, leftType, context)
	if !ok {
		return typedNode{}, false
	}
	rightID, ok := typeExpressionToUnit(unit, node.Patch, rightType, patchContext)
	if !ok {
		return typedNode{}, false
	}

	return typedNode{kind: typedExpressionOverlay, span: expression.ExprSpan(), left: childRef(leftID), right: childRef(rightID)}, true
}

func typeRemovalExpression(unit *typedUnit, expression Expr, context typedEvaluationContext) (typedNode, bool) {
	node, ok := expression.(*RemovalExpr)
	if !ok || len(node.Paths) == 0 {
		return typedNode{}, false
	}
	baseType, known, err := context.inferType(node.Base)
	if err != nil || !known {
		return typedNode{}, false
	}
	baseID, ok := typeExpressionToUnit(unit, node.Base, baseType, context)
	if !ok {
		return typedNode{}, false
	}

	return typedNode{kind: typedExpressionRemoval, span: expression.ExprSpan(), operand: childRef(baseID), removalPaths: removalPaths(node)}, true
}

func typePrimitiveConditionalExpression(unit *typedUnit, expression Expr, inferred ResolvedType, context typedEvaluationContext) (typedNode, bool) {
	node, ok := expression.(*ConditionalExpr)
	if !ok {
		return typedNode{}, false
	}
	conditionID, ok := typeBooleanSubexpression(unit, node.Condition, context)
	if !ok {
		return typedNode{}, false
	}
	thenBindings := narrowStaticBindings(node.Condition, context.staticTypes, context.types, true)
	elseBindings := narrowStaticBindings(node.Condition, context.staticTypes, context.types, false)
	thenContext := context
	thenContext.staticTypes = thenBindings
	thenContext.analysis = newTypedAnalysisCache()
	thenType, thenKnown, thenErr := thenContext.inferType(node.Then)
	elseContext := context
	elseContext.staticTypes = elseBindings
	elseContext.analysis = newTypedAnalysisCache()
	elseType, elseKnown, elseErr := elseContext.inferType(node.Else)
	if thenErr != nil || elseErr != nil || !thenKnown || !elseKnown {
		return typedNode{}, false
	}
	branchTypes := []ResolvedType{thenType, elseType}
	if literal, isLiteral := node.Condition.(*BoolExpr); isLiteral {
		activeBranch := 1
		if literal.Value {
			activeBranch = 0
		}
		activeType := branchTypes[activeBranch]
		if isPrimitiveScalarType(activeType) && semtypes.Equal(activeType, inferred) {
			branchTypes = []ResolvedType{activeType}
		}
	}
	for index, branchType := range branchTypes {
		branch := node.Then
		if index == 1 {
			branch = node.Else
		}
		if containsEmptyCollectionLiteral(branch) {
			if !staticExpressionAssignableWithEmptyCollections(branch, branchType, inferred, context) {
				return typedNode{}, false
			}

			continue
		}
		if !staticTypeCompatibility(branchType, inferred, context.types).isAssignable() {
			return typedNode{}, false
		}
	}
	var thenBranchID ExprID
	if containsEmptyCollectionLiteral(node.Then) {
		thenBranchID, ok = typeExpressionWithExpectedCollections(unit, node.Then, thenType, inferred, thenContext)
	} else {
		thenBranchID, ok = typeExpressionToUnit(unit, node.Then, thenType, thenContext)
	}
	if !ok {
		return typedNode{}, false
	}
	var elseBranchID ExprID
	if containsEmptyCollectionLiteral(node.Else) {
		elseBranchID, ok = typeExpressionWithExpectedCollections(unit, node.Else, elseType, inferred, elseContext)
	} else {
		elseBranchID, ok = typeExpressionToUnit(unit, node.Else, elseType, elseContext)
	}
	if !ok {
		return typedNode{}, false
	}

	return typedNode{
		kind:       typedExpressionConditional,
		span:       expression.ExprSpan(),
		condition:  childRef(conditionID),
		thenBranch: childRef(thenBranchID),
		elseBranch: childRef(elseBranchID),
	}, true
}

func isPrimitiveScalarType(resolved ResolvedType) bool {
	switch resolved.Name {
	case typeBool, typeDecimal, typeInt, typeString:
		return len(resolved.Options) == 0 && len(resolved.Fields) == 0 && len(resolved.Parameters) == 0
	default:
		return false
	}
}
