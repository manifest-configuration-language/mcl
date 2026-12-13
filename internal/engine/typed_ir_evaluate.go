package engine

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

func (unit *typedUnit) evaluateCall(node *typedNode, context typedEvaluationContext) (RuntimeValue, error) {
	if node.builtinID == "" && !node.callee.present {
		return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("invalid function call"))
	}
	var callee RuntimeValue
	var err error
	if node.builtinID != "" {
		callee = RuntimeValue{Value: runtimeValueData{Kind: Function, Text: string(node.builtinID)}}
	} else {
		callee, err = unit.evaluate(node.callee.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}
	}
	arguments := make([]RuntimeValue, len(node.args))
	for index, argumentID := range node.args {
		arguments[index], err = unit.evaluate(argumentID, context)
		if err != nil {
			return RuntimeValue{}, err
		}
	}
	state := &EvaluationState{
		EvaluationSession: &EvaluationSession{Budget: context.budget, Allocations: context.allocations},
		Environment:       context.runtimeEnv, RuntimeFrame: context.frame, StaticTypes: context.staticTypes, Types: context.types,
		Stack:      context.stack,
		SourcePath: context.sourcePath, Module: context.module,
	}
	if callee.Rule != nil {
		ordered, _, err := functionCallRuntimeArguments(callee.Rule.Parameters(), arguments, node.argNames)
		if err != nil {
			return RuntimeValue{}, bindingDiagnostic(context.sourcePath, node.span, node.argSpans, err)
		}
		if len(ordered) != 1 {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("rule call expects exactly one argument"))
		}

		return RuntimeValue{
			Value:    runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
			Deferred: &typedContinuation{Rule: callee.Rule, Arguments: ordered},
		}, nil
	}
	if (callee.Lambda != nil || callee.Kind() == Function) && slices.ContainsFunc(arguments, runtimeValueHasDeferred) {
		return RuntimeValue{
			Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
			Deferred: &typedContinuation{Call: &runtimeCallContinuation{
				Callee: callee, Arguments: slices.Clone(arguments), Names: slices.Clone(node.argNames),
				SourcePath: context.sourcePath, Span: node.span, ArgSpans: slices.Clone(node.argSpans),
			}},
		}, nil
	}
	var calleeSpan SourceSpan
	if node.callee.present {
		if calleeNode, ok := unit.nodePtr(node.callee.id); ok {
			calleeSpan = calleeNode.span
		}
	}
	if callee.Lambda != nil {
		result, err := callRuntimeLambda(callee, arguments, node.argNames, state)
		if err != nil {
			return RuntimeValue{}, bindingDiagnostic(context.sourcePath, node.span, node.argSpans, err)
		}

		calleeReference := RuntimeValue{Value: runtimeValueData{Span: calleeSpan, SourcePath: context.sourcePath}}
		dependencies := append([]RuntimeValue{callee, calleeReference}, arguments...)

		return runtimeValueWithExpressionSources(result, context.sourcePath, node.span, dependencies...), nil
	}
	if callee.Kind() == Function {
		if callee.ModuleContext != nil {
			state.Module = callee.ModuleContext
		}
		result, err := callRuntimeStandard(callee.Value.Text, arguments, node.argNames, state)
		if err != nil {
			return RuntimeValue{}, bindingDiagnostic(context.sourcePath, node.span, node.argSpans, err)
		}

		calleeReference := RuntimeValue{Value: runtimeValueData{Span: calleeSpan, SourcePath: context.sourcePath}}
		dependencies := append([]RuntimeValue{callee, calleeReference}, arguments...)

		return runtimeValueWithExpressionSources(result, context.sourcePath, node.span, dependencies...), nil
	}

	return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, typeDiagnostic(fmt.Errorf("cannot call a %s value", kindName(callee.Kind()))))
}

