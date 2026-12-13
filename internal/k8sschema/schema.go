// Package k8sschemaはKubernetes Schemaを言語非依存の型モデルへ変換します。
package k8sschema

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/kube-openapi/pkg/validation/spec"
)

const (
	maxDepth          = 128
	kindNever         = "Never"
	schemaTypeInteger = "integer"
	schemaTypeObject  = "object"
	schemaTypeString  = "string"
)

var builtinValidators sync.Map //nolint:gochecknoglobals

type builtinValidator struct {
	schema           *jsonschema.Schema
	structural       *structuralschema.Structural
	branchValidators sync.Map
}

type Type struct {
	Kind                 string
	Element              *Type
	ListType             string
	ListMapKeys          []string
	MapType              string
	PatchStrategy        []string
	PatchMergeKey        string
	TopologyError        string
	DefaultJSON          string
	DefaultSet           bool
	Options              []Type
	Fields               []Field
	OpenRecord           bool
	AdditionalProperties *Type
}

// ValidateBuiltinは組み込みKubernetes Schemaでインスタンスを検証します。
func ValidateBuiltin(apiVersion, kind string, value any) []error {
	return ValidateBuiltinForVersion(DefaultKubernetesVersion, apiVersion, kind, value)
}

// ValidateBuiltinForVersionは指定した組み込みKubernetes Schemaでinstanceを検証します。
func ValidateBuiltinForVersion(version, apiVersion, kind string, value any) []error {
	resource, exists, err := BuiltinOpenAPIForVersion(version, apiVersion, kind)
	if err != nil {
		return []error{err}
	}
	if !exists {
		return nil
	}
	key := resourceVersionKey(version, apiVersion, kind)
	compiled, exists := builtinValidators.Load(key)
	if !exists {
		created, err := compileBuiltinValidator(resource.Schema, resource.Definitions)
		if err != nil {
			return []error{err}
		}
		stored, _ := builtinValidators.LoadOrStore(key, created)
		compiled = stored
	}
	validator := compiled.(*builtinValidator)
	var validationErrors []error
	if err := validator.schema.Validate(value); err != nil {
		validationErrors = append(validationErrors, err)
	}
	validationErrors = append(validationErrors, validateBuiltinUnknownFieldsWithBranchValidator(resource.Schema, resource.Definitions, value, func(branch *spec.Schema, value any) bool {
		return validator.validateBranch(branch, resource.Definitions, value)
	})...)
	if object, ok := value.(map[string]any); ok {
		for _, err := range listtype.ValidateListSetsAndMaps(field.NewPath("resource"), validator.structural, object) {
			validationErrors = append(validationErrors, err)
		}
	}

	return validationErrors
}

// HasBuiltinSchemaは組み込みSchemaが指定したGVKに登録されているかを返します。
func HasBuiltinSchema(apiVersion, kind string) bool {
	return HasBuiltinSchemaForVersion(DefaultKubernetesVersion, apiVersion, kind)
}

// HasBuiltinSchemaForVersionは指定したCatalogにresource Schemaがあるか返します。
func HasBuiltinSchemaForVersion(version, apiVersion, kind string) bool {
	_, exists, _ := BuiltinOpenAPIForVersion(version, apiVersion, kind)

	return exists
}

func resourceVersionKey(version, apiVersion, kind string) string {
	normalized, err := NormalizeKubernetesVersion(version)
	if err != nil {
		return version + "/" + apiVersion + "/" + kind
	}

	return normalized + "/" + apiVersion + "/" + kind
}

