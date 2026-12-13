package mcl

import (
	"context"
	"encoding/json/jsontext"

	"github.com/manifest-configuration-language/mcl/internal/engine"
)

type BundleChangeKind = engine.BundleChangeKind

const BundleResourceAdded = engine.BundleResourceAdded

const BundleResourceRemoved = engine.BundleResourceRemoved

const BundleFieldAdded = engine.BundleFieldAdded

const BundleFieldRemoved = engine.BundleFieldRemoved

const BundleFieldChanged = engine.BundleFieldChanged

const BundleLifecycleChanged = engine.BundleLifecycleChanged

type BundleChange = engine.BundleChange

// DiffBundlesはResource、フィールド、Lifecycleの差分をBundle順に返します。
func DiffBundles(before, after Bundle) ([]BundleChange, error) {
	return engine.DiffBundles(before, after)
}

// DiffBundlesForKubernetesVersionは指定したKubernetes versionのSchemaでresourceを比較します。
func DiffBundlesForKubernetesVersion(before, after Bundle, kubernetesVersion string) ([]BundleChange, error) {
	return engine.DiffBundlesForKubernetesVersion(before, after, kubernetesVersion)
}

// DiffBundlesWithCatalogsは各BundleのCatalogを使ってResource identityを解決し、差分を返します。
func DiffBundlesWithCatalogs(before, after Bundle, beforeCatalog, afterCatalog KubernetesResourceCatalog) ([]BundleChange, error) {
	return engine.DiffBundlesWithCatalogs(before, after, beforeCatalog, afterCatalog)
}

type Bundle = engine.Bundle

// EvaluationOptions controls execution behavior for an MCL evaluation.
type EvaluationOptions = engine.EvaluationOptions

// GitCredentials contains credentials for an HTTPS Git source.
type GitCredentials = engine.GitCredentials

// GitCredentialProvider retrieves credentials for a specific HTTPS Git source.
type GitCredentialProvider = engine.GitCredentialProvider

// OCICredentials contains credentials for an OCI Helm registry.
type OCICredentials = engine.OCICredentials

// OCICredentialProvider retrieves credentials for a specific OCI registry host.
type OCICredentialProvider = engine.OCICredentialProvider

// HTTPCredentials contains credentials for a private HTTPS dependency source.
type HTTPCredentials = engine.HTTPCredentials

// HTTPCredentialProvider retrieves credentials for a specific HTTPS dependency URL.
type HTTPCredentialProvider = engine.HTTPCredentialProvider

type ParameterSource = engine.ParameterSource

type ParameterLocation = engine.ParameterLocation

type ModuleAST = engine.ModuleAST

type SourceSpan = engine.SourceSpan

type StandardLibraryFunction = engine.StandardLibraryFunction

type Artifact = engine.Artifact

type Lifecycle = engine.Lifecycle

type Diagnostic = engine.Diagnostic

type DiagnosticAction = engine.DiagnosticAction

type DiagnosticTextEdit = engine.DiagnosticTextEdit

// ParseAST parses MCL source and returns its syntax tree.
func ParseAST(source string) (ModuleAST, error) {
	return engine.ParseAST(source)
}

// FormatSource formats MCL source using the language formatter.
func FormatSource(source string) (string, error) {
	return engine.FormatSource(source)
}

// LintAST returns diagnostics for an already parsed module.
func LintAST(module ModuleAST) []Diagnostic {
	return engine.LintAST(module)
}

// SourcePositionUTF16 returns one-based line and column positions for a byte offset.
func SourcePositionUTF16(source string, offset int) (int, int) {
	return engine.SourcePositionUTF16(source, offset)
}

// ParseParameterFile parses a JSON parameter file and records the source location for each parameter.
func ParseParameterFile(path string, source []byte) (map[string]jsontext.Value, map[string]ParameterSource, error) {
	return engine.ParseParameterFile(path, source)
}

// StandardLibraryFunctions returns the registered standard library function metadata.
func StandardLibraryFunctions() []StandardLibraryFunction {
	return engine.StandardLibraryFunctions()
}

const DiagnosticActionRemoveUnreachableDefinition = engine.DiagnosticActionRemoveUnreachableDefinition

const KubernetesResourceCatalogRevision = engine.KubernetesResourceCatalogRevision

type KubernetesResourceScope = engine.KubernetesResourceScope

const KubernetesResourceScopeNamespaced = engine.KubernetesResourceScopeNamespaced

const KubernetesResourceScopeCluster = engine.KubernetesResourceScopeCluster

const KubernetesResourceScopeUnknown = engine.KubernetesResourceScopeUnknown

type KubernetesResourceIdentity = engine.KubernetesResourceIdentity

type KubernetesResourceIdentityResolver = engine.KubernetesResourceIdentityResolver

type KubernetesResourceDescriptor = engine.KubernetesResourceDescriptor

type KubernetesResourceCatalog = engine.KubernetesResourceCatalog

