package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

type builtin struct {
	name            string
	module          string
	exportName      string
	parameters      []string
	parameterTypes  []string
	returnType      string
	documentation   string
	inference       builtinInference
	evaluation      builtinEvaluation
	staticInference func([]Expr, []ResolvedType, []bool, map[string]ResolvedType) (ResolvedType, bool, error)
	pureEvaluation  func([]RuntimeValue) (RuntimeValue, error)
	deferred        builtinDeferredEvaluation
}

// StandardLibraryFunction describes the exported names and signature metadata for a standard-library function.
type StandardLibraryFunction struct {
	Module         string
	Name           string
	Parameters     []string
	ParameterTypes []string
	ReturnType     string
	Documentation  string
}

// StandardLibraryFunctions returns metadata for exported standard-library functions.
func StandardLibraryFunctions() []StandardLibraryFunction {
	functions := make([]StandardLibraryFunction, 0, len(builtinRegistry))
	for _, item := range builtinRegistry {
		functions = append(functions, StandardLibraryFunction{
			Module:         item.module,
			Name:           item.exportName,
			Parameters:     append([]string(nil), item.parameters...),
			ParameterTypes: append([]string(nil), item.parameterTypes...),
			ReturnType:     item.returnType,
			Documentation:  item.documentation,
		})
	}

	return functions
}

// LookupStandardLibraryFunction returns metadata for an exported module function.
func LookupStandardLibraryFunction(module, name string) (StandardLibraryFunction, bool) {
	for _, item := range builtinRegistry {
		if item.module == module && item.exportName == name {
			return StandardLibraryFunction{
				Module:         item.module,
				Name:           item.exportName,
				Parameters:     append([]string(nil), item.parameters...),
				ParameterTypes: append([]string(nil), item.parameterTypes...),
				ReturnType:     item.returnType,
				Documentation:  item.documentation,
			}, true
		}
	}

	return StandardLibraryFunction{}, false
}

const (
	stdlibListModule   = "std:list"
	stdlibStringModule = "std:string"
)

type builtinInference uint8

const (
	builtinInferenceStatic builtinInference = iota
	builtinInferenceHigherOrder
	builtinInferenceAdapter
)

type builtinEvaluation uint8

const (
	builtinEvaluationPure builtinEvaluation = iota
	builtinEvaluationHigherOrder
	builtinEvaluationAdapter
)

type builtinDeferredEvaluation uint8

const (
	builtinDeferredEvaluationStandard builtinDeferredEvaluation = iota
	builtinDeferredEvaluationClone
	builtinDeferredEvaluationPredicate
)

var builtinRegistry []builtin

