package engine

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	semtypes "github.com/manifest-configuration-language/mcl/internal/types"
)

func specializeTypedExpressionType(reference typedExpressionRef, substitutions map[string]ResolvedType, types map[string]ResolvedType) (ResolvedType, error) {
	node, ok := reference.nodePtr()
	if !ok {
		return ResolvedType{}, fmt.Errorf("invalid typed arena expression ID %d", reference.ID)
	}
	if len(substitutions) == 0 || !node.hasGeneric() {
		return node.resolvedType, nil
	}

	return specializeNodeType(reference.Unit, reference.ID, substitutions, types)
}

func specializeTypedExpressionForEval(reference typedExpressionRef, substitutions map[string]ResolvedType, types map[string]ResolvedType) (typedExpressionRef, ResolvedType, error) {
	node, ok := reference.nodePtr()
	if !ok {
		return typedExpressionRef{}, ResolvedType{}, errors.New("invalid typed Lambda expression ID")
	}
	if len(substitutions) == 0 || !node.hasGeneric() {
		return reference, node.resolvedType, nil
	}
	if !node.hasLambda() {
		resolved, err := specializeNodeType(reference.Unit, reference.ID, substitutions, types)
		if err != nil {
			return typedExpressionRef{}, ResolvedType{}, err
		}

		return reference, resolved, nil
	}
	dstUnit := &typedUnit{}
	id, resolved, err := specializeSubtreeToUnit(reference.Unit, reference.ID, dstUnit, substitutions, types)
	if err != nil {
		return typedExpressionRef{}, ResolvedType{}, err
	}

	return typedExpressionRef{Unit: dstUnit, ID: id}, resolved, nil
}

func specializeNodeType(unit *typedUnit, id ExprID, substitutions map[string]ResolvedType, types map[string]ResolvedType) (ResolvedType, error) {
	node, ok := unit.nodePtr(id)
	if !ok {
		return ResolvedType{}, fmt.Errorf("invalid typed arena expression ID %d", id)
	}
	if !node.hasGeneric() {
		return node.resolvedType, nil
	}
	resolved, err := specializeReferenceNodeType(node, substitutions, types)
	if err != nil {
		return ResolvedType{}, err
	}
	switch node.kind {
	case typedExpressionList:
		var elementType ResolvedType
		for _, item := range node.items {
			itemType, err := specializeNodeType(unit, item.id, substitutions, types)
			if err != nil {
				return ResolvedType{}, err
			}
			itemType, err = specializeSpreadItemType(itemType, item.spread, types)
			if err != nil {
				return ResolvedType{}, err
			}
			elementType = joinStaticTypes(elementType, itemType)
		}
		if len(node.items) == 0 {
			elementType = ResolvedType{Name: typeAny}
		}

		return ResolvedType{Name: typeList, Element: &elementType}, nil
	case typedExpressionMap:
		fields := make([]TypeField, 0, len(node.entries))
		for _, entry := range node.entries {
			if entry.keyExpression.present {
				if _, err := specializeNodeType(unit, entry.keyExpression.id, substitutions, types); err != nil {
					return ResolvedType{}, err
				}
			}
			valueType, err := specializeNodeType(unit, entry.value, substitutions, types)
			if err != nil {
				return ResolvedType{}, err
			}
			fields = append(fields, TypeField{Name: entry.key, NameSpan: entry.keySpan, Type: valueType})
		}

		return ResolvedType{Fields: fields}, nil
	case typedExpressionNot:
		if !node.operand.present {
			return ResolvedType{}, errors.New("invalid generic unary expression")
		}
		operandType, err := specializeNodeType(unit, node.operand.id, substitutions, types)
		if err != nil {
			return ResolvedType{}, err
		}

		return specializeNotType(operandType, resolved, types)
	case typedExpressionBinary:
		if !node.left.present || !node.right.present {
			return ResolvedType{}, errors.New("invalid generic binary expression")
		}
		leftType, err := specializeNodeType(unit, node.left.id, substitutions, types)
		if err != nil {
			return ResolvedType{}, err
		}
		rightType, err := specializeNodeType(unit, node.right.id, substitutions, types)
		if err != nil {
			return ResolvedType{}, err
		}

		return specializeBinaryType(node, leftType, rightType, resolved, types)
	case typedExpressionConditional:
		if !node.condition.present || !node.thenBranch.present || !node.elseBranch.present {
			return ResolvedType{}, errors.New("if condition must be Bool")
		}
		conditionType, err := specializeNodeType(unit, node.condition.id, substitutions, types)
		if err != nil {
			return ResolvedType{}, err
		}
		thenType, err := specializeNodeType(unit, node.thenBranch.id, substitutions, types)
		if err != nil {
			return ResolvedType{}, err
		}
		elseType, err := specializeNodeType(unit, node.elseBranch.id, substitutions, types)
		if err != nil {
			return ResolvedType{}, err
		}

		return specializeConditionalType(conditionType, thenType, elseType, resolved, types)
	case typedExpressionIndexAccess:
		if !node.left.present || !node.right.present {
			return ResolvedType{}, errors.New("invalid generic index expression")
		}
		leftType, err := specializeNodeType(unit, node.left.id, substitutions, types)
		if err != nil {
			return ResolvedType{}, err
		}
		rightType, err := specializeNodeType(unit, node.right.id, substitutions, types)
		if err != nil {
			return ResolvedType{}, err
		}
		rightNode, _ := unit.nodePtr(node.right.id)

		return specializeIndexType(leftType, rightType, rightNode.analysisFacts, resolved, types)
	default:
		for _, child := range []typedNodeChild{node.operand, node.left, node.right, node.condition, node.thenBranch, node.elseBranch, node.callee} {
			if child.present {
				if _, err := specializeNodeType(unit, child.id, substitutions, types); err != nil {
					return ResolvedType{}, err
				}
			}
		}
		for _, argID := range node.args {
			if _, err := specializeNodeType(unit, argID, substitutions, types); err != nil {
				return ResolvedType{}, err
			}
		}
		if node.kind != typedExpressionLambda && node.analysisFacts.FunctionInference != nil && node.analysisFacts.FunctionInference.TypedBody.Unit != nil {
			if _, err := specializeTypedExpressionType(node.analysisFacts.FunctionInference.TypedBody, substitutions, types); err != nil {
				return ResolvedType{}, err
			}
		}

		return resolved, nil
	}
}

