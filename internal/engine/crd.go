package engine

import (
	"cmp"
	"context"
	"crypto/sha256"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/k8sschema"
	kubernetespkg "github.com/manifest-configuration-language/mcl/internal/kubernetes"
	"github.com/manifest-configuration-language/mcl/internal/sourceindex"
	"github.com/shopspring/decimal"
	"go.yaml.in/yaml/v3"
	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	crdcel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	crddefaulting "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/defaulting"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	schemaobjectmeta "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/objectmeta"
	crdpruning "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	crdvalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
)

type crdVersionSchema struct {
	validator         crdvalidation.SchemaValidator
	structural        *structuralschema.Structural
	typeExpr          *ResolvedType
	cel               *crdcel.Validator
	openAPISchema     RuntimeValue
	openAPISchemaNode *yaml.Node
	location          SourceDiagnosticLocation
	served            bool
	descriptor        KubernetesResourceDescriptor
	external          bool
	fingerprint       [sha256.Size]byte
}

type customResourceDefinitionKey struct {
	group   string
	version string
	kind    string
}

func runtimeBundleRequiresCRDSchemaCatalog(bundle *RuntimeBundle, kubernetesVersion string) bool {
	if bundle == nil {
		return false
	}
	for _, artifact := range bundle.Artifacts {
		if runtimeValueRequiresCRDSchemaCatalog(artifact.Value, kubernetesVersion, 0) {
			return true
		}
	}

	return false
}

func runtimeValueRequiresCRDSchemaCatalog(value RuntimeValue, kubernetesVersion string, depth int) bool {
	if depth > 128 {
		return true
	}
	resource := runtimeNodeContents(value)
	if runtimeResourceRequiresCRDSchemaCatalog(resource, kubernetesVersion) {
		return true
	}
	if value.Deferred == nil || value.Deferred.Overlay == nil {
		return false
	}
	overlay := value.Deferred.Overlay
	base := runtimeNodeContents(overlay.Base)
	if runtimeValueRequiresCRDSchemaCatalog(overlay.Base, kubernetesVersion, depth+1) {
		return true
	}
	return !runtimeHasKubernetesGVK(base) && runtimeValueRequiresCRDSchemaCatalog(overlay.Patch, kubernetesVersion, depth+1)
}

func runtimeResourceRequiresCRDSchemaCatalog(resource RuntimeValue, kubernetesVersion string) bool {
	if provenance := runtimeSchemaProvenance(resource); provenance != nil {
		separator := strings.LastIndexByte(provenance.ResourceType, '/')
		if separator > 0 {
			apiVersion, kind := provenance.ResourceType[:separator], provenance.ResourceType[separator+1:]
			if !k8sschema.HasBuiltinSchemaForVersion(kubernetesVersion, apiVersion, kind) {
				return true
			}
		}
	}
	kind, hasKind := runtimeStringField(resource, "kind")
	if !hasKind {
		return false
	}
	if kind == kindCustomResourceDefinition {
		return true
	}
	apiVersion, hasAPIVersion := runtimeStringField(resource, "apiVersion")
	group, version, grouped := strings.Cut(apiVersion, "/")
	if !hasAPIVersion || !grouped || group == "" || version == "" || strings.Contains(version, "/") {
		return false
	}
	key := kubernetesResourceKey{Group: group, Kind: kind}
	if _, known := builtinKubernetesResourceDescriptors[key]; !known {
		return true
	}
	if !k8sschema.HasBuiltinSchemaForVersion(kubernetesVersion, apiVersion, kind) {
		return true
	}

	return false
}

func registerRuntimeBundleCRDSchemas(ctx context.Context, bundle *RuntimeBundle, catalog map[customResourceDefinitionKey]crdVersionSchema) (map[customResourceDefinitionKey]crdVersionSchema, error) {
	schemas := maps.Clone(catalog)
	if schemas == nil {
		schemas = make(map[customResourceDefinitionKey]crdVersionSchema)
	}
	if bundle == nil {
		return schemas, nil
	}
	for index := range bundle.Artifacts {
		resource := runtimeNodeContents(bundle.Artifacts[index].Value)
		kind, _ := runtimeStringField(resource, "kind")
		if kind != kindCustomResourceDefinition {
			continue
		}
		if err := registerRuntimeCustomResourceDefinition(ctx, schemas, resource); err != nil {
			return nil, fmt.Errorf("CustomResourceDefinition artifact %d: %w", index+1, err)
		}
	}
	return schemas, nil
}

// KubernetesのCustomResourceDefinitionのKind名。
const kindCustomResourceDefinition = "CustomResourceDefinition"

