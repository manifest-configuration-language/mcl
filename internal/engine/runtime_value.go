package engine

import (
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"slices"

	semtypes "github.com/manifest-configuration-language/mcl/internal/types"
	values "github.com/manifest-configuration-language/mcl/internal/value"
)

// RuntimeValueは解決済みの値と未評価の型付き式を分離して保持します。Valueにはruntime scalarと実行時metadataを格納し、Map/Listの子要素と未評価式はこの構造体に保持します。
type RuntimeValue struct {
	Value         runtimeValueData
	Deferred      *typedContinuation
	Lambda        *typedLambda
	Rule          *RuntimeRule
	RuleResult    *runtimeRuleResult
	ModuleContext *ModuleContext
	List          []RuntimeValue
	Map           []RuntimeEntry
	Base          *RuntimeValue
}

type runtimeValueData struct {
	Kind              Kind
	Span              SourceSpan
	Bool              bool
	Text              string
	SourcePath        string
	OmitSourceSnippet bool
	SourceLocations   []SourceDiagnosticLocation
	Typing            *ValueTyping
	NodeID            *NodeIdentity
	Lifecycle         *Lifecycle
}

func (value runtimeValueData) snapshotValue() Value {
	value = value.cloneMetadata()
	result := Value{
		Kind: value.Kind, Span: value.Span, Bool: value.Bool, Text: value.Text,
		SourcePath: value.SourcePath, SourceLocations: value.SourceLocations,
		NodeID: value.NodeID,
	}
	result.SetTyping(value.Typing)
	if value.Lifecycle != nil {
		result.SetLifecycleMetadata(value.Lifecycle)
	}

	return result
}

func (value runtimeValueData) cloneMetadata() runtimeValueData {
	value.SourceLocations = slices.Clone(value.SourceLocations)
	value.Typing = values.CloneTyping(value.Typing)
	if value.Lifecycle != nil {
		lifecycle := *value.Lifecycle
		value.Lifecycle = &lifecycle
	}

	return value
}

func (value runtimeValueData) lifecycleMetadata() *Lifecycle {
	return value.Lifecycle
}

func (value *runtimeValueData) setLifecycleMetadata(lifecycle *Lifecycle) {
	if lifecycle == nil {
		value.Lifecycle = nil

		return
	}
	value.Lifecycle = lifecycle
}

func (value *runtimeValueData) ensureTyping() *ValueTyping {
	if value.Typing == nil {
		value.Typing = &ValueTyping{}
	}

	return value.Typing
}

type typedLambda struct {
	Parameters     []string
	ParameterSpans []SourceSpan
	Defaults       []typedExpressionRef
	Locals         []typedLocalBinding
	Body           typedExpressionRef
	Scope          map[string]RuntimeValue
	Frame          *runtimeFrame
	ScopeSpan      SourceSpan
	Typing         *LambdaTyping
	ModuleContext  *ModuleContext
}

type typedLocalBinding struct {
	Name       string
	Expression typedExpressionRef
	Annotation *ResolvedType
	Span       SourceSpan
}

type RuntimeRule struct {
	Name                 string
	Identity             *runtimeRuleIdentity
	ParameterDefinitions []RuleParameter
	Requirements         []typedRuleRequirement
	Closure              map[string]RuntimeValue
	StaticTypes          map[string]TypeAnalysis
	Types                map[string]ResolvedType
	ModuleContext        *ModuleContext
}

type runtimeRuleIdentity byte

type typedRuleRequirement struct {
	Expression typedExpressionRef
	Source     string
	Message    string
	SourcePath string
	Line       int
	Span       SourceSpan
}

type runtimeRuleResult struct {
	Failures []RuleFailure
}

type runtimeReference struct {
	Targets []*NodeIdentity
	Path    []string
}

type typedContinuation struct {
	Expression    typedExpression
	Frame         *runtimeFrame
	Rule          *RuntimeRule
	Arguments     []RuntimeValue
	Reference     *runtimeReference
	Binary        *typedBinaryContinuation
	Conditional   *typedConditionalContinuation
	ListOperation *runtimeListOperationContinuation
	Call          *runtimeCallContinuation
	Unary         *typedUnaryContinuation
	Index         *typedIndexContinuation
	For           *typedForContinuation
	Overlay       *typedOverlayContinuation
	Removal       *typedRemovalContinuation
}

type typedUnaryContinuation struct {
	Operand    RuntimeValue
	SourcePath string
	Span       SourceSpan
}

type typedIndexContinuation struct {
	Base       RuntimeValue
	Key        RuntimeValue
	SourcePath string
	Span       SourceSpan
}

func removeRuntimePath(value RuntimeValue, parts []string) (RuntimeValue, error) {
	if len(parts) == 0 {
		return RuntimeValue{}, errors.New("empty removal path")
	}
	if value.Kind() == Node && value.Base != nil {
		base, err := removeRuntimePath(*value.Base, parts)
		if err != nil {
			return RuntimeValue{}, err
		}
		value.Base = &base

		return value, nil
	}
	if value.Kind() != Map {
		return RuntimeValue{}, errors.New("cannot remove a field from a non-map value")
	}
	value.Map = slices.Clone(value.Map)
	index := slices.IndexFunc(value.Map, func(entry RuntimeEntry) bool { return entry.Key == parts[0] })
	if index < 0 {
		return RuntimeValue{}, fmt.Errorf("field %q does not exist", parts[0])
	}
	if len(parts) == 1 {
		value.Map = slices.Delete(value.Map, index, index+1)

		return value, nil
	}
	child, err := removeRuntimePath(value.Map[index].Value, parts[1:])
	if err != nil {
		return RuntimeValue{}, err
	}
	value.Map[index].Value = child

	return value, nil
}

type typedForContinuation struct {
	Source     RuntimeValue
	Unit       *typedUnit
	Body       ExprID
	LoopName   string
	Frame      *runtimeFrame
	SourcePath string
	Span       SourceSpan
}

type typedOverlayContinuation struct {
	Base       RuntimeValue
	Patch      RuntimeValue
	SourcePath string
	Span       SourceSpan
}

