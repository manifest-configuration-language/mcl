package languageservice

import (
	"strings"
	"testing"
	"testing/fstest"
)

func TestIncludeNavigationAndCompletions(t *testing.T) {
	t.Parallel()
	const child = `param namespace: String
param environment: String = "dev"
let hidden = environment
export let workload = resource "v1/ConfigMap":
  metadata:
    name: hidden
    namespace: namespace
emit workload
`
	const main = `include "./child.mcl" as part with:
  namespace: "test"
emit part.workload
`
	files := fstest.MapFS{"child.mcl": &fstest.MapFile{Data: []byte(child)}}
	for _, test := range []struct{ line, column, wantLine int }{{0, 13, 0}, {1, 5, 0}, {2, 12, 3}} {
		got := DefinitionForProjectFS(NavigationParams{Entrypoint: "main.mcl", Source: main, Line: test.line, Character: test.column}, files)
		if got == nil || got.Path != "child.mcl" || got.Range.Start.Line != test.wantLine {
			t.Errorf("definition at %d:%d = %#v", test.line, test.column, got)
		}
	}
	for _, test := range []struct {
		source       string
		line, column int
		want         string
	}{
		{strings.Replace(main, "part.workload", "part.", 1), 2, len("emit part."), "workload"},
		{strings.Replace(main, "emit part", "  en\nemit part", 1), 2, 4, "environment"},
	} {
		got := CompletionsForProjectFS(CompletionParams{Entrypoint: "main.mcl", Source: test.source, Line: test.line, Character: test.column}, files)
		if len(got) != 1 || got[0].Label != test.want {
			t.Errorf("include completion: got %#v, expected %q", got, test.want)
		}
	}
}

func TestResourceFieldCompletionIncludesSchemaDetails(t *testing.T) {
	t.Parallel()
	const source = "emit resource \"v1/Service\":\n  metadata:\n    name: \"app\"\n  spec:\n    por"
	items := CompletionForSource(source, 4, 7, "")
	for _, item := range items {
		if item.Label == "ports" && item.Detail == "array" && item.Documentation != "" {
			return
		}
	}
	t.Errorf("missing Service spec.ports documentation: %#v", items)
}
