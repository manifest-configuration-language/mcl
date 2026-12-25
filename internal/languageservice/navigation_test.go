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

func TestImportPathAliasMemberNavigationHoverDocsAndSymbols(t *testing.T) {
	t.Parallel()

	const appSource = "# Builds a greeting.\n# Supports custom names.\nexport fn greet(name: String) -> String:\n  name\n\nexport let target = \"cluster\"\n"
	const mainSource = "import \"./app.mcl\" as fleet\n\nlet value = fleet.greet(\"mcl\")\nlet env = fleet.target\n"
	snapshot, err := NewProjectSemanticSnapshotFromSources(map[string]string{
		"main.mcl": mainSource,
		"app.mcl":  appSource,
	})
	if err != nil {
		t.Fatalf("NewProjectSemanticSnapshotFromSources() error = %v", err)
	}

	// importパスクリックで対象ファイルへ移動し、DocumentLinkも返る
	pathDef := DefinitionForSnapshot(snapshot, "main.mcl", Position{Line: 0, Character: 10})
	if pathDef == nil || pathDef.Path != "app.mcl" {
		t.Fatalf("import path definition = %+v, want app.mcl", pathDef)
	}
	links := DocumentLinksForSnapshot(snapshot, "main.mcl")
	if len(links) != 1 || links[0].Path != "app.mcl" || links[0].Range.Start.Character != 8 {
		t.Fatalf("DocumentLinksForSnapshot() = %+v, want single unquoted link to app.mcl", links)
	}

	// fleet.targetのfleetクリックでimport宣言へジャンプ
	aliasDef := DefinitionForSnapshot(snapshot, "main.mcl", Position{Line: 3, Character: 12})
	if aliasDef == nil || aliasDef.Path != "main.mcl" || aliasDef.Range.Start.Line != 0 {
		t.Fatalf("alias usage definition = %+v, want import declaration on line 0", aliasDef)
	}

	// fleet.targetのtargetクリックでapp.mclのexport定義へジャンプ
	memberDef := DefinitionForSnapshot(snapshot, "main.mcl", Position{Line: 3, Character: 18})
	if memberDef == nil || memberDef.Path != "app.mcl" || memberDef.Range.Start.Line != 5 {
		t.Fatalf("member definition = %+v, want app.mcl line 5", memberDef)
	}

	// fleet.targetのfleet位置でReferencesを実行するとimport宣言と全使用箇所が返る
	aliasTarget, ok := ReferenceTargetAtSnapshot(snapshot, "main.mcl", Position{Line: 3, Character: 12})
	if !ok || !aliasTarget.ImportAlias {
		t.Fatalf("ReferenceTargetAtSnapshot(alias) = (%+v, %v), want ImportAlias", aliasTarget, ok)
	}
	refs := ReferencesForSnapshotWithContext(t.Context(), snapshot, aliasTarget, true)
	if len(refs) != 3 {
		t.Fatalf("ReferencesForSnapshotWithContext(alias) len = %d, want 3 (%+v)", len(refs), refs)
	}

	// 関数のホバーでシグネチャと直前の#コメントが取れる
	hover := HoverForSnapshot(snapshot, "main.mcl", Position{Line: 2, Character: 20})
	if hover == nil || !strings.Contains(hover.Contents, "export fn greet(name: String) -> String") {
		t.Fatalf("HoverForSnapshot(greet) = %+v, want signature", hover)
	}
	const wantDoc = "Builds a greeting.\nSupports custom names."
	if hover.Documentation != wantDoc {
		t.Fatalf("HoverForSnapshot(greet).Documentation = %q, want %q", hover.Documentation, wantDoc)
	}

	// DocumentSymbolsでトップレベル宣言が取れる
	symbols := DocumentSymbolsForSnapshot(snapshot, "main.mcl")
	if len(symbols) != 3 || symbols[0].Name != "fleet" || symbols[1].Name != "value" || symbols[2].Name != "env" {
		t.Fatalf("DocumentSymbolsForSnapshot() = %+v, want fleet, value, env", symbols)
	}
}