type typedRemovalContinuation struct {
	Value      RuntimeValue
	Paths      []string
	SourcePath string
	Span       SourceSpan
}

type typedBinaryContinuation struct {
	Operator        typedOperator
	Left            RuntimeValue
	Right           RuntimeValue
	RightExpression *typedExpressionRef
	Frame           *runtimeFrame
}

type typedConditionalContinuation struct {
	Condition  RuntimeValue
	ThenBranch typedExpressionRef
	ElseBranch typedExpressionRef
	Frame      *runtimeFrame
}

type typedExpressionRef struct {
	Unit *typedUnit
	ID   ExprID
}

func newTypedExpressionRef(expression typedExpression) typedExpressionRef {
	if expression.arenaUnit != nil {
		return typedExpressionRef{Unit: expression.arenaUnit, ID: expression.arenaID}
	}
	unit, id := newTypedUnit(expression)

	return typedExpressionRef{Unit: unit, ID: id}
}

func (reference typedExpressionRef) expression() (typedExpression, bool) {
	if reference.Unit == nil {
		return typedExpression{}, false
	}
	if _, ok := reference.Unit.node(reference.ID); !ok {
		return typedExpression{}, false
	}

	return typedExpression{arenaUnit: reference.Unit, arenaID: reference.ID}, true
}

type runtimeListOperationContinuation struct {
	Name      string
	Arguments []RuntimeValue
}

type runtimeCallContinuation struct {
	Callee    RuntimeValue
	Arguments []RuntimeValue
	Names     []string
}

func (rule RuntimeRule) Parameters() []FunctionTypeParameter {
	parameters := make([]FunctionTypeParameter, len(rule.ParameterDefinitions))
	for index, parameter := range rule.ParameterDefinitions {
		parameters[index] = FunctionTypeParameter{Name: parameter.Name, Type: parameter.Type}
	}

	return parameters
}

// Kindはruntime valueの種類を返します。
func (value RuntimeValue) Kind() Kind {
	return value.Value.Kind
}

// BoolValueはBool値を返します。
func (value RuntimeValue) BoolValue() bool {
	return value.Value.Bool
}

// TextValueはscalar値の文字列表現を返します。
func (value RuntimeValue) TextValue() string {
	return value.Value.Text
}

// IsDeferredは型付き式の評価が残っているかを返します。
func (value RuntimeValue) IsDeferred() bool {
	return value.Deferred != nil
}

func runtimeValueHasDeferred(value RuntimeValue) bool {
	if value.IsDeferred() {
		return true
	}
	if value.Kind() == Node && value.Base != nil {
		return runtimeValueHasDeferred(*value.Base)
	}
	if slices.ContainsFunc(value.List, runtimeValueHasDeferred) {
		return true
	}
	for _, entry := range value.Map {
		if entry.KeyExpression != nil || runtimeValueHasDeferred(entry.Value) {
			return true
		}
	}

	return false
}

// IsRuleResultはRule評価の結果かどうかを返します。
func (value RuntimeValue) IsRuleResult() bool {
	return value.RuleResult != nil
}

// ListItemsはruntime Listの要素を返します。
func (value RuntimeValue) ListItems() []RuntimeValue {
	return value.List
}

// Entriesはruntime Mapのentryを返します。
func (value RuntimeValue) Entries() []RuntimeEntry {
	return value.Map
}

func (value RuntimeValue) MapLookup(key string) (RuntimeValue, bool) {
	index := slices.IndexFunc(value.Map, func(entry RuntimeEntry) bool { return entry.Key == key })
	if index < 0 {
		return RuntimeValue{}, false
	}

	return value.Map[index].Value, true
}

func (value *RuntimeValue) MapSet(key string, replacement RuntimeValue) bool {
	index := slices.IndexFunc(value.Map, func(entry RuntimeEntry) bool { return entry.Key == key })
	if index < 0 {
		return false
	}
	value.Map[index].Value = replacement

	return true
}

func (value RuntimeValue) Metadata() runtimeValueData {
	return value.Value
}

func (value *RuntimeValue) EnsureTyping() *ValueTyping {
	return value.Value.ensureTyping()
}

// NodeIdentityはruntime Nodeのidentityを返します。
func (value RuntimeValue) NodeIdentity() *NodeIdentity {
	return value.Value.NodeID
}

// Sourceはruntime valueのsource pathとspanを返します。
func (value RuntimeValue) Source() (string, SourceSpan) {
	return value.Value.SourcePath, value.Value.Span
}

func cloneRuntimeValueGraph(value RuntimeValue, identities map[*NodeIdentity]*NodeIdentity) RuntimeValue {
	cloned, _ := cloneRuntimeValueGraphWithBudget(value, identities, nil)

	return cloned
}

func cloneRuntimeValueGraphWithBudget(value RuntimeValue, identities map[*NodeIdentity]*NodeIdentity, allocations *runtimeAllocationBudget) (RuntimeValue, error) {
	if err := allocations.consume(runtimeValueGraphSize(value)); err != nil {
		return RuntimeValue{}, err
	}
	if identities == nil {
		identities = make(map[*NodeIdentity]*NodeIdentity)
	}
	var references []*runtimeReference
	state := &runtimeValueCloneState{
		identities: identities,
		references: &references,
		values:     make(map[*RuntimeValue]*RuntimeValue),
		deferred:   make(map[*typedContinuation]*typedContinuation),
		lambdas:    make(map[*typedLambda]*typedLambda),
		frames:     make(map[*runtimeFrame]*runtimeFrame),
		rules:      make(map[*RuntimeRule]*RuntimeRule),
	}
	cloned := state.clone(value)
	for _, reference := range references {
		for index, identity := range reference.Targets {
			if replacement, exists := identities[identity]; exists {
				reference.Targets[index] = replacement
			}
		}
	}

	return cloned, nil
}

func runtimeValueGraphSize(value RuntimeValue) int {
	return runtimeValueGraphSizeActive(value, make(map[any]bool))
}