func validateRuntimeBundleCustomResourcesWithCatalog(ctx context.Context, artifacts []RuntimeArtifact, catalog map[customResourceDefinitionKey]crdVersionSchema) (map[customResourceDefinitionKey]crdVersionSchema, error) {
	schemas := maps.Clone(catalog)
	if schemas == nil {
		schemas = make(map[customResourceDefinitionKey]crdVersionSchema)
	}
	for index := range artifacts {
		artifact := &artifacts[index]
		resource := runtimeNodeContents(artifact.Value)
		kind, _ := runtimeStringField(resource, "kind")
		if kind != kindCustomResourceDefinition {
			continue
		}
		if err := registerRuntimeCustomResourceDefinition(ctx, schemas, resource); err != nil {
			metadata := artifact.Value.Metadata()

			return nil, sourceDiagnostic(metadata.SourcePath, metadata.Span, fmt.Errorf("CustomResourceDefinition: %w", err))
		}
	}
	for index := range artifacts {
		artifact := &artifacts[index]
		resource := runtimeNodeContents(artifact.Value)
		apiVersion, hasAPIVersion := runtimeStringField(resource, "apiVersion")
		kind, hasKind := runtimeStringField(resource, "kind")
		if !hasAPIVersion || !hasKind {
			continue
		}
		group, version, namespaced := strings.Cut(apiVersion, "/")
		if !namespaced || strings.Contains(version, "/") {
			continue
		}
		registered, exists := schemas[customResourceDefinitionKey{group: group, version: version, kind: kind}]
		if !exists {
			continue
		}
		metadata := artifact.Value.Metadata()
		if registered.external && registered.descriptor.Scope == KubernetesResourceScopeNamespaced {
			objectMeta, hasMetadata := runtimeMapValue(resource, "metadata")
			namespace, hasNamespace := runtimeStringField(objectMeta, "namespace")
			if !hasMetadata || !hasNamespace || namespace == "" {
				return nil, sourceDiagnostic(metadata.SourcePath, metadata.Span, errors.New("external namespaced CRD resource must set metadata.namespace"))
			}
		}
		if !registered.served {
			return nil, sourceDiagnostic(metadata.SourcePath, metadata.Span, fmt.Errorf("custom resource %s uses unserved version %q", kind, apiVersion))
		}
		if registered.validator == nil {
			if err := compileCRDVersionSchema(&registered); err != nil {
				return nil, sourceDiagnostic(registered.location.Path, registered.location.Span, fmt.Errorf("compile schema for %s %s/%s: %w", kind, group, version, err))
			}
			schemas[customResourceDefinitionKey{group: group, version: version, kind: kind}] = registered
		}
		if registered.typeExpr != nil {
			annotateRuntimeSchemaProvenance(&artifact.Value, apiVersion+"/"+kind, "", registered.typeExpr)
		}
		instance, err := runtimeValueAsKubernetesJSON(resource)
		if err != nil {
			return nil, fmt.Errorf("custom resource %s: %w", kind, err)
		}
		instanceMap, isMap := instance.(map[string]any)
		var validationErrors field.ErrorList
		if isMap {
			_, _, unknownMetadataFields, err := schemaobjectmeta.GetObjectMetaWithOptions(instanceMap, schemaobjectmeta.ObjectMetaOptions{ReturnUnknownFieldPaths: true, ParentPath: field.NewPath("resource")})
			if err != nil {
				validationErrors = append(validationErrors, field.Invalid(field.NewPath("resource", "metadata"), nil, err.Error()))
			}
			for _, unknownField := range unknownMetadataFields {
				validationErrors = append(validationErrors, field.Invalid(field.NewPath(unknownField), nil, "unknown field"))
			}
			unknownFields := crdpruning.PruneWithOptions(instanceMap, registered.structural, true, structuralschema.UnknownFieldPathOptions{TrackUnknownFieldPaths: true})
			for _, unknownField := range unknownFields {
				validationErrors = append(validationErrors, field.Invalid(field.NewPath("resource", unknownField), nil, "unknown field"))
			}
			crddefaulting.Default(instanceMap, registered.structural)
		}
		validationErrors = append(validationErrors, crdvalidation.ValidateCustomResource(field.NewPath("resource"), instance, registered.validator)...)
		if isMap {
			validationErrors = append(validationErrors, listtype.ValidateListSetsAndMaps(field.NewPath("resource"), registered.structural, instanceMap)...)
		}
		if registered.cel != nil {
			celErrors, _ := registered.cel.Validate(ctx, field.NewPath("resource"), registered.structural, instance, nil, int64(celconfig.PerCallLimit))
			validationErrors = append(validationErrors, celErrors...)
		}
		if len(validationErrors) != 0 {
			slices.SortFunc(validationErrors, func(a, b *field.Error) int {
				return cmp.Or(cmp.Compare(a.Field, b.Field), cmp.Compare(a.Error(), b.Error()))
			})

			return nil, fmt.Errorf("custom resource %s (%s): %w", kind, apiVersion, customResourceRuntimeValidationDiagnostic(artifact.Value, validationErrors, registered.location))
		}
	}
	return schemas, nil
}

