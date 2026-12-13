package engine

import "slices"

// ExprID is an index into one immutable typed expression unit.
type ExprID uint32

// typedExpressionRef points to one immutable node inside a typedUnit arena.
type typedExpressionRef struct {
	Unit *typedUnit
	ID   ExprID
}

func (reference typedExpressionRef) isValid() bool {
	if reference.Unit == nil {
		return false
	}
	_, ok := reference.Unit.nodePtr(reference.ID)

	return ok
}

func (reference typedExpressionRef) node() (typedNode, bool) {
	if reference.Unit == nil {
		return typedNode{}, false
	}

	return reference.Unit.node(reference.ID)
}

func (reference typedExpressionRef) nodePtr() (*typedNode, bool) {
	if reference.Unit == nil {
		return nil, false
	}

	return reference.Unit.nodePtr(reference.ID)
}

// typedUnit stores a flat immutable arena. Child expressions are referenced only
// by ExprID so continuations can retain a body without retaining its tree.
type typedUnit struct {
	nodes []typedNode
}

func newTypedUnitWithCapacity(capacity int) *typedUnit {
	if capacity <= 0 {
		return &typedUnit{}
	}

	return &typedUnit{nodes: make([]typedNode, 0, capacity)}
}

type typedNodeChild struct {
	id      ExprID
	present bool
}

func childRef(id ExprID) typedNodeChild {
	return typedNodeChild{id: id, present: true}
}

type typedNodeItem struct {
	id     ExprID
	spread bool
}

type typedNodeMapEntry struct {
	replace       bool
	key           string
	keySpan       SourceSpan
	keyExpression typedNodeChild
	value         ExprID
}

type typedNodeFlags uint8

const (
	typedNodeHasGeneric typedNodeFlags = 1 << iota
	typedNodeHasLambda
)

type typedNode struct {
	kind              typedExpressionKind
	operator          typedOperator
	bool              bool
	sameBinaryOperand bool
	flags             typedNodeFlags
	builtinID         builtinID
	span              SourceSpan
	resolvedType      ResolvedType
	analysisFacts     TypeAnalysisFacts
	text              string
	genericVariable   string
	loopName          string
	items             []typedNodeItem
	entries           []typedNodeMapEntry
	operand           typedNodeChild
	left              typedNodeChild
	right             typedNodeChild
	condition         typedNodeChild
	thenBranch        typedNodeChild
	elseBranch        typedNodeChild
	callee            typedNodeChild
	args              []ExprID
	argNames          []string
	argSpans          []SourceSpan
	parameters        []string
	paramSpans        []SourceSpan
	lambdaTyping      *LambdaTyping
	paths             []string
	removalPaths      [][]removalKey
	optional          bool
	optionalField     bool
	nullableFields    []bool
	fieldSpans        []SourceSpan
	chain             bool
}

func (node typedNode) hasGeneric() bool {
	return node.flags&typedNodeHasGeneric != 0
}

func (node typedNode) hasLambda() bool {
	return node.flags&typedNodeHasLambda != 0
}

func (unit *typedUnit) addNode(node typedNode) ExprID {
	if uint64(len(unit.nodes)) > uint64(^uint32(0)) {
		panic("typed expression arena exceeds the ExprID address range")
	}
	if node.kind == typedExpressionLambda {
		node.flags |= typedNodeHasLambda
	}
	if node.genericVariable != "" || containsLambdaTypeVariableType(node.resolvedType) || analysisFactsHasLambdaTypeVariable(node.analysisFacts) || lambdaTypingHasLambdaTypeVariable(node.lambdaTyping) {
		node.flags |= typedNodeHasGeneric
	}
	propagateChild := func(child typedNodeChild) {
		if child.present {
			if childNode, ok := unit.nodePtr(child.id); ok {
				node.flags |= childNode.flags
			}
		}
	}
	propagateChild(node.operand)
	propagateChild(node.left)
	propagateChild(node.right)
	propagateChild(node.condition)
	propagateChild(node.thenBranch)
	propagateChild(node.elseBranch)
	propagateChild(node.callee)
	for _, item := range node.items {
		if itemNode, ok := unit.nodePtr(item.id); ok {
			node.flags |= itemNode.flags
		}
	}
	for _, entry := range node.entries {
		propagateChild(entry.keyExpression)
		if valueNode, ok := unit.nodePtr(entry.value); ok {
			node.flags |= valueNode.flags
		}
	}
	for _, arg := range node.args {
		if argNode, ok := unit.nodePtr(arg); ok {
			node.flags |= argNode.flags
		}
	}

	id := ExprID(len(unit.nodes)) // #nosec G115 -- the node count is checked against the uint32 limit before conversion.
	unit.nodes = append(unit.nodes, node)

	return id
}