func compileBuiltinValidator(resource *spec.Schema, definitions spec.Definitions) (*builtinValidator, error) {
	document, err := json.Marshal(struct {
		Schema      string           `json:"$schema"`
		Definitions spec.Definitions `json:"definitions"`
		AllOf       []spec.Schema    `json:"allOf"`
	}{
		Schema:      "http://json-schema.org/draft-04/schema#",
		Definitions: definitions,
		AllOf:       []spec.Schema{*resource},
	})
	if err != nil {
		return nil, fmt.Errorf("encode built-in Kubernetes schema: %w", err)
	}
	var schemaDocument map[string]any
	if err := json.Unmarshal(document, &schemaDocument); err != nil {
		return nil, fmt.Errorf("decode built-in Kubernetes schema: %w", err)
	}
	normalizeKubernetesSchemaExtensions(schemaDocument)
	normalizeToNullable(schemaDocument)
	document, err = json.Marshal(schemaDocument)
	if err != nil {
		return nil, fmt.Errorf("encode normalized Kubernetes schema: %w", err)
	}
	parsed, err := jsonschema.UnmarshalJSON(bytes.NewReader(document))
	if err != nil {
		return nil, fmt.Errorf("parse built-in Kubernetes schema: %w", err)
	}
	compiler := jsonschema.NewCompiler()
	const resourceURL = "mcl://kubernetes/builtin-resource.json"
	if err := compiler.AddResource(resourceURL, parsed); err != nil {
		return nil, fmt.Errorf("register built-in Kubernetes schema: %w", err)
	}
	compiled, err := compiler.Compile(resourceURL)
	if err != nil {
		return nil, fmt.Errorf("compile built-in Kubernetes schema: %w", err)
	}
	structural := builtinStructuralSchema(resource, definitions, 0)

	return &builtinValidator{schema: compiled, structural: structural}, nil
}

func normalizeKubernetesSchemaExtensions(value any) {
	switch value := value.(type) {
	case map[string]any:
		if value["x-kubernetes-int-or-string"] == true || value["format"] == "int-or-string" {
			value["type"] = []string{schemaTypeString, schemaTypeInteger}
			delete(value, "x-kubernetes-int-or-string")
			delete(value, "format")
		}
		for _, child := range value {
			normalizeKubernetesSchemaExtensions(child)
		}
		if value["nullable"] == true {
			delete(value, "nullable")
			constraints := make(map[string]any, len(value))
			maps.Copy(constraints, value)
			clear(value)
			value["anyOf"] = []any{constraints, map[string]any{"type": "null"}}
		}
	case []any:
		for _, child := range value {
			normalizeKubernetesSchemaExtensions(child)
		}
	}
}

// normalizeToNullable accepts null for optional object properties, matching
// Kubernetes "null means omitted" semantics.
func normalizeToNullable(value any) {
	var visit func(any)
	visit = func(value any) {
		switch schema := value.(type) {
		case map[string]any:
			properties, hasProperties := schema["properties"].(map[string]any)
			if hasProperties {
				required := make(map[string]struct{})
				if requiredProperties, ok := schema["required"].([]any); ok {
					for _, property := range requiredProperties {
						if name, ok := property.(string); ok {
							required[name] = struct{}{}
						}
					}
				}
				for name, property := range properties {
					visit(property)
					if _, isRequired := required[name]; !isRequired && !schemaAllowsNull(property) {
						properties[name] = map[string]any{
							"anyOf": []any{property, map[string]any{"type": "null"}},
						}
					}
				}
			}
			for keyword, child := range schema {
				switch keyword {
				case "items", "additionalItems", "additionalProperties", "allOf", "anyOf", "oneOf", "not":
					visit(child)
				case "definitions", "$defs", "patternProperties", "dependencies":
					if schemas, ok := child.(map[string]any); ok {
						for _, nestedSchema := range schemas {
							visit(nestedSchema)
						}
					} else {
						visit(child)
					}
				}
			}
		case []any:
			for _, child := range schema {
				visit(child)
			}
		}
	}
	visit(value)
}

func schemaAllowsNull(value any) bool {
	schema, ok := value.(map[string]any)
	if !ok {
		return false
	}
	if schema["nullable"] == true || schema["type"] == "null" {
		return true
	}
	if types, ok := schema["type"].([]any); ok {
		for _, kind := range types {
			if kind == "null" {
				return true
			}
		}
	}
	if enumeration, ok := schema["enum"].([]any); ok {
		for _, candidate := range enumeration {
			if candidate == nil {
				return true
			}
		}
	}
	for _, keyword := range []string{"anyOf", "oneOf"} {
		if alternatives, ok := schema[keyword].([]any); ok {
			if slices.ContainsFunc(alternatives, schemaAllowsNull) {
				return true
			}
		}
	}

	return false
}