func registerRuntimeCustomResourceDefinition(ctx context.Context, schemas map[customResourceDefinitionKey]crdVersionSchema, value RuntimeValue) error {
	if err := validateRuntimeCustomResourceDefinition(ctx, value); err != nil {
		return err
	}

	return registerCustomResourceDefinitionSchemas(schemas, value, true)
}

func registerCatalogCustomResourceDefinition(schemas map[customResourceDefinitionKey]crdVersionSchema, value RuntimeValue) error {
	return registerCustomResourceDefinitionSchemas(schemas, value, false)
}

func registerCatalogCustomResourceDefinitionYAML(schemas map[customResourceDefinitionKey]crdVersionSchema, document *yaml.Node, source []byte, sourcePath string) error {
	apiVersion, hasAPIVersion := yamlNodeStringField(document, "apiVersion")
	if !hasAPIVersion || apiVersion != "apiextensions.k8s.io/v1" {
		return fmt.Errorf("unsupported apiVersion %q", apiVersion)
	}
	spec, exists := yamlNodeMapValue(document, "spec")
	if !exists {
		return errors.New("spec is missing")
	}
	group, hasGroup := yamlNodeStringField(spec, "group")
	scope, hasScope := yamlNodeStringField(spec, "scope")
	names, hasNames := yamlNodeMapValue(spec, "names")
	kind, hasKind := yamlNodeStringField(names, "kind")
	plural, hasPlural := yamlNodeStringField(names, "plural")
	if !hasGroup || !hasNames || !hasKind || !hasScope || !hasPlural {
		return errors.New("spec.group, spec.scope, spec.names.kind, and spec.names.plural are required")
	}
	metadata, hasMetadata := yamlNodeMapValue(document, "metadata")
	name, hasName := yamlNodeStringField(metadata, "name")
	if !hasMetadata || !hasName || name == "" {
		return errors.New("metadata.name is required")
	}
	if name != plural+"."+group {
		return fmt.Errorf("metadata.name %q must match spec.names.plural and spec.group", name)
	}
	descriptor := KubernetesResourceDescriptor{APIGroup: group, Kind: kind, ResourceName: plural, Scope: KubernetesResourceScope(scope)}
	if _, _, err := kubernetesResourceDescriptorFromPublic(descriptor); err != nil {
		return err
	}
	versions, exists := yamlNodeMapValue(spec, "versions")
	if !exists || versions.Kind != yaml.SequenceNode || len(versions.Content) == 0 {
		return errors.New("spec.versions must be a non-empty List")
	}
	registeredVersions := make(map[string]struct{}, len(versions.Content))
	var lineIndex *sourceindex.Index
	for _, versionEntry := range versions.Content {
		version, hasVersion := yamlNodeStringField(versionEntry, "name")
		servedValue, hasServed := yamlNodeMapValue(versionEntry, "served")
		served, isBool := yamlNodeBoolValue(servedValue)
		if !hasVersion || !hasServed || !isBool {
			return errors.New("each spec.versions entry requires name and Bool served fields")
		}
		if _, duplicate := registeredVersions[version]; duplicate {
			return fmt.Errorf("spec.versions contains duplicate version %q", version)
		}
		registeredVersions[version] = struct{}{}
		key := customResourceDefinitionKey{group: group, version: version, kind: kind}
		registered := crdVersionSchema{served: served, descriptor: descriptor}
		if served {
			if lineIndex == nil {
				lineIndex = sourceindex.New(string(source))
			}
			openAPISchema, location, err := customResourceOpenAPISchemaYAML(versionEntry, source, lineIndex, sourcePath)
			if err != nil {
				return fmt.Errorf("schema for %s %s/%s: %w", kind, group, version, err)
			}
			registered.openAPISchemaNode = openAPISchema
			registered.location = location
		}
		if err := registerCRDVersionSchema(schemas, key, registered); err != nil {
			return err
		}
	}

	return nil
}