func specializeSubtreeToUnit(srcUnit *typedUnit, id ExprID, dstUnit *typedUnit, substitutions map[string]ResolvedType, types map[string]ResolvedType) (ExprID, ResolvedType, error) {
	srcNode, ok := srcUnit.nodePtr(id)
	if !ok {
		return 0, ResolvedType{}, fmt.Errorf("invalid typed arena expression ID %d", id)
	}
	if !srcNode.hasGeneric() {
		return copySubtreeToUnit(srcUnit, id, dstUnit), srcNode.resolvedType, nil
	}
	node := *srcNode
	var err error
	node.resolvedType, err = specializeReferenceNodeType(srcNode, substitutions, types)
	if err != nil {
		return 0, ResolvedType{}, err
	}
	node.analysisFacts, err = specializeTypeAnalysisFacts(node.analysisFacts, substitutions, types, node.kind == typedExpressionLambda)
	if err != nil {
		return 0, ResolvedType{}, err
	}

	specializeChild := func(child typedNodeChild) (typedNodeChild, ResolvedType, error) {
		if !child.present {
			return typedNodeChild{}, ResolvedType{}, nil
		}
		childID, childType, err := specializeSubtreeToUnit(srcUnit, child.id, dstUnit, substitutions, types)
		if err != nil {
			return typedNodeChild{}, ResolvedType{}, err
		}

		return childRef(childID), childType, nil
	}

	var operandType, leftType, rightType, conditionType, thenType, elseType ResolvedType
	if node.operand, operandType, err = specializeChild(node.operand); err != nil {
		return 0, ResolvedType{}, err
	}
	if node.left, leftType, err = specializeChild(node.left); err != nil {
		return 0, ResolvedType{}, err
	}
	if node.right, rightType, err = specializeChild(node.right); err != nil {
		return 0, ResolvedType{}, err
	}
	if node.condition, conditionType, err = specializeChild(node.condition); err != nil {
		return 0, ResolvedType{}, err
	}
	if node.thenBranch, thenType, err = specializeChild(node.thenBranch); err != nil {
		return 0, ResolvedType{}, err
	}
	if node.elseBranch, elseType, err = specializeChild(node.elseBranch); err != nil {
		return 0, ResolvedType{}, err
	}
	if node.callee, _, err = specializeChild(node.callee); err != nil {
		return 0, ResolvedType{}, err
	}

	if len(node.items) > 0 {
		items := make([]typedNodeItem, len(node.items))
		for index, item := range node.items {
			itemID, _, err := specializeSubtreeToUnit(srcUnit, item.id, dstUnit, substitutions, types)
			if err != nil {
				return 0, ResolvedType{}, err
			}
			items[index] = typedNodeItem{id: itemID, spread: item.spread}
		}
		node.items = items
	}
	if len(node.entries) > 0 {
		entries := make([]typedNodeMapEntry, len(node.entries))
		for index, entry := range node.entries {
			keyChild, _, err := specializeChild(entry.keyExpression)
			if err != nil {
				return 0, ResolvedType{}, err
			}
			valueID, _, err := specializeSubtreeToUnit(srcUnit, entry.value, dstUnit, substitutions, types)
			if err != nil {
				return 0, ResolvedType{}, err
			}
			entries[index] = typedNodeMapEntry{key: entry.key, keySpan: entry.keySpan, keyExpression: keyChild, value: valueID}
		}
		node.entries = entries
	}
	if len(node.args) > 0 {
		args := make([]ExprID, len(node.args))
		for index, argID := range node.args {
			specializedArgID, _, err := specializeSubtreeToUnit(srcUnit, argID, dstUnit, substitutions, types)
			if err != nil {
				return 0, ResolvedType{}, err
			}
			args[index] = specializedArgID
		}
		node.args = args
	}

	if node.kind == typedExpressionList {
		var elementType ResolvedType
		for _, item := range node.items {
			itemNode, _ := dstUnit.nodePtr(item.id)
			itemType, spreadErr := specializeSpreadItemType(itemNode.resolvedType, item.spread, types)
			if spreadErr != nil {
				return 0, ResolvedType{}, spreadErr
			}
			elementType = joinStaticTypes(elementType, itemType)
		}
		if len(node.items) == 0 {
			elementType = ResolvedType{Name: typeAny}
		}
		node.resolvedType = ResolvedType{Name: typeList, Element: &elementType}
	}
	if node.kind == typedExpressionMap {
		fields := make([]TypeField, 0, len(node.entries))
		for _, entry := range node.entries {
			valueNode, _ := dstUnit.nodePtr(entry.value)
			fields = append(fields, TypeField{Name: entry.key, NameSpan: entry.keySpan, Type: valueNode.resolvedType})
		}
		node.resolvedType = ResolvedType{Fields: fields}
	}

	if node.lambdaTyping != nil {
		typing := *node.lambdaTyping
		typing.ParameterTypes = slices.Clone(typing.ParameterTypes)
		for index := range typing.ParameterTypes {
			typing.ParameterTypes[index] = substituteTypeIfNeeded(typing.ParameterTypes[index], substitutions)
		}
		if typing.ReturnType != nil {
			returnType := substituteTypeIfNeeded(*typing.ReturnType, substitutions)
			typing.ReturnType = &returnType
		}
		if typing.InferenceBody.Unit != nil && node.operand.present {
			typing.InferenceBody = typedExpressionRef{Unit: dstUnit, ID: node.operand.id}
		}
		typing.TypeScope = maps.Clone(typing.TypeScope)
		for name, analysis := range typing.TypeScope {
			analysis.Type = substituteTypeIfNeeded(analysis.Type, substitutions)
			typing.TypeScope[name] = analysis
		}
		node.lambdaTyping = &typing
	}
	if node.kind == typedExpressionLambda && node.analysisFacts.FunctionInference != nil && node.operand.present {
		inference := *node.analysisFacts.FunctionInference
		inference.TypedBody = typedExpressionRef{Unit: dstUnit, ID: node.operand.id}
		node.analysisFacts.FunctionInference = &inference
	}

	//nolint:exhaustive // 部分的なKind判定であり、その他の値は後続の共通処理で扱います。
	switch node.kind {
	case typedExpressionNot:
		if !node.operand.present {
			return 0, ResolvedType{}, errors.New("invalid generic unary expression")
		}
		node.resolvedType, err = specializeNotType(operandType, node.resolvedType, types)
		if err != nil {
			return 0, ResolvedType{}, err
		}
	case typedExpressionBinary:
		if !node.left.present || !node.right.present {
			return 0, ResolvedType{}, errors.New("invalid generic binary expression")
		}
		node.resolvedType, err = specializeBinaryType(&node, leftType, rightType, node.resolvedType, types)
		if err != nil {
			return 0, ResolvedType{}, err
		}
	case typedExpressionConditional:
		if !node.condition.present || !node.thenBranch.present || !node.elseBranch.present {
			return 0, ResolvedType{}, errors.New("if condition must be Bool")
		}
		node.resolvedType, err = specializeConditionalType(conditionType, thenType, elseType, node.resolvedType, types)
		if err != nil {
			return 0, ResolvedType{}, err
		}
	case typedExpressionIndexAccess:
		if !node.left.present || !node.right.present {
			return 0, ResolvedType{}, errors.New("invalid generic index expression")
		}
		rightNode, _ := dstUnit.nodePtr(node.right.id)
		node.resolvedType, err = specializeIndexType(leftType, rightType, rightNode.analysisFacts, node.resolvedType, types)
		if err != nil {
			return 0, ResolvedType{}, err
		}
	}

	node.flags = 0
	newID := dstUnit.addNode(node)

	return newID, node.resolvedType, nil
}