type Field struct {
	Name     string
	Type     Type
	Optional bool
}

func Builtin(apiVersion, kind string) (Type, bool) {
	return BuiltinForVersion(DefaultKubernetesVersion, apiVersion, kind)
}

// BuiltinForVersion returns the structural type for a resource in the selected catalog.
func BuiltinForVersion(version, apiVersion, kind string) (Type, bool) {
	resource, exists, err := BuiltinOpenAPIForVersion(version, apiVersion, kind)
	if err != nil || !exists {
		return Type{}, false
	}

	return openAPISchema(resource.Schema, resource.Definitions, make(map[string]*Type), 0), true
}

func FromStructural(schema *structuralschema.Structural) Type {
	return structuralSchema(schema, 0)
}

func FieldType(schema Type, fieldName string) (Type, bool) {
	if len(schema.Options) > 0 {
		var result Type
		found := false
		for _, option := range schema.Options {
			child, exists := FieldType(option, fieldName)
			if !exists {
				continue
			}
			if !found {
				result = child
				found = true
			} else {
				result = union(result, child)
			}
		}
		if found {
			return result, true
		}
	}
	for _, field := range schema.Fields {
		if field.Name == fieldName {
			return field.Type, true
		}
	}
	if schema.OpenRecord {
		if schema.AdditionalProperties != nil {
			return *schema.AdditionalProperties, true
		}

		return Type{Kind: "Any"}, true
	}

	return Type{}, false
}

func ElementType(schema Type) (Type, bool) {
	if schema.Kind == "List" && schema.Element != nil {
		return *schema.Element, true
	}
	for _, option := range schema.Options {
		if element, exists := ElementType(option); exists {
			return element, true
		}
	}

	return Type{}, false
}

func openAPISchema(schema *spec.Schema, definitions spec.Definitions, refs map[string]*Type, depth int) Type {
	if schema == nil || depth > maxDepth {
		return Type{Kind: "Any"}
	}
	if ref := schema.Ref.String(); ref != "" {
		if existing, exists := refs[ref]; exists {
			return *existing
		}
		resolved := &Type{Kind: "Any"}
		refs[ref] = resolved
		definition := resolveOpenAPIReference(schema, definitions)
		if definition == nil {
			return *resolved
		}
		*resolved = openAPISchema(definition, definitions, refs, depth+1)
		// Kubernetes defaults protocol during admission, but the built-in
		// OpenAPI v2 catalog describes this only in prose. A missing protocol
		// and an explicit TCP must identify the same associative list item.
		// Do not rewrite the manifest or apply this to arbitrary CRD fields.
		if ref == "#/definitions/io.k8s.api.core.v1.ServicePort" || ref == "#/definitions/io.k8s.api.core.v1.ContainerPort" {
			for i := range resolved.Fields {
				field := &resolved.Fields[i]
				if field.Name == "protocol" && !field.Type.DefaultSet {
					field.Type.DefaultSet, field.Type.DefaultJSON = true, `"TCP"`
				}
			}
		}

		return *resolved
	}
	types := []string(schema.Type)
	if schema.Format == "int-or-string" {
		types = []string{schemaTypeInteger, schemaTypeString}
	}
	if len(types) == 0 && len(schema.Properties) > 0 {
		types = []string{schemaTypeObject}
	}
	var inferred Type
	set := false
	for _, schemaKind := range types {
		current := openAPISchemaKind(schemaKind, schema, definitions, refs, depth)
		if !set {
			inferred, set = current, true
		} else {
			inferred = union(inferred, current)
		}
	}
	if !set {
		inferred = Type{Kind: "Any"}
	}
	if schema.Nullable && inferred.Kind != "Null" {
		inferred = union(inferred, Type{Kind: "Null"})
	}
	for index := range schema.AllOf {
		branch := openAPISchema(&schema.AllOf[index], definitions, refs, depth+1)
		inferred = intersect(inferred, branch)
	}
	for _, branches := range [][]spec.Schema{schema.AnyOf, schema.OneOf} {
		if len(branches) == 0 {
			continue
		}
		var alternatives Type
		for index := range branches {
			branch := openAPISchema(&branches[index], definitions, refs, depth+1)
			if index == 0 {
				alternatives = branch
			} else {
				alternatives = union(alternatives, branch)
			}
		}
		inferred = intersect(inferred, alternatives)
	}
	if schema.Default != nil {
		encoded, err := json.Marshal(schema.Default)
		if err != nil {
			inferred.TopologyError = fmt.Sprintf("encode schema default: %v", err)
		} else {
			inferred.DefaultJSON, inferred.DefaultSet = string(encoded), true
		}
	}

	return inferred
}