func (unit *typedUnit) evaluateFor(node *typedNode, context typedEvaluationContext) (RuntimeValue, error) {
	if !node.left.present || !node.thenBranch.present {
		return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("invalid for expression"))
	}
	source, err := unit.evaluate(node.left.id, context)
	if err != nil {
		return RuntimeValue{}, err
	}
	if runtimeValueHasDeferred(source) {
		return RuntimeValue{
			Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
			Deferred: &typedContinuation{For: &typedForContinuation{
				Source: source, Unit: unit, Body: node.thenBranch.id,
				LoopName: node.loopName, Frame: context.captureRuntimeFrame(),
				SourcePath: context.sourcePath, Span: node.span,
			}},
		}, nil
	}
	items, isList := runtimeListValue(source)
	if !isList {
		return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, typeDiagnostic(fmt.Errorf("for expression expects a List, got %s", kindName(source.Kind()))))
	}
	result := RuntimeValue{Value: runtimeValueData{Kind: List, Span: node.span, SourcePath: context.sourcePath, OmitSourceSnippet: source.Metadata().OmitSourceSnippet}, List: make([]RuntimeValue, 0, len(items.List))}
	parentFrame := context.frame
	if parentFrame == nil {
		parentFrame = newRuntimeRootFrame(context.runtimeEnv)
	}
	for _, item := range items.List {
		if err := context.budget.consumeIteration(); err != nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
		}
		childContext := context
		childContext.frame = parentFrame.childBinding(node.loopName, item)
		value, err := unit.evaluate(node.thenBranch.id, childContext)
		if err != nil {
			return RuntimeValue{}, err
		}
		result.Value.OmitSourceSnippet = result.Value.OmitSourceSnippet || value.Metadata().OmitSourceSnippet
		result.List = append(result.List, value)
	}

	return result, nil
}

func runtimeValueWithExpressionSources(value RuntimeValue, sourcePath string, sourceSpan SourceSpan, dependencies ...RuntimeValue) RuntimeValue {
	result := value
	locations := slices.Clone(result.Value.SourceLocations)
	for _, dependency := range dependencies {
		result.Value.OmitSourceSnippet = result.Value.OmitSourceSnippet || dependency.Metadata().OmitSourceSnippet
		appendRuntimeValueSourceLocations(&locations, dependency)
	}
	result.Value.Span = sourceSpan
	result.Value.SourcePath = sourcePath
	result.Value.SourceLocations = locations

	return result
}

func appendRuntimeValueSourceLocations(locations *[]SourceDiagnosticLocation, value RuntimeValue) {
	metadata := value.Metadata()
	*locations = appendSourceLocations(*locations, metadata.SourceLocations, metadata.SourcePath, metadata.Span, "Expression operand")
}

