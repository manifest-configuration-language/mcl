package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

type activeReference struct {
	node *NodeIdentity
	path string
}

func resolveRuntimeBundle(bundle *RuntimeBundle, state *EvaluationState) error {
	if bundle == nil || state == nil {
		return errors.New("runtime Bundle and evaluation state are required")
	}
	state.ensureSession()
	nodes, err := indexRuntimeBundleNodes(bundle, state)
	if err != nil {
		return err
	}
	state.NodeIndex = nodes
	index := newRuntimeBundleIndex(bundle)
	if state.ActiveReferences == nil {
		state.ActiveReferences = make(map[activeReference]bool)
	}
	if state.ActiveRules == nil {
		state.ActiveRules = make(map[*runtimeRuleIdentity]bool)
	}
	keyStates := make(map[*RuntimeValue][]uint8)
	var resolve func(*RuntimeValue) error
	var resolveOccurrence func(*RuntimeValue, *runtimeOrderNode) error
	var resolveKeys func(*RuntimeValue) error
	resolve = func(value *RuntimeValue) error {
		return resolveOccurrence(value, nil)
	}
	resolveKeys = func(value *RuntimeValue) error {
		if value == nil || value.Kind() != Map {
			return nil
		}
		states := keyStates[value]
		if len(states) != len(value.Map) {
			states = make([]uint8, len(value.Map))
			keyStates[value] = states
		}
		keys := make(map[string]int, len(value.Map))
		for index := range value.Map {
			entry := &value.Map[index]
			if err := state.Budget.consumeStep(); err != nil {
				return sourceDiagnostic(entry.KeySourcePath, entry.KeySpan, err)
			}
			if entry.KeyExpression != nil && states[index] != 2 {
				states[index] = 1
				key, err := evaluateTypedExpressionReference(*entry.KeyExpression, state, entry.KeyFrame)
				if err != nil {
					states[index] = 0

					return sourceDiagnostic(entry.KeySourcePath, entry.KeySpan, fmt.Errorf("resolve dynamic map key: %w", err))
				}
				if err := resolve(&key); err != nil {
					states[index] = 0

					return sourceDiagnostic(entry.KeySourcePath, entry.KeySpan, fmt.Errorf("resolve dynamic map key: %w", err))
				}
				if key.Kind() != String {
					states[index] = 0

					return sourceDiagnostic(entry.KeySourcePath, entry.KeySpan, typeDiagnostic(fmt.Errorf("dynamic map key must be String, got %s", kindName(key.Kind()))))
				}
				entry.Key = key.Value.Text
				entry.KeyExpression = nil
				entry.KeyFrame = nil
				states[index] = 2
			}
			if states[index] == 1 {
				continue
			}
			if previous, found := keys[entry.Key]; found {
				first := value.Map[previous]
				related := []SourceDiagnosticLocation{{Path: first.KeySourcePath, Span: first.KeySpan, Message: "First key here"}}
				return sourceDiagnosticWithRelated(entry.KeySourcePath, entry.KeySpan, fmt.Errorf("duplicate key %q after dynamic key evaluation", entry.Key), related)
			}
			keys[entry.Key] = index
		}

		return nil
	}
	resolveOccurrence = func(value *RuntimeValue, occurrence *runtimeOrderNode) error {
		if value == nil {
			return nil
		}
		// A deferred function result must satisfy its declared type before any
		// consumer observes it. Resolution can replace the entire value, so keep
		// the boundary's provenance independent of the continuation's result.
		if value.pendingBoundary {
			value.pendingBoundary = false
			boundary := *value
			if err := resolveOccurrence(value, occurrence); err != nil {
				return err
			}
			inheritRuntimeTypeProvenance(value, boundary, *value)
			if err := validateRuntimeInheritedConstraints(*value); err != nil {
				return fmt.Errorf("return value: %w", err)
			}
			return nil
		}
		if err := state.Budget.consumeStep(); err != nil {
			path, span := value.Source()

			return sourceDiagnostic(path, span, err)
		}
		if value.Deferred != nil {
			var resolved RuntimeValue
			if value.Deferred.Reference != nil {
				resolvedReference, err := resolveRuntimeNodeReference(value.Deferred.Reference, state, resolve, resolveKeys)
				if err != nil {
					path, span := value.Source()
					related := unresolvedRuntimeNodeLocations(value.Deferred.Reference)
					*value = RuntimeValue{}

					return sourceDiagnosticWithCode(path, span, "E401", err, related)
				}
				resolved = resolvedReference
			} else if value.Deferred.Rule != nil {
				arguments := slices.Clone(value.Deferred.Arguments)
				for index := range arguments {
					if err := resolve(&arguments[index]); err != nil {
						return err
					}
				}
				if len(arguments) != 1 {
					return errors.New("rule call expects exactly one argument")
				}
				failures, err := invokeRuntimeRule(*value.Deferred.Rule, arguments[0], state, resolve)
				if err != nil {
					return err
				}
				resolved = RuntimeValue{Value: value.Metadata(), RuleResult: &runtimeRuleResult{Failures: failures}}
			} else if value.Deferred.Binary != nil {
				var err error
				resolved, err = resolveTypedBinaryContinuation(value.Deferred.Binary, state, resolve)
				if err != nil {
					return sourceDiagnostic(value.Value.SourcePath, value.Value.Span, err)
				}
			} else if value.Deferred.Conditional != nil {
				var err error
				resolved, err = resolveTypedConditionalContinuation(value.Deferred.Conditional, state, resolve)
				if err != nil {
					return sourceDiagnostic(value.Value.SourcePath, value.Value.Span, err)
				}
			} else if value.Deferred.ListOperation != nil {
				var err error
				resolved, err = resolveRuntimeListOperationContinuation(value.Deferred.ListOperation, state, resolve)
				if err != nil {
					return sourceDiagnostic(value.Value.SourcePath, value.Value.Span, err)
				}
			} else if value.Deferred.Call != nil {
				var err error
				resolved, err = resolveRuntimeCallContinuation(value.Deferred.Call, state, resolve)
				if err != nil {
					return sourceDiagnostic(value.Value.SourcePath, value.Value.Span, err)
				}
			} else if value.Deferred.Unary != nil {
				var err error
				resolved, err = resolveTypedUnaryContinuation(value.Deferred.Unary, resolve)
				if err != nil {
					return sourceDiagnostic(value.Value.SourcePath, value.Value.Span, err)
				}
			} else if value.Deferred.Index != nil {
				var err error
				resolved, err = resolveTypedIndexContinuation(value.Deferred.Index, state, resolve)
				if err != nil {
					return sourceDiagnostic(value.Value.SourcePath, value.Value.Span, err)
				}
			} else if value.Deferred.For != nil {
				var err error
				resolved, err = resolveTypedForContinuation(value.Deferred.For, state, resolve)
				if err != nil {
					return sourceDiagnostic(value.Value.SourcePath, value.Value.Span, err)
				}
			} else if value.Deferred.Overlay != nil {
				var err error
				resolved, err = resolveTypedOverlayContinuation(value.Deferred.Overlay, state, resolve)
				if err != nil {
					return sourceDiagnostic(value.Value.SourcePath, value.Value.Span, err)
				}
			} else if value.Deferred.Removal != nil {
				var err error
				resolved, err = resolveTypedRemovalContinuation(value.Deferred.Removal, state, resolve)
				if err != nil {
					return sourceDiagnostic(value.Value.SourcePath, value.Value.Span, err)
				}
			} else {
				var err error
				resolved, err = evaluateTypedContinuation(value.Deferred, state)
				if err != nil {
					path, span := value.Source()

					return sourceDiagnostic(path, span, err)
				}
			}
			*value = resolved
			if occurrence != nil {
				if err := index.replace(occurrence, state); err != nil {
					return err
				}
			}
		}
		//nolint:exhaustive // 部分的なKind判定であり、その他の値は後続の共通処理で扱います。
		switch value.Kind() {
		case Node:
			if value.NodeIdentity() == nil || value.Base == nil {
				return errors.New("invalid Node value")
			}
			if occurrence != nil && len(occurrence.children) > 0 {
				return resolveOccurrence(value.Base, occurrence.children[0])
			}

			return resolve(value.Base)
		case List, AdapterBundle:
			for index := range value.List {
				var childOccurrence *runtimeOrderNode
				if occurrence != nil && index < len(occurrence.children) {
					childOccurrence = occurrence.children[index]
				}
				if err := resolveOccurrence(&value.List[index], childOccurrence); err != nil {
					return fmt.Errorf("item %d: %w", index, err)
				}
			}
		case Map:
			if err := resolveKeys(value); err != nil {
				return err
			}
			for index := range value.Map {
				var childOccurrence *runtimeOrderNode
				if occurrence != nil && index < len(occurrence.children) {
					childOccurrence = occurrence.children[index]
				}
				if err := resolveOccurrence(&value.Map[index].Value, childOccurrence); err != nil {
					return fmt.Errorf("field %q: %w", value.Map[index].Key, err)
				}
			}
		}

		return nil
	}
	hasExpandedEach := false
	for artifactIndex := range bundle.Artifacts {
		if err := resolveOccurrence(&bundle.Artifacts[artifactIndex].Value, index.roots[artifactIndex]); err != nil {
			return fmt.Errorf("emitted value %d: %w", artifactIndex+1, err)
		}
		if bundle.Artifacts[artifactIndex].expandEach {
			hasExpandedEach = true
			continue
		}
		if err := rejectRuntimeRuleValues(bundle.Artifacts[artifactIndex].Value); err != nil {
			return fmt.Errorf("emitted value %d: %w", artifactIndex+1, err)
		}
		if _, err := runtimeValueToYAMLNode(bundle.Artifacts[artifactIndex].Value); err != nil {
			return fmt.Errorf("emitted value %d: %w", artifactIndex+1, err)
		}
	}
	if hasExpandedEach {
		expanded := RuntimeBundle{}
		for artifactIndex := range bundle.Artifacts {
			artifact := bundle.Artifacts[artifactIndex]
			if !artifact.expandEach {
				expanded.Artifacts = append(expanded.Artifacts, artifact)
				continue
			}
			if artifact.Value.Kind() != List && artifact.Value.Kind() != AdapterBundle {
				return sourceDiagnostic(artifact.sourcePath, artifact.sourceSpan, errors.New("emit each expects a List"))
			}
			start := len(expanded.Artifacts)
			for _, item := range artifact.Value.List {
				if err := appendRuntimeBundleValue(&expanded, item); err != nil {
					return sourceDiagnostic(artifact.sourcePath, artifact.sourceSpan, err)
				}
			}
			for expandedIndex := start; expandedIndex < len(expanded.Artifacts); expandedIndex++ {
				if err := resolve(&expanded.Artifacts[expandedIndex].Value); err != nil {
					return fmt.Errorf("emitted value %d: %w", expandedIndex+1, err)
				}
				if err := rejectRuntimeRuleValues(expanded.Artifacts[expandedIndex].Value); err != nil {
					return fmt.Errorf("emitted value %d: %w", expandedIndex+1, err)
				}
				if _, err := runtimeValueToYAMLNode(expanded.Artifacts[expandedIndex].Value); err != nil {
					return fmt.Errorf("emitted value %d: %w", expandedIndex+1, err)
				}
			}
		}
		bundle.Artifacts = expanded.Artifacts
	}
	for index := range bundle.PendingChecks {
		check := &bundle.PendingChecks[index]
		if err := resolve(&check.Value); err != nil {
			return fmt.Errorf("%s: %w", check.Message, err)
		}
		if err := checkRuntimeType(check.Value, check.Annotation, check.Types, make(map[string]bool), state.moduleAnalysis()); err != nil {
			return fmt.Errorf("%s: %w", check.Message, err)
		}
	}
	kubernetesVersion := ""
	if state.Module != nil {
		kubernetesVersion = state.Module.KubernetesVersion
	}
	for index := range bundle.Artifacts {
		annotateBuiltinSchemaProvenanceRuntime(&bundle.Artifacts[index].Value, kubernetesVersion)
	}
	var validationContext context.Context
	if state.Module != nil {
		validationContext = state.Module.Context
	}
	if validationContext == nil {
		validationContext = context.Background()
	}
	var catalog map[customResourceDefinitionKey]crdVersionSchema
	if state.Module != nil {
		catalog = state.Module.CRDSchemas
	}
	customSchemas, err := validateRuntimeBundleCustomResourcesWithCatalog(validationContext, bundle.Artifacts, catalog)
	if err != nil {
		return err
	}
	if state.Module != nil {
		state.Module.CRDSchemas = customSchemas
	}
	for _, validation := range bundle.PendingValidations {
		if validation.Output {
			if err := state.Allocations.consume(len(bundle.Artifacts) + 1); err != nil {
				return sourceDiagnostic(validation.SourcePath, validation.Span, err)
			}
			values := make([]RuntimeValue, len(bundle.Artifacts))
			for index := range bundle.Artifacts {
				values[index] = bundle.Artifacts[index].Value
				values[index].Value.setLifecycleMetadata(nil)
			}
			validation.Value = RuntimeValue{Value: runtimeValueData{Kind: List, SourcePath: validation.SourcePath, Span: validation.Span}, List: values}
		} else if err := resolve(&validation.Value); err != nil {
			return fmt.Errorf("line %d: %w", validation.Line, err)
		}
		if validation.Each {
			if validation.QueryType == nil && validation.QuerySchema == nil && validation.QueryWhere == nil {
				return fmt.Errorf("line %d: descendants query is missing its type or selector", validation.Line)
			}
			if validation.QueryType != nil {
				if err := validateTypeExpr(*validation.QueryType, validation.Types, make(map[string]bool)); err != nil {
					return fmt.Errorf("line %d: descendants query: %w", validation.Line, err)
				}
			}
			if validation.QuerySchema != nil {
				if err := validateTypeExpr(*validation.QuerySchema, validation.Types, make(map[string]bool)); err != nil {
					return fmt.Errorf("line %d: descendants schema query: %w", validation.Line, err)
				}
			}
			if !validation.MinMatchesSet && (validation.Each || validation.QuerySchema != nil) {
				validation.MinMatches = 1
			}
			matches := 0
			for _, candidate := range runtimeBundleDescendants(*bundle) {
				if err := state.Budget.consumeIteration(); err != nil {
					path, span := validation.Value.Source()

					return sourceDiagnostic(path, span, err)
				}
				selected := true
				if validation.QueryWhere != nil {
					contents := runtimeMapContents(candidate)
					if contents.Kind() != Map {
						continue
					}
					predicate, err := callRuntimeLambda(*validation.QueryWhere, []RuntimeValue{contents}, nil, state)
					if err != nil {
						return fmt.Errorf("line %d: descendants selector: %w", validation.Line, err)
					}
					if err := resolve(&predicate); err != nil {
						return fmt.Errorf("line %d: descendants selector: %w", validation.Line, err)
					}
					if predicate.Kind() != Bool {
						return sourceDiagnostic(validation.SourcePath, validation.SelectorSpan, typeDiagnostic(fmt.Errorf("descendants selector must return Bool, got %s", kindName(predicate.Kind()))))
					}
					selected = predicate.Value.Bool
				} else if validation.QueryType != nil {
					selected = matchesDeclaredType(candidate, *validation.QueryType, validation.Types) ||
						checkRuntimeType(candidate, *validation.QueryType, validation.Types, make(map[string]bool), state.moduleAnalysis()) == nil
				} else if validation.QuerySchema != nil {
					selected = false
					provenance := runtimeSchemaProvenance(candidate)
					if provenance == nil {
						provenance = runtimeSchemaProvenance(runtimeNodeContents(candidate))
					}
					if provenance != nil {
						if provenance.Unknown || provenance.Type == nil {
							path, span := candidate.Source()
							return sourceDiagnostic(path, span, fmt.Errorf("descendants: no schema for %s", provenance.ResourceType))
						}
						matches, known := staticTypeAssignable(*provenance.Type, *validation.QuerySchema, validation.Types)
						selected = !known || matches
					}
				}
				if !selected {
					continue
				}
				matches++
				validation.Each = false
				validation.Value = candidate
				if err := validateRuntimeRule(validation, state, resolve); err != nil {
					return err
				}
			}
			if matches < validation.MinMatches {
				return fmt.Errorf("line %d: descendants matched %d values, fewer than the required %d", validation.Line, matches, validation.MinMatches)
			}
		} else if err := validateRuntimeRule(validation, state, resolve); err != nil {
			return err
		}
	}
	for index := range bundle.Artifacts {
		artifact := &bundle.Artifacts[index]
		if err := validateBuiltinKubernetesResource(artifact.Value, artifact.Lifecycle, customSchemas, kubernetesVersion); err != nil {
			metadata := artifact.Value.Metadata()

			return sourceDiagnostic(metadata.SourcePath, metadata.Span, fmt.Errorf("emitted value %d: %w", index+1, err))
		}
	}
	_, err = indexRuntimeBundleNodes(bundle, state)

	return err
}

