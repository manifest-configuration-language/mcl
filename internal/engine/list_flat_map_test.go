package engine

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestEvaluateListsFlatMap(t *testing.T) {
	t.Parallel()

	const source = `import "std:list" as lists

let values: List<Int> = [1, 2]
let emptyValues: List<Int> = []
fn expand(value: Int) -> List<Int>:
  [value, value + 10]
let expanded: List<Int> = lists.flatMap(values, expand)
let empty: List<Int> = lists.flatMap(emptyValues, fn(value) => [value])
emit each expanded
emit each empty
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v", err)
	}
	bundle := evaluated.Bundle
	want := []string{"1", "11", "2", "12"}
	if len(bundle.Artifacts) != len(want) {
		t.Fatalf("Evaluate() emitted %d artifacts, want %d", len(bundle.Artifacts), len(want))
	}
	for index, artifact := range bundle.Artifacts {
		if artifact.Value.Kind != Integer || artifact.Value.Text != want[index] {
			t.Errorf("artifact %d = (%v, %q), want (Integer, %q)", index, artifact.Value.Kind, artifact.Value.Text, want[index])
		}
	}
}

func TestEvaluateListsFlatMapResolvesDeferredListResults(t *testing.T) {
	t.Parallel()

	const source = `import "std:list" as lists

let settings = node:
  enabled: true
fn expand(value: Int) -> List<Int>:
  if ref(settings).enabled:
    [value, value + 10]
  else:
    []
let expanded = lists.flatMap([1, 2], expand)
let output = node:
  values: expanded
emit settings
emit output
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want deferred List results to be flattened", err)
	}
	bundle := evaluated.Bundle
	want := []string{"1", "11", "2", "12"}
	if len(bundle.Artifacts) != 2 {
		t.Fatalf("Evaluate() emitted %d artifacts, want settings and output", len(bundle.Artifacts))
	}
	output := bundle.Artifacts[1].Value
	if output.Kind == Node && output.Base != nil {
		output = *output.Base
	}
	if output.Kind != Map {
		t.Fatalf("output = %#v, want a Map", output)
	}
	var values Value
	for _, entry := range output.Map {
		if entry.Key == "values" {
			values = entry.Value
		}
	}
	if values.Kind != List || len(values.List) != len(want) {
		t.Fatalf("output values = %#v, want a List with %d items", values, len(want))
	}
	for index, expected := range want {
		if values.List[index].Kind != Integer || values.List[index].Text != expected {
			t.Errorf("output value %d = (%v, %q), want (Integer, %q)", index, values.List[index].Kind, values.List[index].Text, expected)
		}
	}
}

func TestEvaluateListsFlatMapRejectsNonListCallback(t *testing.T) {
	t.Parallel()

	const source = `import "std:list" as lists

fn scalar(value: Int) -> Int:
  value
let values: List<Int> = [1]
let expanded = lists.flatMap(values, scalar)
emit each expanded
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err == nil || !strings.Contains(err.Error(), "flatMap transform must return a List") {
		t.Fatalf("Evaluate() error = %v, want a flatMap List return-type diagnostic", err)
	}
}

func TestEvaluateListsFlatMapRejectsNonListAnyCallbackResult(t *testing.T) {
	t.Parallel()

	const source = `import "std:list" as lists

fn scalar(value: Int) -> Any:
  value
let values: List<Int> = [1]
let expanded = lists.flatMap(values, scalar)
emit each expanded
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err == nil || !strings.Contains(err.Error(), "flatMap transform for item 0 returned Int, expected a List") {
		t.Fatalf("Evaluate() error = %v, want a runtime flatMap List diagnostic", err)
	}
}

func TestEvaluateListsFlatMapRejectsDeferredNonListCallbackResult(t *testing.T) {
	t.Parallel()

	const source = `import "std:list" as lists

let settings = node:
  enabled: true
fn scalar(value: Int) -> Any:
  if ref(settings).enabled:
    value
  else:
    value
let expanded = lists.flatMap([1], scalar)
emit settings
emit expanded
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err == nil || !strings.Contains(err.Error(), "flatMap transform for item 0 returned Int, expected a List") {
		t.Fatalf("Evaluate() error = %v, want a deferred runtime flatMap List diagnostic", err)
	}
}

func TestEvaluateEmitEachResolvesDeferredList(t *testing.T) {
	t.Parallel()

	const source = `let settings = node:
  name: "example-secret"
fn buildItems(target: String) -> List<Map<String, Any>>:
  let first =
    label: "first"
    secret: target
  let second =
    label: "second"
    secret: target
  [first, second]
emit settings
emit each buildItems(ref(settings).name)
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "app.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want deferred emit each list to expand", err)
	}
	if len(evaluated.Bundle.Artifacts) != 3 {
		t.Fatalf("Evaluate() emitted %d artifacts, want 3", len(evaluated.Bundle.Artifacts))
	}
	for index, wantLabel := range []string{"first", "second"} {
		artifact := evaluated.Bundle.Artifacts[index+1].Value
		if artifact.Kind == Node && artifact.Base != nil {
			artifact = *artifact.Base
		}
		var gotLabel, gotSecret string
		for _, entry := range artifact.Map {
			if entry.Key == "label" {
				gotLabel = entry.Value.Text
			}
			if entry.Key == "secret" {
				gotSecret = entry.Value.Text
			}
		}
		if gotLabel != wantLabel {
			t.Errorf("artifact %d label = %q, want %q", index+1, gotLabel, wantLabel)
		}
		if gotSecret != "example-secret" {
			t.Errorf("artifact %d secret = %q, want %q", index+1, gotSecret, "example-secret")
		}
	}
}

func TestEvaluateEmitEachRejectsDeferredNonList(t *testing.T) {
	t.Parallel()

	const source = `let settings = node:
  name: "example-secret"
fn notAList(target: String) -> String:
  target
emit settings
emit each notAList(ref(settings).name)
`
	_, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "app.mcl"), Source: new(source)}})
	if err == nil || !strings.Contains(err.Error(), "emit each expects a List") {
		t.Fatalf("Evaluate() error = %v, want error containing %q", err, "emit each expects a List")
	}
}