// DefaultKubernetesResourceCatalogは現在の組み込みCatalog revisionを返します。
func DefaultKubernetesResourceCatalog() KubernetesResourceCatalog {
	return engine.DefaultKubernetesResourceCatalog()
}

// NewKubernetesResourceCatalogは現在の組み込みCatalogに追加Descriptorを設定して返します。
func NewKubernetesResourceCatalog(additionalResources ...KubernetesResourceDescriptor) KubernetesResourceCatalog {
	return engine.NewKubernetesResourceCatalog(additionalResources...)
}

// NewKubernetesResourceIdentityResolver builds a reusable identity resolver for one Bundle snapshot.
func NewKubernetesResourceIdentityResolver(bundle Bundle) (*KubernetesResourceIdentityResolver, error) {
	return engine.NewKubernetesResourceIdentityResolver(bundle)
}

// NewKubernetesResourceIdentityResolverWithCatalog builds a reusable resolver with an explicit Resource catalog.
func NewKubernetesResourceIdentityResolverWithCatalog(bundle Bundle, catalog KubernetesResourceCatalog) (*KubernetesResourceIdentityResolver, error) {
	return engine.NewKubernetesResourceIdentityResolverWithCatalog(bundle, catalog)
}

// ResolveKubernetesResourceIdentity applies Kubernetes scope and Argo CD namespace defaults to a resource identity.
func ResolveKubernetesResourceIdentity(bundle Bundle, apiVersion, kind, namespace, name, destinationNamespace string) (KubernetesResourceIdentity, error) {
	return engine.ResolveKubernetesResourceIdentity(bundle, apiVersion, kind, namespace, name, destinationNamespace)
}

// KubernetesResourceScopeForBundle resolves a resource scope using the bundle's CRDs and catalog.
func KubernetesResourceScopeForBundle(bundle Bundle, catalog KubernetesResourceCatalog, apiVersion, kind string) (KubernetesResourceScope, bool, error) {
	return engine.KubernetesResourceScopeForBundle(bundle, catalog, apiVersion, kind)
}

// Operation selects a Kubernetes lifecycle operation for evaluation or lock updates.
type Operation = engine.Operation

const (
	OperationDefault  = engine.OperationDefault
	OperationCreate   = engine.OperationCreate
	OperationUpdate   = engine.OperationUpdate
	OperationDelete   = engine.OperationDelete
	OperationRollback = engine.OperationRollback
	OperationVerify   = engine.OperationVerify
)

// DependencyMode selects how remote dependencies are resolved during evaluation.
type DependencyMode = engine.DependencyMode

const (
	// DependencyModeOffline resolves dependencies exclusively from mcl.lock and the local cache.
	DependencyModeOffline = engine.DependencyModeOffline
	// DependencyModeLockedFetch fetches dependencies recorded in mcl.lock on cache miss and verifies their digests without modifying mcl.lock.
	DependencyModeLockedFetch = engine.DependencyModeLockedFetch
)

// EvaluationInput identifies the MCL entrypoint and project files to evaluate.
// Supported variants are FileInput and ProjectInput.
type EvaluationInput = engine.EvaluationInput

// FileInput evaluates an MCL entrypoint on the host OS filesystem.
type FileInput = engine.FileInput

// ProjectInput evaluates an MCL entrypoint against an injected root-relative fs.FS.
type ProjectInput = engine.ProjectInput

// EvaluationRequest configures a single MCL evaluation.
type EvaluationRequest = engine.EvaluationRequest

// EvaluationResult contains the evaluated Bundle, discovered project root, and project-relative files read during evaluation.
type EvaluationResult = engine.EvaluationResult

// DependencyRequest selects a single Input or a set of file and directory Paths within one project.
type DependencyRequest = engine.DependencyRequest

// FetchLocked fills the dependency cache for all selected entrypoints without modifying mcl.lock.
func FetchLocked(ctx context.Context, request DependencyRequest) error {
	return engine.FetchLocked(ctx, request)
}

// UpdateLockRequest configures a dependency lock update across one or more entrypoints and operations.
type UpdateLockRequest = engine.UpdateLockRequest

// Evaluate validates request and evaluates the MCL project under ctx.
func Evaluate(ctx context.Context, request EvaluationRequest) (EvaluationResult, error) {
	return engine.Evaluate(ctx, request)
}

// UpdateLock evaluates the requested operations, fetches remote dependencies, and writes mcl.lock.
func UpdateLock(ctx context.Context, request UpdateLockRequest) error {
	return engine.UpdateLock(ctx, request)
}

func Render(bundle Bundle) ([]byte, error) { return engine.Render(bundle) }

// RenderWithSourceMapはmain phaseのYAMLとManifest source mapを返します。
func RenderWithSourceMap(bundle Bundle) ([]byte, ManifestSourceMap, error) {
	return engine.RenderWithSourceMap(bundle)
}