func resolveRuntimeCallContinuation(continuation *runtimeCallContinuation, state *EvaluationState, resolve func(*RuntimeValue) error) (RuntimeValue, error) {
	callee := continuation.Callee
	if err := resolve(&callee); err != nil {
		return RuntimeValue{}, err
	}
	arguments := slices.Clone(continuation.Arguments)
	for index := range arguments {
		if err := resolve(&arguments[index]); err != nil {
			return RuntimeValue{}, err
		}
	}
	var result RuntimeValue
	var err error
	if callee.Lambda != nil {
		result, err = callRuntimeLambda(callee, arguments, continuation.Names, state)
	} else if callee.Kind() == Function {
		callState := *state
		if callee.ModuleContext != nil {
			callState.Module = callee.ModuleContext
		}
		result, err = callRuntimeStandard(callee.Value.Text, arguments, continuation.Names, &callState)
	} else {
		return RuntimeValue{}, typeDiagnostic(fmt.Errorf("cannot call a %s value", kindName(callee.Kind())))
	}
	if err != nil {
		return RuntimeValue{}, bindingDiagnostic(continuation.SourcePath, continuation.Span, continuation.ArgSpans, err)
	}
	if err := resolve(&result); err != nil {
		return RuntimeValue{}, err
	}

	return result, nil
}

