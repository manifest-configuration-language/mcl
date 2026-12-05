package engine

import "testing"

func TestArenaLambdaBodySpecializesBeforeCall(t *testing.T) {
	typeVariable := ResolvedType{Name: lambdaTypeVariableName("test.mcl", SourceSpan{Start: 1, End: 2}, 0)}
	unit := &typedUnit{}
	bodyID := unit.addNode(typedNode{
		kind: typedExpressionReference, text: "value", genericVariable: typeVariable.Name,
		resolvedType: typeVariable,
	})
	lambdaID := unit.addNode(typedNode{
		kind:       typedExpressionLambda,
		parameters: []string{"value"},
		operand:    childRef(bodyID),
		lambdaTyping: &LambdaTyping{
			ParameterTypes: []ResolvedType{typeVariable},
			ReturnType:     new(typeVariable),
			TypeScope:      map[string]TypeAnalysis{"value": {Type: typeVariable}},
			Types:          make(map[string]ResolvedType),
		},
	})
	state := &EvaluationState{
		EvaluationSession: &EvaluationSession{Budget: &functionBudget{}, Allocations: &runtimeAllocationBudget{}},
		Types:             make(map[string]ResolvedType),
		Environment:       make(map[string]RuntimeValue),
	}
	lambda, err := evaluateTypedExpressionRuntime(typedExpressionRef{Unit: unit, ID: lambdaID}, state)
	if err != nil {
		t.Fatal(err)
	}
	argument := RuntimeValue{Value: runtimeValueData{Kind: Integer, Text: "42"}}
	result, err := callRuntimeLambda(lambda, []RuntimeValue{argument}, nil, state)
	if err != nil {
		t.Fatal(err)
	}
	if result.Kind() != Integer || result.TextValue() != "42" {
		t.Fatalf("generic arena Lambda returned %#v, want Integer 42", result)
	}

	lambdaNode, ok := unit.node(lambdaID)
	if !ok || !lambdaNode.operand.present {
		t.Fatal("arena Lambda lost its body reference")
	}
	node, ok := unit.node(lambdaNode.operand.id)
	if !ok || node.genericVariable != typeVariable.Name || node.resolvedType.Name != typeVariable.Name {
		t.Fatalf("specialization changed immutable arena node: %#v", node)
	}
}

func TestSpecializationRejectsInvalidArenaID(t *testing.T) {
	unit := &typedUnit{}
	unit.addNode(typedNode{kind: typedExpressionNull})
	if _, err := specializeTypedExpressionType(typedExpressionRef{Unit: unit, ID: 1}, nil, nil); err == nil {
		t.Fatal("specialization accepted an ExprID outside the typed arena")
	}
}

func TestSpecializationOfNestedGenericLambdaPreservesSourceUnit(t *testing.T) {
	typeVariable := ResolvedType{Name: lambdaTypeVariableName("test.mcl", SourceSpan{Start: 1, End: 2}, 0)}
	unit := &typedUnit{}
	xID := unit.addNode(typedNode{
		kind: typedExpressionReference, text: "x", genericVariable: typeVariable.Name,
		resolvedType: typeVariable,
	})
	oneID := unit.addNode(typedNode{
		kind: typedExpressionInteger, text: "1", resolvedType: ResolvedType{Name: typeInt},
	})
	addID := unit.addNode(typedNode{
		kind: typedExpressionBinary, operator: typedOperatorAdd,
		left: childRef(xID), right: childRef(oneID), resolvedType: typeVariable,
	})
	innerLambdaID := unit.addNode(typedNode{
		kind: typedExpressionLambda, parameters: []string{"y"}, operand: childRef(addID),
		resolvedType: ResolvedType{Name: typeFunction, Parameters: []FunctionTypeParameter{{Name: "y", Type: ResolvedType{Name: typeInt}}}, ReturnType: new(typeVariable)},
		lambdaTyping: &LambdaTyping{
			ParameterTypes: []ResolvedType{{Name: typeInt}},
			ReturnType:     new(typeVariable),
			TypeScope:      map[string]TypeAnalysis{"x": {Type: typeVariable}, "y": {Type: ResolvedType{Name: typeInt}}},
			Types:          make(map[string]ResolvedType),
			InferenceBody:  typedExpressionRef{Unit: unit, ID: addID},
		},
	})
	substitutions := map[string]ResolvedType{typeVariable.Name: {Name: typeInt}}
	specialized, specializedType, err := specializeTypedExpressionForEval(typedExpressionRef{Unit: unit, ID: innerLambdaID}, substitutions, nil)
	if err != nil {
		t.Fatal(err)
	}
	if specialized.Unit == unit {
		t.Fatal("nested generic lambda specialization did not create an isolated unit")
	}
	if specializedType.ReturnType == nil || specializedType.ReturnType.Name != typeInt {
		t.Fatalf("specialized lambda return type = %#v, want Int", specializedType.ReturnType)
	}
	origNode, _ := unit.node(addID)
	if origNode.resolvedType.Name != typeVariable.Name {
		t.Fatalf("original arena node was mutated: %#v", origNode)
	}
}

func BenchmarkGenericLambdaEvaluateAST(b *testing.B) {
	module, err := ParseAST("let apply = fn(x) => x + 1\nemit apply(41)\n")
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		bundle, err := EvaluateAST(module)
		if err != nil {
			b.Fatal(err)
		}
		if len(bundle.Artifacts) != 1 || bundle.Artifacts[0].Value.Text != "42" {
			b.Fatalf("unexpected bundle: %#v", bundle)
		}
	}
}

func BenchmarkGenericLambdaCall(b *testing.B) {
	typeVariable := ResolvedType{Name: lambdaTypeVariableName("test.mcl", SourceSpan{Start: 1, End: 2}, 0)}
	unit := &typedUnit{}
	xID := unit.addNode(typedNode{kind: typedExpressionReference, text: "x", genericVariable: typeVariable.Name, resolvedType: typeVariable})
	oneID := unit.addNode(typedNode{kind: typedExpressionInteger, text: "1", resolvedType: ResolvedType{Name: typeInt}})
	bodyID := unit.addNode(typedNode{
		kind: typedExpressionBinary, operator: typedOperatorAdd,
		left: childRef(xID), right: childRef(oneID), resolvedType: typeVariable,
	})
	lambda := RuntimeValue{
		Value: runtimeValueData{Kind: Lambda},
		Lambda: &typedLambda{
			Parameters: []string{"x"},
			Body:       typedExpressionRef{Unit: unit, ID: bodyID},
			Typing: &LambdaTyping{
				ParameterTypes: []ResolvedType{typeVariable},
				ReturnType:     new(typeVariable),
				TypeScope:      map[string]TypeAnalysis{"x": {Type: typeVariable}},
				Types:          make(map[string]ResolvedType),
			},
		},
	}
	state := &EvaluationState{
		EvaluationSession: &EvaluationSession{Budget: &functionBudget{}, Allocations: &runtimeAllocationBudget{}},
		Types:             make(map[string]ResolvedType),
		Environment:       make(map[string]RuntimeValue),
	}
	arg := RuntimeValue{Value: runtimeValueData{Kind: Integer, Text: "41"}}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		state.Budget.steps = 0
		state.Allocations.values = 0
		result, err := callRuntimeLambda(lambda, []RuntimeValue{arg}, nil, state)
		if err != nil {
			b.Fatal(err)
		}
		if result.TextValue() != "42" {
			b.Fatalf("unexpected result: %#v", result)
		}
	}
}
