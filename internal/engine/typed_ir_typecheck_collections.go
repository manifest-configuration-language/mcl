package engine

import (
	"slices"

	semtypes "github.com/manifest-configuration-language/mcl/internal/types"
)

func typePrimitiveListExpression(unit *typedUnit, expression Expr, inferred ResolvedType, contexts ...typedEvaluationContext) (typedNode, bool) {
	context := typedContext(contexts)
	if _, ok := expression.(*EmptyListExpr); ok {
		if _, isList := staticListElement(inferred, context.types); !isList {
			return typedNode{}, false
		}

		return typedNode{kind: typedExpressionList, span: expression.ExprSpan(), resolvedType: inferred}, true
	}
	node, ok := expression.(*ListExpr)
	if !ok {
		return typedNode{}, false
	}
	elementType, isList := staticListElement(inferred, context.types)
	if !isList {
		return typedNode{}, false
	}
	typed := typedNode{kind: typedExpressionList, span: node.Span, items: make([]typedNodeItem, 0, len(node.Items))}
	for _, item := range node.Items {
		index := len(typed.items)
		if index < len(node.Spreads) && node.Spreads[index] {
			listType := ResolvedType{Name: typeList, Element: &elementType}
			itemType, known, err := context.inferType(item)
			if err != nil {
				return typedNode{}, false
			}
			if known && itemType.Name != typeAny {
				itemElement, isList := staticListElement(itemType, context.types)
				if !isList {
					return typedNode{}, false
				}
				if staticTypeCompatibility(itemElement, elementType, context.types).isDefinitelyIncompatible() {
					itemID, ok := typeExpressionToUnit(unit, item, itemType, context)
					if !ok {
						return typedNode{}, false
					}
					typed.items = append(typed.items, typedNodeItem{id: itemID, spread: true})

					continue
				}
			}
			itemID, ok := typeExpressionWithInferredExpected(unit, item, listType, context)
			if !ok {
				return typedNode{}, false
			}
			typed.items = append(typed.items, typedNodeItem{id: itemID, spread: true})

			continue
		}
		itemType, known, err := context.inferType(item)
		if err != nil {
			return typedNode{}, false
		}
		if !known {
			itemID, ok := typeExpressionWithInferredExpected(unit, item, elementType, context)
			if !ok {
				return typedNode{}, false
			}
			typed.items = append(typed.items, typedNodeItem{id: itemID})

			continue
		}
		if !typedExpressionAssignable(item, itemType, elementType, context) {
			return typedNode{}, false
		}
		itemID, ok := typeExpressionWithExpectedCollections(unit, item, itemType, elementType, context)
		if !ok {
			return typedNode{}, false
		}
		typed.items = append(typed.items, typedNodeItem{id: itemID})
	}

	return typed, true
}

