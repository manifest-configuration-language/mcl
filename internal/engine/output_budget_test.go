package engine

import (
	"bytes"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	outputpkg "github.com/manifest-configuration-language/mcl/internal/output"
)

func TestOutputEncoderBudgetsFromEvaluatedBundles(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		source string
		limit  int64
	}{
		{
			name: "repeated shared string in list",
			source: `let s = "0123456789abcdef0123456789abcdef"
let items = [s, s, s, s, s, s]
emit { data: items }
`,
			limit: 120,
		},
		{
			name: "escaped newlines and quotes exceed limit",
			source: `let s = "\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n\"\n"
emit { escaped: s }
`,
			limit: 70,
		},
		{
			name: "deferred node and for comprehension repetition",
			source: `let base = node:
  token: "abcdef0123456789"
let repeated =
  for x in ["a", "b", "c", "d", "e", "f"]:
    ref(base).token
emit base
emit { values: repeated }
`,
			limit: 100,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "main.mcl")
			evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: path, Source: new(tc.source)}})
			if err != nil {
				t.Fatalf("Evaluate() error = %v", err)
			}
			bundle := evaluated.Bundle

			// Exact outputs within a sufficient budget are never truncated.
			fullYAML, err := NewBundleOutputPlan(bundle).RenderPhase(phaseMain)
			if err != nil {
				t.Fatalf("RenderPhase(unbounded) error = %v", err)
			}
			fullJSON, err := NewBundleOutputPlan(bundle).RenderPhaseJSON(phaseMain)
			if err != nil {
				t.Fatalf("RenderPhaseJSON(unbounded) error = %v", err)
			}

			boundedYAML, err := NewBundleOutputPlan(bundle).WithOutputLimit(int64(len(fullYAML))).RenderPhase(phaseMain)
			if err != nil || !bytes.Equal(boundedYAML, fullYAML) {
				t.Fatalf("RenderPhase(exact boundary) = (%d, %v), want %d", len(boundedYAML), err, len(fullYAML))
			}
			boundedJSON, err := NewBundleOutputPlan(bundle).WithOutputLimit(int64(len(fullJSON))).RenderPhaseJSON(phaseMain)
			if err != nil || !bytes.Equal(boundedJSON, fullJSON) {
				t.Fatalf("RenderPhaseJSON(exact boundary) = (%d, %v), want %d", len(boundedJSON), err, len(fullJSON))
			}

			// Small test budget triggers a source-located ErrOutputLimitExceeded across YAML, JSON, and Artifacts.
			if _, err := NewBundleOutputPlan(bundle).WithOutputLimit(tc.limit).RenderPhase(phaseMain); !errors.Is(err, outputpkg.ErrOutputLimitExceeded) {
				t.Fatalf("RenderPhase(limit=%d) error = %v, want ErrOutputLimitExceeded", tc.limit, err)
			} else if diagnostic, ok := SourceDiagnosticFromError(err); !ok || diagnostic.Path != path || diagnostic.Span.End <= diagnostic.Span.Start {
				t.Fatalf("RenderPhase(limit=%d) diagnostic = (%+v, %v), want source location in %q", tc.limit, diagnostic, ok, path)
			}

			if _, err := NewBundleOutputPlan(bundle).WithOutputLimit(tc.limit).RenderPhaseJSON(phaseMain); !errors.Is(err, outputpkg.ErrOutputLimitExceeded) {
				t.Fatalf("RenderPhaseJSON(limit=%d) error = %v, want ErrOutputLimitExceeded", tc.limit, err)
			} else if diagnostic, ok := SourceDiagnosticFromError(err); !ok || diagnostic.Path != path || diagnostic.Span.End <= diagnostic.Span.Start {
				t.Fatalf("RenderPhaseJSON(limit=%d) diagnostic = (%+v, %v), want source location in %q", tc.limit, diagnostic, ok, path)
			}

			if _, err := NewBundleOutputPlan(bundle).WithOutputLimit(tc.limit).RenderPhaseArtifacts(phaseMain); !errors.Is(err, outputpkg.ErrOutputLimitExceeded) {
				t.Fatalf("RenderPhaseArtifacts(limit=%d) error = %v, want ErrOutputLimitExceeded", tc.limit, err)
			} else if diagnostic, ok := SourceDiagnosticFromError(err); !ok || diagnostic.Path != path || diagnostic.Span.End <= diagnostic.Span.Start {
				t.Fatalf("RenderPhaseArtifacts(limit=%d) diagnostic = (%+v, %v), want source location in %q", tc.limit, diagnostic, ok, path)
			}
		})
	}
}

func TestGeneratedStringBudgetCoversCumulativeAndDeferredPaths(t *testing.T) {
	t.Parallel()

	// Five distinct 15 MiB strings = 75 MiB > 64 MiB cumulative limit even though each is < 16 MiB.
	chunk := strings.Repeat("a", 1<<20)
	var cumulative strings.Builder
	cumulative.WriteString("let unit = \"" + chunk + "\"\n")
	cumulative.WriteString("let s1 = unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit\n")
	cumulative.WriteString("let s2 = unit + \"b\" + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit\n")
	cumulative.WriteString("let s3 = unit + \"c\" + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit\n")
	cumulative.WriteString("let s4 = unit + \"d\" + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit\n")
	cumulative.WriteString("let s5 = unit + \"e\" + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit + unit\n")
	cumulative.WriteString("emit [len(s1), len(s2), len(s3), len(s4), len(s5)]\n")

	// Deferred concat inside a node: expression.
	deferred := `let big = "` + strings.Repeat("z", 8<<20) + `"
let base = node:
  first: big + "1"
emit base
let second = ref(base).first + big
emit len(second)
`

	for name, source := range map[string]string{
		"cumulative multiple strings": cumulative.String(),
		"deferred binary concat":      deferred,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "main.mcl")
			_, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: path, Source: new(source)}})
			if err == nil || !strings.Contains(err.Error(), "String") {
				t.Fatalf("Evaluate() error = %v, want String size limit", err)
			}
			if diagnostic, ok := SourceDiagnosticFromError(err); !ok || diagnostic.Path != path {
				t.Fatalf("SourceDiagnosticFromError(%v) = (%+v, %v), want path %q", err, diagnostic, ok, path)
			}
		})
	}
}