func (unit *typedUnit) setNodeAnalysisFacts(id ExprID, facts TypeAnalysisFacts) {
	node, ok := unit.nodePtr(id)
	if !ok {
		return
	}
	node.analysisFacts = facts
	if analysisFactsHasLambdaTypeVariable(facts) {
		node.flags |= typedNodeHasGeneric
	}
}

func (unit *typedUnit) node(id ExprID) (typedNode, bool) {
	if unit == nil || uint64(id) >= uint64(len(unit.nodes)) {
		return typedNode{}, false
	}

	return unit.nodes[id], true
}

func (unit *typedUnit) nodePtr(id ExprID) (*typedNode, bool) {
	if unit == nil || uint64(id) >= uint64(len(unit.nodes)) {
		return nil, false
	}

	return &unit.nodes[id], true
}

func analysisFactsHasLambdaTypeVariable(facts TypeAnalysisFacts) bool {
	for _, fieldFacts := range facts.Fields {
		if analysisFactsHasLambdaTypeVariable(fieldFacts) {
			return true
		}
	}
	if slices.ContainsFunc(facts.Elements, analysisFactsHasLambdaTypeVariable) {
		return true
	}
	if facts.FunctionInference != nil {
		for _, binding := range facts.FunctionInference.Bindings {
			if containsLambdaTypeVariableType(binding.Type) || analysisFactsHasLambdaTypeVariable(binding.Facts) {
				return true
			}
		}
		if body, ok := facts.FunctionInference.TypedBody.nodePtr(); ok && body.hasGeneric() {
			return true
		}
	}

	return false
}

func lambdaTypingHasLambdaTypeVariable(typing *LambdaTyping) bool {
	if typing == nil {
		return false
	}
	if slices.ContainsFunc(typing.ParameterTypes, containsLambdaTypeVariableType) {
		return true
	}
	if typing.ReturnType != nil && containsLambdaTypeVariableType(*typing.ReturnType) {
		return true
	}
	for _, analysis := range typing.TypeScope {
		if containsLambdaTypeVariableType(analysis.Type) || analysisFactsHasLambdaTypeVariable(analysis.Facts) {
			return true
		}
	}
	if body, ok := typing.InferenceBody.nodePtr(); ok && body.hasGeneric() {
		return true
	}

	return false
}

type typedExpressionKind uint8

const (
	typedExpressionNull typedExpressionKind = iota
	typedExpressionBool
	typedExpressionInteger
	typedExpressionDecimal
	typedExpressionString
	typedExpressionReference
	typedExpressionList
	typedExpressionMap
	typedExpressionIndexAccess
	typedExpressionNot
	typedExpressionConditional
	typedExpressionMatch
	typedExpressionBinary
	typedExpressionLambda
	typedExpressionCall
	typedExpressionDeferredReference
	typedExpressionNode
	typedExpressionFor
	typedExpressionOverlay
	typedExpressionUpdates
	typedExpressionRemoval
)

type typedOperator uint8

const (
	typedOperatorEqual typedOperator = iota
	typedOperatorNotEqual
	typedOperatorLess
	typedOperatorLessEqual
	typedOperatorGreater
	typedOperatorGreaterEqual
	typedOperatorAdd
	typedOperatorSubtract
	typedOperatorMultiply
	typedOperatorDivide
	typedOperatorModulo
	typedOperatorAnd
	typedOperatorOr
	typedOperatorCoalesce
	typedOperatorIn
)

type builtinID string

type typedScalarKind uint8

const (
	typedScalarNull typedScalarKind = iota
	typedScalarBool
	typedScalarInt
	typedScalarDecimal
	typedScalarString
)

type typedScalarType struct {
	kind                typedScalarKind
	constantString      string
	constantStringKnown bool
}

type typedEvaluationContext struct {
	runtimeEnv  map[string]RuntimeValue
	frame       *runtimeFrame
	staticTypes map[string]TypeAnalysis
	types       map[string]ResolvedType
	analysis    *typedAnalysisCache
	stack       map[string]bool
	budget      *functionBudget
	allocations *runtimeAllocationBudget
	sourcePath  string
	module      *ModuleContext
}

func (context typedEvaluationContext) runtimeBinding(name string) (RuntimeValue, bool) {
	if context.frame != nil {
		if value, exists := context.frame.lookup(name); exists {
			return value, true
		}
	}

	value, exists := context.runtimeEnv[name]
	return value, exists
}

func (context typedEvaluationContext) captureRuntimeFrame() *runtimeFrame {
	if context.frame != nil {
		return context.frame
	}

	return newRuntimeRootFrame(context.runtimeEnv)
}

func (context typedEvaluationContext) captureLambdaScope() (map[string]RuntimeValue, *runtimeFrame) {
	if context.frame != nil {
		return nil, context.frame
	}

	return nil, newRuntimeRootFrame(context.runtimeEnv)
}