func runtimeValueGraphSizeActive(value RuntimeValue, active map[any]bool) int {
	count := 1
	for _, item := range value.List {
		count += runtimeValueGraphSizeActive(item, active)
	}
	for _, entry := range value.Map {
		count += runtimeValueGraphSizeActive(entry.Value, active)
		count += runtimeFrameGraphSizeActive(entry.KeyFrame, active)
	}
	if value.Base != nil {
		if !active[value.Base] {
			active[value.Base] = true
			count += runtimeValueGraphSizeActive(*value.Base, active)
		}
	}
	if value.Deferred != nil {
		if !active[value.Deferred] {
			active[value.Deferred] = true
			for _, argument := range value.Deferred.Arguments {
				count += runtimeValueGraphSizeActive(argument, active)
			}
			if listOperation := value.Deferred.ListOperation; listOperation != nil {
				for _, argument := range listOperation.Arguments {
					count += runtimeValueGraphSizeActive(argument, active)
				}
			}
			count += runtimeFrameGraphSizeActive(value.Deferred.Frame, active)
			if binary := value.Deferred.Binary; binary != nil {
				count += runtimeFrameGraphSizeActive(binary.Frame, active)
			}
			if conditional := value.Deferred.Conditional; conditional != nil {
				count += runtimeFrameGraphSizeActive(conditional.Frame, active)
			}
			if unary := value.Deferred.Unary; unary != nil {
				count += runtimeValueGraphSizeActive(unary.Operand, active)
			}
			if index := value.Deferred.Index; index != nil {
				count += runtimeValueGraphSizeActive(index.Base, active)
				count += runtimeValueGraphSizeActive(index.Key, active)
			}
			if loop := value.Deferred.For; loop != nil {
				count += runtimeValueGraphSizeActive(loop.Source, active)
				count += runtimeFrameGraphSizeActive(loop.Frame, active)
			}
			if overlay := value.Deferred.Overlay; overlay != nil {
				count += runtimeValueGraphSizeActive(overlay.Base, active)
				count += runtimeValueGraphSizeActive(overlay.Patch, active)
			}
			if removal := value.Deferred.Removal; removal != nil {
				count += runtimeValueGraphSizeActive(removal.Value, active)
			}
		}
	}
	if value.Lambda != nil {
		if !active[value.Lambda] {
			active[value.Lambda] = true
			for _, captured := range value.Lambda.Scope {
				count += runtimeValueGraphSizeActive(captured, active)
			}
			count += runtimeFrameGraphSizeActive(value.Lambda.Frame, active)
		}
	}
	if value.Rule != nil {
		if !active[value.Rule] {
			active[value.Rule] = true
			for _, captured := range value.Rule.Closure {
				count += runtimeValueGraphSizeActive(captured, active)
			}
		}
	}

	return count
}

func runtimeFrameGraphSizeActive(frame *runtimeFrame, active map[any]bool) int {
	if frame == nil || active[frame] {
		return 0
	}
	active[frame] = true
	count := runtimeFrameGraphSizeActive(frame.parent, active)
	for _, value := range frame.bindings {
		count += runtimeValueGraphSizeActive(value, active)
	}

	return count
}

func runtimeBundleValueWithBudget(artifacts []RuntimeArtifact, sourcePath string, allocations *runtimeAllocationBudget) (RuntimeValue, error) {
	if err := allocations.consume(1); err != nil {
		return RuntimeValue{}, err
	}
	value := RuntimeValue{Value: runtimeValueData{Kind: AdapterBundle, SourcePath: sourcePath}, List: make([]RuntimeValue, len(artifacts))}
	for index, artifact := range artifacts {
		document, err := cloneRuntimeValueGraphWithBudget(artifact.Value, nil, allocations)
		if err != nil {
			return RuntimeValue{}, err
		}
		lifecycle := artifact.Lifecycle
		document.Value.setLifecycleMetadata(&lifecycle)
		value.List[index] = document
	}

	return value, nil
}

type runtimeValueCloneState struct {
	identities map[*NodeIdentity]*NodeIdentity
	references *[]*runtimeReference
	values     map[*RuntimeValue]*RuntimeValue
	deferred   map[*typedContinuation]*typedContinuation
	lambdas    map[*typedLambda]*typedLambda
	frames     map[*runtimeFrame]*runtimeFrame
	rules      map[*RuntimeRule]*RuntimeRule
}

