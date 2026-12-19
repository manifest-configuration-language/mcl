package engine

import (
	"strings"
	"sync"

	"github.com/manifest-configuration-language/mcl/internal/k8sschema"
	semtypes "github.com/manifest-configuration-language/mcl/internal/types"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
)

type mergeTopologySchemaKey struct {
	kubernetesVersion string
	apiVersion        string
	kind              string
}

var cachedMergeTopologySchemas sync.Map //nolint:gochecknoglobals

func cachedBuiltinMergeTopologySchema(kubernetesVersion, apiVersion, kind string) (*ResolvedType, bool) {
	key := mergeTopologySchemaKey{kubernetesVersion: kubernetesVersion, apiVersion: apiVersion, kind: kind}
	if cached, ok := cachedMergeTopologySchemas.Load(key); ok {
		return cached.(*ResolvedType), true
	}
	schema, exists := builtinKubernetesSchemaTypeForVersion(kubernetesVersion, apiVersion, kind)
	if !exists {
		return nil, false
	}
	topology := mergeTopologySchema(schema)
	actual, _ := cachedMergeTopologySchemas.LoadOrStore(key, &topology)

	return actual.(*ResolvedType), true
}

func annotateRuntimeKubernetesSchema(value *RuntimeValue, module *ModuleContext) {
	if value == nil || module == nil {
		return
	}
	contents := runtimeMapContents(*value)
	if contents.Kind() != Map {
		return
	}
	apiVersion, hasVersion := runtimeStringField(contents, "apiVersion")
	kind, hasKind := runtimeStringField(contents, "kind")
	if !hasVersion || !hasKind {
		return
	}
	resourceType := apiVersion + "/" + kind
	if topology, exists := cachedBuiltinMergeTopologySchema(module.KubernetesVersion, apiVersion, kind); exists {
		if existing := runtimeSchemaProvenance(*value); existing != nil && !existing.Unknown && existing.Path == "" && existing.ResourceType == resourceType && existing.Type == topology {
			return
		}
		annotateRuntimeSchemaProvenance(value, resourceType, "", topology)
		return
	}
	group, version := "", apiVersion
	if separator := strings.IndexByte(apiVersion, '/'); separator >= 0 {
		group, version = apiVersion[:separator], apiVersion[separator+1:]
	}
	if registered, exists := module.CRDSchemas[customResourceDefinitionKey{group: group, version: version, kind: kind}]; exists && registered.typeExpr != nil {
		topology := mergeTopologySchema(*registered.typeExpr)
		annotateRuntimeSchemaProvenance(value, apiVersion+"/"+kind, "", &topology)
		return
	}
	annotateUnknownRuntimeSchemaProvenance(value, apiVersion+"/"+kind)
}

func runtimeHasKubernetesGVK(value RuntimeValue) bool {
	contents := runtimeMapContents(value)
	_, hasVersion := runtimeStringField(contents, "apiVersion")
	_, hasKind := runtimeStringField(contents, "kind")
	return hasVersion && hasKind
}

func shouldDeferKubernetesSchemaMerge(value RuntimeValue, module *ModuleContext) bool {
	if module == nil {
		return false
	}
	if provenance := runtimeSchemaProvenance(value); provenance != nil {
		if provenance.Unknown {
			return mergeSchemaForProvenance(*provenance, module) == nil
		}
		return false
	}
	resource := runtimeMapContents(value)
	apiVersion, hasVersion := runtimeStringField(resource, "apiVersion")
	kind, hasKind := runtimeStringField(resource, "kind")
	if !hasVersion || !hasKind || !strings.Contains(apiVersion, "/") {
		return false
	}
	if k8sschema.HasBuiltinSchemaForVersion(module.KubernetesVersion, apiVersion, kind) {
		return false
	}
	group, version, _ := strings.Cut(apiVersion, "/")
	_, registered := module.CRDSchemas[customResourceDefinitionKey{group: group, version: version, kind: kind}]
	return !registered
}

func runtimeSchemaProvenance(value RuntimeValue) *SchemaProvenance {
	if typing := value.Metadata().Typing; typing != nil {
		return typing.SchemaProvenance
	}
	return nil
}

func mergeSchemaForProvenance(provenance SchemaProvenance, module *ModuleContext) *ResolvedType {
	if module == nil {
		return nil
	}
	separator := strings.LastIndexByte(provenance.ResourceType, '/')
	if separator < 0 {
		return nil
	}
	apiVersion, kind := provenance.ResourceType[:separator], provenance.ResourceType[separator+1:]
	group, version := "", apiVersion
	if index := strings.IndexByte(apiVersion, '/'); index >= 0 {
		group, version = apiVersion[:index], apiVersion[index+1:]
	}
	var root ResolvedType
	if builtin, exists := builtinKubernetesSchemaTypeForVersion(module.KubernetesVersion, apiVersion, kind); exists {
		root = builtin
	} else if custom, exists := module.CRDSchemas[customResourceDefinitionKey{group: group, version: version, kind: kind}]; exists && custom.typeExpr != nil {
		root = *custom.typeExpr
	} else {
		return nil
	}
	current := &root
	segments := provenance.PathSegments
	if segments == nil && provenance.Path != "" {
		for _, segment := range strings.Split(provenance.Path, ".") {
			segments = append(segments, SchemaPathSegment{Field: segment})
		}
	}
	for _, segment := range segments {
		if !segment.ListElement {
			child, exists := schemaFieldType(*current, segment.Field)
			if !exists {
				return nil
			}
			current = child
		}
		if segment.ListElement {
			child, exists := schemaElementType(*current)
			if !exists {
				return nil
			}
			current = child
		}
	}
	topology := mergeTopologySchema(*current)
	return &topology
}

