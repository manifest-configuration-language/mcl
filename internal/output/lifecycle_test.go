package output

import (
	"encoding/json/v2"
	"testing"

	"github.com/manifest-configuration-language/mcl/internal/value"
)

func TestLifecyclePrioritySortAndWireRepresentation(t *testing.T) {
	t.Parallel()

	priorities := []int64{1<<63 - 1, -1 << 63, 0}
	artifacts := make([]value.Artifact, len(priorities))
	for index, priority := range priorities {
		artifacts[index].Lifecycle = value.Lifecycle{Events: []string{PhaseMain}, Priority: priority}
	}
	plan := NewBundleOutputPlan(artifacts, nil, nil)
	plan.validatedAll = true
	plan.rendered[PhaseMain] = []byte("resource\n")

	sorted := plan.phaseArtifacts[PhaseMain]
	for index, want := range []int64{-1 << 63, 0, 1<<63 - 1} {
		if got := sorted[index].artifact.Lifecycle.Priority; got != want {
			t.Fatalf("sorted priority[%d] = %d, want %d", index, got, want)
		}
	}

	files, err := plan.RenderOperation(OperationCreate)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.Name != "lifecycle.json" {
			continue
		}
		var metadata struct {
			Artifacts []struct {
				Priority string `json:"priority"`
			} `json:"artifacts"`
		}
		if err := json.Unmarshal(file.Content, &metadata); err != nil {
			t.Fatal(err)
		}
		if len(metadata.Artifacts) != 3 || metadata.Artifacts[0].Priority != "9223372036854775807" ||
			metadata.Artifacts[1].Priority != "-9223372036854775808" ||
			metadata.Artifacts[2].Priority != "0" {
			t.Fatalf("lifecycle priorities = %+v, want exact signed decimal strings in artifact order", metadata.Artifacts)
		}

		return
	}
	t.Fatal("RenderOperation() did not return lifecycle.json")
}