func (state *runtimeValueCloneState) clone(value RuntimeValue) RuntimeValue {
	identities, references := state.identities, state.references
	if value.Value.NodeID != nil {
		identity, exists := identities[value.Value.NodeID]
		if !exists {
			identity = value.Value.NodeID.Clone()
			identities[value.Value.NodeID] = identity
		}
		value.Value.NodeID = identity
	}
	value.Value = value.Value.cloneMetadata()
	value.List = slices.Clone(value.List)
	for index := range value.List {
		value.List[index] = state.clone(value.List[index])
	}
	value.Map = slices.Clone(value.Map)
	for index := range value.Map {
		value.Map[index].KeySourceLocations = slices.Clone(value.Map[index].KeySourceLocations)
		value.Map[index].KeyFrame = state.cloneFrame(value.Map[index].KeyFrame)
		value.Map[index].Value = state.clone(value.Map[index].Value)
		if value.Map[index].KeyExpression != nil {
			keyExpression := *value.Map[index].KeyExpression
			value.Map[index].KeyExpression = &keyExpression
		}
	}
	if value.Base != nil {
		if cloned, exists := state.values[value.Base]; exists {
			value.Base = cloned
		} else {
			base := new(RuntimeValue)
			state.values[value.Base] = base
			*base = state.clone(*value.Base)
			value.Base = base
		}
	}
	if value.Deferred != nil {
		if cloned, exists := state.deferred[value.Deferred]; exists {
			value.Deferred = cloned
		} else {
			deferred := *value.Deferred
			state.deferred[value.Deferred] = &deferred
			deferred.Expression = cloneTypedExpression(deferred.Expression)
			deferred.Arguments = slices.Clone(deferred.Arguments)
			if deferred.Binary != nil {
				binary := *deferred.Binary
				binary.Left = state.clone(binary.Left)
				binary.Right = state.clone(binary.Right)
				binary.Frame = state.cloneFrame(binary.Frame)
				if binary.RightExpression != nil {
					expression := *binary.RightExpression
					binary.RightExpression = &expression
				}
				deferred.Binary = &binary
			}
			if deferred.Conditional != nil {
				conditional := *deferred.Conditional
				conditional.Condition = state.clone(conditional.Condition)
				conditional.Frame = state.cloneFrame(conditional.Frame)
				deferred.Conditional = &conditional
			}
			if deferred.ListOperation != nil {
				listOperation := *deferred.ListOperation
				listOperation.Arguments = slices.Clone(listOperation.Arguments)
				for index := range listOperation.Arguments {
					listOperation.Arguments[index] = state.clone(listOperation.Arguments[index])
				}
				deferred.ListOperation = &listOperation
			}
			if deferred.Call != nil {
				call := *deferred.Call
				call.Callee = state.clone(call.Callee)
				call.Arguments = slices.Clone(call.Arguments)
				for index := range call.Arguments {
					call.Arguments[index] = state.clone(call.Arguments[index])
				}
				call.Names = slices.Clone(call.Names)
				deferred.Call = &call
			}
			if deferred.Unary != nil {
				unary := *deferred.Unary
				unary.Operand = state.clone(unary.Operand)
				deferred.Unary = &unary
			}
			if deferred.Index != nil {
				index := *deferred.Index
				index.Base = state.clone(index.Base)
				index.Key = state.clone(index.Key)
				deferred.Index = &index
			}
			if deferred.For != nil {
				loop := *deferred.For
				loop.Source = state.clone(loop.Source)
				loop.Frame = state.cloneFrame(loop.Frame)
				deferred.For = &loop
			}
			if deferred.Overlay != nil {
				overlay := *deferred.Overlay
				overlay.Base = state.clone(overlay.Base)
				overlay.Patch = state.clone(overlay.Patch)
				deferred.Overlay = &overlay
			}
			if deferred.Removal != nil {
				removal := *deferred.Removal
				removal.Value = state.clone(removal.Value)
				removal.Paths = slices.Clone(removal.Paths)
				deferred.Removal = &removal
			}
			for index := range deferred.Arguments {
				deferred.Arguments[index] = state.clone(deferred.Arguments[index])
			}
			if deferred.Rule != nil {
				deferred.Rule = state.cloneRule(deferred.Rule)
			}
			if deferred.Reference != nil {
				reference := *deferred.Reference
				reference.Targets = slices.Clone(reference.Targets)
				reference.Path = slices.Clone(reference.Path)
				deferred.Reference = &reference
				*references = append(*references, deferred.Reference)
			}
			deferred.Frame = state.cloneFrame(deferred.Frame)
			value.Deferred = &deferred
		}
	}
	if value.RuleResult != nil {
		result := *value.RuleResult
		result.Failures = slices.Clone(result.Failures)
		value.RuleResult = &result
	}
	if value.Lambda != nil {
		if cloned, exists := state.lambdas[value.Lambda]; exists {
			value.Lambda = cloned
		} else {
			lambda := *value.Lambda
			state.lambdas[value.Lambda] = &lambda
			lambda.Parameters = slices.Clone(lambda.Parameters)
			lambda.ParameterSpans = slices.Clone(lambda.ParameterSpans)
			lambda.Defaults = slices.Clone(lambda.Defaults)
			lambda.Locals = slices.Clone(lambda.Locals)
			for index := range lambda.Locals {
				if lambda.Locals[index].Annotation != nil {
					annotation := semtypes.Clone(*lambda.Locals[index].Annotation)
					lambda.Locals[index].Annotation = &annotation
				}
			}
			lambda.Scope = maps.Clone(lambda.Scope)
			for name, captured := range lambda.Scope {
				lambda.Scope[name] = state.clone(captured)
			}
			lambda.Frame = state.cloneFrame(lambda.Frame)
			if lambda.Typing != nil {
				typing := *lambda.Typing
				typing.ParameterTypes = slices.Clone(typing.ParameterTypes)
				typing.TypeScope = maps.Clone(typing.TypeScope)
				if typing.ReturnType != nil {
					returnType := *typing.ReturnType
					typing.ReturnType = &returnType
				}
				if typing.InferenceBody != nil {
					inferenceBody := cloneTypedExpression(*typing.InferenceBody)
					typing.InferenceBody = &inferenceBody
				}
				lambda.Typing = &typing
			}
			if lambda.ModuleContext != nil {
				moduleContext := *lambda.ModuleContext
				lambda.ModuleContext = &moduleContext
			}
			value.Lambda = &lambda
		}
	}
	if value.ModuleContext != nil {
		moduleContext := *value.ModuleContext
		value.ModuleContext = &moduleContext
	}
	if value.Rule != nil {
		value.Rule = state.cloneRule(value.Rule)
	}

	return value
}

func (state *runtimeValueCloneState) cloneFrame(frame *runtimeFrame) *runtimeFrame {
	if frame == nil {
		return nil
	}
	if cloned, exists := state.frames[frame]; exists {
		return cloned
	}
	cloned := &runtimeFrame{bindings: make(map[string]RuntimeValue, len(frame.bindings))}
	state.frames[frame] = cloned
	cloned.parent = state.cloneFrame(frame.parent)
	for name, value := range frame.bindings {
		cloned.bindings[name] = state.clone(value)
	}

	return cloned
}

func (state *runtimeValueCloneState) cloneRule(source *RuntimeRule) *RuntimeRule {
	if cloned, exists := state.rules[source]; exists {
		return cloned
	}
	rule := *source
	state.rules[source] = &rule
	rule.ParameterDefinitions = slices.Clone(rule.ParameterDefinitions)
	rule.Requirements = slices.Clone(rule.Requirements)
	rule.Closure = maps.Clone(rule.Closure)
	for name, captured := range rule.Closure {
		rule.Closure[name] = state.clone(captured)
	}
	rule.StaticTypes = maps.Clone(rule.StaticTypes)
	rule.Types = maps.Clone(rule.Types)
	if rule.ModuleContext != nil {
		moduleContext := *rule.ModuleContext
		rule.ModuleContext = &moduleContext
	}

	return &rule
}