func resolveRuntimeListOperationContinuation(continuation *runtimeListOperationContinuation, state *EvaluationState, resolve func(*RuntimeValue) error) (RuntimeValue, error) {
	if len(continuation.Arguments) != 2 {
		return RuntimeValue{}, errors.New("list operation continuation has invalid arguments")
	}
	items, ok := runtimeListValue(continuation.Arguments[0])
	if !ok {
		return RuntimeValue{}, errors.New("list operation continuation expects a List")
	}
	result := RuntimeValue{Value: runtimeListResultMetadata(continuation.Arguments[0]), List: make([]RuntimeValue, 0, len(items.List))}
	matches := 0
	var match RuntimeValue
	for index, item := range items.List {
		if err := state.Budget.consumeIteration(); err != nil {
			return RuntimeValue{}, err
		}
		transformed, err := callRuntimeCallable(continuation.Arguments[1], []RuntimeValue{item}, state)
		if err != nil {
			return RuntimeValue{}, fmt.Errorf("%s item %d: %w", continuation.Name, index, err)
		}
		if err := resolve(&transformed); err != nil {
			return RuntimeValue{}, err
		}
		if continuation.Name == fnFlatMap {
			group, isGroupList := runtimeListValue(transformed)
			if !isGroupList {
				return RuntimeValue{}, fmt.Errorf("%s transform for item %d returned %s, expected a List", continuation.Name, index, kindName(transformed.Kind()))
			}
			if err := runtimeAllocationBudgetOf(state).consume(len(group.List)); err != nil {
				return RuntimeValue{}, err
			}
			result.List = append(result.List, group.List...)

			continue
		}
		if transformed.Kind() != Bool {
			return RuntimeValue{}, fmt.Errorf("%s predicate for item %d returned %s, expected Bool", continuation.Name, index, kindName(transformed.Kind()))
		}
		if !transformed.BoolValue() {
			continue
		}
		match = item
		matches++
		if continuation.Name == fnFilter {
			result.List = append(result.List, item)
		}
	}
	if continuation.Name == fnExactlyOne {
		if matches != 1 {
			return RuntimeValue{}, fmt.Errorf("exactlyOne found %d matching values, expected exactly one", matches)
		}

		return match, nil
	}

	return result, nil
}

