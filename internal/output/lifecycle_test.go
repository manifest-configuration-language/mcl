package output

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/manifest-configuration-language/mcl/internal/kubernetes"
	"github.com/manifest-configuration-language/mcl/internal/source"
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
	plan.renderedYAML[PhaseMain] = []byte("resource\n")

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

func testConfigMapArtifact(name, namespace, dataKey, dataValue string, events ...string) value.Artifact {
	metadataEntries := []value.Entry{
		{Key: "name", Value: value.Value{Kind: value.String, Text: name}},
	}
	if namespace != "" {
		metadataEntries = append(metadataEntries, value.Entry{Key: "namespace", Value: value.Value{Kind: value.String, Text: namespace}})
	}
	if len(events) == 0 {
		events = []string{PhaseMain}
	}

	return value.Artifact{
		Value: value.Value{
			Kind:       value.Map,
			SourcePath: "main.mcl",
			Span:       source.Span{Start: 1, End: 20},
			Map: []value.Entry{
				{Key: "apiVersion", Value: value.Value{Kind: value.String, Text: "v1"}},
				{Key: "kind", Value: value.Value{Kind: value.String, Text: "ConfigMap"}},
				{Key: "metadata", Value: value.Value{Kind: value.Map, Map: metadataEntries}},
				{Key: "data", Value: value.Value{Kind: value.Map, Map: []value.Entry{
					{Key: dataKey, Value: value.Value{Kind: value.String, Text: dataValue, SourcePath: "main.mcl", Span: source.Span{Start: 25, End: 40}}},
				}}},
			},
		},
		Lifecycle: value.Lifecycle{Events: events},
	}
}

func TestBundleOutputPlanSeparatesValidationFromSerialization(t *testing.T) {
	t.Parallel()

	scopes := kubernetes.ScopeIndex{
		{Group: "", Kind: "ConfigMap"}: {ResourceName: "configmaps", Scope: kubernetes.ScopeNamespaced},
	}
	artifacts := []value.Artifact{
		testConfigMapArtifact("app-config", "", "key", "value", PhaseMain),
		testConfigMapArtifact("pre-hook", "ops", "hook", "run", PhaseBeforeCreate),
	}

	plan := NewBundleOutputPlan(artifacts, scopes, nil)
	if err := plan.Validate(); err != nil {
		t.Fatalf("Validate() error = %v", err)
	}
	if len(plan.renderedYAML) != 0 || len(plan.renderedJSON) != 0 {
		t.Fatalf("Validate() populated serialization caches: yaml=%d json=%d", len(plan.renderedYAML), len(plan.renderedJSON))
	}

	renderedArtifacts, err := plan.RenderPhaseArtifacts(PhaseBeforeCreate)
	if err != nil {
		t.Fatalf("RenderPhaseArtifacts() error = %v", err)
	}
	if len(renderedArtifacts) != 1 || len(plan.renderedYAML) != 0 || len(plan.renderedJSON) != 0 {
		t.Fatalf("RenderPhaseArtifacts() populated unexpected caches: artifacts=%d yaml=%d json=%d", len(renderedArtifacts), len(plan.renderedYAML), len(plan.renderedJSON))
	}

	jsonOut, err := plan.RenderPhaseJSON(PhaseMain)
	if err != nil {
		t.Fatalf("RenderPhaseJSON() error = %v", err)
	}
	if len(plan.renderedYAML) != 0 || len(plan.renderedJSON[PhaseMain]) == 0 {
		t.Fatalf("RenderPhaseJSON() yaml cache=%d, json cache=%d", len(plan.renderedYAML), len(plan.renderedJSON[PhaseMain]))
	}
	if !bytes.Contains(jsonOut, []byte(`"app-config"`)) {
		t.Fatalf("RenderPhaseJSON() missing app-config:\n%s", jsonOut)
	}

	opJSONFiles, err := plan.RenderOperationWithFormat(OperationCreate, "json")
	if err != nil {
		t.Fatalf("RenderOperationWithFormat(json) error = %v", err)
	}
	if len(plan.renderedYAML) != 0 {
		t.Fatalf("RenderOperationWithFormat(json) populated YAML cache: %d", len(plan.renderedYAML))
	}
	foundMainJSON := false
	for _, file := range opJSONFiles {
		if file.Name == "main.json" && bytes.Contains(file.Content, []byte(`"app-config"`)) {
			foundMainJSON = true
		}
	}
	if !foundMainJSON {
		t.Fatalf("RenderOperationWithFormat(json) did not populate main.json: %+v", opJSONFiles)
	}

	yamlOut, sourceMap, err := plan.RenderPhaseWithSourceMap(PhaseMain)
	if err != nil {
		t.Fatalf("RenderPhaseWithSourceMap() error = %v", err)
	}
	if len(plan.renderedYAML[PhaseMain]) == 0 || !bytes.Contains(yamlOut, []byte("app-config")) {
		t.Fatalf("RenderPhaseWithSourceMap() did not render YAML: %s", yamlOut)
	}
	if len(sourceMap.Documents) != 1 || len(sourceMap.Documents[0].Entries) == 0 {
		t.Fatalf("RenderPhaseWithSourceMap() sourceMap = %+v, want entries", sourceMap)
	}
	yamlPhaseOut, err := plan.RenderPhase(PhaseMain)
	if err != nil {
		t.Fatalf("RenderPhase() error = %v", err)
	}
	if !bytes.Equal(yamlPhaseOut, yamlOut) {
		t.Fatalf("RenderPhase() differed from RenderPhaseWithSourceMap()")
	}

	// Verify defensive copies are returned from caches.
	yamlPhaseOut[0] = 'X'
	yamlCachedAgain, err := plan.RenderPhase(PhaseMain)
	if err != nil || bytes.Equal(yamlCachedAgain, yamlPhaseOut) {
		t.Fatalf("RenderPhase() did not return a defensive copy")
	}

	// Verify cache invalidation on destination namespace and output limit changes.
	plan.WithDestinationNamespace("custom")
	if len(plan.renderedYAML) != 0 || len(plan.renderedJSON) != 0 || plan.validatedAll {
		t.Fatalf("WithDestinationNamespace() did not reset caches/validation")
	}
}

