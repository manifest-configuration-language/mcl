package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func evaluateFeature(t *testing.T, source string, expectedError string) []Artifact {
	t.Helper()
	return evaluateFeatureAt(t, t.TempDir(), source, expectedError)
}

func evaluateFeatureAt(t *testing.T, dir string, source string, expectedError string) []Artifact {
	t.Helper()
	result, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(dir, "main.mcl"), Source: new(source)}})
	if expectedError != "" {
		if err == nil || !strings.Contains(err.Error(), expectedError) {
			t.Fatalf("Evaluate: got %v, want %q", err, expectedError)
		}
		return nil
	}
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	return result.Bundle.Artifacts
}

const portModel = `type Port = Int using validPort
rule validPort(n: Int):
  require n >= 1 message "below range"
  require n <= 65535 message "above range"
`

func TestConstrainedTypeBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, program, err string }{
		{"limits", "let ports: List<Port> = [1, 65535]\nemit ports", ""},
		{"small", "let port: Port = 0\nemit port", "below range"},
		{"list", "let ports: List<Port> = [1, 65536]\nemit ports", "above range"},
		{"record", "type Server =\n  port: Port\n  fallback?: Port\nlet server: Server =\n  port: 80\n  fallback: 0\nemit server", "below range"},
		{"optional", "type Server =\n  port: Port\n  fallback?: Port\nlet server: Server =\n  port: 80\nemit server", ""},
		{"union", "let item: Port | Null = null\nemit item", ""},
		{"union fallback", "let item: Port | Int = 0\nemit item", ""},
		{"argument", "fn connect(port: Port) -> Int:\n  port\nemit connect(0)", "below range"},
		{"result", "fn next(port: Port) -> Port:\n  port + 1\nemit next(65535)", "above range"},
		{"deferred", "let cfg = node:\n  port: 0\nlet port: Port = ref(cfg).port\nemit cfg\nemit port", "below range"},
		{"overlay", "type Server =\n  port: Port\nlet server: Server =\n  port: 80\nlet invalid = server with:\n  port: 0\nemit invalid", "below range"},
	} {
		t.Run(tc.name, func(t *testing.T) { t.Parallel(); evaluateFeature(t, portModel+tc.program+"\n", tc.err) })
	}
}

func TestConstraintDeclaration(t *testing.T) {
	t.Parallel()
	t.Run("parameter before rule", func(t *testing.T) {
		t.Parallel()
		evaluateFeature(t, strings.Replace(portModel, "rule validPort", "param port: Port = 0\nrule validPort", 1)+"emit port\n", "does not match its declared type Port")
	})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ports.mcl"), []byte("export "+portModel), 0600); err != nil {
		t.Fatal(err)
	}
	evaluateFeatureAt(t, dir, `import "./ports.mcl" as net
let item: net.Port = 0
emit item
`, "below range")
	evaluateFeature(t, `type Port = Int using valid
rule valid(n: Port):
  require true
emit 1
`, "cyclic")
	evaluateFeature(t, `type Port = Int using valid
rule valid(n: Int):
  require positive(n)
rule positive(n: Int):
  require n > 0 message "positive only"
let p: Port = 0
emit p
`, "positive only")
}

const workloadModel = `type Deployment =
  kind: "Deployment"
  replicas: Int
type Job =
  kind: "Job"
  completions: Int
type Workload = Deployment | Job
let work: Workload =
  kind: "Deployment"
  replicas: 2
`

func TestDiscriminatedUnionExpressions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, expr, err string }{
		{"guard", "if work.kind == \"Deployment\" and work.replicas > 0:\n    work.replicas\n  else:\n    0", ""},
		{"other branch", "if work.kind == \"Job\" or work.replicas == 0:\n    0\n  else:\n    work.replicas", ""},
		{"exhaustive", "match work.kind:\n    case \"Deployment\":\n      work.replicas\n    case \"Job\":\n      work.completions", ""},
		{"missing", "match work.kind:\n    case \"Deployment\":\n      work.replicas", "missing \"Job\""},
		{"unknown", "match work.kind:\n    case \"Foo\":\n      0", "unknown match case"},
		{"duplicate", "match work.kind:\n    case \"Job\":\n      0\n    case \"Job\":\n      0", "duplicate match case"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := evaluateFeature(t, workloadModel+"let result =\n  "+tc.expr+"\nemit result\n", tc.err)
			if tc.err == "" && (len(out) != 1 || out[0].Value.Text != "2") {
				t.Fatalf("result = %v", out)
			}
		})
	}
}