func cloneTypedExpression(expression typedExpression) typedExpression {
	expression.items = slices.Clone(expression.items)
	expression.args = slices.Clone(expression.args)
	expression.argNames = slices.Clone(expression.argNames)
	expression.parameters = slices.Clone(expression.parameters)
	expression.paramSpans = slices.Clone(expression.paramSpans)
	expression.paths = slices.Clone(expression.paths)
	for index := range expression.items {
		expression.items[index] = cloneTypedExpression(expression.items[index])
	}
	for index := range expression.args {
		expression.args[index] = cloneTypedExpression(expression.args[index])
	}
	expression.entries = slices.Clone(expression.entries)
	for index := range expression.entries {
		expression.entries[index].value = cloneTypedExpression(expression.entries[index].value)
		if expression.entries[index].keyExpression != nil {
			keyExpression := cloneTypedExpression(*expression.entries[index].keyExpression)
			expression.entries[index].keyExpression = &keyExpression
		}
	}
	for _, child := range []**typedExpression{&expression.operand, &expression.left, &expression.right, &expression.condition, &expression.thenBranch, &expression.elseBranch, &expression.callee} {
		if *child != nil {
			cloned := cloneTypedExpression(**child)
			*child = &cloned
		}
	}

	return expression
}

type RuntimeEntry struct {
	Key                string
	KeyExpression      *typedExpressionRef
	KeyFrame           *runtimeFrame
	KeySpan            SourceSpan
	KeySourcePath      string
	KeySourceLocations []SourceDiagnosticLocation
	Value              RuntimeValue
}

type RuntimeBundle struct {
	Artifacts          []RuntimeArtifact
	PendingChecks      []RuntimeTypeCheck
	PendingValidations []RuntimeValidation
}

type RuntimeArtifact struct {
	Value     RuntimeValue
	Lifecycle Lifecycle
}

type RuntimeTypeCheck struct {
	Value      RuntimeValue
	Annotation ResolvedType
	Types      map[string]ResolvedType
	Message    string
}

type RuntimeValidation struct {
	Value         RuntimeValue
	Rule          RuntimeRule
	Line          int
	Each          bool
	Output        bool
	SourcePath    string
	Span          SourceSpan
	QueryType     *ResolvedType
	QuerySchema   *ResolvedType
	QueryWhere    *RuntimeValue
	MinMatches    int
	MinMatchesSet bool
	Types         map[string]ResolvedType
}

// EvaluationSessionは再帰評価、値生成、Node参照解決で共有する実行制御状態を保持します。
type EvaluationSession struct {
	Budget           *functionBudget
	Allocations      *runtimeAllocationBudget
	NodeIndex        map[*NodeIdentity]runtimeNodeRecord
	ActiveReferences map[activeReference]bool
	ActiveRules      map[*runtimeRuleIdentity]bool
}

// EvaluationStateはモジュールの環境と一回の実行で共有するEvaluationSessionを結び付けます。
type EvaluationState struct {
	*EvaluationSession
	Environment      map[string]RuntimeValue
	RuntimeFrame     *runtimeFrame
	StaticTypes      map[string]TypeAnalysis
	Parameters       map[string]jsontext.Value
	ParameterSources map[string]ParameterSource
	Types            map[string]ResolvedType
	Stack            map[string]bool
	SourcePath       string
	Module           *ModuleContext
}

func (state *EvaluationState) ensureSession() *EvaluationSession {
	if state.EvaluationSession == nil {
		state.EvaluationSession = &EvaluationSession{}
	}

	return state.EvaluationSession
}

type runtimeAllocationBudget struct {
	values      int
	bytes       int64
	stringBytes int64
}

const (
	maxRuntimeValueAllocations = 1_000_000
	maxRuntimeAdapterYAMLBytes = 64 << 20
	// maxRuntimeStringBytes is the largest String value that evaluation can generate.
	maxRuntimeStringBytes = 16 << 20
	// maxRuntimeGeneratedStringBytes bounds the total size of Strings generated in one evaluation.
	maxRuntimeGeneratedStringBytes = 64 << 20
)

var errRuntimeAllocationLimit = errors.New("RuntimeValue allocation limit exceeded")

func (budget *runtimeAllocationBudget) consume(values int) error {
	if budget == nil || values <= 0 {
		return nil
	}
	if values > maxRuntimeValueAllocations-budget.values {
		return fmt.Errorf("%w: limit is %d", errRuntimeAllocationLimit, maxRuntimeValueAllocations)
	}
	budget.values += values

	return nil
}

func (budget *runtimeAllocationBudget) consumeBytes(size int) error {
	if budget == nil || size <= 0 {
		return nil
	}
	if int64(size) > maxRuntimeAdapterYAMLBytes-budget.bytes {
		return fmt.Errorf("%w: adapter YAML input exceeds %d bytes", errRuntimeAllocationLimit, maxRuntimeAdapterYAMLBytes)
	}
	budget.bytes += int64(size)

	return nil
}

// checkRuntimeStringSize rejects a generated String of size bytes that exceeds the single value limit.
func checkRuntimeStringSize(size int64) error {
	if size > maxRuntimeStringBytes {
		return fmt.Errorf("%w: generated String exceeds %d bytes", errRuntimeAllocationLimit, maxRuntimeStringBytes)
	}

	return nil
}

// consumeString charges a generated String against the single value and cumulative limits.
func (budget *runtimeAllocationBudget) consumeString(size int) error {
	if err := checkRuntimeStringSize(int64(size)); err != nil {
		return err
	}
	if budget == nil || size <= 0 {
		return nil
	}
	if int64(size) > maxRuntimeGeneratedStringBytes-budget.stringBytes {
		return fmt.Errorf("%w: generated Strings exceed %d bytes in total", errRuntimeAllocationLimit, maxRuntimeGeneratedStringBytes)
	}
	budget.stringBytes += int64(size)

	return nil
}

func (budget *runtimeAllocationBudget) chargeValueGraph(value RuntimeValue) error {
	return budget.consume(runtimeValueGraphSize(value))
}

