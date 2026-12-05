package engine

import "testing"

func TestRuntimeFrameLookupUsesNearestBinding(t *testing.T) {
	root := newRuntimeRootFrame(map[string]RuntimeValue{
		"shared": runtimeFrameTestValue("root"),
		"root":   runtimeFrameTestValue("root-only"),
	})
	childBindings := map[string]RuntimeValue{"shared": runtimeFrameTestValue("child")}
	child := root.child(childBindings)
	childBindings["shared"] = runtimeFrameTestValue("changed")

	for name, want := range map[string]string{"shared": "child", "root": "root-only"} {
		got, ok := child.lookup(name)
		if !ok || got.TextValue() != want {
			t.Errorf("lookup(%q) = (%q, %t), want (%q, true)", name, got.TextValue(), ok, want)
		}
	}
	if _, ok := child.lookup("missing"); ok {
		t.Fatal("lookup(missing) found a binding")
	}
}

func TestLambdaCapturesRuntimeFrame(t *testing.T) {
	t.Parallel()
	bindings := map[string]RuntimeValue{"outer": runtimeFrameTestValue("outer-value")}
	state := &EvaluationState{
		EvaluationSession: &EvaluationSession{Budget: &functionBudget{}, Allocations: &runtimeAllocationBudget{}},
		Environment:       bindings,
		Types:             make(map[string]ResolvedType),
		Stack:             make(map[string]bool),
	}
	context := typedEvaluationContext{runtimeEnv: bindings, budget: state.Budget, allocations: state.Allocations}
	unit := &typedUnit{}
	outerID := unit.addNode(typedNode{kind: typedExpressionReference, text: "outer"})
	lambdaID := unit.addNode(typedNode{
		kind: typedExpressionLambda, operand: childRef(outerID),
		lambdaTyping: &LambdaTyping{},
	})
	lambda, err := unit.evaluate(lambdaID, context)
	if err != nil {
		t.Fatal(err)
	}
	if lambda.Lambda.Frame == nil || lambda.Lambda.Scope != nil {
		t.Fatalf("captured scope = (frame %p, map %v), want frame-backed scope", lambda.Lambda.Frame, lambda.Lambda.Scope)
	}
	result, err := callRuntimeLambda(lambda, nil, nil, state)
	if err != nil {
		t.Fatal(err)
	}
	if got := result.TextValue(); got != "outer-value" {
		t.Fatalf("Lambda returned %q, want captured value", got)
	}
}

func TestNewRuntimeRootFrameCopiesBindings(t *testing.T) {
	bindings := map[string]RuntimeValue{"name": runtimeFrameTestValue("before")}
	root := newRuntimeRootFrame(bindings)
	bindings["name"] = runtimeFrameTestValue("after")
	bindings["added"] = runtimeFrameTestValue("new")

	got, ok := root.lookup("name")
	if !ok || got.TextValue() != "before" {
		t.Fatalf("lookup(name) = (%q, %t), want (%q, true)", got.TextValue(), ok, "before")
	}
	if _, ok := root.lookup("added"); ok {
		t.Fatal("root frame observed a binding added to its source map")
	}
}

func TestCloningLambdaFramePreservesNodeCloneSemantics(t *testing.T) {
	identity := &NodeIdentity{}
	node := RuntimeValue{Value: runtimeValueData{Kind: Node, NodeID: identity}}
	lambda := RuntimeValue{
		Value:  runtimeValueData{Kind: Lambda},
		Lambda: &typedLambda{Frame: newRuntimeRootFrame(map[string]RuntimeValue{"resource": node})},
	}

	cloned := cloneRuntimeValueGraph(lambda, nil)
	captured, ok := cloned.Lambda.Frame.lookup("resource")
	if !ok {
		t.Fatal("cloned Lambda lost its captured resource")
	}
	if captured.NodeIdentity() == nil || captured.NodeIdentity() == identity {
		t.Fatalf("cloned captured Node identity = %p, want a distinct non-nil identity", captured.NodeIdentity())
	}
}

func TestCloningDeferredForSharesImmutableTypedUnit(t *testing.T) {
	unit := &typedUnit{}
	bodyID := unit.addNode(typedNode{kind: typedExpressionString, text: "body"})
	deferred := RuntimeValue{Deferred: &typedContinuation{For: &typedForContinuation{Unit: unit, Body: bodyID}}}

	cloned := cloneRuntimeValueGraph(deferred, nil)
	if cloned.Deferred.For.Unit != unit {
		t.Fatal("cloned deferred for expression copied its immutable typed unit")
	}
	if cloned.Deferred.For.Body != deferred.Deferred.For.Body {
		t.Fatalf("cloned body ID = %d, want %d", cloned.Deferred.For.Body, deferred.Deferred.For.Body)
	}
	body, ok := cloned.Deferred.For.Unit.node(cloned.Deferred.For.Body)
	if !ok || body.kind != typedExpressionString || body.text != "body" {
		t.Fatalf("cloned body lookup = (%#v, %t), want string body", body, ok)
	}
}