func specializeReferenceNodeType(node *typedNode, substitutions map[string]ResolvedType, types map[string]ResolvedType) (ResolvedType, error) {
	resolved := substituteTypeIfNeeded(node.resolvedType, substitutions)
	if node.genericVariable != "" {
		if baseType, exists := substitutions[node.genericVariable]; exists {
			refType, known, err := specializedReferenceType(node.text, baseType, types)
			if err != nil {
				return ResolvedType{}, err
			}
			if !known {
				return ResolvedType{}, fmt.Errorf("cannot infer generic reference %q", node.text)
			}
			resolved = refType
		}
	}

	return resolved, nil
}

func specializeSpreadItemType(itemType ResolvedType, spread bool, types map[string]ResolvedType) (ResolvedType, error) {
	if !spread {
		return itemType, nil
	}
	if itemType.Name == typeAny {
		return ResolvedType{Name: typeAny}, nil
	}
	itemElement, isList := staticListElement(itemType, types)
	if !isList {
		return ResolvedType{}, errors.New("list spread requires a List value")
	}

	return itemElement, nil
}

func specializeNotType(operandType ResolvedType, fallback ResolvedType, types map[string]ResolvedType) (ResolvedType, error) {
	if isLambdaTypeVariable(operandType) {
		return fallback, nil
	}
	if !staticTypeCompatibility(operandType, ResolvedType{Name: typeBool}, types).isAssignable() {
		return ResolvedType{}, errors.New("not expects a Bool operand")
	}

	return ResolvedType{Name: typeBool}, nil
}

