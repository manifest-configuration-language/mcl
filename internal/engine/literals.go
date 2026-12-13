// Engineで繰り返し現れる文字列リテラルを定数へ寄せたもの。
package engine

import outputpkg "github.com/manifest-configuration-language/mcl/internal/output"

// MCLの組み込み型名。
const (
	typeAny      = "Any"
	typeBool     = "Bool"
	typeDecimal  = "Decimal"
	typeFunction = "Function"
	typeInt      = "Int"
	typeList     = "List"
	typeMap      = "Map"
	typeNode     = "Node"
	typeNever    = "\x00Never"
	typeNull     = "Null"
	typeString   = "String"
)

// JSON Schemaの型名。OpenAPIやKubernetesのスキーマ型をMCLの型へ対応付けるときに使う。
const (
	schemaTypeArray   = "array"
	schemaTypeBoolean = "boolean"
	schemaTypeInteger = "integer"
	schemaTypeNull    = "null"
	schemaTypeNumber  = "number"
	schemaTypeObject  = "object"
	schemaTypeString  = "string"
)

// 標準ライブラリ関数の名前。
const (
	fnClone           = "clone"
	fnConcat          = "concat"
	fnContains        = "string.contains"
	fnCryptoSHA256    = "crypto.sha256"
	fnJSONEncode      = "json.encode"
	fnExactlyOne      = "exactlyOne"
	fnFilter          = "filter"
	fnFlatMap         = "flatMap"
	fnFlatten         = "flatten"
	fnFold            = "fold"
	fnHashFNV1a64     = "hash.fnv1a64"
	fnHelmRender      = "helm.render"
	fnHelmRelease     = "helm.releaseFromHelmfile"
	fnKeyOf           = "keyOf"
	fnKustomizeBuild  = "kustomize.build"
	fnLen             = "len"
	fnLifecycleAttach = "lifecycle.attach"
	fnMap             = "map"
	fnManifestMerge   = "manifest.merge"
	fnManifestLoad    = "manifest.load"
	fnManifestLoadOne = "manifest.loadOne"
	fnMergeByKey      = "mergeByKey"
	fnReplaceAt       = "replaceAt"
	fnStringSplit     = "string.split"
	fnMapKeys         = "map.keys"
	fnStringJoin      = "string.join"
	fnStringTrim      = "string.trim"
	fnUnion           = "union"
)

// 標準ライブラリ関数の引数名。
const (
	paramIndex    = "index"
	paramKey      = "key"
	paramRevision = "revision"
	paramSource   = "source"
	paramValue    = "value"
	paramValues   = "values"
)

const (
	helmOptionReleaseName = "releaseName"
	helmOptionNamespace   = "namespace"
	helmOptionVersion     = "version"
	helmOptionKubeVersion = "kubeVersion"
	helmOptionOperation   = "operation"
)

// 構文ノードの種別。
const (
	statementEmit     = "emit"
	statementFn       = "fn"
	statementImport   = "import"
	statementLet      = "let"
	statementParam    = "param"
	statementRule     = "rule"
	statementType     = "type"
	statementValidate = "validate"
)

// 論理演算子と単項演算子。
const (
	operatorAnd = "and"
	operatorNot = "not"
	operatorOr  = "or"
)

// ライフサイクルイベントの名前。
const (
	phaseMain           = outputpkg.PhaseMain
	phaseBootstrap      = outputpkg.PhaseBootstrap
	phaseBeforeCreate   = outputpkg.PhaseBeforeCreate
	phaseAfterCreate    = outputpkg.PhaseAfterCreate
	phaseBeforeUpdate   = outputpkg.PhaseBeforeUpdate
	phaseAfterUpdate    = outputpkg.PhaseAfterUpdate
	phaseBeforeDelete   = outputpkg.PhaseBeforeDelete
	phaseAfterDelete    = outputpkg.PhaseAfterDelete
	phaseBeforeRollback = outputpkg.PhaseBeforeRollback
	phaseAfterRollback  = outputpkg.PhaseAfterRollback
	phaseVerify         = outputpkg.PhaseVerify
)

// ライフサイクルで扱う操作名。
const (
	operationCreate   = outputpkg.OperationCreate
	operationUpdate   = outputpkg.OperationUpdate
	operationDelete   = outputpkg.OperationDelete
	operationRollback = outputpkg.OperationRollback
	operationVerify   = outputpkg.OperationVerify
)

// YAMLのタグ名。
const (
	yamlTagNull   = "!!null"
	yamlTagBool   = "!!bool"
	yamlTagInt    = "!!int"
	yamlTagFloat  = "!!float"
	yamlTagString = "!!str"
)

// ライフサイクルのクリーンアップタイミング。
const (
	cleanupBeforeNextRun = "before-next-run"
	cleanupOnFailure     = "on-failure"
	cleanupOnSuccess     = "on-success"
)

// URLスキーム。
const schemeHTTPS = "https"

// ソース診断のコード。
const codeMCLType = "MCL-TYPE"