func typePrimitiveMapExpression(unit *typedUnit, expression Expr, inferred ResolvedType, contexts ...typedEvaluationContext) (typedNode, bool) {
	context := typedContext(contexts)
	node, ok := expression.(*MapExpr)
	if !ok {
		if _, empty := expression.(*EmptyMapExpr); empty && isStaticMapType(inferred, context.types) {
			return typedNode{kind: typedExpressionMap, span: expression.ExprSpan()}, true
		}

		return typedNode{}, false
	}
	if len(node.Updates) > 0 {
		return typeUpdates(unit, node, context)
	}
	if !isStaticMapType(inferred, context.types) {
		return typedNode{}, false
	}
	typed := typedNode{kind: typedExpressionMap, span: node.Span, entries: make([]typedNodeMapEntry, 0, len(node.Entries))}
	seen := make(map[string]struct{}, len(node.Entries))
	var dynamicValueType *ResolvedType
	for _, entry := range node.Entries {
		key := entry.Key
		var keyExpression typedNodeChild
		if entry.KeyExpr != nil {
			keyType, known, err := context.inferType(entry.KeyExpr)
			if err != nil || !known || !staticIndexKeyIs(keyType, typeString, context.types) {
				return typedNode{}, false
			}
			keyID, ok := typeExpressionToUnit(unit, entry.KeyExpr, keyType, context)
			if !ok {
				return typedNode{}, false
			}
			keyExpression = childRef(keyID)
		} else if _, exists := seen[key]; exists {
			return typedNode{}, false
		} else {
			seen[key] = struct{}{}
		}
		fieldType, exists := staticMapValueType(inferred, key, !keyExpression.present, context.types)
		if !exists {
			return typedNode{}, false
		}
		valueType, known, err := context.inferType(entry.Value)
		if err != nil {
			return typedNode{}, false
		}
		if !known {
			if keyExpression.present {
				if dynamicValueType != nil && !semtypes.Equal(*dynamicValueType, fieldType) {
					return typedNode{}, false
				}
				if dynamicValueType == nil {
					dynamicValueType = new(fieldType)
				}
			}
			valueID, ok := typeExpressionWithInferredExpected(unit, entry.Value, fieldType, context)
			if !ok {
				return typedNode{}, false
			}
			typed.entries = append(typed.entries, typedNodeMapEntry{replace: entry.Replace, key: key, keySpan: entry.KeySpan, keyExpression: keyExpression, value: valueID})

			continue
		}
		if keyExpression.present {
			if dynamicValueType != nil && !semtypes.Equal(*dynamicValueType, valueType) {
				return typedNode{}, false
			}
			if dynamicValueType == nil {
				dynamicValueType = new(valueType)
			}
		}
		if !typedExpressionAssignable(entry.Value, valueType, fieldType, context) {
			return typedNode{}, false
		}
		valueID, ok := typeExpressionWithExpectedCollections(unit, entry.Value, valueType, fieldType, context)
		if !ok {
			return typedNode{}, false
		}
		typed.entries = append(typed.entries, typedNodeMapEntry{replace: entry.Replace, key: key, keySpan: entry.KeySpan, keyExpression: keyExpression, value: valueID})
	}

	return typed, true
}

func typeExpressionWithInferredExpected(unit *typedUnit, expression Expr, expected ResolvedType, context typedEvaluationContext) (ExprID, bool) {
	inferred, known, err := inferStaticExprTypeWithExpected(expression, expected, context.staticTypes, context.types)
	if err != nil || !known {
		return 0, false
	}
	actual, actualKnown, err := context.inferType(expression)
	if err != nil {
		return 0, false
	}
	if actualKnown && actual.Name != typeAny && !typedExpressionAssignable(expression, actual, expected, context) {
		return 0, false
	}

	return typeExpressionToUnit(unit, expression, inferred, context)
}

func typeExpressionWithExpectedCollections(unit *typedUnit, expression Expr, actual, expected ResolvedType, context typedEvaluationContext) (ExprID, bool) {
	inferred, known, err := inferStaticExprTypeWithExpected(expression, expected, context.staticTypes, context.types)
	if err != nil || !known || !typedExpressionAssignable(expression, actual, expected, context) {
		return 0, false
	}

	return typeExpressionToUnit(unit, expression, inferred, context)
}

func typedExpressionAssignable(expression Expr, actual, expected ResolvedType, context typedEvaluationContext) bool {
	compatibility := staticTypeCompatibility(actual, expected, context.types)
	if compatibility.isAssignable() {
		return true
	}
	if compatibility == typeCompatibilityUnknown && actual.Name != typeAny && staticTypeContainsAny(expected) {
		return true
	}
	if containsEmptyCollectionLiteral(expression) {
		return staticExpressionAssignableWithEmptyCollections(expression, actual, expected, context)
	}
	switch expression.(type) {
	case *ListExpr, *MapExpr, *NodeExpr, *ConditionalExpr:
		return true
	case *ReferenceExpr:
		return !compatibility.isDefinitelyIncompatible()
	default:
		return compatibility.isAssignable()
	}
}

