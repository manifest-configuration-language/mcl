package engine

import (
	"strings"
	"testing"
)

func TestRenderKubernetesSchemaMCL(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		apiVersion string
		kind       string
	}{
		{apiVersion: "v1", kind: "ConfigMap"},
		{apiVersion: "apps/v1", kind: "Deployment"},
	} {
		source, summary, description, ok := RenderKubernetesSchemaMCL(tc.apiVersion, tc.kind)
		if !ok {
			t.Fatalf("RenderKubernetesSchemaMCL(%q, %q) returned ok=false", tc.apiVersion, tc.kind)
		}
		if !strings.Contains(summary, "type "+tc.kind+" = {") {
			t.Errorf("summary for %s/%s missing root type declaration: %q", tc.apiVersion, tc.kind, summary)
		}
		if description == "" {
			t.Errorf("description for %s/%s is empty", tc.apiVersion, tc.kind)
		}
		if _, err := ParseAST(source); err != nil {
			t.Fatalf("generated %s/%s schema failed to parse as MCL: %v", tc.apiVersion, tc.kind, err)
		}
	}
}

func TestKubernetesResourceFieldHover(t *testing.T) {
	t.Parallel()

	const source = "emit resource \"apps/v1/Deployment\":\n  spec:\n    replicas: 2\n    template:\n      spec:\n        containers:\n          - name: \"api\"\n            image: \"nginx:latest\"\n"
	for _, tc := range []struct {
		needle   string
		wantName string
		wantType string
	}{
		{needle: "replicas", wantName: "replicas", wantType: "Int"},
		{needle: "containers", wantName: "containers", wantType: "List<Container>"},
		{needle: "image", wantName: "image", wantType: "String"},
	} {
		offset := strings.Index(source, tc.needle)
		detail, ok := KubernetesResourceFieldHover(source, offset+1)
		if !ok {
			t.Fatalf("KubernetesResourceFieldHover(%q) returned ok=false", tc.needle)
		}
		if detail.Name != tc.wantName || detail.Type != tc.wantType || detail.Description == "" {
			t.Errorf("KubernetesResourceFieldHover(%q) = %+v, want Name=%q Type=%q with Description", tc.needle, detail, tc.wantName, tc.wantType)
		}
	}
}
