package engine

import (
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func evaluateComposition(t *testing.T, main string, fragments map[string]string) (Bundle, error) {
	t.Helper()
	files := fstest.MapFS{"main.mcl": &fstest.MapFile{Data: []byte(main)}}
	for path, source := range fragments {
		files[path] = &fstest.MapFile{Data: []byte(source)}
	}
	result, err := Evaluate(t.Context(), EvaluationRequest{Input: ProjectInput{ProjectRoot: t.TempDir(), Entrypoint: "main.mcl", FS: files, Source: &main}})
	return result.Bundle, err
}

func TestIncludeResourceReferenceAndOrderedUpdates(t *testing.T) {
	t.Parallel()
	const main = `param namespace: String = "test"
include "./workload.mcl" as dep with:
  namespace: namespace
include "./service.mcl" as srv with:
  namespace: namespace
  workload: dep.workload
emit resource "v1/ConfigMap":
  metadata:
    name: "test"
  data:
    service: ref(srv.service).metadata.name
`
	const workload = `param namespace: String
export let workload = resource "apps/v1/Deployment":
  metadata:
    name: "app"
    namespace: namespace
  spec:
    selector:
      matchLabels:
        app: "app"
    template:
      metadata:
        labels:
          app: "app"
      spec:
        containers:
          - name: "app"
            image: "base"
          - name: "sidecar"
            image: "sidecar"
let secured = workload with:
  spec:
    template:
      spec:
        containers:
          update item where item.name == "app":
            image: item.name
          update item where item.image == "app":
            securityContext:
              readOnlyRootFilesystem: true
emit secured
`
	const service = `param namespace: String
param workload: Node<Map<String, Any>>
export let service = resource "v1/Service":
  metadata:
    name: "svc"
    namespace: namespace
  spec:
    selector: ref(workload).spec.selector.matchLabels
    ports:
      - port: 8080
emit service
`
	bundle, err := evaluateComposition(t, main, map[string]string{"workload.mcl": workload, "service.mcl": service})
	if err != nil {
		t.Fatal(err)
	}
	output, sourceMap, err := RenderWithSourceMap(bundle)
	if err != nil {
		t.Fatal(err)
	}
	rendered := string(output)
	for _, want := range []string{`apiVersion: "apps/v1"`, `kind: "Deployment"`, `image: "app"`, "readOnlyRootFilesystem: true", `image: "sidecar"`, `kind: "Service"`, `kind: "ConfigMap"`, `service: "svc"`} {
		_, rest, ok := strings.Cut(rendered, want)
		if !ok {
			t.Fatalf("missing or out-of-order %q in %s", want, output)
		}
		rendered = rest
	}
	origins := map[string]bool{}
	for _, doc := range sourceMap.Documents {
		for _, entry := range doc.Entries {
			for _, origin := range entry.Origins {
				origins[filepath.Base(origin.Path)] = true
			}
		}
	}
	if !origins["workload.mcl"] || !origins["service.mcl"] || !origins["main.mcl"] {
		t.Fatalf("lost source paths across include: %v", origins)
	}
}

func TestIncludeBoundaries(t *testing.T) {
	t.Parallel()
	const include = "include \"./child.mcl\"\n"
	for _, test := range []struct{ main, child, want string }{
		{include + include, "let n = 1\n", "duplicate include"},
		{include, "include \"./main.mcl\"\n", "cycle"},
		{"include \"./child.mcl\" with:\n  unexpected: 42\n", "let n = 1\n", "unknown parameter"},
		{include, "param required: String\n", "required"},
		{"include \"./child.mcl\" with:\n  arg: 42\n", "param arg: String\n", "String"},
		{"include \"./child.mcl\" as lib\nemit lib.private\n", "let private = 42\n", "private"},
		{"let parent = 1\n" + include, "emit parent\n", "parent"},
		{"include \"../outside.mcl\"\n", "", ""},
	} {
		_, err := evaluateComposition(t, test.main, map[string]string{"child.mcl": test.child})
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("include %q with %q: got %v; want error containing %q", test.main, test.child, err, test.want)
		}
	}
}

func TestResourceAndUpdateErrors(t *testing.T) {
	t.Parallel()
	const base = `let base = resource "v1/Service":
  metadata:
    name: "test"
  spec:
    ports:
      - name: "http"
        port: 80
      - name: "https"
        port: 443
`
	if _, err := evaluateComposition(t, base+"let updated = base with:\n  spec:\n    ports:\n      update p where p.name == \"http\":\n        port: 8080\nemit updated\n", nil); err != nil {
		t.Fatalf("optional protocol default prevented a valid port update: %v", err)
	}
	for _, patch := range []string{
		"with:\n  spec:\n    ports:\n      update p where p.name == \"https\":\n        port: 80\n        protocol: \"TCP\"",
		"with:\n  kind: \"Service\"",
		"with:\n  apiVersion: \"v2\"",
		"without:\n  - .kind",
		"with:\n  spec:\n    ports:\n      update p where p.port == 555:\n        port: 1",
		"with:\n  spec:\n    ports:\n      update p where true:\n        port: 1",
		"with:\n  spec:\n    ports:\n      update p where p.name:\n        port: 1",
		"with:\n  metadata:\n    update p where true:\n      name: \"bad\"",
	} {
		if _, err := evaluateComposition(t, base+"let invalid = base "+patch+"\nemit invalid\n", nil); err == nil {
			t.Errorf("unexpectedly accepted %q", patch)
		}
	}
	if _, err := evaluateComposition(t, strings.Replace(base, "port: 80", "port: true", 1)+"emit base\n", nil); err == nil {
		t.Errorf("accepted a Bool port on a typed Service")
	}
}

func TestImportedGenericMapAndLambdaNestedCall(t *testing.T) {
	t.Parallel()
	const fleet = `export type Cluster =
  name: String
  apis: List<String>

export let clusters: Map<String, Cluster> =
  berry:
    name: "berry"
    apis: []
  biscuit:
    name: "biscuit"
    apis:
      - "apps/v1"

export fn minor(config: Cluster) -> String:
  config.name
`
	const main = `import "./fleet.mcl" as fleet
import "std:list" as lists
param cluster: String = "berry"

fn unaudienced(item: Map<String, Any>) -> Bool:
  if item.kind == "SecurityPolicy":
    len(lists.filter(item.spec?.jwt?.providers ?? [], fn(provider) => len(provider?.audiences ?? []) == 0)) > 0
  else:
    false

let policy =
  kind: "SecurityPolicy"
  spec:
    jwt:
      providers:
        - audiences: []

let version = fleet.minor(fleet.clusters[cluster])
emit version
emit unaudienced(policy)
`
	bundle, err := evaluateComposition(t, main, map[string]string{"fleet.mcl": fleet})
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := RenderWithSourceMap(bundle)
	if err != nil || !strings.Contains(string(out), "berry") || !strings.Contains(string(out), "true") {
		t.Fatalf("got %s: %v", out, err)
	}
}