func openAPISchemaKind(kind string, schema *spec.Schema, definitions spec.Definitions, refs map[string]*Type, depth int) Type {
	switch kind {
	case "null":
		return Type{Kind: "Null"}
	case "boolean":
		return Type{Kind: "Bool"}
	case schemaTypeInteger:
		return Type{Kind: "Int"}
	case "number":
		return Type{Options: []Type{{Kind: "Int"}, {Kind: "Decimal"}}}
	case schemaTypeString:
		return Type{Kind: "String"}
	case "array":
		element := Type{Kind: "Any"}
		if schema.Items != nil {
			if schema.Items.Schema != nil {
				element = openAPISchema(schema.Items.Schema, definitions, refs, depth+1)
			} else if len(schema.Items.Schemas) > 0 {
				options := make([]Type, len(schema.Items.Schemas))
				for index := range schema.Items.Schemas {
					options[index] = openAPISchema(&schema.Items.Schemas[index], definitions, refs, depth+1)
				}
				element = Type{Options: options}
			}
		}

		result := Type{Kind: "List", Element: &element}
		if raw, exists := schema.Extensions["x-kubernetes-list-type"]; exists {
			listType, ok := raw.(string)
			if !ok {
				result.TopologyError = "x-kubernetes-list-type must be a String"
			} else {
				result.ListType = listType
			}
		}
		result.ListMapKeys = stringSlice(schema.Extensions["x-kubernetes-list-map-keys"])
		if _, exists := schema.Extensions["x-kubernetes-list-map-keys"]; exists && result.ListMapKeys == nil {
			result.TopologyError = "x-kubernetes-list-map-keys must be a List<String>"
		}
		if raw, exists := schema.Extensions["x-kubernetes-patch-strategy"]; exists {
			strategy, ok := raw.(string)
			if !ok {
				result.TopologyError = "x-kubernetes-patch-strategy must be a String"
			} else {
				result.PatchStrategy = strings.Fields(strings.ReplaceAll(strategy, ",", " "))
			}
		}
		if raw, exists := schema.Extensions["x-kubernetes-patch-merge-key"]; exists {
			mergeKey, ok := raw.(string)
			if !ok {
				result.TopologyError = "x-kubernetes-patch-merge-key must be a String"
			} else {
				result.PatchMergeKey = mergeKey
			}
		}
		if schema.Default != nil {
			encoded, err := json.Marshal(schema.Default)
			if err != nil {
				result.TopologyError = fmt.Sprintf("encode schema default: %v", err)
			} else {
				result.DefaultJSON, result.DefaultSet = string(encoded), true
			}
		}

		return result
	case schemaTypeObject:
		required := make(map[string]bool, len(schema.Required))
		for _, name := range schema.Required {
			required[name] = true
		}
		fields := make([]Field, 0, len(schema.Properties))
		for name := range schema.Properties {
			property := schema.Properties[name]
			fields = append(fields, Field{Name: name, Type: openAPISchema(&property, definitions, refs, depth+1), Optional: !required[name]})
		}
		slices.SortFunc(fields, func(left, right Field) int { return strings.Compare(left.Name, right.Name) })
		open := schema.AdditionalProperties == nil || schema.AdditionalProperties.Allows || schema.AdditionalProperties.Schema != nil
		var additional *Type
		if schema.AdditionalProperties != nil {
			if schema.AdditionalProperties.Schema != nil {
				value := openAPISchema(schema.AdditionalProperties.Schema, definitions, refs, depth+1)
				additional = &value
			} else if !schema.AdditionalProperties.Allows {
				open = false
			}
		}

		result := Type{Fields: fields, OpenRecord: open, AdditionalProperties: additional}
		if raw, exists := schema.Extensions["x-kubernetes-map-type"]; exists {
			mapType, ok := raw.(string)
			if !ok {
				result.TopologyError = "x-kubernetes-map-type must be a String"
			} else {
				result.MapType = mapType
			}
		}

		return result
	default:
		return Type{Kind: "Any"}
	}
}