type runtimeNodeRecord struct {
	value     *RuntimeValue
	ancestors []*NodeIdentity
}

// evaluateRuntimeExpressionは型付き式を指定されたEvaluationStateで評価し、deferred syntaxをValueへ保持せずにruntime dataを返します。
func evaluateRuntimeExpression(expression typedExpression, state *EvaluationState) (RuntimeValue, error) {
	if state == nil {
		return RuntimeValue{}, errors.New("evaluation state is nil")
	}
	session := state.ensureSession()
	if state.Allocations == nil {
		session.Allocations = &runtimeAllocationBudget{}
	}
	value, err := expression.evaluate(typedEvaluationContext{
		runtimeEnv:  state.Environment,
		frame:       state.RuntimeFrame,
		staticTypes: state.StaticTypes,
		types:       state.Types,
		stack:       state.Stack,
		budget:      state.Budget, allocations: state.Allocations,
		sourcePath: state.SourcePath, module: state.Module,
	})
	if err != nil {
		return RuntimeValue{}, err
	}

	return value, nil
}

func evaluateTypedContinuation(continuation *typedContinuation, state *EvaluationState) (RuntimeValue, error) {
	if continuation == nil {
		return RuntimeValue{}, errors.New("typed continuation is nil")
	}
	if state == nil {
		return RuntimeValue{}, errors.New("evaluation state is nil")
	}
	session := state.ensureSession()
	if state.Allocations == nil {
		session.Allocations = &runtimeAllocationBudget{}
	}
	environment := state.Environment
	frame := state.RuntimeFrame
	if continuation.Frame != nil {
		environment = nil
		frame = continuation.Frame
	}
	return evaluateTypedExpressionRuntimeInScope(continuation.Expression, state, environment, frame)
}

func evaluateTypedExpressionReference(reference typedExpressionRef, state *EvaluationState, frame *runtimeFrame) (RuntimeValue, error) {
	if state == nil {
		return RuntimeValue{}, errors.New("evaluation state is nil")
	}
	expression, ok := reference.expression()
	if !ok {
		return RuntimeValue{}, errors.New("invalid deferred typed expression ID")
	}
	environment := state.Environment
	if frame != nil {
		environment = nil
	}

	return evaluateTypedExpressionRuntimeInScope(expression, state, environment, frame)
}

// specializeTypedExpressionReference creates a per-call specialization from a shared immutable arena reference.
func specializeTypedExpressionReference(reference typedExpressionRef, substitutions map[string]ResolvedType, types map[string]ResolvedType) (typedExpression, error) {
	expression, ok := reference.expression()
	if !ok {
		return typedExpression{}, errors.New("invalid typed Lambda expression ID")
	}

	return specializeTypedExpression(expression, substitutions, types)
}