func ValidateBundleOutput(bundle Bundle) error {
	return engine.ValidateBundleOutput(bundle)
}

// ValidateBundleOutputWithCatalogは指定CatalogとBundle内CRDを使って出力検証します。
func ValidateBundleOutputWithCatalog(bundle Bundle, catalog KubernetesResourceCatalog) error {
	return engine.ValidateBundleOutputWithCatalog(bundle, catalog)
}

func RenderPhase(bundle Bundle, phase string) ([]byte, error) {
	return engine.RenderPhase(bundle, phase)
}

// RenderPhaseWithSourceMapは指定phaseのYAMLとManifest source mapを返します。
func RenderPhaseWithSourceMap(bundle Bundle, phase string) ([]byte, ManifestSourceMap, error) {
	return engine.RenderPhaseWithSourceMap(bundle, phase)
}

type RenderedFile = engine.RenderedFile

type RenderedArtifact = engine.RenderedArtifact

type BundleOutputPlan = engine.BundleOutputPlan

func NewBundleOutputPlan(bundle Bundle) *BundleOutputPlan {
	return engine.NewBundleOutputPlan(bundle)
}

// NewBundleOutputPlanForNamespaceは、metadata.namespaceのない名前空間スコープResourceを
// destinationNamespaceへ配置する出力planを返します。空文字列はdefaultを表します。
func NewBundleOutputPlanForNamespace(bundle Bundle, destinationNamespace string) *BundleOutputPlan {
	return engine.NewBundleOutputPlan(bundle).WithDestinationNamespace(destinationNamespace)
}

// RenderPhaseArtifactsはLifecycle情報を保った構造化Resourceを返します。
func RenderPhaseArtifacts(bundle Bundle, phase string) ([]RenderedArtifact, error) {
	return engine.RenderPhaseArtifacts(bundle, phase)
}

func RenderOperation(bundle Bundle, operation string) ([]RenderedFile, error) {
	return engine.RenderOperation(bundle, operation)
}

// LoadKubernetesResourceCatalogForFileは組み込みResource Catalogを返します。
//
// Deprecated: プロジェクト設定からResource Descriptorを読み込む機能はありません。DefaultKubernetesResourceCatalogを使ってください。
func LoadKubernetesResourceCatalogForFile(entryPath string) (KubernetesResourceCatalog, error) {
	return engine.LoadKubernetesResourceCatalogForFile(entryPath)
}

type SourceDiagnosticLocation = engine.SourceDiagnosticLocation

type SourceOriginKind = engine.SourceOriginKind

const SourceOriginMCL = engine.SourceOriginMCL

const SourceOriginMCLOverlayBase = engine.SourceOriginMCLOverlayBase

const SourceOriginMCLOverlayPatch = engine.SourceOriginMCLOverlayPatch

const SourceOriginKustomizeInput = engine.SourceOriginKustomizeInput

const SourceOriginKustomizeChange = engine.SourceOriginKustomizeChange

const SourceOriginHelmExpression = engine.SourceOriginHelmExpression

const SourceOriginHelmBranch = engine.SourceOriginHelmBranch

const SourceOriginHelmFallback = engine.SourceOriginHelmFallback

type SourceOriginMultiplicity = engine.SourceOriginMultiplicity

const SourceOriginUnique = engine.SourceOriginUnique

const SourceOriginRepeated = engine.SourceOriginRepeated

const SourceOriginAmbiguous = engine.SourceOriginAmbiguous

type SourceDiagnosticError = engine.SourceDiagnosticError

// SourceDiagnosticFromError はエラー列からソース診断を取得します。
func SourceDiagnosticFromError(err error) (SourceDiagnosticError, bool) {
	return engine.SourceDiagnosticFromError(err)
}

type ManifestSourceMap = engine.ManifestSourceMap

type ManifestDocumentSourceMap = engine.ManifestDocumentSourceMap

type ManifestSourceMapEntry = engine.ManifestSourceMapEntry

type ManifestSourceOrigin = engine.ManifestSourceOrigin

type Kind = engine.Kind

const Null = engine.Null

const Bool = engine.Bool

const Integer = engine.Integer

const Decimal = engine.Decimal

const String = engine.String

const List = engine.List

const AdapterBundle = engine.AdapterBundle

const Map = engine.Map

const Replacement = engine.Replacement

const Function = engine.Function

const Lambda = engine.Lambda

const Node = engine.Node

const Rule = engine.Rule

type Value = engine.Value

type RuleFailure = engine.RuleFailure

type NodeIdentity = engine.NodeIdentity

type Entry = engine.Entry

var ToolchainVersion = engine.ToolchainVersion

type BuildIdentity = engine.BuildIdentity

func CurrentBuildIdentity() BuildIdentity {
	return engine.CurrentBuildIdentity()
}

func init() {
	engine.SetToolchainVersionProvider(func() string { return ToolchainVersion })
}