func TestBundleOutputPlanValidateRejectsUnrenderableAndInvalidArtifacts(t *testing.T) {
	t.Parallel()

	scopes := kubernetes.ScopeIndex{
		{Group: "", Kind: "ConfigMap"}: {ResourceName: "configmaps", Scope: kubernetes.ScopeNamespaced},
		{Group: "", Kind: "Namespace"}: {ResourceName: "namespaces", Scope: kubernetes.ScopeCluster},
	}

	cases := []struct {
		name      string
		artifacts []value.Artifact
		wantErr   string
	}{
		{
			name: "top-level list",
			artifacts: []value.Artifact{{
				Value:     value.Value{Kind: value.List, List: []value.Value{{Kind: value.Null}}},
				Lifecycle: value.Lifecycle{Events: []string{PhaseMain}},
			}},
			wantErr: "emit each",
		},
		{
			name: "node wrapped list",
			artifacts: []value.Artifact{{
				Value:     value.Value{Kind: value.Node, Base: &value.Value{Kind: value.List}},
				Lifecycle: value.Lifecycle{Events: []string{PhaseMain}},
			}},
			wantErr: "emit each",
		},
		{
			name: "rule value",
			artifacts: []value.Artifact{{
				Value: value.Value{
					Kind: value.Map,
					Map:  []value.Entry{{Key: "r", Value: value.Value{Kind: value.Rule, Text: "rule"}}},
				},
				Lifecycle: value.Lifecycle{Events: []string{PhaseMain}},
			}},
			wantErr: "rule values cannot be emitted",
		},
		{
			name: "unresolved replacement",
			artifacts: []value.Artifact{{
				Value: value.Value{
					Kind: value.Map,
					Map:  []value.Entry{{Key: "x", Value: value.Value{Kind: value.Replacement, Text: "ref(x)"}}},
				},
				Lifecycle: value.Lifecycle{Events: []string{PhaseMain}},
			}},
			wantErr: "cannot render unresolved reference",
		},
		{
			name: "invalid number",
			artifacts: []value.Artifact{{
				Value: value.Value{
					Kind: value.Map,
					Map:  []value.Entry{{Key: "n", Value: value.Value{Kind: value.Decimal, Text: "NaN"}}},
				},
				Lifecycle: value.Lifecycle{Events: []string{PhaseMain}},
			}},
			wantErr: "invalid number",
		},
		{
			name: "duplicate kubernetes identity",
			artifacts: []value.Artifact{
				testConfigMapArtifact("same", "", "a", "1", PhaseMain),
				testConfigMapArtifact("same", "default", "a", "2", PhaseMain),
			},
			wantErr: "duplicate Kubernetes resource",
		},
		{
			name: "cluster scoped resource with namespace",
			artifacts: []value.Artifact{{
				Value: value.Value{
					Kind: value.Map,
					Map: []value.Entry{
						{Key: "apiVersion", Value: value.Value{Kind: value.String, Text: "v1"}},
						{Key: "kind", Value: value.Value{Kind: value.String, Text: "Namespace"}},
						{Key: "metadata", Value: value.Value{Kind: value.Map, Map: []value.Entry{
							{Key: "name", Value: value.Value{Kind: value.String, Text: "ns"}},
							{Key: "namespace", Value: value.Value{Kind: value.String, Text: "bad"}},
						}}},
					},
				},
				Lifecycle: value.Lifecycle{Events: []string{PhaseMain}},
			}},
			wantErr: "must not set metadata.namespace",
		},
		{
			name: "invalid lifecycle events",
			artifacts: []value.Artifact{{
				Value:     value.Value{Kind: value.Null},
				Lifecycle: value.Lifecycle{Events: []string{PhaseMain, PhaseBeforeCreate}},
			}},
			wantErr: "cannot combine lifecycle event",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			plan := NewBundleOutputPlan(tc.artifacts, scopes, nil)
			err := plan.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestBundleOutputPlanEnforcesOutputLimitAcrossMethods(t *testing.T) {
	t.Parallel()

	artifacts := []value.Artifact{
		testConfigMapArtifact("cm-1", "default", "k1", strings.Repeat("a", 60), PhaseMain),
		testConfigMapArtifact("cm-2", "default", "k2", strings.Repeat("b", 60), PhaseMain),
	}
	scopes := kubernetes.ScopeIndex{
		{Group: "", Kind: "ConfigMap"}: {ResourceName: "configmaps", Scope: kubernetes.ScopeNamespaced},
	}

	baseline := NewBundleOutputPlan(artifacts, scopes, nil)
	yamlFull, err := baseline.RenderPhase(PhaseMain)
	if err != nil {
		t.Fatal(err)
	}
	jsonFull, err := baseline.RenderPhaseJSON(PhaseMain)
	if err != nil {
		t.Fatal(err)
	}
	renderedArtifacts, err := baseline.RenderPhaseArtifacts(PhaseMain)
	if err != nil {
		t.Fatal(err)
	}
	artifactsBytes := int64(len(renderedArtifacts[0].Resource) + len(renderedArtifacts[1].Resource))

	opYAMLFiles, err := baseline.RenderOperation(OperationCreate)
	if err != nil {
		t.Fatal(err)
	}
	var opYAMLBytes int64
	for _, file := range opYAMLFiles {
		opYAMLBytes += int64(len(file.Content))
	}

	opJSONFiles, err := baseline.RenderOperationWithFormat(OperationCreate, "json")
	if err != nil {
		t.Fatal(err)
	}
	var opJSONBytes int64
	for _, file := range opJSONFiles {
		opJSONBytes += int64(len(file.Content))
	}

	// Exact limits succeed without truncation; limit-1 fails with ErrOutputLimitExceeded.
	plan := NewBundleOutputPlan(artifacts, scopes, nil).WithOutputLimit(int64(len(yamlFull)))
	if got, err := plan.RenderPhase(PhaseMain); err != nil || !bytes.Equal(got, yamlFull) {
		t.Fatalf("RenderPhase(exact) = (%d, %v), want %d", len(got), err, len(yamlFull))
	}
	if _, err := plan.WithOutputLimit(int64(len(yamlFull) - 1)).RenderPhase(PhaseMain); !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("RenderPhase(exact-1) error = %v, want ErrOutputLimitExceeded", err)
	}

	plan.WithOutputLimit(int64(len(jsonFull)))
	if got, err := plan.RenderPhaseJSON(PhaseMain); err != nil || !bytes.Equal(got, jsonFull) {
		t.Fatalf("RenderPhaseJSON(exact) = (%d, %v), want %d", len(got), err, len(jsonFull))
	}
	if _, err := plan.WithOutputLimit(int64(len(jsonFull) - 1)).RenderPhaseJSON(PhaseMain); !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("RenderPhaseJSON(exact-1) error = %v, want ErrOutputLimitExceeded", err)
	}

	plan.WithOutputLimit(artifactsBytes)
	if got, err := plan.RenderPhaseArtifacts(PhaseMain); err != nil || len(got) != 2 {
		t.Fatalf("RenderPhaseArtifacts(exact) = (%d, %v), want 2", len(got), err)
	}
	if _, err := plan.WithOutputLimit(artifactsBytes - 1).RenderPhaseArtifacts(PhaseMain); !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("RenderPhaseArtifacts(exact-1) error = %v, want ErrOutputLimitExceeded", err)
	}

	plan.WithOutputLimit(opYAMLBytes)
	if _, err := plan.RenderOperation(OperationCreate); err != nil {
		t.Fatalf("RenderOperation(exact) error = %v", err)
	}
	if _, err := plan.WithOutputLimit(opYAMLBytes - 1).RenderOperation(OperationCreate); !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("RenderOperation(exact-1) error = %v, want ErrOutputLimitExceeded", err)
	}

	plan.WithOutputLimit(opJSONBytes)
	if _, err := plan.RenderOperationWithFormat(OperationCreate, "json"); err != nil {
		t.Fatalf("RenderOperationWithFormat(json, exact) error = %v", err)
	}
	if _, err := plan.WithOutputLimit(opJSONBytes-1).RenderOperationWithFormat(OperationCreate, "json"); !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("RenderOperationWithFormat(json, exact-1) error = %v, want ErrOutputLimitExceeded", err)
	}
}