func resolveTypedBinaryContinuation(continuation *typedBinaryContinuation, state *EvaluationState, resolve func(*RuntimeValue) error) (RuntimeValue, error) {
	left := continuation.Left
	if err := resolve(&left); err != nil {
		return RuntimeValue{}, err
	}
	if (continuation.Operator == typedOperatorAnd || continuation.Operator == typedOperatorOr) && left.Kind() != Bool {
		return RuntimeValue{}, typeDiagnostic(fmt.Errorf("%s expects Bool operands", continuation.Operator.token()))
	}
	shortCircuits := continuation.Operator == typedOperatorAnd && left.Kind() == Bool && !left.BoolValue() ||
		continuation.Operator == typedOperatorOr && left.Kind() == Bool && left.BoolValue() ||
		continuation.Operator == typedOperatorCoalesce && left.Kind() != Null
	if shortCircuits {
		return left, nil
	}
	right := continuation.Right
	if continuation.RightExpression != nil {
		var err error
		right, err = evaluateTypedExpressionReference(*continuation.RightExpression, state, continuation.Frame)
		if err != nil {
			return RuntimeValue{}, err
		}
	}
	if err := resolve(&right); err != nil {
		return RuntimeValue{}, err
	}
	result, err := applyRuntimeTypedBinary(continuation.Operator, left, right)
	if err != nil {
		return RuntimeValue{}, err
	}

	return result, nil
}

func resolveTypedConditionalContinuation(continuation *typedConditionalContinuation, state *EvaluationState, resolve func(*RuntimeValue) error) (RuntimeValue, error) {
	condition := continuation.Condition
	if err := resolve(&condition); err != nil {
		return RuntimeValue{}, err
	}
	branch := continuation.ElseBranch
	if node, ok := continuation.Match.nodePtr(); ok {
		id, err := matchBranch(node, condition)
		if err != nil {
			return RuntimeValue{}, err
		}
		branch = typedExpressionRef{Unit: continuation.Match.Unit, ID: id}
	} else if condition.Kind() != Bool {
		return RuntimeValue{}, typeDiagnostic(fmt.Errorf("if condition must be Bool, got %s", kindName(condition.Kind())))
	} else if condition.BoolValue() {
		branch = continuation.ThenBranch
	}
	resolved, err := evaluateTypedExpressionReference(branch, state, continuation.Frame)
	if err != nil {
		return RuntimeValue{}, err
	}
	if err := resolve(&resolved); err != nil {
		return RuntimeValue{}, err
	}

	return resolved, nil
}

func resolveTypedUnaryContinuation(continuation *typedUnaryContinuation, resolve func(*RuntimeValue) error) (RuntimeValue, error) {
	operand := continuation.Operand
	if err := resolve(&operand); err != nil {
		return RuntimeValue{}, err
	}
	if operand.Kind() != Bool {
		return RuntimeValue{}, typeDiagnostic(fmt.Errorf("not expects Bool, got %s", kindName(operand.Kind())))
	}
	result := RuntimeValue{Value: runtimeValueData{Kind: Bool, Bool: !operand.BoolValue()}}

	return runtimeValueWithExpressionSources(result, continuation.SourcePath, continuation.Span, operand), nil
}

