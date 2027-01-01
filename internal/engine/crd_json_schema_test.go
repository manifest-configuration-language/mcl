package engine

import (
	"strings"
	"testing"
)

func TestRegisterCatalogJSONSchemaYAMLNormalizesAndCompiles(t *testing.T) {
	t.Parallel()
	source := []byte(`$schema: http://json-schema.org/draft-07/schema#
x-kubernetes-group-version-kind:
  - group: kubevirt.io
    version: v1
    kind: VirtualMachine
type: object
additionalProperties: false
properties:
  spec:
    type: object
    properties:
      template:
        type: object
        properties:
          spec:
            type: object
            properties:
              domain:
                type: object
                properties:
                  devices:
                    type: object
                    properties:
                      disks:
                        type: array
                        items:
                          type: object
                          properties:
                            name:
                              type: ["string", "null"]
                            bus:
                              type: ["null", "string"]
                            serial:
                              type: ["integer", "string"]
                              x-kubernetes-int-or-string: true
`)
	documents, err := decodeYAMLDocumentNodes(source)
	if err != nil || len(documents) != 1 {
		t.Fatalf("decodeYAMLDocumentNodes() = (%d documents, %v), want one document", len(documents), err)
	}
	catalog := make(map[customResourceDefinitionKey]crdVersionSchema)
	if err := registerCatalogJSONSchemaYAML(catalog, documents[0], source, "virtualmachine_v1.json", "Namespaced", "virtualmachines"); err != nil {
		t.Fatalf("registerCatalogJSONSchemaYAML() error = %v", err)
	}
	key := customResourceDefinitionKey{group: "kubevirt.io", version: "v1", kind: "VirtualMachine"}
	schema := catalog[key]
	if schema.openAPISchemaNode == nil || schema.descriptor.Scope != KubernetesResourceScopeNamespaced {
		t.Fatalf("registered schema = %#v, want normalized schema and Namespaced descriptor", schema)
	}
	if err := compileCRDVersionSchema(&schema); err != nil {
		t.Fatalf("compileCRDVersionSchema() error = %v", err)
	}
	if schema.validator == nil || schema.structural == nil {
		t.Fatal("compiled schema is missing its validator or structural schema")
	}
	if _, exists := yamlNodeMapValue(schema.openAPISchemaNode, "$schema"); exists {
		t.Fatal("normalized schema retained root $schema")
	}
}

func TestRegisterCatalogJSONSchemaYAMLRejectsInvalidGVKAndTypes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		source string
	}{
		{name: "missing GVK", source: "type: object\n"},
		{name: "empty GVK", source: "x-kubernetes-group-version-kind: []\ntype: object\n"},
		{name: "multiple GVKs", source: "x-kubernetes-group-version-kind: [{group: one.test, version: v1, kind: One}, {group: two.test, version: v1, kind: Two}]\ntype: object\n"},
		{name: "core group", source: "x-kubernetes-group-version-kind: [{group: '', version: v1, kind: Core}]\ntype: object\n"},
		{name: "unrepresentable type", source: "x-kubernetes-group-version-kind: [{group: example.test, version: v1, kind: Widget}]\ntype: object\nproperties:\n  value:\n    type: [string, boolean]\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			documents, err := decodeYAMLDocumentNodes([]byte(test.source))
			if err != nil {
				t.Fatal(err)
			}
			err = registerCatalogJSONSchemaYAML(make(map[customResourceDefinitionKey]crdVersionSchema), documents[0], []byte(test.source), "schema.json", "Namespaced", "widgets")
			if err == nil {
				t.Fatal("registerCatalogJSONSchemaYAML() succeeded, want an error")
			}
		})
	}
}

func TestNormalizeJSONSchemaToOpenAPIV3RejectsNullOnlyTypeArray(t *testing.T) {
	t.Parallel()
	documents, err := decodeYAMLDocumentNodes([]byte("type: [null]\n"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = normalizeJSONSchemaToOpenAPIV3(documents[0])
	if err == nil || !strings.Contains(err.Error(), "null") {
		t.Fatalf("normalizeJSONSchemaToOpenAPIV3() error = %v, want null-only type error", err)
	}
}

func TestRegisterExternalCRDRejectsRegisteredSchema(t *testing.T) {
	t.Parallel()
	source := []byte(`x-kubernetes-group-version-kind: [{group: kubevirt.io, version: v1, kind: VirtualMachine}]
type: object
`)
	documents, err := decodeYAMLDocumentNodes(source)
	if err != nil {
		t.Fatal(err)
	}
	catalog := make(map[customResourceDefinitionKey]crdVersionSchema)
	if err := registerCatalogJSONSchemaYAML(catalog, documents[0], source, "schema.json", "Namespaced", "virtualmachines"); err != nil {
		t.Fatal(err)
	}
	external := projectExternalCRD{APIVersion: "kubevirt.io/v1", Kind: "VirtualMachine", Scope: "Namespaced", Plural: "virtualmachines", Reason: "No standalone CRD is published"}
	if err := registerExternalCRD(catalog, external); err == nil {
		t.Fatal("registerExternalCRD() succeeded for a GVK with a schema")
	}
	key := customResourceDefinitionKey{group: "kubevirt.io", version: "v1", kind: "VirtualMachine"}
	externalCatalog := make(map[customResourceDefinitionKey]crdVersionSchema)
	if err := registerExternalCRD(externalCatalog, external); err != nil {
		t.Fatal(err)
	}
	registered := externalCatalog[key]
	if err := registerCRDVersionSchema(externalCatalog, key, crdVersionSchema{served: true, descriptor: registered.descriptor, openAPISchemaNode: registered.openAPISchemaNode}); err == nil {
		t.Fatal("registerCRDVersionSchema() succeeded for a GVK registered as external")
	}
}
