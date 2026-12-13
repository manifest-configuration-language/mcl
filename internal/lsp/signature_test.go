package lsp

import (
	"path/filepath"
	"strings"
	"testing"

	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

func TestSignatureAndCanonicalCallAction(t *testing.T) {
	t.Parallel()
	const declaration = "fn join(a: String, b: String = a, c: String = b) -> String:\n  a + b + c\n"
	key := filePathToURI(filepath.Join(t.TempDir(), "main.mcl"))
	document := protocol.TextDocumentIdentifier{URI: uri.URI(key)}
	for _, tc := range []struct {
		call, marker string
		active       int
		edit         string
	}{
		{`join("A", c = "C")`, `"C"`, 2, ""},
		{`join(a = "A", c = "C")`, `"A"`, 0, "remove"},
		{`join("A", "B")`, `"B"`, 1, "b = "},
		{`join(c = "C", a = "A")`, `"A"`, 0, ""},
		{`join(typo = "A")`, `"A"`, -1, ""},
		{`join("A", b = `, "", 1, ""},
		{`len(value = "x")`, `"x"`, 0, "remove"},
	} {
		line := "emit " + tc.call
		s := &server{documents: map[string]documentState{key: {Text: declaration + line + "\n"}}}
		cursor := strings.Index(line, tc.marker)
		if tc.marker == "" {
			cursor = len(line)
		}
		position := protocol.Position{Line: 2, Character: protocolPosition(cursor)}
		help, err := s.SignatureHelp(t.Context(), &protocol.SignatureHelpParams{TextDocumentPositionParams: protocol.TextDocumentPositionParams{TextDocument: document, Position: position}})
		if err != nil || help == nil || len(help.Signatures) != 1 {
			t.Errorf("%s: signature %v, %v", tc.call, help, err)
			continue
		}
		active, found := help.ActiveParameter.Get()
		if found != (tc.active >= 0) || found && int(active) != tc.active {
			t.Errorf("%s: active=%d found=%v", tc.call, active, found)
		}
		actions, err := s.CodeAction(t.Context(), &protocol.CodeActionParams{TextDocument: document, Range: protocol.Range{Start: position, End: position}})
		if err != nil || len(actions) > 1 || (len(actions) == 0) != (tc.edit == "") {
			t.Errorf("%s: actions %v, %v", tc.call, actions, err)
			continue
		}
		if len(actions) == 1 {
			edits := actions[0].(*protocol.CodeAction).Edit.Changes[document.URI]
			if len(edits) != 1 || tc.edit == "remove" && (edits[0].NewText != "" || edits[0].Range.Start == edits[0].Range.End) || tc.edit != "remove" && edits[0].NewText != tc.edit {
				t.Errorf("%s: edits %#v", tc.call, edits)
			}
		}
	}
}

func TestArgumentDiagnosticRange(t *testing.T) {
	t.Parallel()
	key := filePathToURI(filepath.Join(t.TempDir(), "main.mcl"))
	s := &server{}
	got := s.diagnosticsForDocument(t.Context(), key, `emit len(typo = "value")`, true)
	if len(got) != 1 || got[0].Code != "MCL-TYPE" || got[0].Range.Start.Character != 9 || got[0].Range.End.Character != 13 || !strings.Contains(got[0].Message, "unknown argument") {
		t.Fatalf("got %+v", got)
	}
}

func TestBlockSyntaxFixAndRefSpan(t *testing.T) {
	t.Parallel()
	key := filePathToURI(filepath.Join(t.TempDir(), "main.mcl"))
	document := protocol.TextDocumentIdentifier{URI: uri.URI(key)}
	for _, source := range []string{"fn id(x: Int) -> Int = x\nemit id(1)\n", "let names = for x in xs:\n  name: x\nemit names\n", "emit ref(node, \"key\", typo)\n"} {
		s := &server{documents: map[string]documentState{key: {Text: source}}}
		got := s.diagnosticsForDocument(t.Context(), key, source, true)
		if len(got) != 1 || got[0].Code != "MCL-SYNTAX" {
			t.Fatalf("%q: %+v", source, got)
		}
		wantFix := !strings.Contains(source, "typo")
		if !wantFix && got[0].Range.Start.Character != strings.Index(source, "typo") {
			t.Fatalf("ref range: %+v", got)
		}
		position := protocol.Position{Line: 0, Character: protocolPosition(got[0].Range.Start.Character)}
		actions, err := s.CodeAction(t.Context(), &protocol.CodeActionParams{TextDocument: document, Range: protocol.Range{Start: position, End: position}})
		if err != nil || (len(actions) == 1) != wantFix {
			t.Fatalf("%q: %v %v", source, actions, err)
		}
	}
}

func TestHoverTypeWithConstraint(t *testing.T) {
	t.Parallel()
	key := filePathToURI(filepath.Join(t.TempDir(), "main.mcl"))
	source := "type Port = Int using positive\nrule positive(n: Int):\n  require n > 0\nlet port: Port = 3\nemit port\n"
	s := &server{documents: map[string]documentState{key: {Text: source}}}
	params := &protocol.HoverParams{TextDocumentPositionParams: protocol.TextDocumentPositionParams{TextDocument: protocol.TextDocumentIdentifier{URI: uri.URI(key)}, Position: protocol.Position{Line: 3, Character: 11}}}
	got, err := s.Hover(t.Context(), params)
	if err != nil || got == nil || !strings.Contains(got.Contents.(*protocol.MarkupContent).Value, "using positive") {
		t.Fatalf("hover=%+v, err=%v", got, err)
	}
}