func resolveTypedIndexContinuation(continuation *typedIndexContinuation, state *EvaluationState, resolve func(*RuntimeValue) error) (RuntimeValue, error) {
	base, key := continuation.Base, continuation.Key
	if err := resolve(&base); err != nil {
		return RuntimeValue{}, err
	}
	if skipSelection(base, continuation.Optional, continuation.Chain) {
		return missingSelection(base, continuation.SourcePath, continuation.Span), nil
	}
	if continuation.KeyExpression.Unit != nil {
		var err error
		key, err = evaluateTypedExpressionReference(continuation.KeyExpression, state, continuation.Frame)
		if err != nil {
			return RuntimeValue{}, err
		}
	}
	if err := resolve(&key); err != nil {
		return RuntimeValue{}, err
	}
	indexed, err := selectValue(base, key, continuation.Optional, continuation.OptionalField)
	if err != nil {
		return RuntimeValue{}, sourceDiagnostic(continuation.SourcePath, continuation.KeySpan, err)
	}

	return runtimeValueWithExpressionSources(indexed, continuation.SourcePath, continuation.Span, base, key), nil
}

func resolveTypedForContinuation(continuation *typedForContinuation, state *EvaluationState, resolve func(*RuntimeValue) error) (RuntimeValue, error) {
	if _, ok := continuation.Unit.node(continuation.Body); !ok {
		return RuntimeValue{}, errors.New("invalid deferred for body expression")
	}
	source := continuation.Source
	if err := resolve(&source); err != nil {
		return RuntimeValue{}, err
	}
	items, isList := runtimeListValue(source)
	if !isList {
		return RuntimeValue{}, typeDiagnostic(fmt.Errorf("for expression expects a List, got %s", kindName(source.Kind())))
	}
	result := RuntimeValue{Value: runtimeValueData{Kind: List, Span: continuation.Span, SourcePath: continuation.SourcePath}, List: make([]RuntimeValue, 0, len(items.List))}
	environment := state.Environment
	parentFrame := continuation.Frame
	if parentFrame == nil {
		parentFrame = newRuntimeRootFrame(environment)
	} else {
		environment = nil
	}
	for _, item := range items.List {
		if err := state.Budget.consumeIteration(); err != nil {
			return RuntimeValue{}, err
		}
		frame := parentFrame.childBinding(continuation.LoopName, item)
		body := typedExpressionRef{Unit: continuation.Unit, ID: continuation.Body}
		value, err := evaluateTypedExpressionRuntimeInScope(body, state, environment, frame)
		if err != nil {
			return RuntimeValue{}, err
		}
		if err := resolve(&value); err != nil {
			return RuntimeValue{}, err
		}
		result.List = append(result.List, value)
	}

	return runtimeValueWithExpressionSources(result, continuation.SourcePath, continuation.Span, source), nil
}

func resolveTypedOverlayContinuation(continuation *typedOverlayContinuation, state *EvaluationState, resolve func(*RuntimeValue) error) (RuntimeValue, error) {
	base, patch := continuation.Base, continuation.Patch
	if err := resolve(&base); err != nil {
		return RuntimeValue{}, err
	}
	if err := resolve(&patch); err != nil {
		return RuntimeValue{}, err
	}
	var merged RuntimeValue
	var err error
	if continuation.Kubernetes {
		merged, err = mergeManifest(base, patch, state)
	} else {
		merged, err = mergeWithPolicy(base, patch, false, state.Budget)
	}
	if err != nil {
		return RuntimeValue{}, err
	}
	if err := state.Allocations.chargeValueGraph(merged); err != nil {
		return RuntimeValue{}, err
	}

	return runtimeValueWithExpressionSources(merged, continuation.SourcePath, continuation.Span, base, patch), nil
}

func resolveTypedRemovalContinuation(continuation *typedRemovalContinuation, state *EvaluationState, resolve func(*RuntimeValue) error) (RuntimeValue, error) {
	value := continuation.Value
	if err := resolve(&value); err != nil {
		return RuntimeValue{}, err
	}
	var err error
	for _, path := range continuation.Paths {
		value, err = removeRuntimePath(value, path)
		if err != nil {
			return RuntimeValue{}, sourceDiagnostic(continuation.SourcePath, continuation.Span, err)
		}
	}
	if err := validateRuntimeInheritedConstraints(value); err != nil {
		return RuntimeValue{}, err
	}
	if err := state.Allocations.chargeValueGraph(value); err != nil {
		return RuntimeValue{}, err
	}

	return runtimeValueWithExpressionSources(value, continuation.SourcePath, continuation.Span, continuation.Value), nil
}

func unresolvedRuntimeNodeLocations(reference *runtimeReference) []SourceDiagnosticLocation {
	locations := make([]SourceDiagnosticLocation, 0, len(reference.Targets))
	labels := []string{"Referenced Node definition", "Referenced child Node definition"}
	for index, identity := range reference.Targets {
		originPath, originSpan := identity.Origin()
		if originPath == "" || originSpan.End <= originSpan.Start {
			continue
		}
		locations = append(locations, SourceDiagnosticLocation{Path: originPath, Span: originSpan, Message: labels[min(index, len(labels)-1)]})
	}

	return locations
}

func matchesDeclaredType(value RuntimeValue, query ResolvedType, types map[string]ResolvedType) bool {
	for {
		if typing := value.Metadata().Typing; typing != nil {
			for _, origin := range typing.TypeProvenance {
				if matches, known := staticTypeAssignable(origin.Type, query, origin.Types); known && matches {
					return true
				}
				if matches, known := staticTypeAssignable(origin.Type, query, types); known && matches {
					return true
				}
			}
		}
		if value.Kind() != Node || value.Base == nil {
			return false
		}
		value = *value.Base
	}
}