func structuralSchema(schema *structuralschema.Structural, depth int) Type {
	if schema == nil || depth > maxDepth {
		return Type{Kind: "Any"}
	}
	var inferred Type
	switch schema.Type {
	case "null":
		inferred = Type{Kind: "Null"}
	case "boolean":
		inferred = Type{Kind: "Bool"}
	case schemaTypeInteger:
		inferred = Type{Kind: "Int"}
	case "number":
		inferred = Type{Options: []Type{{Kind: "Int"}, {Kind: "Decimal"}}}
	case schemaTypeString:
		inferred = Type{Kind: "String"}
	case "array":
		element := structuralSchema(schema.Items, depth+1)
		inferred = Type{Kind: "List", Element: &element}
		if schema.XListType != nil {
			inferred.ListType = *schema.XListType
		}
		inferred.ListMapKeys = slices.Clone(schema.XListMapKeys)
	case schemaTypeObject:
		required := make(map[string]bool)
		if schema.ValueValidation != nil {
			for _, name := range schema.ValueValidation.Required {
				required[name] = true
			}
		}
		fields := make([]Field, 0, len(schema.Properties))
		for name, property := range schema.Properties {
			fields = append(fields, Field{Name: name, Type: structuralSchema(&property, depth+1), Optional: !required[name]})
		}
		slices.SortFunc(fields, func(left, right Field) int { return strings.Compare(left.Name, right.Name) })
		open := schema.XPreserveUnknownFields
		var additional *Type
		if schema.AdditionalProperties != nil {
			open = open || schema.AdditionalProperties.Bool || schema.AdditionalProperties.Structural != nil
			if schema.AdditionalProperties.Structural != nil {
				value := structuralSchema(schema.AdditionalProperties.Structural, depth+1)
				additional = &value
			}
		}
		inferred = Type{Fields: fields, OpenRecord: open, AdditionalProperties: additional}
		if schema.XMapType != nil {
			inferred.MapType = *schema.XMapType
		}
	default:
		inferred = Type{Kind: "Any"}
	}
	if schema.Default.Object != nil {
		encoded, err := json.Marshal(schema.Default.Object)
		if err != nil {
			inferred.TopologyError = fmt.Sprintf("encode schema default: %v", err)
		} else {
			inferred.DefaultJSON, inferred.DefaultSet = string(encoded), true
		}
	}
	if schema.Nullable && inferred.Kind != "Null" {
		inferred = union(inferred, Type{Kind: "Null"})
	}

	return inferred
}

func union(left, right Type) Type {
	options := make([]Type, 0, 2)
	for _, candidate := range []Type{left, right} {
		if len(candidate.Options) > 0 {
			options = append(options, candidate.Options...)
		} else {
			options = append(options, candidate)
		}
	}
	filtered := options[:0]
	for _, option := range options {
		if hasNoValues(option) {
			continue
		}
		if option.Kind == "Any" {
			return Type{Kind: "Any"}
		}
		if option.Kind != kindNever {
			filtered = append(filtered, option)
		}
	}
	switch len(filtered) {
	case 0:
		return Type{Kind: kindNever}
	case 1:
		return filtered[0]
	default:
		return Type{Options: filtered}
	}
}