func TestTypedUnitStoresChildrenAsArenaIDsAndEvaluatesDeferredBody(t *testing.T) {
	unit := &typedUnit{}
	itemID := unit.addNode(typedNode{kind: typedExpressionReference, text: "item"})
	twoID := unit.addNode(typedNode{kind: typedExpressionInteger, text: "2"})
	addID := unit.addNode(typedNode{
		kind: typedExpressionBinary, operator: typedOperatorAdd,
		left: childRef(itemID), right: childRef(twoID),
	})
	bodyID := unit.addNode(typedNode{
		kind:    typedExpressionMap,
		entries: []typedNodeMapEntry{{key: "result", value: addID}},
	})
	if len(unit.nodes) != 4 {
		t.Fatalf("arena node count = %d, want map, binary, and two operands", len(unit.nodes))
	}
	root, ok := unit.node(bodyID)
	if !ok || len(root.entries) != 1 || root.entries[0].value == bodyID {
		t.Fatalf("arena root = %#v, want an entry linked to a distinct child ID", root)
	}
	binary, ok := unit.node(root.entries[0].value)
	if !ok || binary.kind != typedExpressionBinary || !binary.left.present || !binary.right.present {
		t.Fatalf("arena binary = %#v, want two ExprID child edges", binary)
	}
	if _, err := unit.evaluate(ExprID(len(unit.nodes)), typedEvaluationContext{}); err == nil { /* #nosec G115 -- this test constructs fewer than ten arena nodes. */
		t.Fatal("evaluation accepted an ExprID outside the typed arena")
	}

	state := &EvaluationState{
		EvaluationSession: &EvaluationSession{Budget: &functionBudget{}, Allocations: &runtimeAllocationBudget{}},
		Types:             make(map[string]ResolvedType),
	}
	continuation := &typedForContinuation{
		Source: RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{{Value: runtimeValueData{Kind: Integer, Text: "3"}}}},
		Unit:   unit, Body: bodyID, LoopName: "item",
	}
	result, err := resolveTypedForContinuation(continuation, state, func(*RuntimeValue) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if result.Kind() != List || len(result.List) != 1 || len(result.List[0].Map) != 1 || result.List[0].Map[0].Value.TextValue() != "5" {
		t.Fatalf("deferred body result = %#v, want a one element list containing result=5", result)
	}
}

func TestCloningDeferredFramePreservesCyclesAndNodeIdentity(t *testing.T) {
	identity := &NodeIdentity{}
	frame := &runtimeFrame{bindings: make(map[string]RuntimeValue)}
	deferred := RuntimeValue{Deferred: &typedContinuation{Frame: frame}}
	frame.bindings["node"] = RuntimeValue{Value: runtimeValueData{Kind: Node, NodeID: identity}}
	frame.bindings["deferred"] = deferred

	if size := runtimeValueGraphSize(deferred); size == 0 {
		t.Fatal("runtimeValueGraphSize() returned zero for a deferred frame cycle")
	}
	cloned := cloneRuntimeValueGraph(deferred, nil)
	clonedFrame := cloned.Deferred.Frame
	if clonedFrame == nil || clonedFrame == frame {
		t.Fatalf("cloned frame = %p, want a distinct non-nil frame", clonedFrame)
	}
	capturedNode, ok := clonedFrame.lookup("node")
	if !ok || capturedNode.NodeIdentity() == nil || capturedNode.NodeIdentity() == identity {
		t.Fatalf("cloned node identity = %p, want a distinct non-nil identity", capturedNode.NodeIdentity())
	}
	capturedDeferred, ok := clonedFrame.lookup("deferred")
	if !ok || capturedDeferred.Deferred == nil || capturedDeferred.Deferred.Frame != clonedFrame {
		t.Fatalf("cloned frame cycle points to %#v, want its cloned frame", capturedDeferred.Deferred)
	}
}

func TestCloningDynamicKeyFramePreservesNodeIdentity(t *testing.T) {
	identity := &NodeIdentity{}
	frame := newRuntimeRootFrame(map[string]RuntimeValue{
		"target": {Value: runtimeValueData{Kind: Node, NodeID: identity}},
	})
	unit := &typedUnit{}
	targetID := unit.addNode(typedNode{kind: typedExpressionReference, text: "target"})
	expressionRef := typedExpressionRef{Unit: unit, ID: targetID}
	value := RuntimeValue{
		Value: runtimeValueData{Kind: Map},
		Map:   []RuntimeEntry{{KeyExpression: &expressionRef, KeyFrame: frame}},
	}

	cloned := cloneRuntimeValueGraph(value, nil)
	clonedFrame := cloned.Map[0].KeyFrame
	if clonedFrame == nil || clonedFrame == frame {
		t.Fatalf("cloned dynamic key frame = %p, want a distinct non-nil frame", clonedFrame)
	}
	captured, ok := clonedFrame.lookup("target")
	if !ok || captured.NodeIdentity() == nil || captured.NodeIdentity() == identity {
		t.Fatalf("cloned dynamic key target identity = %p, want a distinct non-nil identity", captured.NodeIdentity())
	}
}

func runtimeFrameTestValue(text string) RuntimeValue {
	return RuntimeValue{Value: runtimeValueData{Kind: String, Text: text}}
}