func (state *EvaluationState) moduleAnalysis() *TypeAnalysisContext {
	if state == nil || state.Module == nil {
		return nil
	}
	return state.Module.Analysis
}

func runtimeBundleDescendants(bundle RuntimeBundle) []RuntimeValue {
	values := make([]RuntimeValue, len(bundle.Artifacts))
	for index := range bundle.Artifacts {
		values[index] = bundle.Artifacts[index].Value
	}

	return runtimeDescendantValues(values)
}

func runtimeDescendantValues(values []RuntimeValue) []RuntimeValue {
	result := make([]RuntimeValue, 0)
	var visit func(RuntimeValue)
	visit = func(value RuntimeValue) {
		contents := runtimeNodeContents(value)
		if contents.Kind() == Map {
			result = append(result, value)
			for _, entry := range contents.Map {
				visit(entry.Value)
			}

			return
		}
		if contents.Kind() == List || contents.Kind() == AdapterBundle {
			result = append(result, value)
			for _, item := range contents.List {
				visit(item)
			}
		}
	}
	for _, value := range values {
		visit(value)
	}

	return result
}

func indexRuntimeBundleNodes(bundle *RuntimeBundle, state *EvaluationState) (map[*NodeIdentity]runtimeNodeRecord, error) {
	nodes := make(map[*NodeIdentity]runtimeNodeRecord)
	count := 0
	var visit func(*RuntimeValue, []*NodeIdentity) error
	visit = func(value *RuntimeValue, ancestors []*NodeIdentity) error {
		count++
		if count > maxBundleValueNodes {
			path, span := value.Source()

			return sourceDiagnostic(path, span, fmt.Errorf("final Bundle value node limit exceeds %d", maxBundleValueNodes))
		}
		if err := state.Budget.consumeStep(); err != nil {
			path, span := value.Source()

			return sourceDiagnostic(path, span, err)
		}
		if value.Kind() == Node {
			identity := value.NodeIdentity()
			if identity == nil || value.Base == nil {
				return errors.New("invalid Node value")
			}
			if _, exists := nodes[identity]; exists {
				return errors.New("the same Node appears more than once in the final output")
			}
			ancestors = append(slices.Clone(ancestors), identity)
			node := *value
			nodes[identity] = runtimeNodeRecord{value: &node, ancestors: ancestors}

			return visit(value.Base, ancestors)
		}
		//nolint:exhaustive // 部分的なKind判定であり、その他の値は後続の共通処理で扱います。
		switch value.Kind() {
		case List, AdapterBundle:
			for index := range value.List {
				if err := visit(&value.List[index], ancestors); err != nil {
					return fmt.Errorf("item %d: %w", index, err)
				}
			}
		case Map:
			for index := range value.Map {
				if err := visit(&value.Map[index].Value, ancestors); err != nil {
					return fmt.Errorf("field %q: %w", value.Map[index].Key, err)
				}
			}
		}

		return nil
	}
	for index := range bundle.Artifacts {
		if err := visit(&bundle.Artifacts[index].Value, nil); err != nil {
			return nil, fmt.Errorf("emitted value %d: %w", index+1, err)
		}
	}

	return nodes, nil
}

func resolveRuntimeNodeReference(reference *runtimeReference, state *EvaluationState, resolve func(*RuntimeValue) error, resolveKeys func(*RuntimeValue) error) (RuntimeValue, error) {
	if len(reference.Targets) < 1 || len(reference.Targets) > 2 {
		return RuntimeValue{}, errors.New("ref expects a Node and an optional child Node")
	}
	root, exists := state.NodeIndex[reference.Targets[0]]
	if !exists {
		return RuntimeValue{}, errors.New("ref target is not present in the final output")
	}
	target := root
	if len(reference.Targets) == 2 {
		child, exists := state.NodeIndex[reference.Targets[1]]
		if !exists || !slices.Contains(child.ancestors, reference.Targets[0]) {
			return RuntimeValue{}, errors.New("ref child Node is not present inside its root Node")
		}
		target = child
	}
	selected := target.value.Base
	if len(reference.Path) == 0 {
		key := activeReference{node: target.value.NodeIdentity()}
		if state.ActiveReferences[key] {
			return RuntimeValue{}, errors.New("cyclic reference involving a Node")
		}
		state.ActiveReferences[key] = true
		defer delete(state.ActiveReferences, key)
		if err := resolve(selected); err != nil {
			return RuntimeValue{}, err
		}

		return *selected, nil
	}
	for index, field := range reference.Path {
		for selected != nil && selected.Kind() == Node && selected.Base != nil {
			selected = selected.Base
		}
		if selected == nil || selected.Kind() != Map {
			return RuntimeValue{}, fmt.Errorf("cannot select ref field %q from a non-map value", field)
		}
		if err := resolveKeys(selected); err != nil {
			return RuntimeValue{}, err
		}
		found := false
		for entryIndex := range selected.Map {
			if selected.Map[entryIndex].Key == field {
				selected = &selected.Map[entryIndex].Value
				found = true

				break
			}
		}
		if !found {
			for entryIndex := range selected.Map {
				if selected.Map[entryIndex].KeyExpression != nil {
					return RuntimeValue{}, errors.New("cyclic reference involving a dynamic map key")
				}
			}

			return RuntimeValue{}, fmt.Errorf("ref field %q does not exist", field)
		}
		key := activeReference{node: target.value.NodeIdentity(), path: referencePathKey(reference.Path[:index+1])}
		if state.ActiveReferences[key] {
			return RuntimeValue{}, errors.New("cyclic reference involving a Node")
		}
		state.ActiveReferences[key] = true
		if err := resolve(selected); err != nil {
			delete(state.ActiveReferences, key)

			return RuntimeValue{}, err
		}
		delete(state.ActiveReferences, key)
	}

	return *selected, nil
}