func specializeBinaryType(node *typedNode, leftType, rightType, fallback ResolvedType, types map[string]ResolvedType) (ResolvedType, error) {
	if isLambdaTypeVariable(leftType) || isLambdaTypeVariable(rightType) {
		return fallback, nil
	}
	checked, err := checkStaticBinaryOperator(staticBinaryCheckRequest{
		operator:    node.operator,
		left:        leftType,
		leftKnown:   true,
		right:       rightType,
		rightKnown:  true,
		sameOperand: node.sameBinaryOperand,
		types:       types,
	})
	if err != nil {
		return ResolvedType{}, err
	}
	if !checked.known {
		return ResolvedType{}, fmt.Errorf("operator %s does not accept %s and %s", node.operator.token(), staticTypeName(leftType), staticTypeName(rightType))
	}

	return checked.resultType, nil
}

func specializeConditionalType(conditionType, thenType, elseType, fallback ResolvedType, types map[string]ResolvedType) (ResolvedType, error) {
	if !staticTypeCompatibility(conditionType, ResolvedType{Name: typeBool}, types).isAssignable() {
		if isLambdaTypeVariable(conditionType) {
			return fallback, nil
		}

		return ResolvedType{}, errors.New("if condition must be Bool")
	}

	return joinStaticTypes(thenType, elseType), nil
}

func specializeIndexType(leftType, rightType ResolvedType, rightFacts TypeAnalysisFacts, fallback ResolvedType, types map[string]ResolvedType) (ResolvedType, error) {
	if isLambdaTypeVariable(leftType) || isLambdaTypeVariable(rightType) {
		return fallback, nil
	}
	baseType, baseKnown := resolveStaticAlias(leftType, types, make(map[string]bool))
	keyType, keyKnown := resolveStaticAlias(rightType, types, make(map[string]bool))
	if !baseKnown || !keyKnown {
		return ResolvedType{}, errors.New("cannot infer generic index types")
	}
	resultType, known, indexErr := staticIndexExprTypeWithConstant(baseType, keyType, types, rightFacts.ConstantString, rightFacts.ConstantStringKnown)
	if indexErr != nil || !known {
		if indexErr != nil {
			return ResolvedType{}, indexErr
		}

		return ResolvedType{}, errors.New("cannot infer generic index result type")
	}

	return resultType, nil
}

