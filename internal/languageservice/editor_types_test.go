package languageservice

import (
	"strings"
	"testing"
)

func TestMatchSuggestsOnlyRemainingTags(t *testing.T) {
	t.Parallel()
	const source = `type Web =
  kind: "Web"
  port: Int
type Job =
  kind: "Job"
  count: Int
type App = Web | Job
fn size(app: App) -> Int:
  match app.kind:
    case "Web":
      app.port
    case `
	lines := strings.Split(source, "\n")
	got := CompletionForSource(source, len(lines)-1, len(lines[len(lines)-1]), "")
	if len(got) != 1 || got[0].Label != "Job" || got[0].InsertText != "\"Job\":" {
		t.Fatalf("match candidates: %+v", got)
	}
}

func TestCompletionsUseReplacedRecord(t *testing.T) {
	t.Parallel()
	source := `let original =
  config:
    enabled: true
let modified = original with:
  config: replace({status: "disabled"})
emit modified.config.`
	items := CompletionForSource(source, 5, len("emit modified.config."), "")
	if len(items) != 1 || items[0].Label != "status" {
		t.Fatalf("record candidates: %+v", items)
	}
}

func TestOptionalMemberCompletionUsesSelectorBase(t *testing.T) {
	t.Parallel()
	const cfg = "let cfg =\n  network:\n    port: 8080\n"
	for _, tc := range []struct{ line, field string }{{"emit cfg?.", "network"}, {"emit cfg?.network.", "port"}, {"emit cfg?.network?.po", "port"}, {`emit cfg?["network"].`, "port"}} {
		items := CompletionForSource(cfg+tc.line, 3, len(tc.line), "")
		if len(items) != 1 || items[0].Label != tc.field {
			t.Errorf("%s: got %+v", tc.line, items)
		}
	}
}

func TestCallAliasSharesOptionalSlotReferences(t *testing.T) {
	t.Parallel()
	const src = "fn format(text: String, suffix: String = \"!\") -> String:\n  text + suffix\nlet show = format\nlet alias = show\nemit alias(\"A\", suffix = \"?\")\n"
	index, err := AnalyzeSource(src)
	if err != nil {
		t.Fatal(err)
	}
	if len(index.NamedArguments) != 1 || index.NamedArguments[0].Declaration.Start != strings.Index(src, "suffix:") {
		t.Fatalf("alias references: %+v", index.NamedArguments)
	}
	sig := SignatureAt(NavigationParams{Source: src, Line: 4, Character: 18}, nil, true)
	if sig == nil || sig.Active != 1 || len(sig.Names) != 2 || sig.Names[1] != "suffix" {
		t.Fatalf("alias signature: %+v", sig)
	}
}

func TestLiteralKeyCompletionPreservesQuotedSelector(t *testing.T) {
	t.Parallel()
	const cfg = "let labels =\n  \"example.org/owner\": \"ops\"\n"
	for _, tc := range []struct{ line, insert string }{
		{`emit labels?[`, `"example.org/owner"]`},
		{`emit labels["ex`, `example.org/owner"]`},
	} {
		got := CompletionForSource(cfg+tc.line, 2, len(tc.line), "")
		if len(got) != 1 || got[0].InsertText != tc.insert {
			t.Errorf("%s: %+v", tc.line, got)
		}
	}
}