func rejectRuntimeRuleValues(value RuntimeValue) error {
	if value.Kind() == Rule || value.Rule != nil || value.IsRuleResult() || value.Deferred != nil {
		path, span := value.Source()

		return sourceDiagnostic(path, span, errors.New("rule values cannot be emitted"))
	}
	if value.Kind() == Node && value.Base != nil {
		return rejectRuntimeRuleValues(*value.Base)
	}
	for index, item := range value.List {
		if err := rejectRuntimeRuleValues(item); err != nil {
			return fmt.Errorf("item %d: %w", index, err)
		}
	}
	for _, entry := range value.Map {
		if err := rejectRuntimeRuleValues(entry.Value); err != nil {
			return fmt.Errorf("field %q: %w", entry.Key, err)
		}
	}

	return nil
}

func validateRuntimeRule(validation RuntimeValidation, state *EvaluationState, resolve func(*RuntimeValue) error) error {
	if len(validation.Rule.ParameterDefinitions) != 1 {
		return fmt.Errorf("rule %q must declare exactly one parameter", validation.Rule.Name)
	}
	failures, err := invokeRuntimeRule(validation.Rule, validation.Value, state, resolve)
	if err != nil {
		return fmt.Errorf("line %d: %w", validation.Line, err)
	}
	if len(failures) == 0 {
		return nil
	}
	diagnostics := make([]error, len(failures))
	for index, failure := range failures {
		related := []SourceDiagnosticLocation{{Path: failure.Path, Span: failure.Span, Message: fmt.Sprintf("Rule %q requirement: %s", failure.Rule, failure.Expression)}}
		message := fmt.Sprintf("rule %q requirement %q failed; actual %s", failure.Rule, failure.Expression, failure.Actual)
		if failure.Message != "" {
			message = fmt.Sprintf("rule %q: %s; actual %s", failure.Rule, failure.Message, failure.Actual)
		}
		if failure.Target != "" {
			message += "; target " + failure.Target
		}
		path, span := validation.Value.Source()
		if span.End <= span.Start {
			path, span = failure.Path, failure.Span
		}
		diagnostics[index] = SourceDiagnosticError{Path: path, Code: "E501", Message: message, Span: span, Related: related, OmitSourceSnippet: failure.OmitSourceSnippet, Cause: errors.New(message)}
	}

	return errors.Join(diagnostics...)
}

func invokeRuntimeRule(rule RuntimeRule, value RuntimeValue, state *EvaluationState, resolve func(*RuntimeValue) error) ([]RuleFailure, error) {
	leave, err := state.Budget.enterCall()
	if err != nil {
		path, span := value.Source()

		return nil, sourceDiagnostic(path, span, err)
	}
	defer leave()
	if len(rule.ParameterDefinitions) != 1 {
		return nil, fmt.Errorf("rule %q must declare exactly one parameter", rule.Name)
	}
	if rule.Identity != nil {
		if state.ActiveRules[rule.Identity] {
			return nil, fmt.Errorf("cyclic Rule call involving %q", rule.Name)
		}
		state.ActiveRules[rule.Identity] = true
		defer delete(state.ActiveRules, rule.Identity)
	}
	if err := resolve(&value); err != nil {
		return nil, fmt.Errorf("resolve Rule target for %q: %w", rule.Name, err)
	}
	parameter := rule.ParameterDefinitions[0]
	if err := checkRuntimeType(value, parameter.Type, rule.Types, make(map[string]bool), state.moduleAnalysis()); err != nil {
		return nil, fmt.Errorf("rule %q argument %q does not match its type: %w", rule.Name, parameter.Name, err)
	}
	child := *state
	child.Environment = maps.Clone(rule.Closure)
	if child.Environment == nil {
		child.Environment = make(map[string]RuntimeValue)
	}
	child.Environment[parameter.Name] = value
	child.StaticTypes = maps.Clone(rule.StaticTypes)
	child.StaticTypes[parameter.Name] = TypeAnalysis{Type: parameter.Type}
	child.Types = maps.Clone(rule.Types)
	if rule.ModuleContext != nil {
		child.Module = rule.ModuleContext
	}
	protected := state.protectedRule || protectedRuleValue(value)
	if protected && !state.protectedRule {
		state.protectedRule = true
		defer func() { state.protectedRule = false }()
	}
	var failures []RuleFailure
	for _, requirement := range rule.Requirements {
		child.SourcePath = requirement.SourcePath
		if !requirement.Expression.isValid() {
			return nil, fmt.Errorf("line %d: rule %q require %q has an invalid typed expression reference", requirement.Line, rule.Name, requirement.Source)
		}
		condition, actual, err := evaluateRuntimeRuleRequirement(requirement.Expression, &child, resolve, protected)
		if err != nil {
			return nil, fmt.Errorf("line %d: rule %q require %q: %w", requirement.Line, rule.Name, requirement.Source, err)
		}
		if condition.IsRuleResult() {
			for _, failure := range condition.RuleResult.Failures {
				if protected {
					failure.OmitSourceSnippet = true
					failure.Target = ""
					failure.Actual = redactedValidationValue
				}
				failures = append(failures, failure)
			}

			continue
		}
		if condition.Kind() != Bool {
			return nil, typeDiagnostic(fmt.Errorf("line %d: rule %q require %q must be Bool, got %s", requirement.Line, rule.Name, requirement.Source, kindName(condition.Kind())))
		}
		if !condition.Value.Bool {
			target := ""
			redacted := protected || actual == redactedValidationValue
			if redacted {
				actual = redactedValidationValue
			} else {
				target = runtimeKubernetesResourceTarget(value)
				if actual == "" {
					actual = "require result: false"
				}
			}
			failures = append(failures, RuleFailure{
				Rule: rule.Name, Expression: requirement.Source, Message: requirement.Message, Line: requirement.Line,
				Path: requirement.SourcePath, Span: requirement.Span, Actual: actual,
				Target: target, OmitSourceSnippet: redacted,
			})
		}
	}

	return failures, nil
}

