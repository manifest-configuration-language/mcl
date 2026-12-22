package output

import (
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/manifest-configuration-language/mcl/internal/value"
)

func testString(text string) value.Value {
	return value.Value{Kind: value.String, Text: text}
}

func testEntry(key string, node value.Value) value.Entry {
	return value.Entry{Key: key, Value: node}
}

func testMap(entries ...value.Entry) value.Value {
	return value.Value{Kind: value.Map, Map: entries}
}

func testList(items ...value.Value) value.Value {
	return value.Value{Kind: value.List, List: items}
}

func testResourceArtifact(kind, name string, extra ...value.Entry) value.Artifact {
	entries := make([]value.Entry, 0, 3+len(extra))
	entries = append(entries,
		testEntry("apiVersion", testString("v1")),
		testEntry("kind", testString(kind)),
		testEntry("metadata", testMap(testEntry("name", testString(name)))),
	)
	entries = append(entries, extra...)

	return value.Artifact{Value: testMap(entries...), Lifecycle: value.Lifecycle{Events: []string{PhaseMain}}}
}

func TestSecretRedactionDropsTopLevelSecretsAndKeepsDocumentNumbering(t *testing.T) {
	t.Parallel()

	plan := NewBundleOutputPlan([]value.Artifact{
		testResourceArtifact("Secret", "first", testEntry("data", testMap(testEntry("password", testString("TOP_SECRET"))))),
		testResourceArtifact("ConfigMap", "kept", testEntry("data", testMap(testEntry("key", testString("visible"))))),
	}, nil, nil).WithSecretRedaction()
	if err := plan.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	artifacts, err := plan.RenderPhaseArtifacts(PhaseMain)
	if err != nil {
		t.Fatalf("RenderPhaseArtifacts() error = %v", err)
	}
	if len(artifacts) != 1 || !strings.Contains(string(artifacts[0].Resource), `"name":"kept"`) {
		t.Fatalf("RenderPhaseArtifacts() = %+v, want only the ConfigMap", artifacts)
	}
	files, err := plan.RenderOperation(OperationCreate)
	if err != nil {
		t.Fatalf("RenderOperation() error = %v", err)
	}
	for _, file := range files {
		switch file.Name {
		case "main.yaml":
			if strings.Contains(string(file.Content), "TOP_SECRET") || strings.Contains(string(file.Content), "kind: Secret") {
				t.Fatalf("main.yaml contains a Secret: %s", file.Content)
			}
		case "lifecycle.json":
			var metadata struct {
				Artifacts []struct {
					Documents []struct {
						File     string `json:"file"`
						Document int    `json:"document"`
					} `json:"documents"`
				} `json:"artifacts"`
			}
			if err := json.Unmarshal(file.Content, &metadata); err != nil {
				t.Fatal(err)
			}
			if len(metadata.Artifacts) != 1 || len(metadata.Artifacts[0].Documents) != 1 ||
				metadata.Artifacts[0].Documents[0].File != "main.yaml" || metadata.Artifacts[0].Documents[0].Document != 1 {
				t.Fatalf("lifecycle documents = %+v, want the ConfigMap as main.yaml document 1", metadata.Artifacts)
			}
		}
	}
}

func TestSecretRedactionRemovesNestedPayloads(t *testing.T) {
	t.Parallel()

	nested := testMap(
		testEntry("kind", testString("Secret")),
		testEntry("metadata", testMap(testEntry("name", testString("nested")))),
		testEntry("data", testMap(testEntry("password", testString("NESTED_SECRET")))),
		testEntry("stringData", testMap(testEntry("token", testString("NESTED_TOKEN")))),
		testEntry("type", testString("Opaque")),
	)
	artifact := testResourceArtifact("ConfigMap", "owner",
		testEntry("template", nested),
		testEntry("items", testList(nested, testString("plain"))),
	)
	plan := NewBundleOutputPlan([]value.Artifact{artifact}, nil, nil).WithSecretRedaction()
	if err := plan.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	rendered, err := plan.RenderPhase(PhaseMain)
	if err != nil {
		t.Fatalf("RenderPhase() error = %v", err)
	}
	for _, secret := range []string{"NESTED_SECRET", "NESTED_TOKEN", "password", "stringData"} {
		if strings.Contains(string(rendered), secret) {
			t.Fatalf("output contains %q: %s", secret, rendered)
		}
	}
	for _, expected := range []string{`kind: "Secret"`, `name: "nested"`, `type: "Opaque"`, `"plain"`} {
		if !strings.Contains(string(rendered), expected) {
			t.Fatalf("output does not contain %q: %s", expected, rendered)
		}
	}
}

func TestSecretRedactionUnwrapsNodes(t *testing.T) {
	t.Parallel()

	secret := testMap(
		testEntry("kind", testString("Secret")),
		testEntry("data", testMap(testEntry("password", testString("WRAPPED_SECRET")))),
	)
	wrappedSecret := value.Value{Kind: value.Node, Base: &secret}
	template := testMap(
		testEntry("kind", testString("Secret")),
		testEntry("stringData", testMap(testEntry("token", testString("WRAPPED_TOKEN")))),
	)
	nested := testMap(
		testEntry("apiVersion", testString("v1")),
		testEntry("kind", testString("ConfigMap")),
		testEntry("metadata", testMap(testEntry("name", testString("owner")))),
		testEntry("template", value.Value{Kind: value.Node, Base: &template}),
	)
	plan := NewBundleOutputPlan([]value.Artifact{
		{Value: wrappedSecret, Lifecycle: value.Lifecycle{Events: []string{PhaseMain}}},
		{Value: nested, Lifecycle: value.Lifecycle{Events: []string{PhaseMain}}},
	}, nil, nil).WithSecretRedaction()
	if err := plan.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	rendered, err := plan.RenderPhase(PhaseMain)
	if err != nil {
		t.Fatalf("RenderPhase() error = %v", err)
	}
	for _, secret := range []string{"WRAPPED_SECRET", "WRAPPED_TOKEN"} {
		if strings.Contains(string(rendered), secret) {
			t.Fatalf("output contains %q: %s", secret, rendered)
		}
	}
	if strings.Count(string(rendered), `kind: "Secret"`) != 1 {
		t.Fatalf("expected only the nested Secret: %s", rendered)
	}
}

func TestSecretRedactionIsOptIn(t *testing.T) {
	t.Parallel()

	plan := NewBundleOutputPlan([]value.Artifact{
		testResourceArtifact("Secret", "kept", testEntry("data", testMap(testEntry("password", testString("SECRET"))))),
	}, nil, nil)
	if err := plan.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	rendered, err := plan.RenderPhase(PhaseMain)
	if err != nil {
		t.Fatalf("RenderPhase() error = %v", err)
	}
	if !strings.Contains(string(rendered), "SECRET") {
		t.Fatalf("default output lost the Secret: %s", rendered)
	}
}
