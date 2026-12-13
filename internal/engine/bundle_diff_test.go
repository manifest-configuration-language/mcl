package engine

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/manifest-configuration-language/mcl/internal/content"
)

func TestDiffRetainsExplicitIdentity(t *testing.T) {
	t.Parallel()
	named := func(id, name string) Artifact {
		field := func(k, v string) Entry { return Entry{Key: k, Value: Value{Kind: String, Text: v}} }
		key := "name"
		if name == "" {
			key = "generateName"
			name = "demo-"
		}
		return Artifact{Lifecycle: Lifecycle{Identity: id, Events: []string{"before.create"}}, Value: Value{Kind: Map, Map: []Entry{field("apiVersion", "v1"), field("kind", "ConfigMap"), {Key: "metadata", Value: Value{Kind: Map, Map: []Entry{field(key, name)}}}}}}
	}
	a, b := named("a", ""), named("b", "")
	for _, pair := range [][2]string{{"old", "new"}, {"", "new"}, {"old", ""}} {
		changes, err := DiffBundles(Bundle{Artifacts: []Artifact{named(pair[0], "demo")}}, Bundle{Artifacts: []Artifact{named(pair[1], "demo")}})
		if err != nil || len(changes) != 1 || changes[0].Kind != BundleLifecycleChanged || !strings.Contains(changes[0].Before, fmt.Sprintf("identity=%q", pair[0])) || !strings.Contains(changes[0].After, fmt.Sprintf("identity=%q", pair[1])) {
			t.Fatalf("identity %v = %+v, %v", pair, changes, err)
		}
	}
	original := Bundle{Artifacts: []Artifact{a, b}}
	changes, err := DiffBundles(original, Bundle{Artifacts: []Artifact{b, a}})
	if err != nil || len(changes) != 0 {
		t.Fatalf("reordering generated artifacts: %+v, %v", changes, err)
	}
	b.Lifecycle.Priority++
	changes, err = DiffBundles(original, Bundle{Artifacts: []Artifact{b, a}})
	if err != nil || len(changes) != 1 || changes[0].Resource != `artifact["b"]` {
		t.Fatalf("changed wrong hook: %+v, %v", changes, err)
	}
	if _, err = DiffBundles(original, Bundle{Artifacts: []Artifact{a, a}}); err == nil {
		t.Fatal("duplicate logical key accepted")
	}
}

func TestDiffCatalogAndInlineTopology(t *testing.T) {
	t.Parallel()
	crd := projectCRD("example.test", "Widget", "widgets") + `          properties:
            spec:
              type: object
              properties:
                backends:
                  type: array
                  x-kubernetes-list-type: map
                  x-kubernetes-list-map-keys: [name]
                  items:
                    type: object
                    required: [name]
                    properties:
                      name: {type: string}
                      port: {type: integer}
                zones:
                  type: array
                  x-kubernetes-list-type: set
                  items: {type: string}
                flags:
                  type: array
                  x-kubernetes-list-type: atomic
                  items: {type: string}
`
	digest := content.SHA256([]byte(crd))
	const url = "https://schemas.example.test/widget.yaml"
	evaluate := func(inline, reverse bool, port int, flags string) Bundle {
		t.Helper()
		files := fstest.MapFS{}
		source := "import \"std:manifest\" as manifest\n"
		if inline {
			files["widget.yaml"] = &fstest.MapFile{Data: []byte(crd)}
			source += "emit manifest.load(\"widget.yaml\")\n"
		} else {
			files["mcl.toml"] = &fstest.MapFile{Data: fmt.Appendf(nil, "[[crd_schemas]]\nsource = %q\n", url)}
			files["mcl.lock"] = &fstest.MapFile{Data: fmt.Appendf(nil, `{"version":5,"schemas":{%q:%q}}`, url, digest)}
			files[".mcl/cache/sha256/"+digest] = &fstest.MapFile{Data: []byte(crd)}
		}
		first, second := fmt.Sprintf("{name: \"api\", port: %d}", port), `{name: "web", port: 81}`
		zones := `["east", "west"]`
		if reverse {
			first, second = second, first
			zones = `["west", "east"]`
		}
		files["sample.yaml"] = &fstest.MapFile{Data: fmt.Appendf(nil, "apiVersion: example.test/v1\nkind: Widget\nmetadata: {name: sample}\nspec:\n  backends: [%s, %s]\n  zones: %s\n  flags: %s\n", first, second, zones, flags)}
		source += "emit manifest.load(\"sample.yaml\")\n"
		result, err := Evaluate(t.Context(), EvaluationRequest{Input: ProjectInput{ProjectRoot: filepath.Join(string(filepath.Separator), "project"), Entrypoint: "main.mcl", Source: &source, FS: files}})
		if err != nil {
			t.Fatal(err)
		}
		return result.Bundle
	}
	left := evaluate(false, false, 80, "[a,b]")
	for _, inline := range []bool{false, true} {
		right := evaluate(inline, true, 80, "[a,b]")
		if inline {
			right.Artifacts = right.Artifacts[1:]
		}
		if changes, err := DiffBundles(left, right); err != nil || len(changes) != 0 {
			t.Fatalf("reorder inline=%v: %+v %v", inline, changes, err)
		}
	}
	portChange := evaluate(false, true, 82, "[a,b]")
	single, err := DiffBundles(left, portChange)
	if err != nil || len(single) != 1 || !strings.Contains(single[0].Path, "/backends/@map/") || !strings.HasSuffix(single[0].Path, "/port") {
		t.Fatalf("map port change: %+v %v", single, err)
	}
	incompatible := evaluate(false, true, 80, "[a,b]")
	incompatible.diffSchemas["example.test/v1\x00Widget"].properties["spec"].properties["backends"].listMapKeys = []string{"port"}
	if positional, err := DiffBundles(left, incompatible); err != nil || len(positional) == 0 || strings.Contains(positional[0].Path, "/@map/") {
		t.Fatalf("incompatible list keys must use positions: %+v %v", positional, err)
	}
	right := evaluate(false, true, 82, "[b,a]")
	changes, err := DiffBundles(left, right)
	if err != nil || len(changes) != 2 || !strings.Contains(changes[0].Path, "/backends/@map/") || !strings.HasSuffix(changes[0].Path, "/port") || changes[1].Path != "/spec/flags" {
		t.Fatalf("catalog diff = %+v %v", changes, err)
	}
	if fallback, err := DiffBundles(left, Bundle{Artifacts: right.Artifacts, resourceDescriptors: right.resourceDescriptors}); err != nil || len(fallback) <= len(changes) {
		t.Fatalf("expected positional fallback, got %+v %v", fallback, err)
	}
}
