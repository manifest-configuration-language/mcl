package source

import (
	"errors"
	"fmt"
	"testing"
)

func TestCollectDiagnosticsPreservesJoinOrderAndRedaction(t *testing.T) {
	t.Parallel()
	raw := DiagnosticError{Message: "do not expose"}
	one := DiagnosticError{Code: "ONE", Cause: raw, Related: []DiagnosticLocation{{Path: "rule.mcl"}}}
	two := DiagnosticError{Code: "TWO"}
	if got := CollectDiagnostics(nil); len(got) != 0 {
		t.Fatal(got)
	}
	if got := CollectDiagnostics(fmt.Errorf("diff: %w", errors.Join(one, fmt.Errorf("nested: %w", errors.Join(errors.New("no location"), &two))))); len(got) != 2 || got[0].Code != "ONE" || len(got[0].Related) != 1 || got[1].Code != "TWO" {
		t.Fatalf("unexpected diagnostics: %+v", got)
	}
}