func staticExpressionAssignableWithEmptyCollections(expression Expr, actual, expected ResolvedType, context typedEvaluationContext) bool {
	if staticTypeCompatibility(actual, expected, context.types).isAssignable() {
		return true
	}
	if !containsEmptyCollectionLiteral(expression) {
		return false
	}

	switch node := expression.(type) {
	case *EmptyListExpr:
		_, isList := staticListElement(expected, context.types)

		return isList
	case *EmptyMapExpr:
		return isStaticMapType(expected, context.types)
	case *ListExpr:
		elementType, isList := staticListElement(expected, context.types)
		if !isList {
			return false
		}
		for _, item := range node.Items {
			itemType, known, err := context.inferType(item)
			if err != nil || !known || !staticExpressionAssignableWithEmptyCollections(item, itemType, elementType, context) {
				return false
			}
		}

		return true
	case *MapExpr:
		if !isStaticMapType(expected, context.types) {
			return false
		}
		for _, entry := range node.Entries {
			valueType, exists := staticMapValueType(expected, entry.Key, entry.KeyExpr == nil, context.types)
			if !exists {
				return false
			}
			actualValueType, known, err := context.inferType(entry.Value)
			if err != nil || !known || !staticExpressionAssignableWithEmptyCollections(entry.Value, actualValueType, valueType, context) {
				return false
			}
		}
		resolvedExpected, known := resolveStaticAlias(expected, context.types, make(map[string]bool))
		if !known || resolvedExpected.Name == typeMap || resolvedExpected.OpenRecord {
			return true
		}
		for _, field := range resolvedExpected.Fields {
			if field.Optional {
				continue
			}
			found := false
			for _, entry := range node.Entries {
				if entry.KeyExpr == nil && entry.Key == field.Name {
					found = true

					break
				}
			}
			if !found {
				return false
			}
		}

		return true
	case *ConditionalExpr:
		return staticExpressionAssignableWithEmptyCollections(node.Then, actual, expected, context) && staticExpressionAssignableWithEmptyCollections(node.Else, actual, expected, context)
	default:
		return staticTypeCompatibility(actual, expected, context.types).isAssignable()
	}
}

func containsEmptyCollectionLiteral(expression Expr) bool {
	switch node := expression.(type) {
	case *EmptyListExpr, *EmptyMapExpr:
		return true
	case *ListExpr:
		return slices.ContainsFunc(node.Items, containsEmptyCollectionLiteral)
	case *MapExpr:
		for _, entry := range node.Entries {
			if containsEmptyCollectionLiteral(entry.Value) {
				return true
			}
		}
	case *ConditionalExpr:
		return containsEmptyCollectionLiteral(node.Then) || containsEmptyCollectionLiteral(node.Else)
	case *NodeExpr:
		return containsEmptyCollectionLiteral(node.Body)
	}

	return false
}

func isStaticMapType(typeExpr ResolvedType, types map[string]ResolvedType) bool {
	resolved, known := resolveStaticAlias(typeExpr, types, make(map[string]bool))
	if !known {
		return false
	}
	if resolved.Name == typeNode && len(resolved.Arguments) == 1 {
		return isStaticMapType(resolved.Arguments[0], types)
	}

	return resolved.Name == typeMap || resolved.Fields != nil || resolved.OpenRecord
}

func staticMapValueType(typeExpr ResolvedType, key string, hasConstantKey bool, types map[string]ResolvedType) (ResolvedType, bool) {
	resolved, known := resolveStaticAlias(typeExpr, types, make(map[string]bool))
	if !known {
		return ResolvedType{}, false
	}
	if resolved.Name == typeNode && len(resolved.Arguments) == 1 {
		return staticMapValueType(resolved.Arguments[0], key, hasConstantKey, types)
	}
	if resolved.Fields != nil || resolved.OpenRecord {
		if hasConstantKey {
			for _, field := range resolved.Fields {
				if field.Name == key {
					return field.Type, true
				}
			}
		}
		if resolved.Element != nil {
			return *resolved.Element, true
		}
		if resolved.AdditionalProperties != nil {
			return *resolved.AdditionalProperties, true
		}

		return ResolvedType{}, false
	}
	if resolved.Name == typeMap && resolved.Element != nil {
		return *resolved.Element, true
	}

	return ResolvedType{}, false
}

