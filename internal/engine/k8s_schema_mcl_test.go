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