func (unit *typedUnit) evaluate(id ExprID, context typedEvaluationContext) (RuntimeValue, error) {
	node, ok := unit.nodePtr(id)
	if !ok {
		return RuntimeValue{}, sourceDiagnostic(context.sourcePath, SourceSpan{}, errors.New("invalid typed arena expression ID"))
	}
	if err := context.allocations.consume(1); err != nil {
		return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
	}
	if err := context.budget.consumeStep(); err != nil {
		return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
	}
	value := RuntimeValue{Value: runtimeValueData{Span: node.span, SourcePath: context.sourcePath}}
	switch node.kind {
	case typedExpressionNull:
		value.Value.Kind = Null
	case typedExpressionBool:
		value.Value.Kind = Bool
		value.Value.Bool = node.bool
	case typedExpressionInteger:
		value.Value.Kind = Integer
		value.Value.Text = node.text
	case typedExpressionDecimal:
		value.Value.Kind = Decimal
		value.Value.Text = node.text
	case typedExpressionString:
		value.Value.Kind = String
		value.Value.Text = node.text
	case typedExpressionReference:
		root, rest, _ := strings.Cut(node.text, ".")
		resolved, exists := context.runtimeBinding(root)
		if !exists {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, fmt.Errorf("%w %q", errUndefinedName, root))
		}
		annotateRuntimeKubernetesSchema(&resolved, context.module)
		if context.stack == nil {
			context.stack = make(map[string]bool)
		}
		if context.stack[root] {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, fmt.Errorf("cyclic definition involving %q", root))
		}
		context.stack[root] = true
		defer delete(context.stack, root)
		if err := context.budget.consumeStep(); err != nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
		}
		for depth := 0; rest != ""; depth++ {
			field, remaining, found := strings.Cut(rest, ".")
			keySpan := referenceFieldSpan(node.span, node.text, rest, field, node.fieldSpans, depth)
			if !found {
				rest = ""
			} else {
				rest = remaining
			}
			resolved = runtimeNodeContents(resolved)
			optionalField := depth < len(node.nullableFields) && node.nullableFields[depth]
			if resolved.IsDeferred() {
				key := RuntimeValue{Value: runtimeValueData{Kind: String, Text: field}}
				resolved = RuntimeValue{Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath}, Deferred: &typedContinuation{Index: &typedIndexContinuation{Base: resolved, Key: key, KeySpan: keySpan, OptionalField: optionalField, SourcePath: context.sourcePath, Span: node.span}}}
				continue
			}
			if resolved.Kind() != Map {
				return RuntimeValue{}, sourceDiagnostic(context.sourcePath, keySpan, fmt.Errorf("cannot select field %q from a non-map value", field))
			}
			selected, found := resolved.MapLookup(field)
			if !found && optionalField {
				resolved = runtimeValueWithExpressionSources(RuntimeValue{Value: runtimeValueData{Kind: Null}}, context.sourcePath, node.span, resolved)
				continue
			}
			if !found {
				return RuntimeValue{}, sourceDiagnostic(context.sourcePath, keySpan, fmt.Errorf("field %q does not exist", field))
			}
			resolved = selected
		}
		value = resolved
	case typedExpressionList:
		value.Value.Kind = List
		value.List = make([]RuntimeValue, 0, len(node.items))
		for _, item := range node.items {
			resolved, err := unit.evaluate(item.id, context)
			if err != nil {
				return RuntimeValue{}, err
			}
			value.Value.OmitSourceSnippet = value.Value.OmitSourceSnippet || resolved.Metadata().OmitSourceSnippet
			if item.spread {
				var itemSpan SourceSpan
				if itemNode, ok := unit.nodePtr(item.id); ok {
					itemSpan = itemNode.span
				}
				if resolved.Kind() != List {
					return RuntimeValue{}, sourceDiagnostic(context.sourcePath, itemSpan, errors.New("list spread requires a List value"))
				}
				if err := context.allocations.consume(len(resolved.List)); err != nil {
					return RuntimeValue{}, sourceDiagnostic(context.sourcePath, itemSpan, err)
				}
				value.List = append(value.List, resolved.List...)
			} else {
				value.List = append(value.List, resolved)
			}
		}
	case typedExpressionUpdates:
		context.frame = context.captureRuntimeFrame()
		context.runtimeEnv = nil
		value.Value.Kind = List
		value.updates = &runtimeUpdates{unit: unit, node: node, scope: context}
	case typedExpressionMap:
		value.Value.Kind = Map
		value.Map = make([]RuntimeEntry, 0, len(node.entries))
		for _, entry := range node.entries {
			resolved, err := unit.evaluate(entry.value, context)
			if err != nil {
				return RuntimeValue{}, err
			}
			value.Value.OmitSourceSnippet = value.Value.OmitSourceSnippet || resolved.Metadata().OmitSourceSnippet
			result := RuntimeEntry{
				Replace: entry.replace, Key: entry.key, KeySpan: entry.keySpan, KeySourcePath: context.sourcePath, Value: resolved,
			}
			if entry.keyExpression.present {
				key, err := unit.evaluate(entry.keyExpression.id, context)
				if err != nil {
					return RuntimeValue{}, err
				}
				value.Value.OmitSourceSnippet = value.Value.OmitSourceSnippet || key.Metadata().OmitSourceSnippet
				if key.IsDeferred() {
					keyExpression := typedExpressionRef{Unit: unit, ID: entry.keyExpression.id}
					result.KeyExpression = &keyExpression
					result.KeyFrame = context.captureRuntimeFrame()
				} else if key.Kind() == String {
					result.Key = key.Value.Text
				} else {
					return RuntimeValue{}, sourceDiagnostic(context.sourcePath, entry.keySpan, typeDiagnostic(fmt.Errorf("dynamic map key must be String, got %s", kindName(key.Kind()))))
				}
			}
			value.Map = append(value.Map, result)
		}
	case typedExpressionIndexAccess:
		if !node.left.present || !node.right.present {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("invalid index access"))
		}
		base, err := unit.evaluate(node.left.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}
		if !base.IsDeferred() && skipSelection(base, node.optional, node.chain) {
			return missingSelection(base, context.sourcePath, node.span), nil
		}
		if base.IsDeferred() {
			return RuntimeValue{Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath}, Deferred: &typedContinuation{Index: &typedIndexContinuation{
				Base: base, KeySpan: unit.nodes[node.right.id].span, KeyExpression: typedExpressionRef{Unit: unit, ID: node.right.id}, Frame: context.captureRuntimeFrame(), Optional: node.optional, OptionalField: node.optionalField, Chain: node.chain, SourcePath: context.sourcePath, Span: node.span,
			}}}, nil
		}
		key, err := unit.evaluate(node.right.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}
		if runtimeValueHasDeferred(base) || runtimeValueHasDeferred(key) {
			return RuntimeValue{
				Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
				Deferred: &typedContinuation{Index: &typedIndexContinuation{
					Base: base, Key: key, KeySpan: unit.nodes[node.right.id].span, Optional: node.optional, OptionalField: node.optionalField, Chain: node.chain, SourcePath: context.sourcePath, Span: node.span,
				}},
			}, nil
		}
		indexed, err := selectValue(base, key, node.optional, node.optionalField)
		if err != nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, unit.nodes[node.right.id].span, err)
		}

		return runtimeValueWithExpressionSources(indexed, context.sourcePath, node.span, base, key), nil
	case typedExpressionNot:
		if !node.operand.present {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("invalid unary expression"))
		}
		operand, err := unit.evaluate(node.operand.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}
		if operand.IsDeferred() {
			return RuntimeValue{
				Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
				Deferred: &typedContinuation{Unary: &typedUnaryContinuation{
					Operand: operand, SourcePath: context.sourcePath, Span: node.span,
				}},
			}, nil
		}
		if operand.Kind() != Bool {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, typeDiagnostic(fmt.Errorf("not expects Bool, got %s", kindName(operand.Kind()))))
		}

		result := RuntimeValue{Value: runtimeValueData{Kind: Bool, Bool: !operand.BoolValue()}}

		return runtimeValueWithExpressionSources(result, context.sourcePath, node.span, operand), nil
	case typedExpressionMatch:
		subject, err := unit.evaluate(node.condition.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}
		if subject.IsDeferred() {
			return RuntimeValue{Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath}, Deferred: &typedContinuation{Conditional: &typedConditionalContinuation{Condition: subject, Frame: context.captureRuntimeFrame(), Match: typedExpressionRef{Unit: unit, ID: id}}}}, nil
		}
		arm, err := matchBranch(node, subject)
		if err != nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
		}
		result, err := unit.evaluate(arm, context)
		if err != nil {
			return RuntimeValue{}, err
		}
		return runtimeValueWithExpressionSources(result, context.sourcePath, node.span, subject, result), nil
	case typedExpressionConditional:
		if !node.condition.present || !node.thenBranch.present || !node.elseBranch.present {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("invalid conditional expression"))
		}
		condition, err := unit.evaluate(node.condition.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}
		if condition.IsDeferred() {
			return RuntimeValue{
				Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
				Deferred: &typedContinuation{Conditional: &typedConditionalContinuation{
					Condition: condition, ThenBranch: typedExpressionRef{Unit: unit, ID: node.thenBranch.id},
					ElseBranch: typedExpressionRef{Unit: unit, ID: node.elseBranch.id}, Frame: context.captureRuntimeFrame(),
				}},
			}, nil
		}
		if condition.Kind() != Bool {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, typeDiagnostic(fmt.Errorf("if condition must be Bool, got %s", kindName(condition.Kind()))))
		}
		if condition.BoolValue() {
			branch, err := unit.evaluate(node.thenBranch.id, context)
			if err != nil {
				return RuntimeValue{}, err
			}

			return runtimeValueWithExpressionSources(branch, context.sourcePath, node.span, condition, branch), nil
		}

		branch, err := unit.evaluate(node.elseBranch.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}

		return runtimeValueWithExpressionSources(branch, context.sourcePath, node.span, condition, branch), nil
	case typedExpressionBinary:
		return unit.evaluateBinary(node, context)
	case typedExpressionLambda:
		if !node.operand.present || node.lambdaTyping == nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("invalid Lambda expression"))
		}
		scope, frame := context.captureLambdaScope()
		body := typedExpressionRef{Unit: unit, ID: node.operand.id}
		typing := *node.lambdaTyping
		if typing.InferenceBody.Unit != nil {
			typing.InferenceBody = body
		}

		return RuntimeValue{
			Value: runtimeValueData{Kind: Lambda, Span: node.span, SourcePath: context.sourcePath},
			Lambda: &typedLambda{
				Parameters: slices.Clone(node.parameters), ParameterSpans: slices.Clone(node.paramSpans),
				Body: body, Scope: scope, Frame: frame, ScopeSpan: node.span,
				Typing: &typing, ModuleContext: context.module,
			},
		}, nil
	case typedExpressionCall:
		return unit.evaluateCall(node, context)
	case typedExpressionDeferredReference:
		if len(node.args) == 0 || len(node.args) > 2 {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("ref expects a Node and an optional child Node"))
		}
		value := RuntimeValue{
			Value:    runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
			Deferred: &typedContinuation{Reference: &runtimeReference{Path: slices.Clone(node.paths)}},
		}
		for index, argumentID := range node.args {
			target, err := unit.evaluate(argumentID, context)
			if err != nil {
				return RuntimeValue{}, err
			}
			if target.Kind() != Node || target.NodeIdentity() == nil {
				return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, typeDiagnostic(fmt.Errorf("ref argument %d must be a Node", index+1)))
			}
			value.Deferred.Reference.Targets = append(value.Deferred.Reference.Targets, target.NodeIdentity())
		}

		return value, nil
	case typedExpressionNode:
		if !node.operand.present {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("invalid Node expression"))
		}
		body, err := unit.evaluate(node.operand.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}
		if body.Kind() != Map && body.Kind() != List && body.Kind() != AdapterBundle {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, typeDiagnostic(fmt.Errorf("node expects a Map or List, got %s", kindName(body.Kind()))))
		}

		return RuntimeValue{
			Value: runtimeValueData{Kind: Node, Resource: node.text, Span: node.span, SourcePath: context.sourcePath, OmitSourceSnippet: body.Metadata().OmitSourceSnippet, NodeID: newNodeIdentity(context.sourcePath, node.span)},
			Base:  &body,
		}, nil
	case typedExpressionFor:
		return unit.evaluateFor(node, context)
	case typedExpressionOverlay:
		if !node.left.present || !node.right.present {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("invalid with expression"))
		}
		base, err := unit.evaluate(node.left.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}
		patch, err := unit.evaluate(node.right.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}
		if runtimeValueHasDeferred(base) || runtimeValueHasDeferred(patch) {
			return RuntimeValue{
				Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
				Deferred: &typedContinuation{Overlay: &typedOverlayContinuation{
					Base: base, Patch: patch, SourcePath: context.sourcePath, Span: node.span,
				}},
			}, nil
		}
		merged, err := mergeWithPolicy(base, patch, false, context.budget)
		if err != nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
		}
		if err := context.allocations.chargeValueGraph(merged); err != nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
		}

		return merged, nil
	case typedExpressionRemoval:
		if !node.operand.present {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, errors.New("invalid without expression"))
		}
		value, err := unit.evaluate(node.operand.id, context)
		if err != nil {
			return RuntimeValue{}, err
		}
		if runtimeValueHasDeferred(value) {
			return RuntimeValue{
				Value: runtimeValueData{Kind: Null, Span: node.span, SourcePath: context.sourcePath},
				Deferred: &typedContinuation{Removal: &typedRemovalContinuation{
					Value: value, Paths: slices.Clone(node.removalPaths), SourcePath: context.sourcePath, Span: node.span,
				}},
			}, nil
		}
		for _, path := range node.removalPaths {
			value, err = removeRuntimePath(value, path)
			if err != nil {
				return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
			}
		}
		if err := validateRuntimeInheritedConstraints(value); err != nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
		}
		if err := context.allocations.chargeValueGraph(value); err != nil {
			return RuntimeValue{}, sourceDiagnostic(context.sourcePath, node.span, err)
		}

		return value, nil
	}

	return value, nil
}