func registerCatalogJSONSchemaYAML(schemas map[customResourceDefinitionKey]crdVersionSchema, document *yaml.Node, source []byte, sourcePath, scope, plural, fallbackAPIVersion, fallbackKind string) error {
	if document == nil || document.Kind != yaml.MappingNode {
		return errors.New("JSON schema root must be a Map")
	}
	var group, version, kind string
	gvk, exists := yamlNodeMapValue(document, "x-kubernetes-group-version-kind")
	if exists {
		if gvk.Kind != yaml.SequenceNode || len(gvk.Content) != 1 {
			return errors.New("x-kubernetes-group-version-kind must contain exactly one entry")
		}
		var hasGroup, hasVersion, hasKind bool
		group, hasGroup = yamlNodeStringField(gvk.Content[0], "group")
		version, hasVersion = yamlNodeStringField(gvk.Content[0], "version")
		kind, hasKind = yamlNodeStringField(gvk.Content[0], "kind")
		if !hasGroup || group == "" || !hasVersion || version == "" || !hasKind || kind == "" {
			return errors.New("x-kubernetes-group-version-kind entry requires non-empty group, version, and kind")
		}
		// フォールバックと埋め込みGVKの両方がある場合は、指定ミスによる別リソース登録を防ぐために一致を検証する。
		if fallbackAPIVersion != "" || fallbackKind != "" {
			schemaAPIVersion := group + "/" + version
			if schemaAPIVersion != fallbackAPIVersion || kind != fallbackKind {
				return fmt.Errorf("JSON schema GVK %s/%s conflicts with configured %s/%s", schemaAPIVersion, kind, fallbackAPIVersion, fallbackKind)
			}
		}
	} else {
		if fallbackAPIVersion == "" || fallbackKind == "" {
			return errors.New("JSON schema is missing x-kubernetes-group-version-kind; specify api_version and kind in [[crd_schemas]]")
		}
		var grouped bool
		group, version, grouped = strings.Cut(fallbackAPIVersion, "/")
		if !grouped || group == "" || version == "" || strings.Contains(version, "/") || !validKubernetesAPIVersion(version) {
			return fmt.Errorf("fallback api_version %q must be a grouped Kubernetes API version", fallbackAPIVersion)
		}
		kind = fallbackKind
	}
	descriptor := KubernetesResourceDescriptor{APIGroup: group, Kind: kind, ResourceName: plural, Scope: KubernetesResourceScope(scope)}
	if _, _, err := kubernetesResourceDescriptorFromPublic(descriptor); err != nil {
		return err
	}
	normalized, err := normalizeJSONSchemaToOpenAPIV3(document)
	if err != nil {
		return err
	}
	lineIndex := sourceindex.New(string(source))
	location := SourceDiagnosticLocation{Path: sourcePath, Span: yamlNodeSourceSpan(source, lineIndex, document), Message: "CRD JSON schema"}
	key := customResourceDefinitionKey{group: group, version: version, kind: kind}
	return registerCRDVersionSchema(schemas, key, crdVersionSchema{served: true, descriptor: descriptor, openAPISchemaNode: normalized, location: location})
}

func registerExternalCRD(schemas map[customResourceDefinitionKey]crdVersionSchema, external projectExternalCRD) error {
	group, version, _ := strings.Cut(external.APIVersion, "/")
	key := customResourceDefinitionKey{group: group, version: version, kind: external.Kind}
	if _, exists := schemas[key]; exists {
		return fmt.Errorf("external CRD %s/%s duplicates a registered CRD schema", external.APIVersion, external.Kind)
	}
	descriptor := KubernetesResourceDescriptor{APIGroup: group, Kind: external.Kind, ResourceName: external.Plural, Scope: KubernetesResourceScope(external.Scope)}
	if _, _, err := kubernetesResourceDescriptorFromPublic(descriptor); err != nil {
		return err
	}
	schema := &yaml.Node{
		Kind: yaml.MappingNode,
		Tag:  "!!map",
		Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: yamlTagString, Value: "type"},
			{Kind: yaml.ScalarNode, Tag: yamlTagString, Value: "object"},
			{Kind: yaml.ScalarNode, Tag: yamlTagString, Value: "x-kubernetes-preserve-unknown-fields"},
			{Kind: yaml.ScalarNode, Tag: yamlTagBool, Value: "true"},
		},
	}
	schemas[key] = crdVersionSchema{served: true, descriptor: descriptor, external: true, openAPISchemaNode: schema}
	return nil
}