func typeRuntimeIndexAccess(unit *typedUnit, expression Expr, inferred ResolvedType, context typedEvaluationContext) (typedNode, bool) {
	node, ok := expression.(*IndexExpr)
	if !ok {
		return typedNode{}, false
	}
	baseType, baseKnown, err := context.inferType(node.Base)
	if err != nil || !baseKnown {
		return typedNode{}, false
	}
	keyType, keyKnown, err := context.inferType(node.Key)
	if err != nil || !keyKnown {
		return typedNode{}, false
	}
	resolvedBaseType, baseResolvable := resolveStaticAlias(baseType, context.types, make(map[string]bool))
	resolvedKeyType, keyResolvable := resolveStaticAlias(keyType, context.types, make(map[string]bool))
	if !baseResolvable || !keyResolvable {
		return typedNode{}, false
	}
	keyAnalysis, keyAnalysisKnown, err := context.inferAnalysis(node.Key)
	if err != nil {
		return typedNode{}, false
	}
	indexType, indexKnown, err := selectionType(resolvedBaseType, resolvedKeyType, context.types, keyAnalysis.Facts.ConstantString, keyAnalysisKnown && keyAnalysis.Facts.ConstantStringKnown, node.Optional, hasOptionalSelector(node.Base))
	if err != nil || !indexKnown {
		return typedNode{}, false
	}
	if !staticTypeCompatibility(indexType, inferred, context.types).isAssignable() {
		return typedNode{}, false
	}
	baseID, ok := typeExpressionToUnit(unit, node.Base, baseType, context)
	if !ok {
		return typedNode{}, false
	}
	keyID, ok := typeExpressionToUnit(unit, node.Key, keyType, context)
	if !ok {
		return typedNode{}, false
	}

	optionalField := false
	if keyAnalysisKnown && keyAnalysis.Facts.ConstantStringKnown {
		_, _, _, optionalField = staticField(resolvedBaseType, keyAnalysis.Facts.ConstantString, context.types, make(map[string]bool))
	}
	return typedNode{kind: typedExpressionIndexAccess, span: node.Span, left: childRef(baseID), right: childRef(keyID), optional: node.Optional, optionalField: optionalField, chain: hasOptionalSelector(node.Base)}, true
}

func typeBooleanSubexpression(unit *typedUnit, expression Expr, contexts ...typedEvaluationContext) (ExprID, bool) {
	context := typedContext(contexts)
	inferred, known, err := context.inferType(expression)
	if err != nil || !known {
		return 0, false
	}
	if !staticTypeCompatibility(inferred, ResolvedType{Name: typeBool}, context.types).isAssignable() {
		return 0, false
	}

	return typeExpressionToUnit(unit, expression, inferred, context)
}

func typedContext(contexts []typedEvaluationContext) typedEvaluationContext {
	if len(contexts) == 0 {
		return typedEvaluationContext{}
	}

	return contexts[0]
}

func typedScalarTypeFromTypeExpr(typeExpr ResolvedType) (typedScalarType, bool) {
	if len(typeExpr.TypeParameters) != 0 || len(typeExpr.Arguments) != 0 || typeExpr.SchemaPath != "" || typeExpr.Element != nil || len(typeExpr.Options) != 0 || len(typeExpr.Fields) != 0 || typeExpr.OpenRecord || typeExpr.AdditionalProperties != nil || typeExpr.Optional || len(typeExpr.Parameters) != 0 || typeExpr.ReturnType != nil {
		return typedScalarType{}, false
	}
	var kind typedScalarKind
	switch typeExpr.Name {
	case typeNull:
		kind = typedScalarNull
	case typeBool:
		kind = typedScalarBool
	case typeInt:
		kind = typedScalarInt
	case typeDecimal:
		kind = typedScalarDecimal
	case typeString:
		kind = typedScalarString
	default:
		return typedScalarType{}, false
	}
	if kind != typedScalarString && (typeExpr.StringLiteral != "" || typeExpr.StringLiteralKnown) {
		return typedScalarType{}, false
	}

	return typedScalarType{kind: kind, constantString: typeExpr.StringLiteral, constantStringKnown: typeExpr.StringLiteralKnown}, true
}