func copySubtreeToUnit(srcUnit *typedUnit, id ExprID, dstUnit *typedUnit) ExprID {
	srcNode, ok := srcUnit.nodePtr(id)
	if !ok {
		return 0
	}
	node := *srcNode
	copyChild := func(child typedNodeChild) typedNodeChild {
		if !child.present {
			return typedNodeChild{}
		}

		return childRef(copySubtreeToUnit(srcUnit, child.id, dstUnit))
	}
	node.operand = copyChild(node.operand)
	node.left = copyChild(node.left)
	node.right = copyChild(node.right)
	node.condition = copyChild(node.condition)
	node.thenBranch = copyChild(node.thenBranch)
	node.elseBranch = copyChild(node.elseBranch)
	node.callee = copyChild(node.callee)
	if len(node.items) > 0 {
		items := make([]typedNodeItem, len(node.items))
		for index, item := range node.items {
			items[index] = typedNodeItem{id: copySubtreeToUnit(srcUnit, item.id, dstUnit), spread: item.spread}
		}
		node.items = items
	}
	if len(node.entries) > 0 {
		entries := make([]typedNodeMapEntry, len(node.entries))
		for index, entry := range node.entries {
			entries[index] = typedNodeMapEntry{
				key: entry.key, keySpan: entry.keySpan,
				keyExpression: copyChild(entry.keyExpression),
				value:         copySubtreeToUnit(srcUnit, entry.value, dstUnit),
			}
		}
		node.entries = entries
	}
	if len(node.args) > 0 {
		args := make([]ExprID, len(node.args))
		for index, argID := range node.args {
			args[index] = copySubtreeToUnit(srcUnit, argID, dstUnit)
		}
		node.args = args
	}
	node.flags = 0
	newID := dstUnit.addNode(node)
	if node.lambdaTyping != nil && node.lambdaTyping.InferenceBody.Unit != nil && node.operand.present {
		typing := *node.lambdaTyping
		typing.InferenceBody = typedExpressionRef{Unit: dstUnit, ID: node.operand.id}
		dstUnit.nodes[newID].lambdaTyping = &typing
	}

	return newID
}

func substituteTypeIfNeeded(typeExpr ResolvedType, substitutions map[string]ResolvedType) ResolvedType {
	if len(substitutions) == 0 || !containsLambdaTypeVariableType(typeExpr) {
		return typeExpr
	}

	return semtypes.Substitute(typeExpr, substitutions)
}

func specializeTypeAnalysisFacts(facts TypeAnalysisFacts, substitutions map[string]ResolvedType, types map[string]ResolvedType, skipTypedBody bool) (TypeAnalysisFacts, error) {
	if !analysisFactsHasLambdaTypeVariable(facts) {
		return facts, nil
	}
	facts = cloneTypeAnalysisFacts(facts)
	if facts.Replacement != nil {
		replacement := substituteTypeIfNeeded(*facts.Replacement, substitutions)
		facts.Replacement = &replacement
	}
	for name, fieldFacts := range facts.Fields {
		specialized, err := specializeTypeAnalysisFacts(fieldFacts, substitutions, types, false)
		if err != nil {
			return TypeAnalysisFacts{}, err
		}
		facts.Fields[name] = specialized
	}
	for index, elementFacts := range facts.Elements {
		specialized, err := specializeTypeAnalysisFacts(elementFacts, substitutions, types, false)
		if err != nil {
			return TypeAnalysisFacts{}, err
		}
		facts.Elements[index] = specialized
	}
	if facts.FunctionInference == nil {
		return facts, nil
	}
	inference := *facts.FunctionInference
	inference.Bindings = maps.Clone(inference.Bindings)
	for name, analysis := range inference.Bindings {
		analysis.Type = substituteTypeIfNeeded(analysis.Type, substitutions)
		var err error
		analysis.Facts, err = specializeTypeAnalysisFacts(analysis.Facts, substitutions, types, false)
		if err != nil {
			return TypeAnalysisFacts{}, err
		}
		inference.Bindings[name] = analysis
	}
	if !skipTypedBody && inference.TypedBody.Unit != nil {
		typedBody, _, err := specializeTypedExpressionForEval(inference.TypedBody, substitutions, types)
		if err != nil {
			return TypeAnalysisFacts{}, err
		}
		inference.TypedBody = typedBody
	}
	facts.FunctionInference = &inference

	return facts, nil
}

func specializedReferenceType(reference string, base ResolvedType, types map[string]ResolvedType) (ResolvedType, bool, error) {
	_, path, _ := strings.Cut(reference, ".")
	for path != "" {
		field, rest, _ := strings.Cut(path, ".")
		fieldType, known, exists, optional := staticField(base, field, types, make(map[string]bool))
		if !known {
			return ResolvedType{}, false, nil
		}
		if !exists {
			return ResolvedType{}, false, fmt.Errorf("field %q does not exist in the inferred type", field)
		}
		if optional {
			return ResolvedType{}, false, nil
		}
		base = fieldType
		path = rest
	}

	return base, true, nil
}