// A partially protected aggregate must never be serialized into a diagnostic.
func protectedRuleValue(value RuntimeValue) bool {
	if value.Value.OmitSourceSnippet {
		return true
	}
	if value.Base != nil && protectedRuleValue(*value.Base) {
		return true
	}
	if kind, ok := runtimeStringField(value, "kind"); ok && kind == "Secret" {
		if _, data := value.MapLookup("data"); data {
			return true
		}
		if _, data := value.MapLookup("stringData"); data {
			return true
		}
	}
	for _, entry := range value.Map {
		if protectedRuleValue(entry.Value) {
			return true
		}
	}
	for _, item := range value.List {
		if protectedRuleValue(item) {
			return true
		}
	}
	return false
}

func evaluateRuntimeRuleRequirement(reference typedExpressionRef, state *EvaluationState, resolve func(*RuntimeValue) error, protected bool) (RuntimeValue, string, error) {
	node, ok := reference.nodePtr()
	if !ok {
		return RuntimeValue{}, "", sourceDiagnostic(state.SourcePath, SourceSpan{}, errors.New("invalid typed arena expression ID"))
	}
	if node.kind != typedExpressionBinary || !isBooleanComparisonOperator(node.operator) || !node.left.present || !node.right.present {
		condition, err := evaluateTypedExpressionRuntime(reference, state)
		if err != nil {
			return RuntimeValue{}, "", err
		}
		if err := resolve(&condition); err != nil {
			return RuntimeValue{}, "", err
		}

		return condition, "", nil
	}
	leftIsLiteral := isTypedScalarLiteral(typedExpressionRef{Unit: reference.Unit, ID: node.left.id})
	context := typedEvaluationContext{
		runtimeEnv: state.Environment, frame: state.RuntimeFrame, staticTypes: state.StaticTypes, types: state.Types,
		stack: state.Stack, budget: state.Budget, sourcePath: state.SourcePath, module: state.Module,
	}
	if err := runtimeAllocationBudgetOf(state).consume(1); err != nil {
		return RuntimeValue{}, "", sourceDiagnostic(state.SourcePath, node.span, err)
	}
	if err := state.Budget.consumeStep(); err != nil {
		return RuntimeValue{}, "", sourceDiagnostic(state.SourcePath, node.span, err)
	}
	left, err := reference.Unit.evaluate(node.left.id, context)
	if err != nil {
		return RuntimeValue{}, "", err
	}
	if err := resolve(&left); err != nil {
		return RuntimeValue{}, "", err
	}
	right, err := reference.Unit.evaluate(node.right.id, context)
	if err != nil {
		return RuntimeValue{}, "", err
	}
	if err := resolve(&right); err != nil {
		return RuntimeValue{}, "", err
	}
	condition, err := applyRuntimeTypedBinary(node.operator, left, right)
	if err != nil {
		return RuntimeValue{}, "", sourceDiagnostic(state.SourcePath, node.span, err)
	}
	if err := resolve(&condition); err != nil {
		return RuntimeValue{}, "", err
	}
	if condition.Kind() != Bool || condition.Value.Bool {
		return condition, "", nil
	}
	if protected || protectedRuleValue(left) || protectedRuleValue(right) {
		return condition, redactedValidationValue, nil
	}
	actual := left
	if leftIsLiteral {
		actual = right
	}

	return condition, formatRuntimeDiagnosticValue(actual), nil
}

func isTypedScalarLiteral(reference typedExpressionRef) bool {
	node, ok := reference.nodePtr()
	if !ok {
		return false
	}
	switch node.kind {
	case typedExpressionNull, typedExpressionBool, typedExpressionInteger, typedExpressionDecimal, typedExpressionString:
		return true
	default:
		return false
	}
}

func runtimeKubernetesResourceTarget(value RuntimeValue) string {
	value = runtimeNodeContents(value)
	apiVersion, hasAPIVersion := runtimeStringField(value, "apiVersion")
	kind, hasKind := runtimeStringField(value, "kind")
	metadata, hasMetadata := value.MapLookup("metadata")
	if !hasAPIVersion || !hasKind || !hasMetadata {
		return ""
	}
	name, hasName := runtimeStringField(metadata, "name")
	if !hasName || name == "" {
		return ""
	}
	group, version, hasGroup := strings.Cut(apiVersion, "/")
	if !hasGroup {
		group = ""
		version = apiVersion
	} else if group == "" || strings.Contains(version, "/") {
		return ""
	}
	if !validKubernetesAPIVersion(version) {
		return ""
	}
	namespace := ""
	if namespaceValue, exists := runtimeNodeContents(metadata).MapLookup("namespace"); exists {
		if namespaceValue.Kind() != String {
			return ""
		}
		namespace = namespaceValue.TextValue()
	}
	if descriptor, known := builtinKubernetesResourceDescriptors[kubernetesResourceKey{Group: group, Kind: kind}]; known && descriptor.Scope == kubernetesResourceCluster {
		namespace = ""
	}
	if namespace == "" {
		return apiVersion + "/" + kind + "/" + name
	}

	return apiVersion + "/" + kind + "/" + namespace + "/" + name
}

func formatRuntimeDiagnosticValue(value RuntimeValue) string {
	node, err := runtimeValueToYAMLNode(value)
	if err != nil {
		return kindName(value.Kind()) + " value"
	}
	data, err := yaml.Marshal(node)
	if err != nil {
		return kindName(value.Kind()) + " value"
	}

	return strings.TrimSpace(string(data))
}

func referencePathKey(path []string) string {
	var builder strings.Builder
	for _, field := range path {
		fmt.Fprintf(&builder, "%d:", len(field))
		builder.WriteString(field)
	}

	return builder.String()
}

func nodeContents(value Value) Value {
	for value.Kind == Node && value.Base != nil {
		value = *value.Base
	}

	return value
}