func intersect(left, right Type) Type {
	if hasNoValues(left) || hasNoValues(right) {
		return Type{Kind: kindNever}
	}
	if left.Kind == "Any" {
		return right
	}
	if right.Kind == "Any" {
		return left
	}
	if len(left.Options) > 0 {
		options := make([]Type, 0, len(left.Options))
		for _, option := range left.Options {
			intersection := intersect(option, right)
			if intersection.Kind != kindNever {
				options = append(options, intersection)
			}
		}
		if len(options) == 1 {
			return options[0]
		}
		if len(options) > 1 {
			return Type{Options: options}
		}

		return Type{Kind: kindNever}
	}
	if len(right.Options) > 0 {
		return intersect(right, left)
	}
	if left.Kind != right.Kind {
		return Type{Kind: kindNever}
	}
	if left.Kind == "List" {
		if left.Element == nil {
			return right
		}
		if right.Element == nil {
			return left
		}
		element := intersect(*left.Element, *right.Element)

		return Type{Kind: "List", Element: &element}
	}
	if left.Kind != "" {
		return left
	}
	fields := make(map[string]struct{}, len(left.Fields)+len(right.Fields))
	for _, field := range left.Fields {
		fields[field.Name] = struct{}{}
	}
	for _, field := range right.Fields {
		fields[field.Name] = struct{}{}
	}
	merged := make([]Field, 0, len(fields))
	for name := range fields {
		field, exists, impossible := intersectRecordField(left, right, name)
		if impossible {
			return Type{Kind: kindNever}
		}
		if exists {
			merged = append(merged, field)
		}
	}
	slices.SortFunc(merged, func(left, right Field) int { return strings.Compare(left.Name, right.Name) })
	result := Type{Fields: merged, OpenRecord: left.OpenRecord && right.OpenRecord}
	if result.OpenRecord {
		leftAdditional := Type{Kind: "Any"}
		if left.AdditionalProperties != nil {
			leftAdditional = *left.AdditionalProperties
		}
		rightAdditional := Type{Kind: "Any"}
		if right.AdditionalProperties != nil {
			rightAdditional = *right.AdditionalProperties
		}
		additional := intersect(leftAdditional, rightAdditional)
		result.AdditionalProperties = &additional
	}

	return result
}

func intersectRecordField(left, right Type, name string) (Field, bool, bool) {
	leftType, leftOptional, leftAllowed := recordFieldConstraint(left, name)
	rightType, rightOptional, rightAllowed := recordFieldConstraint(right, name)
	if !leftAllowed || !rightAllowed {
		if (!leftAllowed && !rightOptional) || (!rightAllowed && !leftOptional) {
			return Field{}, false, true
		}

		return Field{Name: name, Type: Type{Kind: kindNever}, Optional: true}, true, false
	}

	fieldType := intersect(leftType, rightType)
	optional := leftOptional && rightOptional
	if hasNoValues(fieldType) && !optional {
		return Field{}, false, true
	}

	return Field{Name: name, Type: fieldType, Optional: optional}, true, false
}

func recordFieldConstraint(schema Type, name string) (Type, bool, bool) {
	for _, field := range schema.Fields {
		if field.Name == name {
			return field.Type, field.Optional, true
		}
	}
	if !schema.OpenRecord {
		return Type{}, true, false
	}
	if schema.AdditionalProperties != nil {
		return *schema.AdditionalProperties, true, true
	}

	return Type{Kind: "Any"}, true, true
}

func hasNoValues(schema Type) bool {
	if schema.Kind == kindNever {
		return true
	}
	if schema.Kind != "" {
		return false
	}
	for _, field := range schema.Fields {
		if !field.Optional && hasNoValues(field.Type) {
			return true
		}
	}

	return false
}