func callRuntimeLambda(lambda RuntimeValue, args []RuntimeValue, names []string, state *EvaluationState) (RuntimeValue, error) {
	if lambda.Lambda == nil || state == nil {
		return RuntimeValue{}, errors.New("invalid typed Lambda call")
	}
	state.ensureSession()
	definition := lambda.Lambda
	parameters := make([]FunctionTypeParameter, len(definition.Parameters))
	for index, name := range definition.Parameters {
		parameters[index] = FunctionTypeParameter{Name: name, Optional: index < len(definition.Defaults) && definition.Defaults[index].Unit != nil}
	}
	ordered, assigned, ok := functionCallRuntimeArguments(parameters, args, names)
	if !ok {
		return RuntimeValue{}, errors.New("function call arguments do not match its signature")
	}
	leave, err := state.Budget.enterCall()
	if err != nil {
		return RuntimeValue{}, sourceDiagnostic(lambda.Value.SourcePath, definition.ScopeSpan, err)
	}
	defer leave()
	lambdaTypes := state.Types
	var lambdaAnalysis *TypeAnalysisContext
	if state.Module != nil {
		lambdaAnalysis = state.Module.Analysis
	}
	if definition.Typing != nil && definition.Typing.Types != nil {
		lambdaTypes = definition.Typing.Types
	}
	if definition.ModuleContext != nil {
		lambdaAnalysis = definition.ModuleContext.Analysis
	}
	substitutions := make(map[string]ResolvedType)
	if definition.Typing != nil {
		for index, parameterType := range definition.Typing.ParameterTypes {
			if !assigned[index] || !isLambdaTypeVariable(parameterType) || index >= len(ordered) {
				continue
			}
			argumentAnalysis, known := inferRuntimeValueStaticType(ordered[index])
			if !known {
				return RuntimeValue{}, sourceDiagnostic(lambda.Value.SourcePath, definition.ScopeSpan, errors.New("cannot infer an untyped Lambda parameter at this call"))
			}
			substitutions[parameterType.Name] = argumentAnalysis.Type
		}
	}
	var environment map[string]RuntimeValue
	if definition.Frame != nil {
		environment = make(map[string]RuntimeValue, len(definition.Parameters)+len(definition.Locals))
	} else {
		environment = maps.Clone(definition.Scope)
		if environment == nil {
			environment = make(map[string]RuntimeValue)
		}
	}
	lambdaState := *state
	lambdaState.Environment = environment
	lambdaState.RuntimeFrame = definition.Frame
	for index, parameter := range definition.Parameters {
		if assigned[index] {
			environment[parameter] = ordered[index]
			if lambdaState.RuntimeFrame != nil {
				lambdaState.RuntimeFrame = lambdaState.RuntimeFrame.childBinding(parameter, ordered[index])
			}

			continue
		}

		if index >= len(definition.Defaults) || definition.Defaults[index].Unit == nil {
			return RuntimeValue{}, sourceDiagnostic(lambda.Value.SourcePath, definition.ScopeSpan, fmt.Errorf("missing required argument %q", parameter))
		}
		defaultExpression, err := specializeTypedExpressionReference(definition.Defaults[index], substitutions, lambdaTypes)
		if err != nil {
			return RuntimeValue{}, sourceDiagnostic(lambda.Value.SourcePath, defaultExpression.span, err)
		}
		defaultState := lambdaState
		defaultState.StaticTypes = definition.Typing.TypeScope
		defaultState.Types = lambdaTypes
		defaultState.SourcePath = lambda.Value.SourcePath
		defaultState.Module = definition.ModuleContext
		defaultValue, err := evaluateTypedExpressionRuntime(defaultExpression, &defaultState)
		if err != nil {
			return RuntimeValue{}, err
		}
		ordered[index] = defaultValue
		environment[parameter] = defaultValue
		if lambdaState.RuntimeFrame != nil {
			lambdaState.RuntimeFrame = lambdaState.RuntimeFrame.childBinding(parameter, defaultValue)
		}
	}
	if definition.Typing != nil {
		for index, parameterType := range definition.Typing.ParameterTypes {
			if index >= len(ordered) || isLambdaTypeVariable(parameterType) {
				continue
			}
			if isRuntimeCallable(ordered[index]) {
				continue
			}
			parameterType = semtypes.Substitute(parameterType, substitutions)
			argumentAnalysis, known := inferRuntimeValueStaticType(ordered[index])
			matches, compatible := staticTypeAssignable(argumentAnalysis.Type, parameterType, lambdaTypes, lambdaAnalysis)
			if known && compatible && matches {
				continue
			}
			if err := checkRuntimeType(ordered[index], parameterType, lambdaTypes, make(map[string]bool), lambdaAnalysis); err != nil {
				return RuntimeValue{}, sourceDiagnostic(lambda.Value.SourcePath, definition.ScopeSpan, fmt.Errorf("argument %q: %w", definition.Parameters[index], err))
			}
		}
	}
	types := lambdaTypes
	body, err := specializeTypedExpressionReference(definition.Body, substitutions, types)
	if err != nil {
		return RuntimeValue{}, sourceDiagnostic(lambda.Value.SourcePath, definition.ScopeSpan, err)
	}
	if definition.Typing != nil && definition.Typing.ReturnType != nil {
		returnType := semtypes.Substitute(*definition.Typing.ReturnType, substitutions)
		if staticTypeCompatibility(body.resolvedType, returnType, types).isDefinitelyIncompatible() {
			return RuntimeValue{}, sourceDiagnostic(lambda.Value.SourcePath, definition.ScopeSpan, fmt.Errorf("lambda returns %s, expected %s", staticTypeName(body.resolvedType), staticTypeName(returnType)))
		}
	}
	for index, parameter := range definition.Parameters {
		environment[parameter] = ordered[index]
	}
	childState := lambdaState
	childState.SourcePath = lambda.Value.SourcePath
	childState.Types = lambdaTypes
	if definition.ModuleContext != nil {
		childState.Module = definition.ModuleContext
	}

	for _, local := range definition.Locals {
		expression, err := specializeTypedExpressionReference(local.Expression, substitutions, types)
		if err != nil {
			return RuntimeValue{}, sourceDiagnostic(lambda.Value.SourcePath, expression.span, err)
		}
		value, err := evaluateTypedExpressionRuntime(expression, &childState)
		if err != nil {
			return RuntimeValue{}, err
		}
		if local.Annotation != nil {
			annotation := semtypes.Substitute(*local.Annotation, substitutions)
			checkValue := value
			checkValue.Value.SourcePath = lambda.Value.SourcePath
			checkValue.Value.Span = local.Span
			if err := checkRuntimeType(checkValue, annotation, types, make(map[string]bool), childState.Module.Analysis); err != nil {
				return RuntimeValue{}, sourceDiagnostic(lambda.Value.SourcePath, local.Span, err)
			}
		}
		childState.Environment[local.Name] = value
		if childState.RuntimeFrame != nil {
			childState.RuntimeFrame = childState.RuntimeFrame.childBinding(local.Name, value)
		}
	}

	return evaluateTypedExpressionRuntime(body, &childState)
}

func functionCallRuntimeArguments(parameters []FunctionTypeParameter, args []RuntimeValue, names []string) ([]RuntimeValue, []bool, bool) {
	if len(args) > len(parameters) || len(names) != 0 && len(names) != len(args) {
		return nil, nil, false
	}
	ordered := make([]RuntimeValue, len(parameters))
	assigned := make([]bool, len(parameters))
	named := len(names) != 0
	for index, argument := range args {
		parameterIndex := index
		if named && names[index] != "" {
			parameterIndex = slices.IndexFunc(parameters, func(parameter FunctionTypeParameter) bool { return parameter.Name == names[index] })
			if parameterIndex < 0 {
				return nil, nil, false
			}
		} else if named {
			for parameterIndex < len(assigned) && assigned[parameterIndex] {
				parameterIndex++
			}
		}
		if parameterIndex >= len(ordered) || assigned[parameterIndex] {
			return nil, nil, false
		}
		assigned[parameterIndex] = true
		ordered[parameterIndex] = argument
	}
	for index, parameter := range parameters {
		if !assigned[index] && !parameter.Optional {
			return nil, nil, false
		}
	}

	return ordered, assigned, true
}

func evaluateTypedExpressionRuntime(expression typedExpression, state *EvaluationState) (RuntimeValue, error) {
	if state == nil {
		return RuntimeValue{}, errors.New("evaluation state is nil")
	}
	return evaluateTypedExpressionRuntimeInScope(expression, state, state.Environment, state.RuntimeFrame)
}

func evaluateTypedExpressionRuntimeInScope(expression typedExpression, state *EvaluationState, environment map[string]RuntimeValue, frame *runtimeFrame) (RuntimeValue, error) {
	if state == nil {
		return RuntimeValue{}, errors.New("evaluation state is nil")
	}
	session := state.ensureSession()
	if state.Allocations == nil {
		session.Allocations = &runtimeAllocationBudget{}
	}
	value, err := expression.evaluate(typedEvaluationContext{
		runtimeEnv: environment, frame: frame, staticTypes: state.StaticTypes, types: state.Types,
		stack: state.Stack, budget: state.Budget, allocations: state.Allocations, sourcePath: state.SourcePath, module: state.Module,
	})
	if err != nil {
		return RuntimeValue{}, err
	}

	return value, nil
}