func init() {
	builtinRegistry = []builtin{
		{name: fnLen, exportName: fnLen, parameters: []string{paramValue}, parameterTypes: []string{"String | List<Any> | Map<String, Any>"}, returnType: "Int", documentation: "文字列、リスト、マップの長さを返します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticLenBuiltin, pureEvaluation: evaluateLenBuiltin},
		{name: fnClone, exportName: fnClone, parameters: []string{paramValue}, parameterTypes: []string{"T"}, returnType: "T", documentation: "値のディープコピーを返します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticCloneBuiltin, pureEvaluation: evaluateCloneBuiltin, deferred: builtinDeferredEvaluationClone},
		{name: fnContains, module: stdlibStringModule, exportName: "contains", parameters: []string{"text", "substring"}, parameterTypes: []string{"String", "String"}, returnType: "Bool", documentation: "文字列内の部分文字列を検索します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticContainsBuiltin, pureEvaluation: evaluateContainsBuiltin},
		{name: fnCryptoSHA256, module: "std:crypto", exportName: "sha256", parameters: []string{paramValue, "hexLength"}, parameterTypes: []string{"Any", "Int"}, returnType: "String", documentation: "値を決定的なJSON bytesへ変換し、指定した16進文字数の小文字SHA-256 digestを返します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticCryptoSHA256, pureEvaluation: evaluateCryptoSHA256},
		{name: fnJSONEncode, module: "std:json", exportName: "encode", parameters: []string{paramValue}, parameterTypes: []string{"Any"}, returnType: "String", documentation: "値を決定的なJSON文字列へ変換します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticJSONEncode, pureEvaluation: evaluateJSONEncode},
		{name: fnHashFNV1a64, module: "std:hash", exportName: "fnv1a64", parameters: []string{paramValue}, parameterTypes: []string{"Any"}, returnType: "String", documentation: "値を決定的なJSON bytesへ変換し、非暗号学的なFNV-1a 64-bit digestを小文字16進数で返します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticFNV1a64, pureEvaluation: evaluateFNV1a64},
		{name: fnConcat, module: stdlibListModule, exportName: fnConcat, parameters: []string{"first", "second"}, parameterTypes: []string{"List<T>", "List<T>"}, returnType: "List<T>", documentation: "2つのリストを連結します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticConcatBuiltin, pureEvaluation: evaluateConcatBuiltin},
		{name: fnUnion, module: stdlibListModule, exportName: fnUnion, parameters: []string{"first", "second"}, parameterTypes: []string{"List<T>", "List<T>"}, returnType: "List<T>", documentation: "重複を除きながら2つのリストを結合します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticUnionBuiltin, pureEvaluation: evaluateUnionBuiltin},
		{name: fnFlatten, module: stdlibListModule, exportName: fnFlatten, parameters: []string{paramValues}, parameterTypes: []string{"List<List<T>>"}, returnType: "List<T>", documentation: "リストのリストを1階層平坦化します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticFlattenBuiltin, pureEvaluation: evaluateFlattenBuiltin},
		{name: fnReplaceAt, module: stdlibListModule, exportName: fnReplaceAt, parameters: []string{paramValues, paramIndex, paramValue}, parameterTypes: []string{"List<T>", "Int", "T"}, returnType: "List<T>", documentation: "リストの指定位置にある要素を置き換えます。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticReplaceAtBuiltin, pureEvaluation: evaluateReplaceAtBuiltin},
		{name: fnMergeByKey, module: stdlibListModule, exportName: fnMergeByKey, parameters: []string{"existing", "overrides", paramKey}, parameterTypes: []string{"List<Map<String, Any>>", "List<Map<String, Any>>", "String"}, returnType: "List<Map<String, Any>>", documentation: "指定したキーを使ってマップのリストをマージします。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticMergeByKeyBuiltin, pureEvaluation: evaluateMergeByKeyBuiltin},
		{name: fnMap, module: stdlibListModule, exportName: fnMap, parameters: []string{paramValues, "transform"}, parameterTypes: []string{"List<T>", "(T) -> U"}, returnType: "List<U>", documentation: "リストの各要素に関数を適用します。", inference: builtinInferenceHigherOrder, evaluation: builtinEvaluationHigherOrder},
		{name: fnFlatMap, module: stdlibListModule, exportName: fnFlatMap, parameters: []string{paramValues, "transform"}, parameterTypes: []string{"List<T>", "(T) -> List<U>"}, returnType: "List<U>", documentation: "リストの各要素へListを返す関数を適用し、結果を1段平坦化します。", inference: builtinInferenceHigherOrder, evaluation: builtinEvaluationHigherOrder},
		{name: fnFilter, module: stdlibListModule, exportName: fnFilter, parameters: []string{paramValues, "predicate"}, parameterTypes: []string{"List<T>", "(T) -> Bool"}, returnType: "List<T>", documentation: "条件に一致する要素だけをリストに残します。", inference: builtinInferenceHigherOrder, evaluation: builtinEvaluationHigherOrder, deferred: builtinDeferredEvaluationPredicate},
		{name: fnExactlyOne, module: stdlibListModule, exportName: fnExactlyOne, parameters: []string{paramValues, "predicate"}, parameterTypes: []string{"List<T>", "(T) -> Bool"}, returnType: "T", documentation: "条件に一致する要素が1つであることを確認して返します。", inference: builtinInferenceHigherOrder, evaluation: builtinEvaluationHigherOrder, deferred: builtinDeferredEvaluationPredicate},
		{name: fnFold, module: stdlibListModule, exportName: fnFold, parameters: []string{paramValues, "initial", "combine"}, parameterTypes: []string{"List<T>", "Acc", "(Acc, T) -> Acc"}, returnType: "Acc", documentation: "初期値と関数を使ってリストの要素を1つの値にまとめます。", inference: builtinInferenceHigherOrder, evaluation: builtinEvaluationHigherOrder},
		{name: fnMapKeys, module: "std:map", exportName: "keys", parameters: []string{"mapping"}, parameterTypes: []string{"Map<String, Any>"}, returnType: "List<String>", documentation: "マップのキーを辞書順のList<String>で返します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticMapKeysBuiltin, pureEvaluation: evaluateMapKeysBuiltin},
		{name: fnStringSplit, module: stdlibStringModule, exportName: "split", parameters: []string{"text", "separator"}, parameterTypes: []string{"String", "String"}, returnType: "List<String>", documentation: "文字列を区切り文字列で分割し、List<String>で返します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticStringSplitBuiltin, pureEvaluation: evaluateStringSplitBuiltin},
		{name: fnKeyOf, module: "std:map", exportName: fnKeyOf, parameters: []string{"mapping", paramKey}, parameterTypes: []string{"Map<String, Any>", "String"}, returnType: "String", documentation: "マップに指定したキーが存在することを確認し、そのキーを返します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticKeyOfBuiltin, pureEvaluation: evaluateKeyOfBuiltin},
		{name: fnStringJoin, module: stdlibStringModule, exportName: "join", parameters: []string{paramValues, "separator"}, parameterTypes: []string{"List<String>", "String"}, returnType: "String", documentation: "StringのListを指定したseparatorで連結します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticStringJoinBuiltin, pureEvaluation: evaluateStringJoinBuiltin},
		{name: fnStringTrim, module: stdlibStringModule, exportName: "trim", parameters: []string{paramValue}, parameterTypes: []string{"String"}, returnType: "String", documentation: "文字列の前後にあるUnicode whitespaceを削除します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticStringTrimBuiltin, pureEvaluation: evaluateStringTrimBuiltin},
		{name: fnKustomizeBuild, module: "std:kustomize", exportName: "build", parameters: []string{paramSource, paramRevision, "directory"}, parameterTypes: []string{"String", "String", "String"}, returnType: "List<Map<String, Any>>", documentation: "指定したKustomizeディレクトリをビルドします。", inference: builtinInferenceAdapter, evaluation: builtinEvaluationAdapter},
		{name: fnManifestLoad, module: "std:manifest", exportName: "load", parameters: []string{paramSource}, parameterTypes: []string{"String"}, returnType: "List<Map<String, Any>>", documentation: "指定したソースからManifestを読み込みます。", inference: builtinInferenceAdapter, evaluation: builtinEvaluationAdapter},
		{name: fnManifestMerge, module: "std:manifest", exportName: "merge", parameters: []string{"base", "patch"}, parameterTypes: []string{"Map<String, Any>", "Map<String, Any>"}, returnType: "Map<String, Any>", documentation: "Kubernetes Schema のマージ規則に従ってリソースを合成します。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferManifestMerge},
		{name: fnManifestLoadOne, module: "std:manifest", exportName: "loadOne", parameters: []string{paramSource}, parameterTypes: []string{"String"}, returnType: "Any", documentation: "指定したソースから単一のManifestを読み込みます。", inference: builtinInferenceAdapter, evaluation: builtinEvaluationAdapter},
		{name: fnHelmRelease, module: "std:helm", exportName: "releaseFromHelmfile", parameters: []string{"file", "name", "namespace"}, parameterTypes: []string{"String", "String", "String"}, returnType: "{ source: Any, options: Map<String, Any> }", documentation: "静的なHelmfileのリリースからsourceとoptionsを取得します。", inference: builtinInferenceAdapter, evaluation: builtinEvaluationAdapter},
		{name: fnHelmRender, module: "std:helm", exportName: "render", parameters: []string{paramSource, "options"}, parameterTypes: []string{"String | Map<String, Any>", "Map<String, Any>"}, returnType: "List<Map<String, Any>>", documentation: "指定したHelmチャートをレンダリングします。", inference: builtinInferenceAdapter, evaluation: builtinEvaluationAdapter},
		{name: "lifecycle.withIdentity", module: "std:lifecycle", exportName: "withIdentity", parameters: []string{paramValue, "identity"}, parameterTypes: []string{"T", "String"}, returnType: "T", documentation: "Lifecycleが設定された値に操作間で共通の論理キーを設定します。同じArtifactには同じキー、異なるArtifactには異なるキーを指定してください。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticLifecycleWithIdentity, pureEvaluation: lifecycleWithIdentity},
		{name: fnLifecycleAttach, module: "std:lifecycle", exportName: "attach", parameters: []string{paramValue, "options"}, parameterTypes: []string{"T", "Map<String, Any>"}, returnType: "T", documentation: "値にLifecycleイベントを関連付けます。", inference: builtinInferenceStatic, evaluation: builtinEvaluationPure, staticInference: inferStaticLifecycleAttachBuiltin, pureEvaluation: lifecycleAttach},
	}
}

// IsPrelude reports whether a builtin is visible without a module binding.
func IsPrelude(name string) bool {
	item, ok := builtinByName(name)
	return ok && item.module == ""
}

func builtinByName(name string) (builtin, bool) {
	for _, item := range builtinRegistry {
		if item.name == name {
			return item, true
		}
	}

	return builtin{}, false
}

func standardRuntimeLibrary(path string) ([]RuntimeEntry, bool) {
	entries := make([]RuntimeEntry, 0)
	knownModule := false
	for _, item := range builtinRegistry {
		if item.module != path {
			continue
		}
		knownModule = true
		entries = append(entries, RuntimeEntry{Key: item.exportName, Value: RuntimeValue{Value: runtimeValueData{Kind: Function, Text: item.name}}})
	}

	return entries, knownModule
}

func callRuntimeStandard(name string, arguments []RuntimeValue, names []string, state *EvaluationState) (RuntimeValue, error) {
	item, exists := builtinByName(name)
	if !exists {
		return RuntimeValue{}, fmt.Errorf("unknown standard function %q", name)
	}
	ordered, _, err := functionCallRuntimeArguments(builtinParameters(item), arguments, names)
	if err != nil {
		return RuntimeValue{}, err
	}
	if name == fnManifestMerge {
		if state == nil || len(ordered) != 2 {
			return RuntimeValue{}, errors.New("manifest.merge expects a resource and a patch")
		}
		base, patch := ordered[0], ordered[1]
		if shouldDeferKubernetesSchemaMerge(base, state.Module) {
			return RuntimeValue{Value: runtimeValueData{Kind: Null, SourcePath: state.SourcePath}, Deferred: &typedContinuation{Overlay: &typedOverlayContinuation{Base: base, Patch: patch, SourcePath: state.SourcePath, Kubernetes: true}}}, nil
		}
		value, err := mergeManifest(base, patch, state)
		if err == nil {
			err = runtimeAllocationBudgetOf(state).chargeValueGraph(value)
		}
		return value, err
	}
	if item.pureEvaluation != nil {
		if name == fnClone {
			if len(ordered) != 1 {
				return RuntimeValue{}, fmt.Errorf("%s expects 1 arguments", name)
			}
			identities := make(map[*NodeIdentity]*NodeIdentity)

			return cloneRuntimeValueGraphWithBudget(ordered[0], identities, runtimeAllocationBudgetOf(state))
		}
		value, err := item.pureEvaluation(ordered)
		if err == nil && (value.Kind() == List || value.Kind() == Map || value.Kind() == AdapterBundle) {
			err = runtimeAllocationBudgetOf(state).chargeValueGraph(value)
		}
		if err == nil && value.Kind() == String {
			err = runtimeAllocationBudgetOf(state).consumeString(len(value.TextValue()))
		}

		return value, err
	}
	if item.evaluation == builtinEvaluationAdapter {
		return callRuntimeAdapter(name, ordered, state)
	}
	if state == nil {
		return RuntimeValue{}, errors.New("evaluation state is nil")
	}
	value, err := callRuntimeHigherOrder(name, ordered, state)
	if err == nil && (value.Kind() == List || value.Kind() == Map || value.Kind() == AdapterBundle) {
		err = runtimeAllocationBudgetOf(state).chargeValueGraph(value)
	}

	return value, err
}

func evaluateCryptoSHA256(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 2 {
		return RuntimeValue{}, errors.New("crypto.sha256 expects a value and hexLength")
	}
	if arguments[1].Kind() != Integer {
		return RuntimeValue{}, errors.New("crypto.sha256 hexLength must be an Integer")
	}
	length, err := strconv.Atoi(arguments[1].Value.Text)
	if err != nil || length < 1 || length > sha256.Size*2 {
		return RuntimeValue{}, fmt.Errorf("crypto.sha256 hexLength must be between 1 and %d", sha256.Size*2)
	}
	value, err := runtimeValueAsJSON(arguments[0])
	if err != nil {
		return RuntimeValue{}, fmt.Errorf("crypto.sha256 value: %w", err)
	}
	encoded, err := jsonv2.Marshal(value, jsonv2.Deterministic(true))
	if err != nil {
		return RuntimeValue{}, fmt.Errorf("encode crypto.sha256 value: %w", err)
	}
	digest := sha256.Sum256(encoded)

	return RuntimeValue{Value: runtimeValueData{Kind: String, Text: hex.EncodeToString(digest[:])[:length]}}, nil
}

func evaluateJSONEncode(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 1 {
		return RuntimeValue{}, errors.New("json.encode expects a value")
	}
	value, err := runtimeValueAsJSON(arguments[0])
	if err != nil {
		return RuntimeValue{}, fmt.Errorf("json.encode value: %w", err)
	}
	encoded, err := jsonv2.Marshal(value, jsonv2.Deterministic(true))
	if err != nil {
		return RuntimeValue{}, fmt.Errorf("encode json.encode value: %w", err)
	}

	return RuntimeValue{Value: runtimeValueData{Kind: String, Text: string(encoded)}}, nil
}

func evaluateFNV1a64(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 1 {
		return RuntimeValue{}, errors.New("hash.fnv1a64 expects a value")
	}
	value, err := runtimeValueAsJSON(arguments[0])
	if err != nil {
		return RuntimeValue{}, fmt.Errorf("hash.fnv1a64 value: %w", err)
	}
	encoded, err := jsonv2.Marshal(value, jsonv2.Deterministic(true))
	if err != nil {
		return RuntimeValue{}, fmt.Errorf("encode hash.fnv1a64 value: %w", err)
	}
	hasher := fnv.New64a()
	if _, err := hasher.Write(encoded); err != nil {
		return RuntimeValue{}, fmt.Errorf("hash.fnv1a64 value: %w", err)
	}

	return RuntimeValue{Value: runtimeValueData{Kind: String, Text: fmt.Sprintf("%016x", hasher.Sum64())}}, nil
}

func runtimeAllocationBudgetOf(state *EvaluationState) *runtimeAllocationBudget {
	if state == nil {
		return nil
	}
	state.ensureSession()
	if state.Allocations == nil {
		state.Allocations = &runtimeAllocationBudget{}
	}

	return state.Allocations
}

func callRuntimeAdapter(name string, arguments []RuntimeValue, state *EvaluationState) (RuntimeValue, error) {
	if state == nil || state.Module == nil {
		return RuntimeValue{}, errors.New("adapter evaluation requires module context")
	}
	switch name {
	case fnKustomizeBuild:
		return kustomizeBuild(arguments, state)
	case fnManifestLoad:
		return manifestLoad(arguments, state)
	case fnManifestLoadOne:
		return manifestLoadOne(arguments, state)
	case fnHelmRelease:
		return helmReleaseFromHelmfile(arguments, state)
	case fnHelmRender:
		return helmRender(arguments, state)
	default:
		return RuntimeValue{}, fmt.Errorf("unknown adapter function %q", name)
	}
}

func callRuntimeHigherOrder(name string, arguments []RuntimeValue, state *EvaluationState) (RuntimeValue, error) {
	if len(arguments) == 0 {
		return RuntimeValue{}, fmt.Errorf("%s expects a List as its first argument", name)
	}
	items, isList := runtimeListValue(arguments[0])
	if !isList {
		return RuntimeValue{}, fmt.Errorf("%s expects a List as its first argument", name)
	}
	if name == fnMap || name == fnFlatMap || name == fnFilter || name == fnExactlyOne {
		if len(arguments) != 2 || !isRuntimeCallable(arguments[1]) {
			argumentKind := "predicate"
			if name == fnMap || name == fnFlatMap {
				argumentKind = "transform"
			}

			return RuntimeValue{}, fmt.Errorf("%s expects a List and a %s", name, argumentKind)
		}
		if name == fnExactlyOne {
			var match RuntimeValue
			matches := 0
			for index, value := range items.List {
				if err := state.Budget.consumeIteration(); err != nil {
					path, span := arguments[0].Source()

					return RuntimeValue{}, sourceDiagnostic(path, span, err)
				}
				predicate, err := callRuntimeCallable(arguments[1], []RuntimeValue{value}, state)
				if err != nil {
					return RuntimeValue{}, fmt.Errorf("exactlyOne item %d: %w", index, err)
				}
				if predicate.IsDeferred() {
					return deferredRuntimeListOperation(name, arguments), nil
				}
				if predicate.Kind() != Bool {
					return RuntimeValue{}, fmt.Errorf("exactlyOne predicate for item %d returned %s, expected Bool", index, kindName(predicate.Kind()))
				}
				if predicate.Value.Bool {
					match, matches = value, matches+1
				}
			}
			if matches != 1 {
				return RuntimeValue{}, fmt.Errorf("exactlyOne found %d matching values, expected exactly one", matches)
			}

			return match, nil
		}
		result := RuntimeValue{Value: runtimeListResultMetadata(arguments[0]), List: make([]RuntimeValue, 0, len(items.List))}
		for index, value := range items.List {
			if err := state.Budget.consumeIteration(); err != nil {
				path, span := arguments[0].Source()

				return RuntimeValue{}, sourceDiagnostic(path, span, err)
			}
			transformed, err := callRuntimeCallable(arguments[1], []RuntimeValue{value}, state)
			if err != nil {
				return RuntimeValue{}, fmt.Errorf("%s item %d: %w", name, index, err)
			}
			if name == fnMap {
				result.List = append(result.List, transformed)

				continue
			}
			if name == fnFlatMap {
				if transformed.IsDeferred() {
					return deferredRuntimeListOperation(name, arguments), nil
				}
				group, isGroupList := runtimeListValue(transformed)
				if !isGroupList {
					return RuntimeValue{}, fmt.Errorf("%s transform for item %d returned %s, expected a List", name, index, kindName(transformed.Kind()))
				}
				if err := runtimeAllocationBudgetOf(state).consume(len(group.List)); err != nil {
					return RuntimeValue{}, err
				}
				result.List = append(result.List, group.List...)

				continue
			}
			if transformed.IsDeferred() {
				return deferredRuntimeListOperation(name, arguments), nil
			}
			if transformed.Kind() != Bool {
				return RuntimeValue{}, fmt.Errorf("filter predicate for item %d returned %s, expected Bool", index, kindName(transformed.Kind()))
			}
			if transformed.Value.Bool {
				result.List = append(result.List, value)
			}
		}

		return result, nil
	}
	if name != fnFold || len(arguments) != 3 || !isRuntimeCallable(arguments[2]) {
		return RuntimeValue{}, errors.New("fold expects a List, an initial value, and a lambda")
	}
	accumulator := arguments[1]
	for index, value := range items.List {
		if err := state.Budget.consumeIteration(); err != nil {
			path, span := arguments[0].Source()

			return RuntimeValue{}, sourceDiagnostic(path, span, err)
		}
		var err error
		accumulator, err = callRuntimeCallable(arguments[2], []RuntimeValue{accumulator, value}, state)
		if err != nil {
			return RuntimeValue{}, fmt.Errorf("fold item %d: %w", index, err)
		}
	}

	return accumulator, nil
}

func deferredRuntimeListOperation(name string, arguments []RuntimeValue) RuntimeValue {
	return RuntimeValue{
		Value: runtimeValueData{Kind: Null},
		Deferred: &typedContinuation{ListOperation: &runtimeListOperationContinuation{
			Name: name, Arguments: slices.Clone(arguments),
		}},
	}
}

func isRuntimeCallable(value RuntimeValue) bool {
	return value.Lambda != nil || value.Kind() == Function
}

func callRuntimeCallable(function RuntimeValue, arguments []RuntimeValue, state *EvaluationState) (RuntimeValue, error) {
	if function.Lambda != nil {
		return callRuntimeLambda(function, arguments, nil, state)
	}
	if function.Kind() != Function {
		return RuntimeValue{}, fmt.Errorf("cannot call a %s value", kindName(function.Kind()))
	}
	if function.ModuleContext != nil {
		if state == nil {
			return RuntimeValue{}, errors.New("evaluation state is nil")
		}
		moduleState := *state
		moduleState.Module = function.ModuleContext
		state = &moduleState
	}

	return callRuntimeStandard(function.Value.Text, arguments, nil, state)
}

func evaluateMergeByKeyBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 3 {
		return RuntimeValue{}, fmt.Errorf("%s expects 3 arguments", fnMergeByKey)
	}

	return mergeByKey(arguments[0], arguments[1], arguments[2])
}

func evaluateKeyOfBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 2 {
		return RuntimeValue{}, fmt.Errorf("%s expects 2 arguments", fnKeyOf)
	}
	mapping, key := arguments[0], arguments[1]
	if mapping.Kind() != Map || key.Kind() != String {
		return RuntimeValue{}, errors.New("keyOf expects a Map and a String")
	}
	for _, entry := range mapping.Entries() {
		if entry.Key == key.Value.Text {
			return key, nil
		}
	}
	available := make([]string, 0, len(mapping.Entries()))
	for _, entry := range mapping.Entries() {
		available = append(available, entry.Key)
	}

	return RuntimeValue{}, fmt.Errorf("key %q does not exist; available keys: %s", key.Value.Text, strings.Join(available, ", "))
}

func evaluateConcatBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	return evaluateListCombinationBuiltin(fnConcat, arguments, false)
}

func evaluateUnionBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	return evaluateListCombinationBuiltin(fnUnion, arguments, true)
}

func evaluateFlattenBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 1 {
		return RuntimeValue{}, fmt.Errorf("%s expects 1 argument", fnFlatten)
	}
	outer, isList := runtimeListValue(arguments[0])
	if !isList {
		return RuntimeValue{}, fmt.Errorf("%s expects a List of Lists", fnFlatten)
	}

	capacity := 0
	for index, group := range outer.List {
		items, groupIsList := runtimeListValue(group)
		if !groupIsList {
			return RuntimeValue{}, fmt.Errorf("%s expects each item to be a List (item %d is %s)", fnFlatten, index, kindName(group.Kind()))
		}
		capacity += len(items.List)
	}

	result := RuntimeValue{Value: runtimeListResultMetadata(outer), List: make([]RuntimeValue, 0, capacity)}
	for _, group := range outer.List {
		items, _ := runtimeListValue(group)
		result.List = append(result.List, items.List...)
	}

	return result, nil
}

func evaluateListCombinationBuiltin(name string, arguments []RuntimeValue, deduplicate bool) (RuntimeValue, error) {
	if len(arguments) != 2 {
		return RuntimeValue{}, fmt.Errorf("%s expects 2 arguments", name)
	}
	left, right := arguments[0], arguments[1]
	leftItems, leftIsList := runtimeListValue(left)
	rightItems, rightIsList := runtimeListValue(right)
	if !leftIsList || !rightIsList {
		return RuntimeValue{}, fmt.Errorf("%s expects two Lists", name)
	}
	result := RuntimeValue{Value: runtimeListResultMetadata(left), List: make([]RuntimeValue, 0, len(leftItems.List)+len(rightItems.List))}
	seen := make(map[string][]RuntimeValue)
	unindexed := make([]RuntimeValue, 0)
	for _, item := range append(slices.Clone(leftItems.List), rightItems.List...) {
		if deduplicate {
			if err := requireRuntimeComparable(item); err != nil {
				return RuntimeValue{}, fmt.Errorf("%s: %w", name, err)
			}
			fingerprint, indexable := runtimeMergeKeyFingerprint(item)
			duplicate := false
			if indexable {
				for _, existing := range seen[fingerprint] {
					if equalRuntimeValues(existing, item) {
						duplicate = true

						break
					}
				}
				if !duplicate {
					duplicate = slices.ContainsFunc(unindexed, func(existing RuntimeValue) bool { return equalRuntimeValues(existing, item) })
				}
			} else {
				duplicate = slices.ContainsFunc(result.List, func(existing RuntimeValue) bool { return equalRuntimeValues(existing, item) })
			}
			if duplicate {
				continue
			}
			if indexable {
				seen[fingerprint] = append(seen[fingerprint], item)
			} else {
				unindexed = append(unindexed, item)
			}
		}
		result.List = append(result.List, item)
	}

	return result, nil
}

func evaluateReplaceAtBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 3 {
		return RuntimeValue{}, fmt.Errorf("%s expects 3 arguments", fnReplaceAt)
	}
	list, index := arguments[0], arguments[1]
	items, isList := runtimeListValue(list)
	if !isList || index.Kind() != Integer {
		return RuntimeValue{}, errors.New("replaceAt expects a List and an Integer index")
	}
	position, err := strconv.Atoi(index.Value.Text)
	if err != nil || position < 0 || position >= len(items.List) {
		return RuntimeValue{}, fmt.Errorf("replaceAt index %q is out of range", index.Value.Text)
	}
	result := RuntimeValue{Value: runtimeListResultMetadata(list), List: slices.Clone(items.List)}
	result.List[position] = arguments[2]

	return result, nil
}

func evaluateCloneBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 1 {
		return RuntimeValue{}, fmt.Errorf("%s expects 1 arguments", fnClone)
	}

	identities := make(map[*NodeIdentity]*NodeIdentity)

	return cloneRuntimeValueGraph(arguments[0], identities), nil
}

func evaluateContainsBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 2 || arguments[0].Kind() != String || arguments[1].Kind() != String {
		return RuntimeValue{}, errors.New("string.contains expects two Strings")
	}
	return RuntimeValue{Value: runtimeValueData{Kind: Bool, Bool: strings.Contains(arguments[0].TextValue(), arguments[1].TextValue())}}, nil
}

func evaluateStringTrimBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 1 {
		return RuntimeValue{}, fmt.Errorf("%s expects 1 argument", fnStringTrim)
	}
	value := runtimeNodeContents(arguments[0])
	if value.Kind() != String {
		return RuntimeValue{}, fmt.Errorf("%s expects a String", fnStringTrim)
	}

	return RuntimeValue{Value: runtimeValueData{Kind: String, Text: strings.TrimSpace(value.TextValue())}}, nil
}

func evaluateStringJoinBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 2 {
		return RuntimeValue{}, fmt.Errorf("%s expects a List<String> and a String separator", fnStringJoin)
	}
	values, isList := runtimeListValue(arguments[0])
	if !isList {
		return RuntimeValue{}, fmt.Errorf("%s expects a List<String>", fnStringJoin)
	}
	separator := runtimeNodeContents(arguments[1])
	if separator.Kind() != String {
		return RuntimeValue{}, fmt.Errorf("%s separator must be a String", fnStringJoin)
	}
	parts := make([]string, len(values.List))
	size := int64(len(separator.TextValue())) * int64(max(len(values.List)-1, 0))
	for index, item := range values.List {
		item = runtimeNodeContents(item)
		if item.Kind() != String {
			return RuntimeValue{}, fmt.Errorf("%s item %d must be a String", fnStringJoin, index)
		}
		parts[index] = item.TextValue()
		size += int64(len(parts[index]))
		if err := checkRuntimeStringSize(size); err != nil {
			return RuntimeValue{}, fmt.Errorf("%s: %w", fnStringJoin, err)
		}
	}

	return RuntimeValue{Value: runtimeValueData{Kind: String, Text: strings.Join(parts, separator.TextValue())}}, nil
}

func evaluateLenBuiltin(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 1 {
		return RuntimeValue{}, fmt.Errorf("%s expects 1 arguments", fnLen)
	}
	var length int
	arguments = []RuntimeValue{runtimeNodeContents(arguments[0])}
	switch arguments[0].Kind() {
	case String:
		length = utf8.RuneCountInString(arguments[0].Value.Text)
	case List, AdapterBundle:
		items, ok := runtimeListValue(arguments[0])
		if !ok {
			return RuntimeValue{}, errors.New("adapter Bundle must contain a List")
		}
		length = len(items.List)
	case Map:
		length = len(arguments[0].Entries())
	default:
		return RuntimeValue{}, fmt.Errorf("len does not accept %s", kindName(arguments[0].Kind()))
	}

	return RuntimeValue{Value: runtimeValueData{Kind: Integer, Text: strconv.Itoa(length)}}, nil
}

func mergeByKey(base, overrides, key RuntimeValue) (RuntimeValue, error) {
	baseItems, baseIsList := runtimeListValue(base)
	overrideItems, overridesAreList := runtimeListValue(overrides)
	if !baseIsList || !overridesAreList || key.Kind() != String {
		return RuntimeValue{}, errors.New("mergeByKey expects two Lists and a String key")
	}
	if err := validateRuntimeMergeKeys(baseItems.List, key.Value.Text); err != nil {
		return RuntimeValue{}, fmt.Errorf("base list: %w", err)
	}
	if err := validateRuntimeMergeKeys(overrideItems.List, key.Value.Text); err != nil {
		return RuntimeValue{}, fmt.Errorf("override list: %w", err)
	}
	result := RuntimeValue{Value: runtimeListResultMetadata(base), List: slices.Clone(baseItems.List)}
	indices := make(map[string][]int, len(result.List))
	linear := false
	for index, item := range result.List {
		itemKey, _ := runtimeMapValue(item, key.Value.Text)
		if fingerprint, ok := runtimeMergeKeyFingerprint(itemKey); ok {
			indices[fingerprint] = append(indices[fingerprint], index)
		} else {
			linear = true
		}
	}
	for _, override := range overrideItems.List {
		overrideKey, exists := runtimeMapValue(override, key.Value.Text)
		if !exists {
			return RuntimeValue{}, fmt.Errorf("mergeByKey item is missing key %q", key.Value.Text)
		}
		fingerprint, indexable := runtimeMergeKeyFingerprint(overrideKey)
		found := false
		if linear || !indexable {
			linear = true
			for index, existing := range result.List {
				existingKey, _ := runtimeMapValue(existing, key.Value.Text)
				if !equalRuntimeValues(existingKey, overrideKey) {
					continue
				}
				merged, err := mergeWithPolicy(existing, override, false)
				if err != nil {
					return RuntimeValue{}, err
				}
				result.List[index] = merged
				found = true

				break
			}
		} else {
			for _, index := range indices[fingerprint] {
				existing := result.List[index]
				existingKey, _ := runtimeMapValue(existing, key.Value.Text)
				if !equalRuntimeValues(existingKey, overrideKey) {
					continue
				}
				merged, err := mergeWithPolicy(existing, override, false)
				if err != nil {
					return RuntimeValue{}, err
				}
				result.List[index] = merged
				found = true

				break
			}
		}
		if !found {
			return RuntimeValue{}, fmt.Errorf("mergeByKey override has no matching base item for key %q", key.Value.Text)
		}
	}

	return result, nil
}

func lifecycleWithIdentity(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 2 {
		return RuntimeValue{}, errors.New("lifecycle.withIdentity expects 2 arguments")
	}
	value := arguments[0]
	lifecycle := value.Metadata().lifecycleMetadata()
	if lifecycle == nil {
		return RuntimeValue{}, errors.New("lifecycle.withIdentity requires lifecycle metadata")
	}
	if arguments[1].Kind() != String || arguments[1].Value.Text == "" {
		return RuntimeValue{}, errors.New("lifecycle.withIdentity identity must be a non-empty String")
	}
	if lifecycle.Identity != "" {
		return RuntimeValue{}, errors.New("lifecycle.withIdentity cannot replace an existing identity")
	}
	updatedLifecycle := *lifecycle
	updatedLifecycle.Identity = arguments[1].Value.Text
	value.Value.setLifecycleMetadata(&updatedLifecycle)

	return value, nil
}

func lifecycleAttach(arguments []RuntimeValue) (RuntimeValue, error) {
	if len(arguments) != 2 {
		return RuntimeValue{}, errors.New("lifecycle.attach expects a value and AttachOptions")
	}
	value := arguments[0]
	if runtimeMapContents(value).Kind() != Map || value.Kind() == AdapterBundle {
		return RuntimeValue{}, errors.New("lifecycle.attach expects a Map value")
	}
	if value.Metadata().lifecycleMetadata() != nil {
		return RuntimeValue{}, errors.New("lifecycle.attach cannot replace existing lifecycle metadata")
	}
	options := runtimeNodeContents(arguments[1])
	if err := checkRuntimeType(options, lifecycleOptionsType(), nil, make(map[string]bool)); err != nil {
		return RuntimeValue{}, fmt.Errorf("lifecycle.attach options: %w", err)
	}
	lifecycle, err := checkedLifecycle(options)
	if err != nil {
		return RuntimeValue{}, err
	}
	value.Value.setLifecycleMetadata(lifecycle)
	return value, nil
}

func checkedLifecycle(options RuntimeValue) (*Lifecycle, error) {
	eventValues, _ := options.MapLookup("events")
	priorityValue, _ := options.MapLookup("priority")
	wait, _ := options.MapLookup("wait")
	cleanupValues, _ := options.MapLookup("cleanup")
	if (eventValues.Kind() != List && eventValues.Kind() != AdapterBundle) || len(eventValues.ListItems()) == 0 {
		return nil, errors.New("lifecycle.attach events must be a non-empty List")
	}
	lifecycle := &Lifecycle{Priority: 0}
	for _, event := range eventValues.ListItems() {
		if event.Kind() != String || !validLifecycleEvent(event.Value.Text) || event.Value.Text == phaseMain {
			return nil, errors.New("lifecycle.attach contains an invalid event")
		}
		if slices.Contains(lifecycle.Events, event.Value.Text) {
			return nil, fmt.Errorf("lifecycle.attach event %q is duplicated", event.Value.Text)
		}
		lifecycle.Events = append(lifecycle.Events, event.Value.Text)
	}
	if priorityValue.Kind() != Integer {
		return nil, errors.New("lifecycle.attach priority must be an Integer")
	}
	priority, err := strconv.ParseInt(priorityValue.Value.Text, 10, 64)
	if err != nil {
		return nil, errors.New("lifecycle.attach priority is outside the supported range")
	}
	lifecycle.Priority = priority
	if wait.Kind() != Bool {
		return nil, errors.New("lifecycle.attach wait must be a Bool")
	}
	lifecycle.Wait = wait.Value.Bool
	if cleanupValues.Kind() != List && cleanupValues.Kind() != AdapterBundle {
		return nil, errors.New("lifecycle.attach cleanup must be a List")
	}
	for _, cleanup := range cleanupValues.ListItems() {
		if cleanup.Kind() != String {
			return nil, errors.New("lifecycle.attach cleanup must contain only Strings")
		}
		switch cleanup.Value.Text {
		case cleanupBeforeNextRun, cleanupOnSuccess, cleanupOnFailure:
		default:
			return nil, fmt.Errorf("lifecycle.attach has an unsupported cleanup policy %q", cleanup.Value.Text)
		}
		if slices.Contains(lifecycle.Cleanup, cleanup.Value.Text) {
			return nil, fmt.Errorf("lifecycle.attach cleanup policy %q is duplicated", cleanup.Value.Text)
		}
		lifecycle.Cleanup = append(lifecycle.Cleanup, cleanup.Value.Text)
	}
	return lifecycle, nil
}

func validateRuntimeMergeKeys(values []RuntimeValue, key string) error {
	keys := make(map[string][]RuntimeValue, len(values))
	prior := make([]RuntimeValue, 0, len(values))
	linear := false
	for _, value := range values {
		if runtimeMapContents(value).Kind() != Map {
			return errors.New("list items must be Maps")
		}
		itemKey, exists := runtimeMapValue(value, key)
		if !exists {
			return fmt.Errorf("item is missing key %q", key)
		}
		if err := requireRuntimeComparable(itemKey); err != nil {
			return fmt.Errorf("key %q: %w", key, err)
		}
		fingerprint, indexable := runtimeMergeKeyFingerprint(itemKey)
		if linear || !indexable {
			linear = true
			for _, existing := range prior {
				if equalRuntimeValues(existing, itemKey) {
					return fmt.Errorf("duplicate value for key %q", key)
				}
			}
		} else {
			for _, existing := range keys[fingerprint] {
				if equalRuntimeValues(existing, itemKey) {
					return fmt.Errorf("duplicate value for key %q", key)
				}
			}
			keys[fingerprint] = append(keys[fingerprint], itemKey)
		}
		prior = append(prior, itemKey)
	}

	return nil
}

func runtimeMergeKeyFingerprint(value RuntimeValue) (string, bool) {
	var builder strings.Builder
	if !writeRuntimeMergeKeyFingerprint(&builder, value) {
		return "", false
	}

	return builder.String(), true
}

func writeRuntimeMergeKeyFingerprint(builder *strings.Builder, value RuntimeValue) bool {
	kind := value.Kind()
	if kind == AdapterBundle {
		// equalRuntimeValuesはListとAdapterBundleを同じ比較対象として扱います。
		kind = List
	}
	builder.WriteByte(byte(kind))
	switch value.Kind() {
	case Null:
		return true
	case Node:
		if value.NodeIdentity() == nil {
			return false
		}
		text := fmt.Sprintf("%p", value.NodeIdentity())
		builder.WriteString(strconv.Itoa(len(text)))
		builder.WriteByte(':')
		builder.WriteString(text)
	case Bool:
		builder.WriteString(strconv.FormatBool(value.Value.Bool))
	case Integer, String:
		builder.WriteString(strconv.Itoa(len(value.Value.Text)))
		builder.WriteByte(':')
		builder.WriteString(value.Value.Text)
	case Decimal:
		decimalValue, err := parseRuntimeDecimal(value.Value.Text)
		if err != nil {
			return false
		}
		if err := validateRuntimeDecimal(decimalValue); err != nil {
			return false
		}
		text := decimalValue.String()
		builder.WriteString(strconv.Itoa(len(text)))
		builder.WriteByte(':')
		builder.WriteString(text)
	case List, AdapterBundle:
		items, ok := runtimeListValue(value)
		if !ok {
			return false
		}
		builder.WriteString(strconv.Itoa(len(items.List)))
		builder.WriteByte(':')
		for _, item := range items.List {
			if !writeRuntimeMergeKeyFingerprint(builder, item) {
				return false
			}
		}
	case Map:
		builder.WriteString(strconv.Itoa(len(value.Entries())))
		builder.WriteByte(':')
		keys := make([]string, 0, len(value.Entries()))
		seen := make(map[string]struct{}, len(value.Entries()))
		for _, entry := range value.Entries() {
			if _, exists := seen[entry.Key]; exists {
				return false
			}
			seen[entry.Key] = struct{}{}
			keys = append(keys, entry.Key)
		}
		slices.Sort(keys)
		for _, key := range keys {
			builder.WriteString(strconv.Itoa(len(key)))
			builder.WriteByte(':')
			builder.WriteString(key)
			item, _ := runtimeMapValue(value, key)
			if !writeRuntimeMergeKeyFingerprint(builder, item) {
				return false
			}
		}
	default:
		return false
	}

	return true
}

// runtimeListValueは読み取り用のList viewを返します。Nodeは内容を透過して扱います。
func runtimeListValue(value RuntimeValue) (RuntimeValue, bool) {
	value = runtimeNodeContents(value)

	return runtimeStrictListValue(value)
}

// runtimeStrictListValueはNodeを透過せず、値そのものがListである場合だけ返します。
func runtimeStrictListValue(value RuntimeValue) (RuntimeValue, bool) {
	if value.Kind() != List && value.Kind() != AdapterBundle {
		return RuntimeValue{}, false
	}

	return value, true
}

func runtimeListResultMetadata(value RuntimeValue) runtimeValueData {
	metadata := runtimeNodeContents(value).Metadata()
	metadata.Kind = List
	metadata.setLifecycleMetadata(nil)

	return metadata
}

func runtimeMapContents(value RuntimeValue) RuntimeValue {
	for value.Kind() == Node && value.Base != nil {
		value = *value.Base
	}

	return value
}

func runtimeMapValue(value RuntimeValue, key string) (RuntimeValue, bool) {
	value = runtimeMapContents(value)

	return value.MapLookup(key)
}

func mapValue(value Value, key string) (Value, bool) {
	for _, entry := range value.Map {
		if entry.Key == key {
			return entry.Value, true
		}
	}

	return Value{}, false
}

func equalRuntimeValues(left, right RuntimeValue) bool {
	leftItems, leftIsList := runtimeStrictListValue(left)
	rightItems, rightIsList := runtimeStrictListValue(right)
	if leftIsList && rightIsList {
		if len(leftItems.List) != len(rightItems.List) {
			return false
		}
		for index := range leftItems.List {
			if !equalRuntimeValues(leftItems.List[index], rightItems.List[index]) {
				return false
			}
		}

		return true
	}
	if left.Kind() != right.Kind() {
		return false
	}
	switch left.Kind() {
	case Null:
		return true
	case Node:
		return left.NodeIdentity() != nil && left.NodeIdentity() == right.NodeIdentity()
	case Bool:
		return left.Value.Bool == right.Value.Bool
	case Decimal:
		leftDecimal, leftErr := parseRuntimeDecimal(left.Value.Text)
		rightDecimal, rightErr := parseRuntimeDecimal(right.Value.Text)

		return leftErr == nil && rightErr == nil && compareRuntimeDecimals(leftDecimal, rightDecimal) == 0
	case Integer, String:
		return left.Value.Text == right.Value.Text
	case List, AdapterBundle:
		return false
	case Map:
		if len(left.Entries()) != len(right.Entries()) {
			return false
		}
		for _, entry := range left.Entries() {
			other, exists := runtimeMapValue(right, entry.Key)
			if !exists || !equalRuntimeValues(entry.Value, other) {
				return false
			}
		}

		return true
	default:
		return false
	}
}

func mergeRuntimeValues(base, patch RuntimeValue, budgets ...*functionBudget) (RuntimeValue, error) {
	return mergeWithPolicy(base, patch, true, budgets...)
}

func mergeWithPolicy(base, patch RuntimeValue, kubernetes bool, budgets ...*functionBudget) (RuntimeValue, error) {
	var budget *functionBudget
	if len(budgets) > 0 {
		budget = budgets[0]
	}
	if err := budget.consumeStep(); err != nil {
		return RuntimeValue{}, err
	}
	if patch.Kind() == Null {
		patch.Value.OmitSourceSnippet = patch.Value.OmitSourceSnippet || base.Metadata().OmitSourceSnippet
		patch.Value.SourceLocations = mergedOverrideSourceLocations(base.Metadata(), patch.Metadata())
		inheritRuntimeTypeProvenance(&patch, base, patch)
		if err := validateRuntimeInheritedConstraints(patch); err != nil {
			return RuntimeValue{}, err
		}

		return patch, nil
	}
	baseContents, patchContents := runtimeMapContents(base), runtimeMapContents(patch)
	if err := validateMergeResourceGVK(baseContents, patchContents); kubernetes && err != nil {
		return RuntimeValue{}, err
	}
	if base.Kind() == Node && base.Base != nil {
		if base.Value.Resource != "" {
			for _, entry := range patchContents.Map {
				if entry.Key == "apiVersion" || entry.Key == "kind" {
					return RuntimeValue{}, errors.New("cannot override a resource apiVersion or kind")
				}
			}
		}
		merged, err := mergeWithPolicy(*base.Base, patch, kubernetes, budget)
		if err != nil {
			return RuntimeValue{}, err
		}
		base.Base = &merged
		base.Value.OmitSourceSnippet = base.Value.OmitSourceSnippet || merged.Metadata().OmitSourceSnippet

		return base, nil
	}
	if patch.updates != nil {
		return patch.updates.apply(base)
	}
	listKindsMatch := (baseContents.Kind() == List || baseContents.Kind() == AdapterBundle) && (patchContents.Kind() == List || patchContents.Kind() == AdapterBundle)
	if baseContents.Kind() != patchContents.Kind() && !listKindsMatch {
		return RuntimeValue{}, mergeKindMismatch{message: fmt.Sprintf("cannot merge %s with %s; use an explicit replacement", kindName(base.Kind()), kindName(patch.Kind()))}
	}
	metadata := base.Metadata().lifecycleMetadata()
	if metadata == nil {
		metadata = patch.Metadata().lifecycleMetadata()
	}
	switch baseContents.Kind() {
	case Map:
		if schema := runtimeSchemaType(baseContents); kubernetes && schema != nil {
			if schema.TopologyError != "" {
				return RuntimeValue{}, runtimeSchemaMergeError(baseContents, fmt.Errorf("invalid merge schema: %s", schema.TopologyError))
			}
			if schema.MapType != "" && schema.MapType != "atomic" && schema.MapType != "granular" {
				return RuntimeValue{}, runtimeSchemaMergeError(baseContents, fmt.Errorf("invalid map type %q", schema.MapType))
			}
			if schema.MapType == "atomic" {
				replacement := patch
				replacementContents := runtimeNodeContentsPointer(&replacement)
				replacementContents.Value.OmitSourceSnippet = baseContents.Metadata().OmitSourceSnippet || patchContents.Metadata().OmitSourceSnippet
				replacementContents.Value.setLifecycleMetadata(metadata)
				replacementContents.Value.SourceLocations = mergedOverrideSourceLocations(baseContents.Metadata(), patchContents.Metadata())
				inheritRuntimeTypeProvenance(&replacement, baseContents, patchContents)
				if err := validateRuntimeInheritedConstraints(replacement); err != nil {
					return RuntimeValue{}, err
				}
				return replacement, nil
			}
		}
		result := RuntimeValue{Value: baseContents.Metadata(), Map: slices.Clone(baseContents.Map)}
		result.Value.OmitSourceSnippet = baseContents.Metadata().OmitSourceSnippet || patchContents.Metadata().OmitSourceSnippet
		result.Value.SourceLocations = mergedSourceLocations(baseContents.Metadata(), patchContents.Metadata())
		indices := make(map[string]int, len(result.Map))
		for index, entry := range result.Map {
			if _, exists := indices[entry.Key]; !exists {
				indices[entry.Key] = index
			}
		}
		for _, override := range patchContents.Map {
			if err := budget.consumeStep(); err != nil {
				return RuntimeValue{}, err
			}
			index, exists := indices[override.Key]
			if exists {
				if override.Replace {
					replacement := override.Value
					existing := result.Map[index].Value
					if (existing.Kind() == List || existing.Kind() == AdapterBundle) && (replacement.Kind() == List || replacement.Kind() == AdapterBundle) {
						replacement.Value.Kind = existing.Kind()
					}
					if replacement.Metadata().lifecycleMetadata() == nil {
						replacement.Value.setLifecycleMetadata(existing.Metadata().lifecycleMetadata())
					}
					replacement.Value.SourceLocations = mergedOverrideSourceLocations(existing.Metadata(), replacement.Metadata())
					inheritRuntimeTypeProvenance(&replacement, existing, replacement)
					if err := validateRuntimeInheritedConstraints(replacement); err != nil {
						return RuntimeValue{}, fmt.Errorf("field %q: %w", override.Key, err)
					}
					result.Map[index] = mergeRuntimeEntrySourceLocations(result.Map[index], override)
					result.Map[index].Value = replacement

					continue
				}
				existing := result.Map[index].Value
				merged, err := mergeWithPolicy(existing, override.Value, kubernetes, budget)
				if err != nil {
					return RuntimeValue{}, fmt.Errorf("field %q: %w", override.Key, err)
				}
				result.Map[index] = mergeRuntimeEntrySourceLocations(result.Map[index], override)
				result.Map[index].Value = merged

				continue
			}
			if override.Replace {
				return RuntimeValue{}, fmt.Errorf("replace requires an existing field %q", override.Key)
			}
			if err := checkNewSubtree(override.Value); err != nil {
				return RuntimeValue{}, err
			}
			indices[override.Key] = len(result.Map)
			result.Map = append(result.Map, override)
		}
		result.Value.setLifecycleMetadata(metadata)
		inheritRuntimeTypeProvenance(&result, baseContents, patchContents)
		if err := validateRuntimeInheritedConstraints(result); err != nil {
			return RuntimeValue{}, err
		}

		return result, nil
	case List, AdapterBundle:
		if baseContents.Kind() != patchContents.Kind() && baseContents.Kind() == AdapterBundle {
			patchContents.Value.Kind = AdapterBundle
		}
		if kubernetes {
			if merged, handled, err := mergeKubernetesList(baseContents, patchContents, budget); handled || err != nil {
				if err != nil {
					return RuntimeValue{}, err
				}
				merged.Value.OmitSourceSnippet = baseContents.Metadata().OmitSourceSnippet || patchContents.Metadata().OmitSourceSnippet
				merged.Value.setLifecycleMetadata(metadata)
				merged.Value.SourceLocations = mergedOverrideSourceLocations(baseContents.Metadata(), patchContents.Metadata())
				inheritRuntimeTypeProvenance(&merged, baseContents, patchContents)
				if err := validateRuntimeInheritedConstraints(merged); err != nil {
					return RuntimeValue{}, err
				}

				return merged, nil
			}
		}
		replacement := patch
		replacementContents := runtimeNodeContentsPointer(&replacement)
		replacementContents.Value.Kind = patchContents.Kind()
		replacementContents.Value.OmitSourceSnippet = baseContents.Metadata().OmitSourceSnippet || patchContents.Metadata().OmitSourceSnippet
		replacementContents.Value.setLifecycleMetadata(metadata)
		replacementContents.Value.SourceLocations = mergedOverrideSourceLocations(baseContents.Metadata(), patchContents.Metadata())
		inheritRuntimeTypeProvenance(&replacement, baseContents, patchContents)
		if err := validateRuntimeInheritedConstraints(replacement); err != nil {
			return RuntimeValue{}, err
		}

		return replacement, nil
	case Bool, Integer, Decimal, String:
		patchContents.Value.Kind = baseContents.Kind()
		patchContents.Value.setLifecycleMetadata(metadata)
		patchContents.Value.SourceLocations = mergedOverrideSourceLocations(baseContents.Metadata(), patchContents.Metadata())
		inheritRuntimeTypeProvenance(&patchContents, baseContents, patchContents)
		if err := validateRuntimeInheritedConstraints(patchContents); err != nil {
			return RuntimeValue{}, err
		}

		return patchContents, nil
	case Null:
		return RuntimeValue{}, fmt.Errorf("cannot replace Null with %s using with", kindName(patchContents.Kind()))
	default:
		return RuntimeValue{}, fmt.Errorf("cannot merge %s", kindName(baseContents.Kind()))
	}
}

// Inserting a new subtree must not bypass the presence check of any
// nested replace entry. A replacement is never ordinary user data.
func checkNewSubtree(value RuntimeValue) error {
	if value.updates != nil {
		return errors.New("update requires an existing List")
	}
	for _, entry := range runtimeMapContents(value).Map {
		if entry.Replace {
			return sourceDiagnostic(entry.KeySourcePath, entry.KeySpan, fmt.Errorf("replace requires an existing field %q", entry.Key))
		}
		if err := checkNewSubtree(entry.Value); err != nil {
			return err
		}
	}
	return nil
}

func validateMergeResourceGVK(base, patch RuntimeValue) error {
	provenance := runtimeSchemaProvenance(base)
	if provenance == nil || provenance.Path != "" || len(provenance.PathSegments) != 0 {
		return nil
	}
	baseVersion, baseHasVersion := runtimeStringField(base, "apiVersion")
	baseKind, baseHasKind := runtimeStringField(base, "kind")
	patchVersion, patchHasVersion := runtimeStringField(patch, "apiVersion")
	patchKind, patchHasKind := runtimeStringField(patch, "kind")
	if baseHasVersion && baseHasKind {
		effectiveVersion, effectiveKind := baseVersion, baseKind
		if patchHasVersion {
			effectiveVersion = patchVersion
		}
		if patchHasKind {
			effectiveKind = patchKind
		}
		if effectiveVersion != baseVersion || effectiveKind != baseKind {
			return fmt.Errorf("cannot merge Kubernetes resources with different GVKs %s/%s and %s/%s", baseVersion, baseKind, effectiveVersion, effectiveKind)
		}
	}
	return nil
}

func runtimeSchemaType(value RuntimeValue) *ResolvedType {
	typing := value.Metadata().Typing
	if typing == nil || typing.SchemaProvenance == nil {
		return nil
	}

	return typing.SchemaProvenance.Type
}

func runtimeSchemaMergeError(value RuntimeValue, err error) error {
	provenance := runtimeSchemaProvenance(value)
	if provenance == nil {
		return err
	}
	path := provenance.ResourceType
	if provenance.Path != "" {
		path += "." + provenance.Path
	}
	return fmt.Errorf("kubernetes schema %s: %w", path, err)
}

func mergeKubernetesList(base, patch RuntimeValue, budget *functionBudget) (RuntimeValue, bool, error) {
	schema := runtimeSchemaType(base)
	if schema == nil {
		return RuntimeValue{}, false, nil
	}
	locationError := func(err error) error { return runtimeSchemaMergeError(base, err) }
	if schema.TopologyError != "" {
		return RuntimeValue{}, true, locationError(fmt.Errorf("invalid merge schema: %s", schema.TopologyError))
	}
	topology := schema.ListType
	if topology == "" {
		for _, strategy := range schema.PatchStrategy {
			if strategy != "merge" && strategy != "retainKeys" {
				return RuntimeValue{}, true, locationError(fmt.Errorf("unsupported Kubernetes patch strategy %q", strategy))
			}
		}
		mergeStrategy := slices.Contains(schema.PatchStrategy, "merge")
		if len(schema.ListMapKeys) > 0 && !mergeStrategy {
			return RuntimeValue{}, true, locationError(errors.New("invalid Kubernetes list schema: list map keys require list type map or legacy merge strategy"))
		}
		if schema.PatchMergeKey != "" && !mergeStrategy {
			return RuntimeValue{}, true, locationError(errors.New("invalid Kubernetes list schema: patch merge key is set without merge strategy"))
		}
		if mergeStrategy && schema.Element != nil && schemaTypeIsMap(*schema.Element) {
			if schema.PatchMergeKey == "" {
				return RuntimeValue{}, true, locationError(errors.New("invalid Kubernetes list schema: map merge strategy requires a patch merge key"))
			}
			if _, exists := schemaFieldType(*schema.Element, schema.PatchMergeKey); !exists {
				return RuntimeValue{}, true, locationError(fmt.Errorf("invalid Kubernetes list schema: patch merge key %q is not an element field", schema.PatchMergeKey))
			}
			topology, schema.ListMapKeys = "map", []string{schema.PatchMergeKey}
		} else if mergeStrategy && schema.Element != nil && !schemaTypeIsMap(*schema.Element) {
			topology = "set"
		}
	}
	if topology == "" {
		topology = "atomic"
	}
	if topology != "map" && len(schema.ListMapKeys) > 0 {
		return RuntimeValue{}, true, locationError(fmt.Errorf("invalid Kubernetes list schema: list map keys are not valid with list type %q", topology))
	}
	switch topology {
	case "atomic":
		return RuntimeValue{}, false, nil
	case "set":
		items := slices.Clone(base.List)
		if err := validateUniqueSetValues(items, "base", budget); err != nil {
			return RuntimeValue{}, true, locationError(err)
		}
		if err := validateUniqueSetValues(patch.List, "patch", budget); err != nil {
			return RuntimeValue{}, true, locationError(err)
		}
		for _, candidate := range patch.List {
			if err := budget.consumeStep(); err != nil {
				return RuntimeValue{}, true, err
			}
			found := false
			for _, existing := range items {
				if err := budget.consumeStep(); err != nil {
					return RuntimeValue{}, true, err
				}
				equal, err := equalKubernetesSetValues(existing, candidate, budget)
				if err != nil {
					return RuntimeValue{}, true, err
				}
				if equal {
					found = true
					break
				}
			}
			if !found {
				items = append(items, candidate)
			}
		}
		base.List = items
		return base, true, nil
	case "map":
		if len(schema.ListMapKeys) == 0 || schema.Element == nil {
			return RuntimeValue{}, true, locationError(errors.New("invalid Kubernetes list map schema: missing list map keys or element schema"))
		}
		items := slices.Clone(base.List)
		if err := validateUniqueListMapKeys(items, schema.ListMapKeys, *schema.Element, "base", budget); err != nil {
			return RuntimeValue{}, true, locationError(err)
		}
		if err := validateUniqueListMapKeys(patch.List, schema.ListMapKeys, *schema.Element, "patch", budget); err != nil {
			return RuntimeValue{}, true, locationError(err)
		}
		for patchIndex, candidate := range patch.List {
			if err := budget.consumeStep(); err != nil {
				return RuntimeValue{}, true, err
			}
			key, err := kubernetesListMapKey(candidate, schema.ListMapKeys, *schema.Element, budget)
			if err != nil {
				return RuntimeValue{}, true, fmt.Errorf("patch list element %d: %w", patchIndex+1, err)
			}
			match := -1
			for index, existing := range items {
				if err := budget.consumeStep(); err != nil {
					return RuntimeValue{}, true, err
				}
				existingKey, keyErr := kubernetesListMapKey(existing, schema.ListMapKeys, *schema.Element, budget)
				if keyErr != nil {
					return RuntimeValue{}, true, fmt.Errorf("base list element %d: %w", index+1, keyErr)
				}
				equal, compareErr := equalRuntimeKeyTuples(key, existingKey, budget)
				if compareErr != nil {
					return RuntimeValue{}, true, compareErr
				}
				if equal {
					match = index
				}
			}
			if match >= 0 {
				merged, mergeErr := mergeRuntimeValues(items[match], candidate, budget)
				if mergeErr != nil {
					return RuntimeValue{}, true, fmt.Errorf("list element %d: %w", patchIndex+1, mergeErr)
				}
				items[match] = merged
			} else {
				items = append(items, candidate)
			}
		}
		base.List = items
		return base, true, nil
	default:
		return RuntimeValue{}, true, locationError(fmt.Errorf("invalid Kubernetes list type %q", topology))
	}
}

func schemaTypeIsMap(schema ResolvedType) bool {
	return schema.Name == typeMap || schema.Fields != nil || schema.OpenRecord
}

func validateUniqueSetValues(items []RuntimeValue, side string, budget *functionBudget) error {
	for index, item := range items {
		if err := budget.consumeStep(); err != nil {
			return err
		}
		for previous := range index {
			if err := budget.consumeStep(); err != nil {
				return err
			}
			equal, err := equalKubernetesSetValues(items[previous], item, budget)
			if err != nil {
				return err
			}
			if equal {
				return runtimeValueDiagnostic(item, fmt.Errorf("duplicate Kubernetes set value in %s list at elements %d and %d", side, previous+1, index+1))
			}
		}
	}
	return nil
}

func validateUniqueListMapKeys(items []RuntimeValue, keys []string, elementSchema ResolvedType, side string, budget *functionBudget) error {
	seen := make([][]RuntimeValue, 0, len(items))
	for index, item := range items {
		if err := budget.consumeStep(); err != nil {
			return err
		}
		key, err := kubernetesListMapKey(item, keys, elementSchema, budget)
		if err != nil {
			return runtimeValueDiagnostic(item, fmt.Errorf("%s list element %d: %w", side, index+1, err))
		}
		for previous, existing := range seen {
			if err := budget.consumeStep(); err != nil {
				return err
			}
			equal, err := equalRuntimeKeyTuples(existing, key, budget)
			if err != nil {
				return err
			}
			if equal {
				return runtimeValueDiagnostic(item, fmt.Errorf("duplicate Kubernetes list map key in %s list at elements %d and %d", side, previous+1, index+1))
			}
		}
		seen = append(seen, key)
	}
	return nil
}

func runtimeValueDiagnostic(value RuntimeValue, err error) error {
	metadata := value.Metadata()
	if metadata.SourcePath == "" || metadata.Span.End <= metadata.Span.Start {
		return err
	}
	return sourceDiagnostic(metadata.SourcePath, metadata.Span, err)
}

func kubernetesListMapKey(value RuntimeValue, keys []string, elementSchema ResolvedType, budget *functionBudget) ([]RuntimeValue, error) {
	contents := runtimeMapContents(value)
	if contents.Kind() != Map {
		return nil, errors.New("expected a map element")
	}
	result := make([]RuntimeValue, len(keys))
	for index, name := range keys {
		if err := budget.consumeStep(); err != nil {
			return nil, err
		}
		key, exists := contents.MapLookup(name)
		if !exists {
			fieldSchema, known := schemaFieldType(elementSchema, name)
			if known && fieldSchema.DefaultSet {
				defaultValue, err := runtimeValueFromJSON(jsontext.Value(fieldSchema.DefaultJSON), name, ParameterSource{}, false)
				if err != nil {
					return nil, fmt.Errorf("invalid default for list map key %q: %w", name, err)
				}
				result[index] = defaultValue
				continue
			}
			return nil, fmt.Errorf("missing list map key %q", name)
		}
		if key.Kind() == Null {
			return nil, fmt.Errorf("missing list map key %q", name)
		}
		result[index] = key
	}
	return result, nil
}

func equalRuntimeKeyTuples(left, right []RuntimeValue, budget *functionBudget) (bool, error) {
	if len(left) != len(right) {
		return false, nil
	}
	for index := range left {
		equal, err := equalKubernetesSetValues(left[index], right[index], budget)
		if err != nil {
			return false, err
		}
		if !equal {
			return false, nil
		}
	}
	return true, nil
}

func equalKubernetesSetValues(left, right RuntimeValue, budget *functionBudget) (bool, error) {
	if err := budget.consumeStep(); err != nil {
		return false, err
	}
	left, right = runtimeMapContents(left), runtimeMapContents(right)
	if left.Kind() != right.Kind() {
		return false, nil
	}
	switch left.Kind() {
	case Map:
		if len(left.Entries()) != len(right.Entries()) {
			return false, nil
		}
		for _, entry := range left.Entries() {
			if err := budget.consumeStep(); err != nil {
				return false, err
			}
			other, exists := runtimeMapValue(right, entry.Key)
			if !exists {
				return false, nil
			}
			equal, err := equalKubernetesSetValues(entry.Value, other, budget)
			if err != nil {
				return false, err
			}
			if !equal {
				return false, nil
			}
		}
		return true, nil
	case List, AdapterBundle:
		if len(left.List) != len(right.List) {
			return false, nil
		}
		for index := range left.List {
			equal, err := equalKubernetesSetValues(left.List[index], right.List[index], budget)
			if err != nil {
				return false, err
			}
			if !equal {
				return false, nil
			}
		}
		return true, nil
	default:
		return equalRuntimeValues(left, right), nil
	}
}

func mergeRuntimeEntrySourceLocations(base, patch RuntimeEntry) RuntimeEntry {
	baseLocations := appendSourceLocations(nil, base.KeySourceLocations, base.KeySourcePath, base.KeySpan, "Base map key")
	patchLocations := appendSourceLocations(nil, patch.KeySourceLocations, patch.KeySourcePath, patch.KeySpan, "Overlay map key")
	base.KeySourceLocations = appendSourceLocations(baseLocations, patchLocations, "", SourceSpan{}, "")
	if patch.KeySourcePath != "" && patch.KeySpan.End > patch.KeySpan.Start {
		base.KeySourcePath, base.KeySpan = patch.KeySourcePath, patch.KeySpan
	}

	return base
}

func inheritRuntimeTypeProvenance(value *RuntimeValue, base, patch RuntimeValue) {
	if value == nil {
		return
	}
	value.constraintContext = base.constraintContext
	if value.constraintContext == nil {
		value.constraintContext = patch.constraintContext
	}
	inheritRuntimeSchemaProvenance(value, base, patch)
	var origins []TypeProvenance
	if base.Value.Typing != nil {
		origins = base.Value.Typing.TypeProvenance
	}
	if len(origins) == 0 && patch.Value.Typing != nil {
		origins = patch.Value.Typing.TypeProvenance
	}
	if len(origins) == 0 {
		return
	}
	value.EnsureTyping().TypeProvenance = slices.Clone(origins)
}

func validateRuntimeInheritedConstraints(value RuntimeValue) error {
	if value.Value.Typing == nil {
		return nil
	}
	for _, origin := range value.Value.Typing.TypeProvenance {
		if typeProvenanceCoveredByUnion(origin, value.Value.Typing.TypeProvenance) {
			continue
		}
		if err := checkRuntimeType(value, origin.Type, origin.Types, make(map[string]bool), value.constraintContext); err != nil {
			return fmt.Errorf("value does not satisfy its declared type: %w", err)
		}
	}
	if provenance := value.Value.Typing.SchemaProvenance; provenance != nil && provenance.Type != nil {
		if err := checkRuntimeType(value, *provenance.Type, nil, make(map[string]bool)); err != nil {
			return fmt.Errorf("value does not satisfy its schema: %w", err)
		}
	}

	return nil
}

func applyRuntimeIndexAccess(base, key RuntimeValue) (RuntimeValue, error) {
	base = runtimeMapContents(base)
	switch base.Kind() {
	case Map:
		if key.Kind() != String {
			return RuntimeValue{}, typeDiagnostic(fmt.Errorf("map index must be String, got %s", kindName(key.Kind())))
		}
		if value, exists := base.MapLookup(key.Value.Text); exists {
			return value, nil
		}

		return RuntimeValue{}, fmt.Errorf("map key %q does not exist", key.Value.Text)
	case List, AdapterBundle:
		if key.Kind() != Integer {
			return RuntimeValue{}, typeDiagnostic(fmt.Errorf("list index must be Int, got %s", kindName(key.Kind())))
		}
		index, err := parseRuntimeInteger(key.Value.Text)
		if err != nil || !index.IsInt64() {
			return RuntimeValue{}, fmt.Errorf("list index %q is out of range", key.Value.Text)
		}
		position := index.Int64()
		if position < 0 || position >= int64(len(base.List)) {
			return RuntimeValue{}, fmt.Errorf("list index %d is out of range for length %d", position, len(base.List))
		}

		return base.List[position], nil
	default:
		return RuntimeValue{}, typeDiagnostic(fmt.Errorf("cannot index a %s value", kindName(base.Kind())))
	}
}

// requireRuntimeComparable rejects values that have no equality: Functions, Rules and internal
// values. Node values are compared by identity, so their contents are not inspected.
func requireRuntimeComparable(value RuntimeValue) error {
	if value.IsDeferred() {
		return nil
	}
	//nolint:exhaustive // 比較不能なKindだけを明示し、その他は比較可能として扱います。
	switch value.Kind() {
	case Function, Lambda, Rule, Replacement:
		return typeDiagnostic(fmt.Errorf("%s values cannot be compared", kindName(value.Kind())))
	case Node:
		return nil
	case List, AdapterBundle:
		for index, item := range value.List {
			if err := requireRuntimeComparable(item); err != nil {
				return fmt.Errorf("item %d: %w", index, err)
			}
		}
	case Map:
		for _, entry := range value.Map {
			if err := requireRuntimeComparable(entry.Value); err != nil {
				return fmt.Errorf("field %q: %w", entry.Key, err)
			}
		}
	}

	return nil
}
