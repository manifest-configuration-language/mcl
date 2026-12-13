package languageservice

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/manifest-configuration-language/mcl/internal/syntax"
)

func TestDeclarationHoverShowsFunctionParameterDefaults(t *testing.T) {
	t.Parallel()

	const source = "fn service(name: String = \"api\", retries: Int = 3) -> String:\n  name\n"
	index, err := AnalyzeSource(source)
	if err != nil {
		t.Fatalf("AnalyzeSource() error = %v", err)
	}
	declaration, ok := index.Module.Nodes[0].(*syntax.FunctionDeclaration)
	if !ok {
		t.Fatalf("first declaration = %T, want *syntax.FunctionDeclaration", index.Module.Nodes[0])
	}

	got := DeclarationHover(declaration, source)
	const want = "fn service(name: String = \"api\", retries: Int = 3) -> String"
	if got != want {
		t.Errorf("DeclarationHover() = %q, want %q", got, want)
	}
}

func TestSnapshotDefinitionAndHoverUseCachedProjectState(t *testing.T) {
	snapshot, err := NewProjectSemanticSnapshotFromSources(map[string]string{
		"main.mcl": "let value = 1\nemit value\n",
	})
	if err != nil {
		t.Fatalf("NewProjectSemanticSnapshotFromSources() error = %v", err)
	}
	position := Position{Line: 1, Character: 6}
	definition := DefinitionForSnapshot(snapshot, "main.mcl", position)
	if definition == nil || definition.Path != "main.mcl" {
		t.Fatalf("DefinitionForSnapshot() = %+v, want main.mcl definition", definition)
	}
	hover := HoverForSnapshot(snapshot, "main.mcl", position)
	if hover == nil || hover.Contents != "let value" {
		t.Fatalf("HoverForSnapshot() = %+v, want let value hover", hover)
	}
}

func TestEarlierFunctionParameterResolvesInsideDefault(t *testing.T) {
	t.Parallel()

	const source = "fn configure(prefix: String, name: String = prefix) -> String:\n  name\n"
	position := Position{Line: 0, Character: strings.LastIndex(source, "prefix")}
	files := fstest.MapFS{mainMCLPath: {Data: []byte(source)}}
	definition := DefinitionForProjectFS(NavigationParams{Entrypoint: mainMCLPath, Source: source, Line: position.Line, Character: position.Character}, files)
	if definition == nil || definition.Range.Start.Character != strings.Index(source, "prefix") {
		t.Fatalf("DefinitionForProjectFS() = %#v, want earlier parameter declaration", definition)
	}

	result := RenameForSource(mainMCLPath, source, position, "namePrefix")
	if result == nil || len(result.Edits) != 2 {
		t.Fatalf("RenameForSource() = %#v, want parameter declaration and default reference", result)
	}
}