func runtimeValueToValue(value RuntimeValue) (Value, error) {
	if value.Deferred != nil || value.RuleResult != nil || value.Rule != nil {
		return Value{}, errors.New("runtime value cannot be serialized before continuation resolution")
	}
	result := value.Value.snapshotValue()
	if result.Kind == List || result.Kind == AdapterBundle {
		result.List = make([]Value, len(value.List))
		for index, item := range value.List {
			resolved, err := runtimeValueToValue(item)
			if err != nil {
				return Value{}, err
			}
			result.List[index] = resolved
		}
	}
	if result.Kind == Map {
		result.Map = make([]Entry, len(value.Map))
		for index, entry := range value.Map {
			if entry.KeyExpression != nil {
				return Value{}, errors.New("runtime Map entry still has an unevaluated key expression")
			}
			resolved, err := runtimeValueToValue(entry.Value)
			if err != nil {
				return Value{}, err
			}
			result.Map[index] = Entry{
				Key: entry.Key, KeySpan: entry.KeySpan, KeySourcePath: entry.KeySourcePath,
				KeySourceLocations: slices.Clone(entry.KeySourceLocations), Value: resolved,
			}
		}
	}
	if result.Kind == Node && value.Base != nil {
		base, err := runtimeValueToValue(*value.Base)
		if err != nil {
			return Value{}, err
		}
		result.Base = &base
	}

	return result, nil
}

func inferRuntimeValueStaticType(value RuntimeValue) (TypeAnalysis, bool) {
	if value.Deferred != nil {
		return TypeAnalysis{}, false
	}
	if value.Kind() == Node && value.Base != nil {
		baseAnalysis, known := inferRuntimeValueStaticType(*value.Base)
		if known {
			return TypeAnalysis{Type: ResolvedType{Name: typeNode, Arguments: []ResolvedType{baseAnalysis.Type}}}, true
		}

		return TypeAnalysis{}, false
	}
	if value.Value.Typing != nil && (value.Kind() == List || value.Kind() == AdapterBundle) && len(value.List) == 0 {
		for _, provenance := range value.Value.Typing.TypeProvenance {
			resolved, known := resolveStaticAlias(provenance.Type, provenance.Types, make(map[string]bool))
			if known && resolved.Name == typeList {
				return TypeAnalysis{Type: resolved, Facts: TypeAnalysisFacts{Bundle: value.Kind() == AdapterBundle, BundleKnown: true}}, true
			}
		}
	}
	if value.Value.Typing != nil && value.Kind() == Map && len(value.Map) == 0 {
		for _, provenance := range value.Value.Typing.TypeProvenance {
			resolved, known := resolveStaticAlias(provenance.Type, provenance.Types, make(map[string]bool))
			if known && isStaticMapType(resolved, provenance.Types) {
				return TypeAnalysis{Type: resolved}, true
			}
		}
	}
	switch value.Kind() {
	case Null:
		return TypeAnalysis{Type: ResolvedType{Name: typeNull}}, true
	case Bool:
		return TypeAnalysis{Type: ResolvedType{Name: typeBool}}, true
	case Integer:
		return TypeAnalysis{Type: ResolvedType{Name: typeInt}}, true
	case Decimal:
		return TypeAnalysis{Type: ResolvedType{Name: typeDecimal}}, true
	case String:
		return TypeAnalysis{Type: ResolvedType{Name: typeString}, Facts: TypeAnalysisFacts{ConstantString: value.Value.Text, ConstantStringKnown: true}}, true
	case List, AdapterBundle:
		var element ResolvedType
		for index, item := range value.List {
			itemAnalysis, known := inferRuntimeValueStaticType(item)
			if !known {
				return TypeAnalysis{Type: ResolvedType{Name: typeList}, Facts: TypeAnalysisFacts{Bundle: value.Kind() == AdapterBundle, BundleKnown: true}}, true
			}
			if index == 0 {
				element = itemAnalysis.Type
			} else {
				element = joinStaticTypes(element, itemAnalysis.Type)
			}
		}
		if len(value.List) == 0 {
			element = ResolvedType{Name: typeAny}
		}

		return TypeAnalysis{Type: ResolvedType{Name: typeList, Element: &element}, Facts: TypeAnalysisFacts{Bundle: value.Kind() == AdapterBundle, BundleKnown: true}}, true
	case Map:
		fields := make([]TypeField, 0, len(value.Map))
		for _, entry := range value.Map {
			fieldAnalysis, known := inferRuntimeValueStaticType(entry.Value)
			fieldType := ResolvedType{}
			if !known {
			} else {
				fieldType = fieldAnalysis.Type
			}
			fields = append(fields, TypeField{Name: entry.Key, Type: fieldType})
		}

		return TypeAnalysis{Type: ResolvedType{Fields: fields}}, true
	case Function:
		return TypeAnalysis{Type: ResolvedType{Name: typeFunction, SchemaPath: value.Value.Text}}, true
	case Lambda:
		if value.Lambda == nil {
			return TypeAnalysis{}, false
		}
		if value.Lambda.Typing == nil {
			return TypeAnalysis{Type: ResolvedType{Name: typeFunction}}, true
		}
		parameters := make([]FunctionTypeParameter, len(value.Lambda.Parameters))
		for index, name := range value.Lambda.Parameters {
			var parameterType ResolvedType
			if index < len(value.Lambda.Typing.ParameterTypes) {
				parameterType = value.Lambda.Typing.ParameterTypes[index]
			}
			parameters[index] = FunctionTypeParameter{Name: name, Type: parameterType, Optional: index < len(value.Lambda.Defaults) && value.Lambda.Defaults[index].Unit != nil}
		}
		function := ResolvedType{Name: typeFunction, Parameters: parameters, ReturnType: value.Lambda.Typing.ReturnType}
		facts := TypeAnalysisFacts{}
		if value.Lambda.Typing.InferenceBody != nil {
			body := *value.Lambda.Typing.InferenceBody
			facts.FunctionInference = &FunctionInference{TypedBody: &body, Bindings: maps.Clone(value.Lambda.Typing.TypeScope)}
		}

		return TypeAnalysis{Type: function, Facts: facts}, true
	default:
		return TypeAnalysis{}, false
	}
}
