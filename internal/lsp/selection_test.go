package lsp

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSelectorsIdentifyTheFailingKey(t *testing.T) {
	t.Parallel()
	key := filePathToURI(filepath.Join(t.TempDir(), "main.mcl"))
	const cfg = "let cfg =\n  network:\n    port: 8443\n"
	for _, test := range []struct {
		code, marker string
	}{
		{"emit cfg.network.potr", "potr"},
		{`emit cfg["network"]["potr"]`, `"potr"`},
		{"emit cfg?.network.potr ?? 80", "potr"},
		{`emit cfg.network["p.ort"]`, `"p.ort"`},
		{"let removed = cfg without:\n  - .network.absent\nemit removed", "absent"},
		{"let removed = cfg without:\n  - .network[\"a.b\"]\nemit removed", `"a.b"`},
		{"let removed = cfg without:\n  - .network.port.name\nemit removed", "name"},
		{"let dynamic: Map<String, Int> =\n  id: 1\nlet removed = dynamic without:\n  - .none\nemit removed", "none"},
	} {
		source := cfg + test.code + "\n"
		got := (&server{}).diagnosticsForDocument(t.Context(), key, source, true)
		marker := strings.Index(source, test.marker)
		line := strings.Count(source[:marker], "\n")
		col := marker - strings.LastIndex(source[:marker], "\n") - 1
		found := false
		for _, d := range got {
			if d.Severity == 1 && d.Range.Start.Line == line && d.Range.Start.Character == col && d.Range.End.Character == col+len(test.marker) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: want %q at %d:%d, got %+v", test.code, test.marker, line, col, got)
		}
	}
}
