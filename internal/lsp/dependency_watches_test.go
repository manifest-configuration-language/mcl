package lsp

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestWatchInputsAfterEvaluationFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	uri := filePathToURI(filepath.Join(root, "main.mcl"))
	lock := filepath.Join(root, "mcl.lock")
	dependency := filepath.Join(root, "widget.yaml")
	s := &server{}
	check := func(wantError bool, source string, paths ...string) {
		t.Helper()
		got, deps := s.diagnosticsByURIForDocument(t.Context(), uri, source, true)
		errors := false
		for _, items := range got {
			errors = errors || slices.ContainsFunc(items, func(item diagnostic) bool { return item.Severity == 1 })
		}
		if errors != wantError {
			t.Fatalf("diagnostics = %+v; want error=%v", got, wantError)
		}
		for _, path := range paths {
			if !dependsOnAnyPath(deps, []string{path}) {
				t.Fatalf("missing dependency %s in %v (diagnostics=%+v)", path, deps, got)
			}
		}
		if dependsOnAnyPath(deps, []string{filepath.Join(root, "other.yaml")}) {
			t.Fatal("unrelated file triggered reevaluation")
		}
	}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const source = "import \"std:manifest\" as manifest\nemit manifest.load(\"widget.yaml\")\n"
	check(true, source, dependency, lock)
	write(dependency, "broken: [\n")
	check(true, source, dependency)
	write(dependency, "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: widget}\n")
	check(false, source, dependency, lock)
	write(lock, "{")
	check(true, source, lock)
	write(lock, `{"version":5}`)
	check(false, source, dependency, lock)
	if err := os.Remove(dependency); err != nil {
		t.Fatal(err)
	}
	check(true, source, dependency)
	check(true, "import \"./missing.mcl\" as missing\nemit missing.name\n", filepath.Join(root, "missing.mcl"))
}

func TestDynamicDependencyWatchLifecycle(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	file := filepath.Join(root, "config[1].yaml")
	doc := documentState{Dependencies: []string{file, filepath.Join(root, "main.mcl"), filepath.Join(root, "mcl.lock")}}
	s := &server{canWatchMCLFiles: true, relativeWatchPatterns: true, documents: map[string]documentState{"a": doc, "b": doc}}
	calls := make(chan string, 4)
	s.callback = func(method string, params any) error { calls <- fmt.Sprint(method, params); return nil }
	next := func() string {
		t.Helper()
		select {
		case call := <-calls:
			return call
		case <-time.After(5 * time.Second):
			t.Fatal("capability request missing")
			return ""
		}
	}
	s.mu.Lock()
	s.syncDependencyWatchesLocked()
	s.mu.Unlock()
	registration := next()
	if !strings.HasPrefix(registration, "client/registerCapability") || strings.Count(registration, "config[[]1[]].yaml") != 1 || !strings.Contains(registration, filePathToURI(root)) || strings.Contains(registration, "main.mcl") || strings.Contains(registration, "mcl.lock") {
		t.Fatalf("registration: %s", registration)
	}
	s.mu.Lock()
	delete(s.documents, "a")
	s.syncDependencyWatchesLocked()
	delete(s.documents, "b")
	s.syncDependencyWatchesLocked()
	s.mu.Unlock()
	if call := next(); !strings.HasPrefix(call, "client/unregisterCapability") || !strings.Contains(call, "mcl-dependencies-1") {
		t.Fatalf("unregistration: %s", call)
	}
}

func TestPublishDeduplicatesSharedDiagnostics(t *testing.T) {
	t.Parallel()
	const uri = "file:///common.mcl"
	doc := func(related string) documentState {
		d := diagnostic{Message: "invalid", Severity: 1, Source: "mcl", Code: "E501", RelatedInformation: []diagnosticRelatedInformation{{Message: related}}}
		w := d
		w.Severity = 2
		return documentState{Diagnostics: map[string][]diagnostic{uri: {d, d, w}}}
	}
	s := &server{documents: map[string]documentState{"a": doc("one"), "b": doc("two")}}
	var got []diagnostic
	s.notify = func(_ string, params any) error {
		got = params.(map[string]any)["diagnostics"].([]diagnostic)
		return nil
	}
	check := func(count, related int) {
		t.Helper()
		got = nil
		if err := s.publishDiagnosticResult(diagnosticResult{}); err != nil {
			t.Fatal(err)
		}
		if got == nil || len(got) != count || count > 0 && len(got[0].RelatedInformation) != related {
			t.Fatalf("received %+v, want %d diagnostics with %d related", got, count, related)
		}
	}
	check(2, 2)
	delete(s.documents, "a")
	check(2, 1)
	delete(s.documents, "b")
	check(0, 0)
}