func TestOptionalSelectionAndLiteralPaths(t *testing.T) {
	t.Parallel()
	const cfg = `let cfg =
  network:
    port: 8443
  encrypted: null
  "network.port": 1
`
	for _, expr := range []string{"cfg?.network.port", "cfg?.network?.port", "cfg?[\"network\"].port", "cfg?.absent.port ?? 8443", "cfg?.encrypted?.port ?? 8443", "cfg?.absent?[[\"key\"][9]] ?? 8443"} {
		t.Run(expr, func(t *testing.T) {
			t.Parallel()
			out := evaluateFeature(t, cfg+"emit "+expr+"\n", "")
			if len(out) != 1 || out[0].Value.Text != "8443" {
				t.Errorf("result = %v", out)
			}
		})
	}
	out := evaluateFeature(t, cfg+`let filtered = cfg without:
  - .["network.port"]
emit filtered.network.port
emit cfg["network.port"]
`, "")
	if len(out) != 2 || out[0].Value.Text != "8443" || out[1].Value.Text != "1" {
		t.Fatalf("removal result = %v", out)
	}
}

func TestExplicitMergePolicy(t *testing.T) {
	t.Parallel()
	const pod = `import "std:manifest" as manifest
let resource =
  apiVersion: "v1"
  kind: "Pod"
  metadata:
    name: "api"
  spec:
    containers:
      - name: "api"
        image: "example.com/api:v1"
      - name: "sidecar"
        image: "example.com/sidecar:v1"
let patch =
  spec:
    containers:
      - name: "api"
        image: "example.com/api:v2"
let plain = resource with:
  spec: patch.spec
let strategic = manifest.merge(resource, patch)
emit len(plain.spec.containers)
emit len(strategic.spec.containers)
`
	out := evaluateFeature(t, pod, "")
	if len(out) != 2 || out[0].Value.Text != "1" || out[1].Value.Text != "2" {
		t.Fatalf("merge result = %v", out)
	}
	out = evaluateFeature(t, `let original =
  config:
    enabled: true
let modified = original with:
  config: replace("disabled")
let status: String = modified.config
emit status
`, "")
	if len(out) != 1 || out[0].Value.Text != "disabled" {
		t.Fatalf("replace result = %v", out)
	}
}

func TestStructuralDescendantsAndNodeCardinality(t *testing.T) {
	t.Parallel()
	const pod = `type Container =
  name: String
  image: String
rule safe(c: Container):
  require c.image != "bad" message "blocked"
let a: Container =
  name: "a"
  image: "ok"
let b =
  name: "b"
  image: "bad"
let pod =
  apiVersion: "v1"
  kind: "Pod"
  metadata:
    name: "test"
  spec:
    containers:
      - a
      - b
emit pod
validate descendants by type Container using safe
`
	evaluateFeature(t, pod, "blocked")
	evaluateFeature(t, `type Item =
  name: String
rule ok(item: Item):
  require true
let item = node:
  name: "example"
emit item
validate descendants by type Item minMatches 2 using ok
`, "fewer than the required 2")
}

func TestLifecycleOptionsContract(t *testing.T) {
	t.Parallel()
	const source = `import "std:lifecycle" as events
let options: events.AttachOptions =
  events: ["before.create", "after.delete"]
  priority: 10
  wait: false
  cleanup: ["on-success"]
let resource =
  name: "api"
let hook = events.attach(resource, options)
emit hook
`
	evaluateFeature(t, source, "")
	for _, tc := range []struct{ name, field, replacement, err string }{
		{"duplicate events", "after.delete", "before.create", "duplicated"},
		{"empty events", "[\"before.create\", \"after.delete\"]", "[]", "non-empty"},
		{"unknown cleanup", "on-success", "typo", "does not match"},
		{"duplicate cleanup", "[\"on-success\"]", "[\"on-success\", \"on-success\"]", "duplicated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			evaluateFeature(t, strings.Replace(source, tc.field, tc.replacement, 1), tc.err)
		})
	}
}