func annotateRuntimeKubernetesMergeSchema(base *RuntimeValue, patch RuntimeValue, module *ModuleContext) {
	annotateRuntimeKubernetesSchema(base, module)
	if provenance := runtimeSchemaProvenance(*base); provenance != nil && (provenance.Path != "" || provenance.Unknown) {
		if schema := mergeSchemaForProvenance(*provenance, module); schema != nil {
			annotateRuntimeSchemaProvenancePath(base, provenance.ResourceType, provenance.Path, provenance.PathSegments, schema)
		}
	}
	if !runtimeHasKubernetesGVK(*base) {
		annotateRuntimeKubernetesSchema(&patch, module)
		inheritRuntimeSchemaProvenance(base, patch, patch)
	}
}

func mergeTopologySchema(schema ResolvedType) ResolvedType {
	result := semtypes.Clone(schema)
	var soften func(*ResolvedType)
	soften = func(current *ResolvedType) {
		if current == nil {
			return
		}
		for index := range current.Fields {
			current.Fields[index].Optional = true
			soften(&current.Fields[index].Type)
		}
		soften(current.Element)
		soften(current.AdditionalProperties)
		for index := range current.Options {
			soften(&current.Options[index])
		}
	}
	soften(&result)
	return result
}

func builtinKubernetesSchemaTypeForVersion(version, apiVersion, kind string) (ResolvedType, bool) {
	schema, exists := k8sschema.BuiltinForVersion(version, apiVersion, kind)
	if !exists {
		return ResolvedType{}, false
	}

	return mclSchemaType(schema), true
}

func structuralSchemaType(schema *structuralschema.Structural, _ int) ResolvedType {
	return mclSchemaType(k8sschema.FromStructural(schema))
}

func mclSchemaType(schema k8sschema.Type) ResolvedType {
	if schema.Kind == "Never" {
		return ResolvedType{Name: typeNever}
	}
	if len(schema.Options) > 0 {
		result := mclSchemaType(schema.Options[0])
		for _, option := range schema.Options[1:] {
			result = joinStaticTypes(result, mclSchemaType(option))
		}

		return result
	}
	result := ResolvedType{
		Name: schema.Kind, ListType: schema.ListType, ListMapKeys: schema.ListMapKeys,
		MapType: schema.MapType, PatchStrategy: schema.PatchStrategy, PatchMergeKey: schema.PatchMergeKey, TopologyError: schema.TopologyError,
		DefaultJSON: schema.DefaultJSON, DefaultSet: schema.DefaultSet,
	}
	if schema.Element != nil {
		element := mclSchemaType(*schema.Element)
		result.Element = &element
	}
	if len(schema.Fields) > 0 || schema.Fields != nil {
		result.Fields = make([]TypeField, len(schema.Fields))
		for index, field := range schema.Fields {
			result.Fields[index] = TypeField{Name: field.Name, Type: mclSchemaType(field.Type), Optional: field.Optional}
		}
	}
	result.OpenRecord = schema.OpenRecord
	if schema.AdditionalProperties != nil {
		additional := mclSchemaType(*schema.AdditionalProperties)
		result.AdditionalProperties = &additional
	}

	return result
}

func schemaFieldType(schemaType ResolvedType, fieldName string) (*ResolvedType, bool) {
	field, exists := k8sschema.FieldType(k8sschemaType(schemaType), fieldName)
	if !exists {
		return nil, false
	}
	result := mclSchemaType(field)

	return &result, true
}

func schemaElementType(schemaType ResolvedType) (*ResolvedType, bool) {
	element, exists := k8sschema.ElementType(k8sschemaType(schemaType))
	if !exists {
		return nil, false
	}
	result := mclSchemaType(element)

	return &result, true
}

func k8sschemaType(schema ResolvedType) k8sschema.Type {
	result := k8sschema.Type{
		Kind: schema.Name, OpenRecord: schema.OpenRecord, ListType: schema.ListType,
		ListMapKeys: schema.ListMapKeys, MapType: schema.MapType,
		PatchStrategy: schema.PatchStrategy, PatchMergeKey: schema.PatchMergeKey, TopologyError: schema.TopologyError,
		DefaultJSON: schema.DefaultJSON, DefaultSet: schema.DefaultSet,
	}
	if schema.Name == typeMap || schema.Fields != nil || schema.OpenRecord {
		result.Kind = ""
	}
	if schema.Element != nil {
		element := k8sschemaType(*schema.Element)
		result.Element = &element
	}
	if schema.AdditionalProperties != nil {
		additional := k8sschemaType(*schema.AdditionalProperties)
		result.AdditionalProperties = &additional
	}
	if len(schema.Options) > 0 {
		result.Options = make([]k8sschema.Type, len(schema.Options))
		for index, option := range schema.Options {
			result.Options[index] = k8sschemaType(option)
		}
	}
	if schema.Fields != nil {
		result.Fields = make([]k8sschema.Field, len(schema.Fields))
		for index, field := range schema.Fields {
			result.Fields[index] = k8sschema.Field{Name: field.Name, Type: k8sschemaType(field.Type), Optional: field.Optional}
		}
	}

	return result
}
