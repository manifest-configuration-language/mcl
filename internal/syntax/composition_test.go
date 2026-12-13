package syntax

import (
	"strings"
	"testing"
)

func TestResourceIncludeUpdateFormatRoundTrip(t *testing.T) {
	t.Parallel()
	source := `param namespace: String
include "./fragment.mcl" as part with:
  namespace: namespace
let resource = resource "v1/Service":
  metadata:
    name: "example"
  spec:
    ports:
      - name: "http"
        port: 80
let updated = resource with:
  spec:
    ports:
      update item where item.name=="http":
        port: 8080
emit updated
`
	formatted, err := FormatSource(source)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`include "./fragment.mcl" as part with:`, `let resource = resource "v1/Service":`, `update item where item.name == "http":`} {
		if !strings.Contains(formatted, want) {
			t.Errorf("missing %q in %s", want, formatted)
		}
	}
	if strings.Contains(formatted, "apiVersion:") {
		t.Fatalf("resource's synthetic fields leaked into %q", formatted)
	}
	if second, err := FormatSource(formatted); err != nil || second != formatted {
		t.Fatalf("reformat changed output: %q %v", second, err)
	}
}

func TestInvalidCompositionForms(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"emit resource gvk:\n  metadata: {}\n",
		"emit resource \"v1/Service\":\n  kind: \"Service\"\n",
		"emit resource \"apps/v1/Deployment\":\n  apiVersion: \"apps/v1\"\n",
		"emit resource \"invalid\":\n  metadata: {}\n",
		"include \"https://example.com/a.mcl\"\n",
		"include module\n",
		"let patch =\n  update item where true:\n    name: \"x\"\n",
		"let patch = items with:\n  update item where true:\n    - name: \"x\"\n",
		"let patch = items with:\n  update item where true:\n    name: \"x\"\n  - name: \"y\"\n",
	} {
		if _, err := ParseAST(source); err == nil {
			t.Errorf("expected syntax error for %q", source)
		}
	}
}
