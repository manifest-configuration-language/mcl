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