func TestExplicitStandardLibrary(t *testing.T) {
	t.Parallel()
	out := evaluateFeature(t, "import \"std:string\" as text\nemit text.contains(\"hello\", \"ell\")\nemit 2 in [1, 2]\nemit len(clone([1]))\n", "")
	if len(out) != 3 || !out[0].Value.Bool || !out[1].Value.Bool || out[2].Value.Text != "1" {
		t.Fatalf("prelude = %v", out)
	}
	for _, legacy := range []string{"string.join([], \"-\")", "map([], fn(x) => x)", "contains(\"hello\", \"ell\")"} {
		t.Run(legacy, func(t *testing.T) { t.Parallel(); evaluateFeature(t, "emit "+legacy+"\n", "import") })
	}
}

func TestStrictAndDeferredSelection(t *testing.T) {
	t.Parallel()
	const source = "let cfg = node:\n  name: \"server\"\n  nested:\n    \"a.b\": 2\n    a:\n      b: 1\n"
	out := evaluateFeature(t, source+"let cleaned = ref(cfg).nested without:\n  - .[\"a.b\"]\nemit cfg\nemit cleaned.a.b\nemit ref(cfg)?.absent?[[\"name\"][9]] ?? \"none\"\n", "")
	if len(out) != 3 || out[1].Value.Text != "1" || out[2].Value.Text != "none" {
		t.Fatalf("deferred selectors = %v", out)
	}
	evaluateFeature(t, "let cfg =\n  network:\n    port: 80\nemit cfg?.network.prot\n", "prot")
	evaluateFeature(t, "let cfg =\n  network: false\nemit cfg.network?.port\n", "Map")
}

func TestConstraintClosure(t *testing.T) {
	t.Parallel()
	evaluateFeature(t, "type Port = Int using valid\nrule valid(n: Int):\n  require child(n)\nrule child(n: Port):\n  require true\nemit 1\n", "cyclic")
	evaluateFeature(t, "type Port = Int using valid\nparam low: Int = 1\nfn accept(n: Int) -> Bool:\n  n >= low\nrule valid(n: Int):\n  require accept(n)\nemit 1\n", "capture")
	evaluateFeature(t, "type Port = Int using valid\nfn accept(n: Int) -> Bool:\n  n > 0\nrule valid(n: Int):\n  require accept(n)\nlet value: Port = 1\nemit value\n", "")
}

func TestConstraintExternalDependencies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, model, cause string }{
		{"parameter", "type Port = Int using valid\nparam low: Int = 1\nrule valid(n: Int):\n  require n >= low\nemit 1\n", "low"},
		{"ref via helper", "type Port = Int using valid\nfn accept(n: Int) -> Bool:\n  ref(nodeValue).port == n\nrule valid(n: Int):\n  require accept(n)\nemit 1\n", "ref"},
		{"adapter via helper", "import \"std:manifest\" as file\ntype Port = Int using valid\nfn accept(n: Int) -> Bool:\n  len(file.load(\"missing.yaml\")) == n\nrule valid(n: Int):\n  require accept(n)\nemit 1\n", "file.load"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			evaluateFeature(t, tc.model, "cannot capture runtime input \""+tc.cause+"\"")
		})
	}
	dir := t.TempDir()
	for name, source := range map[string]string{
		"input.txt":    "input",
		"external.mcl": "import text \"./input.txt\" as raw\nexport fn size(n: Int) -> Bool:\n  n == len(raw)\nexport rule denied(n: Int):\n  require size(n)\nexport rule allowed(n: Int):\n  require n > 0\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const program = "import \"./external.mcl\" as lib\ntype Port = Int using lib.denied\nlet item: Port = 5\nemit item\n"
	evaluateFeatureAt(t, dir, program, "cannot capture runtime input")
	evaluateFeatureAt(t, dir, strings.Replace(program, "lib.denied", "lib.allowed", 1), "")
}

func TestDeferredConstrainedReturn(t *testing.T) {
	t.Parallel()
	const program = "let cfg = node:\n  port: PORT\nfn read() -> Port:\n  ref(cfg).port\nlet selected = read()\nemit cfg\nemit selected + 1\n"
	evaluateFeature(t, portModel+strings.Replace(program, "PORT", "0", 1), "below range")
	out := evaluateFeature(t, portModel+strings.Replace(program, "PORT", "65535", 1), "")
	if len(out) != 2 || out[1].Value.Text != "65536" {
		t.Fatalf("deferred return = %v", out)
	}
}