func normalizeJSONSchemaToOpenAPIV3(document *yaml.Node) (*yaml.Node, error) {
	normalized := cloneYAMLNode(document)
	for _, field := range []string{"$schema", "id", "$id", "x-kubernetes-group-version-kind"} {
		removeYAMLNodeMapValue(normalized, field)
	}
	if err := normalizeJSONSchemaNodeTypes(normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

func cloneYAMLNode(node *yaml.Node) *yaml.Node {
	clone := *node
	clone.Content = make([]*yaml.Node, len(node.Content))
	for index, child := range node.Content {
		clone.Content[index] = cloneYAMLNode(child)
	}
	if node.Alias != nil {
		clone.Alias = node.Alias
	}
	return &clone
}

func removeYAMLNodeMapValue(node *yaml.Node, field string) {
	if node == nil || node.Kind != yaml.MappingNode {
		return
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		if node.Content[index].Kind == yaml.ScalarNode && node.Content[index].Value == field {
			node.Content = slices.Delete(node.Content, index, index+2)
			return
		}
	}
}

func normalizeJSONSchemaNodeTypes(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.MappingNode {
		typeNode, hasType := yamlNodeMapValue(node, "type")
		if hasType && typeNode.Kind == yaml.SequenceNode {
			if err := normalizeJSONSchemaTypeArray(node, typeNode); err != nil {
				return err
			}
		}
	}
	for _, child := range node.Content {
		if err := normalizeJSONSchemaNodeTypes(child); err != nil {
			return err
		}
	}
	return nil
}

func normalizeJSONSchemaTypeArray(schema, typeNode *yaml.Node) error {
	if len(typeNode.Content) == 1 && typeNode.Content[0].Kind == yaml.ScalarNode && typeNode.Content[0].Tag == yamlTagString && typeNode.Content[0].Value != "null" {
		typeNode.Kind = yaml.ScalarNode
		typeNode.Tag = yamlTagString
		typeNode.Value = typeNode.Content[0].Value
		typeNode.Content = nil
		return nil
	}
	if len(typeNode.Content) != 2 {
		return errors.New("JSON schema type arrays must contain one type or a nullable type pair")
	}
	values := make([]string, 2)
	for index, item := range typeNode.Content {
		if item.Kind != yaml.ScalarNode || item.Tag != yamlTagString {
			return errors.New("JSON schema type array entries must be strings")
		}
		values[index] = item.Value
	}
	if values[0] == "null" || values[1] == "null" {
		nonNull := values[0]
		if nonNull == "null" {
			nonNull = values[1]
		}
		if nonNull == "null" {
			return errors.New("JSON schema type array cannot contain only null")
		}
		typeNode.Kind = yaml.ScalarNode
		typeNode.Tag = yamlTagString
		typeNode.Value = nonNull
		typeNode.Content = nil
		if _, exists := yamlNodeMapValue(schema, "nullable"); !exists {
			key := &yaml.Node{Kind: yaml.ScalarNode, Tag: yamlTagString, Value: "nullable"}
			value := &yaml.Node{Kind: yaml.ScalarNode, Tag: yamlTagBool, Value: "true"}
			schema.Content = append(schema.Content, key, value)
		}
		return nil
	}
	intOrString, exists := yamlNodeMapValue(schema, "x-kubernetes-int-or-string")
	if exists && intOrString.Kind == yaml.ScalarNode && intOrString.Tag == yamlTagBool && intOrString.Value == "true" && slices.Contains(values, "integer") && slices.Contains(values, "string") {
		removeYAMLNodeMapValue(schema, "type")
		return nil
	}
	return fmt.Errorf("JSON schema type array %q cannot be represented by Kubernetes OpenAPI v3", values)
}

func yamlNodeMapValue(node *yaml.Node, field string) (*yaml.Node, bool) {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, false
	}
	for index := 0; index+1 < len(node.Content); index += 2 {
		key := node.Content[index]
		if key.Kind == yaml.ScalarNode && key.Tag == yamlTagString && key.Value == field {
			return node.Content[index+1], true
		}
	}

	return nil, false
}

func yamlNodeStringField(node *yaml.Node, field string) (string, bool) {
	value, exists := yamlNodeMapValue(node, field)
	if !exists || value.Kind != yaml.ScalarNode || value.Tag != yamlTagString {
		return "", false
	}

	return value.Value, true
}

func yamlNodeBoolValue(node *yaml.Node) (bool, bool) {
	if node == nil || node.Kind != yaml.ScalarNode || node.Tag != yamlTagBool {
		return false, false
	}
	value, err := strconv.ParseBool(strings.ToLower(node.Value))

	return value, err == nil
}

func customResourceOpenAPISchemaYAML(version *yaml.Node, source []byte, lineIndex *sourceindex.Index, sourcePath string) (*yaml.Node, SourceDiagnosticLocation, error) {
	versionSchema, exists := yamlNodeMapValue(version, "schema")
	if !exists {
		return nil, SourceDiagnosticLocation{}, errors.New("schema is missing")
	}
	openAPISchema, exists := yamlNodeMapValue(versionSchema, "openAPIV3Schema")
	if !exists || openAPISchema.Kind != yaml.MappingNode {
		return nil, SourceDiagnosticLocation{}, errors.New("schema.openAPIV3Schema must be a Map")
	}
	location := SourceDiagnosticLocation{Path: sourcePath, Span: yamlNodeSourceSpan(source, lineIndex, openAPISchema), Message: "CRD OpenAPI schema"}

	return openAPISchema, location, nil
}

func registerCustomResourceDefinitionSchemas(schemas map[customResourceDefinitionKey]crdVersionSchema, value RuntimeValue, compileSchemas bool) error {
	apiVersion, hasAPIVersion := runtimeStringField(value, "apiVersion")
	if !hasAPIVersion || apiVersion != "apiextensions.k8s.io/v1" {
		return fmt.Errorf("unsupported apiVersion %q", apiVersion)
	}
	spec, exists := runtimeMapValue(value, "spec")
	if !exists {
		return errors.New("spec is missing")
	}
	group, hasGroup := runtimeStringField(spec, "group")
	scope, hasScope := runtimeStringField(spec, "scope")
	names, hasNames := runtimeMapValue(spec, "names")
	kind, hasKind := runtimeStringField(names, "kind")
	plural, hasPlural := runtimeStringField(names, "plural")
	if !hasGroup || !hasNames || !hasKind || !hasScope || !hasPlural {
		return errors.New("spec.group, spec.scope, spec.names.kind, and spec.names.plural are required")
	}
	metadata, hasMetadata := runtimeMapValue(value, "metadata")
	name, hasName := runtimeStringField(metadata, "name")
	if !hasMetadata || !hasName || name == "" {
		return errors.New("metadata.name is required")
	}
	if name != plural+"."+group {
		return fmt.Errorf("metadata.name %q must match spec.names.plural and spec.group", name)
	}
	descriptor := KubernetesResourceDescriptor{APIGroup: group, Kind: kind, ResourceName: plural, Scope: KubernetesResourceScope(scope)}
	if _, _, err := kubernetesResourceDescriptorFromPublic(descriptor); err != nil {
		return err
	}
	versions, exists := runtimeMapValue(spec, "versions")
	if !exists || (versions.Kind() != List && versions.Kind() != AdapterBundle) || len(versions.List) == 0 {
		return errors.New("spec.versions must be a non-empty List")
	}
	registeredVersions := make(map[string]struct{}, len(versions.List))
	for _, versionEntry := range versions.List {
		version, hasVersion := runtimeStringField(versionEntry, "name")
		served, hasServed := runtimeMapValue(versionEntry, "served")
		if !hasVersion || !hasServed || served.Kind() != Bool {
			return errors.New("each spec.versions entry requires name and Bool served fields")
		}
		if _, duplicate := registeredVersions[version]; duplicate {
			return fmt.Errorf("spec.versions contains duplicate version %q", version)
		}
		registeredVersions[version] = struct{}{}
		key := customResourceDefinitionKey{group: group, version: version, kind: kind}
		registered := crdVersionSchema{served: served.BoolValue(), descriptor: descriptor}
		if served.BoolValue() {
			openAPISchema, location, err := customResourceOpenAPISchemaRuntime(versionEntry)
			if err != nil {
				return fmt.Errorf("schema for %s %s/%s: %w", kind, group, version, err)
			}
			registered.openAPISchema = openAPISchema
			registered.location = location
			if compileSchemas {
				if err := compileCRDVersionSchema(&registered); err != nil {
					return fmt.Errorf("compile schema for %s %s/%s: %w", kind, group, version, err)
				}
			}
		}
		if err := registerCRDVersionSchema(schemas, key, registered); err != nil {
			return err
		}
	}

	return nil
}

func registerCRDVersionSchema(schemas map[customResourceDefinitionKey]crdVersionSchema, key customResourceDefinitionKey, registered crdVersionSchema) error {
	existing, duplicate := schemas[key]
	if !duplicate {
		schemas[key] = registered

		return nil
	}
	if existing.external != registered.external {
		return fmt.Errorf("external CRD %s %s/%s conflicts with a registered schema", key.kind, key.group, key.version)
	}
	if err := ensureCRDVersionFingerprint(&existing); err != nil {
		return fmt.Errorf("encode schema for %s %s/%s: %w", key.kind, key.group, key.version, err)
	}
	if err := ensureCRDVersionFingerprint(&registered); err != nil {
		return fmt.Errorf("encode schema for %s %s/%s: %w", key.kind, key.group, key.version, err)
	}
	if existing.served != registered.served || existing.descriptor != registered.descriptor || existing.fingerprint != registered.fingerprint {
		return fmt.Errorf("conflicting schemas for %s %s/%s", key.kind, key.group, key.version)
	}
	if existing.validator == nil && registered.validator != nil {
		schemas[key] = registered
	} else {
		schemas[key] = existing
	}

	return nil
}

func compileCRDVersionSchema(schema *crdVersionSchema) error {
	encodedSchema, err := encodeCRDOpenAPISchema(schema)
	if err != nil {
		return fmt.Errorf("encode openAPIV3Schema: %w", err)
	}
	schema.fingerprint = sha256.Sum256(encodedSchema)
	validator, structural, celValidator, err := compileCRDValidatorJSONBytes(encodedSchema)
	if err != nil {
		return err
	}
	schema.validator = validator
	schema.structural = structural
	typeExpr := structuralSchemaType(structural, 0)
	schema.typeExpr = &typeExpr
	schema.cel = celValidator
	schema.openAPISchema = RuntimeValue{}
	schema.openAPISchemaNode = nil

	return nil
}

func ensureCRDVersionFingerprint(schema *crdVersionSchema) error {
	if !schema.served || schema.fingerprint != ([sha256.Size]byte{}) {
		return nil
	}
	encodedSchema, err := encodeCRDOpenAPISchema(schema)
	if err != nil {
		return err
	}
	schema.fingerprint = sha256.Sum256(encodedSchema)

	return nil
}

func kubernetesResourceDescriptorsFromCRDSchemas(schemas map[customResourceDefinitionKey]crdVersionSchema) ([]KubernetesResourceDescriptor, error) {
	descriptors := make([]KubernetesResourceDescriptor, 0, len(schemas))
	for key, schema := range schemas {
		descriptor := schema.descriptor
		if descriptor.APIGroup == "" {
			descriptor.APIGroup = key.group
		}
		if descriptor.Kind == "" {
			descriptor.Kind = key.kind
		}
		descriptors = append(descriptors, descriptor)
	}

	return kubernetespkg.CanonicalizeCRDDescriptors(descriptors)
}

func customResourceOpenAPISchemaRuntime(version RuntimeValue) (RuntimeValue, SourceDiagnosticLocation, error) {
	versionSchema, exists := runtimeMapValue(version, "schema")
	if !exists {
		return RuntimeValue{}, SourceDiagnosticLocation{}, errors.New("schema is missing")
	}
	openAPISchema, exists := runtimeMapValue(versionSchema, "openAPIV3Schema")
	if !exists || runtimeNodeContents(openAPISchema).Kind() != Map {
		return RuntimeValue{}, SourceDiagnosticLocation{}, errors.New("schema.openAPIV3Schema must be a Map")
	}
	openAPISchema = runtimeNodeContents(openAPISchema)
	metadata := openAPISchema.Metadata()
	location := SourceDiagnosticLocation{Path: metadata.SourcePath, Span: metadata.Span, Message: "CRD OpenAPI schema"}

	return openAPISchema, location, nil
}

func encodeCRDOpenAPISchema(schema *crdVersionSchema) ([]byte, error) {
	value := schema.openAPISchema
	if schema.openAPISchemaNode != nil {
		var err error
		value, err = runtimeYAMLNodeValue(schema.openAPISchemaNode, nil, nil, "", nil)
		if err != nil {
			return nil, err
		}
	}
	data, err := runtimeValueAsJSON(value)
	if err != nil {
		return nil, err
	}
	encoded, err := jsonv2.Marshal(data, jsonv2.Deterministic(true))
	if err != nil {
		return nil, err
	}

	return encoded, nil
}

func customResourceRuntimeValidationDiagnostic(value RuntimeValue, validationErrors field.ErrorList, schemaLocation SourceDiagnosticLocation) error {
	kind, _ := runtimeStringField(runtimeNodeContents(value), "kind")
	messages := make([]string, 0, len(validationErrors))
	var primary RuntimeValue
	var primaryFound bool
	var related []SourceDiagnosticLocation
	anyRedacted := false
	for _, validationError := range validationErrors {
		fieldPath := customResourceFieldPath(strings.TrimPrefix(validationError.Field, "resource"))
		sanitized := validationError
		if shouldRedactValidationPath(value, kind, fieldPath) {
			sanitized = sanitizeValidationFieldError(validationError)
			anyRedacted = true
		}
		messages = append(messages, sanitized.Error())
		current, locations := customResourceRuntimeFieldValueAtPath(value, fieldPath)
		related = appendSourceLocations(related, locations, "", SourceSpan{}, "")
		metadata := current.Metadata()
		if !primaryFound && metadata.SourcePath != "" && metadata.Span.End > metadata.Span.Start {
			primary = current
			primaryFound = true
		}
	}
	related = appendSourceLocations(related, nil, schemaLocation.Path, schemaLocation.Span, schemaLocation.Message)
	message := strings.Join(messages, "; ")
	if primaryFound {
		metadata := primary.Metadata()
		related = withoutSourceLocation(related, metadata.SourcePath, metadata.Span)

		return SourceDiagnosticError{Path: metadata.SourcePath, Code: "MCL-CRD", Message: message, Span: metadata.Span, Related: related, OmitSourceSnippet: metadata.OmitSourceSnippet || anyRedacted, Cause: fmt.Errorf("%s", message)}
	}
	if len(related) != 0 {
		return SourceDiagnosticError{Code: "MCL-CRD", Message: message, Related: related, OmitSourceSnippet: value.Metadata().OmitSourceSnippet || anyRedacted, Cause: fmt.Errorf("%s", message)}
	}

	return fmt.Errorf("%s", message)
}

func customResourceRuntimeFieldValueAtPath(value RuntimeValue, path []string) (RuntimeValue, []SourceDiagnosticLocation) {
	current := runtimeNodeContents(value)
	var related []SourceDiagnosticLocation
	for _, segment := range path {
		current = runtimeNodeContents(current)
		metadata := current.Metadata()
		if current.Kind() == Map || current.Kind() == List || current.Kind() == AdapterBundle {
			related = appendSourceLocations(related, metadata.SourceLocations, metadata.SourcePath, metadata.Span, "Containing value")
		}
		var next RuntimeValue
		var exists bool
		//nolint:exhaustive // 部分的なKind判定であり、その他の値は後続の共通処理で扱います。
		switch current.Kind() {
		case Map:
			next, exists = runtimeMapValue(current, segment)
		case List, AdapterBundle:
			index, err := strconv.Atoi(segment)
			if err == nil && index >= 0 && index < len(current.List) {
				next, exists = current.List[index], true
			}
		}
		if !exists {
			return current, related
		}
		current = next
	}
	current = runtimeNodeContents(current)
	metadata := current.Metadata()
	related = appendSourceLocations(related, metadata.SourceLocations, "", SourceSpan{}, "")

	return current, related
}

func compileCRDValidatorJSON(data any) (crdvalidation.SchemaValidator, *structuralschema.Structural, *crdcel.Validator, error) {
	encoded, err := jsonv2.Marshal(data)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("encode openAPIV3Schema: %w", err)
	}

	return compileCRDValidatorJSONBytes(encoded)
}