func benchmarkBundleArtifacts(count int) ([]value.Artifact, kubernetes.ScopeIndex) {
	scopes := kubernetes.ScopeIndex{
		{Group: "", Kind: "ConfigMap"}: {ResourceName: "configmaps", Scope: kubernetes.ScopeNamespaced},
	}
	payload := strings.Repeat("line-of-config-data-", 20)
	artifacts := make([]value.Artifact, count)
	for index := range count {
		artifacts[index] = testConfigMapArtifact("cm-"+strconv.Itoa(index), "ns-"+strconv.Itoa(index%5), "data", payload, PhaseMain)
	}

	return artifacts, scopes
}

func BenchmarkBundleOutputPlanValidate(b *testing.B) {
	artifacts, scopes := benchmarkBundleArtifacts(200)
	for b.Loop() {
		plan := NewBundleOutputPlan(artifacts, scopes, nil)
		if err := plan.Validate(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBundleOutputPlanRenderPhaseArtifacts(b *testing.B) {
	artifacts, scopes := benchmarkBundleArtifacts(200)
	for b.Loop() {
		plan := NewBundleOutputPlan(artifacts, scopes, nil)
		if _, err := plan.RenderPhaseArtifacts(PhaseMain); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBundleOutputPlanRenderPhaseYAML(b *testing.B) {
	artifacts, scopes := benchmarkBundleArtifacts(200)
	for b.Loop() {
		plan := NewBundleOutputPlan(artifacts, scopes, nil)
		if _, err := plan.RenderPhase(PhaseMain); err != nil {
			b.Fatal(err)
		}
	}
}
