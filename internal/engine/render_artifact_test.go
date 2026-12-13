package engine

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"go.yaml.in/yaml/v3"
)

func TestRenderPhaseArtifactsPreservesResourceAndLifecycle(t *testing.T) {
	t.Parallel()

	source := `import "std:lifecycle" as lifecycle
let resource =
  apiVersion: "coordination.k8s.io/v1"
  kind: "Lease"
  metadata:
    name: "sample"

let hook = lifecycle.attach(resource, {events: ["before.create", "after.create"], priority: 4, wait: false, cleanup: ["on-success"]})
emit hook
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle
	artifacts, err := RenderPhaseArtifacts(bundle, phaseBeforeCreate)
	if err != nil {
		t.Fatal(err)
	}
	if len(artifacts) != 1 {
		t.Fatalf("RenderPhaseArtifacts() returned %d artifacts, want 1", len(artifacts))
	}
	var resource map[string]any
	if err := json.Unmarshal(artifacts[0].Resource, &resource); err != nil {
		t.Fatalf("resource is invalid JSON: %v", err)
	}
	if resource["kind"] != "Lease" || artifacts[0].Lifecycle.Priority != 4 || len(artifacts[0].Lifecycle.Cleanup) != 1 || artifacts[0].Lifecycle.Cleanup[0] != cleanupOnSuccess {
		t.Fatalf("unexpected structured artifact: resource=%v lifecycle=%+v", resource, artifacts[0].Lifecycle)
	}
	if artifacts[0].ArtifactID != "" {
		t.Fatal("RenderPhaseArtifacts() returned an identity without an explicit key")
	}
	afterArtifacts, err := RenderPhaseArtifacts(bundle, phaseAfterCreate)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterArtifacts) != 1 || afterArtifacts[0].ArtifactID != artifacts[0].ArtifactID {
		t.Fatalf("artifact identity changed between lifecycle phases: before=%+v after=%+v", artifacts, afterArtifacts)
	}
}

func TestLifecyclePriorityUsesSignedInt64Range(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		priority string
		want     int64
		wantErr  bool
	}{
		{priority: "-2147483648", want: -1 << 31},
		{priority: "2147483647", want: 1<<31 - 1},
		{priority: "-2147483649", want: (-1 << 31) - 1},
		{priority: "2147483648", want: 1 << 31},
		{priority: "-9223372036854775808", want: -1 << 63},
		{priority: "9223372036854775807", want: 1<<63 - 1},
		{priority: "-9223372036854775809", wantErr: true},
		{priority: "9223372036854775808", wantErr: true},
	} {
		t.Run("attach/"+test.priority, func(t *testing.T) {
			t.Parallel()

			source := `import "std:lifecycle" as lifecycle
let hook = lifecycle.attach({apiVersion: "v1", kind: "ConfigMap", metadata: {name: "sample"}}, {events: ["before.create"], priority: ` + test.priority + `, wait: false, cleanup: []})
emit hook
`
			evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
			if test.wantErr {
				if err == nil {
					t.Fatal("Evaluate() succeeded for an out-of-range priority")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			bundle := evaluated.Bundle
			if got := bundle.Artifacts[0].Lifecycle.Priority; got != test.want {
				t.Fatalf("priority = %d, want %d", got, test.want)
			}
		})

		t.Run("helm/"+test.priority, func(t *testing.T) {
			t.Parallel()

			root := filepath.Clean(t.TempDir())
			files := fstest.MapFS{
				"chart/Chart.yaml": &fstest.MapFile{Data: []byte("apiVersion: v2\nname: app\nversion: 1.0.0\n")},
				"chart/templates/hook.yaml": &fstest.MapFile{Data: []byte(
					"apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: sample\n  annotations:\n    helm.sh/hook: pre-install\n    helm.sh/hook-weight: \"" + test.priority + "\"\n",
				)},
			}
			source := `import "std:helm" as helm
let resources = helm.render("chart", {releaseName: "sample", namespace: "default", kubeVersion: "1.36.0", apiVersions: ["v1"]})
emit resources
`
			evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: ProjectInput{ProjectRoot: root, Entrypoint: "main.mcl", FS: files, Source: new(source)}})
			if test.wantErr {
				if err == nil {
					t.Fatal("Evaluate() succeeded for an out-of-range helm.sh/hook-weight")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := evaluated.Bundle.Artifacts[0].Lifecycle.Priority; got != test.want {
				t.Fatalf("helm priority = %d, want %d", got, test.want)
			}
		})
	}
}

func TestExplicitArtifactIdentityAcrossEvaluations(t *testing.T) {
	t.Parallel()
	const source = `import "std:lifecycle" as lifecycle
import "std:list" as lists
fn hook(id: String) -> Map<String, Any>:
  lifecycle.withIdentity(lifecycle.attach({apiVersion: "batch/v1", kind: "Job", metadata: {generateName: "job-", labels: {id: id}}}, {events: ["before.create", "before.update"], priority: 0, wait: false, cleanup: []}), id)
let resources = lists.map(ITEMS, hook)
emit each resources
`
	path := filepath.Join(t.TempDir(), "main.mcl")
	for _, tc := range []struct{ operation, items string }{
		{"create", `["a", "b"]`},
		{"update", `["b", "a"]`},
	} {
		if err := os.WriteFile(path, []byte(strings.Replace(source, "ITEMS", tc.items, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: path}, Operation: Operation(tc.operation)})
		if err != nil {
			t.Fatal(err)
		}
		bundle := evaluated.Bundle
		for _, phase := range []string{phaseBeforeCreate, phaseBeforeUpdate} {
			artifacts, err := RenderPhaseArtifacts(bundle, phase)
			if err != nil {
				t.Fatal(err)
			}
			if len(artifacts) != 2 {
				t.Fatalf("got %d artifacts", len(artifacts))
			}
			seen := map[string]bool{}
			for _, artifact := range artifacts {
				var resource struct {
					Metadata struct {
						Labels map[string]string `json:"labels"`
					} `json:"metadata"`
				}
				if err := json.Unmarshal(artifact.Resource, &resource); err != nil {
					t.Fatal(err)
				}
				id := resource.Metadata.Labels["id"]
				if artifact.ArtifactID != id || seen[id] {
					t.Fatalf("identity for %q = %q", id, artifact.ArtifactID)
				}
				seen[id] = true
			}
		}
	}
}

func TestExplicitArtifactIdentityValidation(t *testing.T) {
	t.Parallel()
	const source = `import "std:lifecycle" as lifecycle
import "std:list" as lists
fn hook(id: String) -> Map<String, Any>:
  lifecycle.withIdentity(lifecycle.attach({apiVersion: "batch/v1", kind: "Job", metadata: {generateName: "job-"}}, {events: ["before.create"], priority: 0, wait: false, cleanup: []}), id)
let resources = lists.map(ITEMS, hook)
emit each resources
`
	for _, tc := range []struct{ items, message string }{
		{`["same", "same"]`, "repeats lifecycle identity"},
		{`[""]`, "identity must be a non-empty String"},
	} {
		evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(strings.Replace(source, "ITEMS", tc.items, 1))}})
		var bundle Bundle
		if err == nil {
			bundle = evaluated.Bundle
			_, err = RenderPhaseArtifacts(bundle, phaseBeforeCreate)
		}
		if err == nil || !strings.Contains(err.Error(), tc.message) {
			t.Errorf("identity validation for %s: %v; want %q", tc.items, err, tc.message)
		}
	}
}

func TestRenderPhaseArtifactsMatchPhaseOutputForHelmResources(t *testing.T) {
	t.Parallel()

	root := filepath.Clean(t.TempDir())
	files := fstest.MapFS{
		"chart/Chart.yaml":               &fstest.MapFile{Data: []byte("apiVersion: v2\nname: app\nversion: 1.0.0\n")},
		helmConfigMapPath:                &fstest.MapFile{Data: []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\n")},
		"chart/templates/migration.yaml": &fstest.MapFile{Data: []byte("apiVersion: batch/v1\nkind: Job\nmetadata:\n  name: migration\n  annotations:\n    helm.sh/hook: pre-install\n    helm.sh/hook-weight: \"-2\"\nspec:\n  template:\n    spec:\n      restartPolicy: Never\n      containers:\n        - name: migration\n          image: busybox:1.37.0\n")},
	}
	source := `import "std:helm" as helm
let options =
  releaseName: "sample"
  namespace: "default"
  kubeVersion: "1.36.0"
  apiVersions: ["apps/v1"]

let resources = helm.render("chart", options)
emit resources
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: ProjectInput{ProjectRoot: root, Entrypoint: "main.mcl", FS: files, Source: new(source)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle

	for _, phase := range []string{phaseMain, phaseBeforeCreate} {
		phaseOutput, err := RenderPhase(bundle, phase)
		if err != nil {
			t.Fatalf("RenderPhase(%q): %v", phase, err)
		}
		artifacts, err := RenderPhaseArtifacts(bundle, phase)
		if err != nil {
			t.Fatalf("RenderPhaseArtifacts(%q): %v", phase, err)
		}
		var outputDocuments []map[string]any
		decoder := yaml.NewDecoder(bytes.NewReader(phaseOutput))
		for {
			var document map[string]any
			if err := decoder.Decode(&document); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				t.Fatalf("decode RenderPhase(%q): %v", phase, err)
			}
			if document != nil {
				outputDocuments = append(outputDocuments, document)
			}
		}
		artifactDocuments := make([]map[string]any, 0, len(artifacts))
		for _, artifact := range artifacts {
			var document map[string]any
			if err := yaml.Unmarshal(artifact.Resource, &document); err != nil {
				t.Fatalf("decode %q artifact JSON: %v", phase, err)
			}
			artifactDocuments = append(artifactDocuments, document)
		}
		if !reflect.DeepEqual(outputDocuments, artifactDocuments) {
			t.Errorf("RenderPhase(%q) documents differ from structured artifacts:\noutput: %#v\nartifacts: %#v", phase, outputDocuments, artifactDocuments)
		}
	}
}