func compileCRDValidatorJSONBytes(encoded []byte) (crdvalidation.SchemaValidator, *structuralschema.Structural, *crdcel.Validator, error) {
	var versionedSchema apiextensionsv1.JSONSchemaProps
	if err := jsonv2.Unmarshal(encoded, &versionedSchema); err != nil {
		return nil, nil, nil, fmt.Errorf("decode openAPIV3Schema: %w", err)
	}
	internalSchema := new(apiextensions.JSONSchemaProps)
	if err := apiextensionsv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(&versionedSchema, internalSchema, nil); err != nil {
		return nil, nil, nil, fmt.Errorf("convert openAPIV3Schema: %w", err)
	}
	structural, err := structuralschema.NewStructural(internalSchema)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("convert to structural schema: %w", err)
	}
	validator, _, err := crdvalidation.NewSchemaValidator(internalSchema)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("create schema validator: %w", err)
	}
	celValidator := crdcel.NewValidator(structural, true, celconfig.PerCallLimit)

	return validator, structural, celValidator, nil
}

func runtimeValueAsKubernetesJSON(value RuntimeValue) (any, error) {
	value = runtimeNodeContents(value)
	switch value.Kind() {
	case Null:
		return nil, nil
	case Bool:
		return value.BoolValue(), nil
	case Integer:
		displayValue := value.TextValue()
		if value.Metadata().OmitSourceSnippet {
			displayValue = redactedValidationValue
		}
		if _, err := parseRuntimeInteger(value.TextValue()); err != nil {
			return nil, fmt.Errorf("integer %q exceeds the %d-digit limit", displayValue, maxNumericCoefficientDigits)
		}
		converted, err := strconv.ParseInt(value.TextValue(), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("integer %q is outside Kubernetes' supported range", displayValue)
		}

		return converted, nil
	case Decimal:
		parsed, err := parseRuntimeDecimal(value.TextValue())
		if err != nil {
			return nil, err
		}
		if err := validateRuntimeDecimal(parsed); err != nil {
			return nil, err
		}
		converted, _ := parsed.Float64()
		if math.IsInf(converted, 0) || math.IsNaN(converted) {
			return nil, errors.New("decimal is outside Kubernetes' supported numeric range")
		}
		// Kubernetes validates numbers as float64. Compare their decimal JSON
		// representation so ordinary fractions remain valid without silently
		// rounding values that require more precision than JSON can preserve.
		if !decimal.NewFromFloat(converted).Equal(parsed) {
			return nil, errors.New("decimal cannot round-trip through a Kubernetes number without losing precision")
		}

		return converted, nil
	case String:
		return value.TextValue(), nil
	case List, AdapterBundle:
		result := make([]any, len(value.List))
		for index, item := range value.List {
			converted, err := runtimeValueAsKubernetesJSON(item)
			if err != nil {
				return nil, fmt.Errorf("item %d: %w", index, err)
			}
			result[index] = converted
		}

		return result, nil
	case Map:
		result := make(map[string]any, len(value.Map))
		for _, entry := range value.Map {
			converted, err := runtimeValueAsKubernetesJSON(entry.Value)
			if err != nil {
				return nil, fmt.Errorf("field %q: %w", entry.Key, err)
			}
			result[entry.Key] = converted
		}

		return result, nil
	default:
		return nil, fmt.Errorf("cannot validate %s as a Kubernetes resource", kindName(value.Kind()))
	}
}

func customResourceFieldPath(path string) []string {
	var segments []string
	for len(path) > 0 {
		path = strings.TrimPrefix(path, ".")
		fieldEnd := strings.IndexAny(path, ".[ ")
		if fieldEnd < 0 {
			segments = append(segments, path)

			break
		}
		if fieldEnd > 0 {
			segments = append(segments, path[:fieldEnd])
			path = path[fieldEnd:]

			continue
		}
		if path[0] == '[' {
			end := strings.IndexByte(path, ']')
			if end < 0 {
				break
			}
			segments = append(segments, path[1:end])
			path = path[end+1:]

			continue
		}
		path = path[1:]
	}

	return segments
}
