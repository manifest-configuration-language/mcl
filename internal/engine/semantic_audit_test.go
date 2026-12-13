package engine

import "testing"

func TestSemanticBoundaries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, program, err string }{
		{"unusedmodule", `import "std:list" as lists
emit lists.contains([1],1)
`, "contains"},
		{"unknownmerge", `import "std:manifest" as manifest
let cfg =
  apiVersion: "unknown/v1"
  kind: "Missing"
  metadata:
    name: "api"
let merged = manifest.merge(cfg, {})
emit merged
`, "requires a registered"},
		{"baremerge", `import "std:manifest" as manifest
let base =
  field: 2
let merged = manifest.merge(base, {})
emit merged
`, "requires a resource"},
		{"badGVK", `import "std:manifest" as manifest
let base =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "cfg"
let merged = manifest.merge(base, {kind:"Secret"})
emit merged
`, "different GVK"},
		{"goodGVK", `import "std:manifest" as manifest
let base = node:
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "cfg"
let merged = manifest.merge(base, {data: {key:"value"}})
emit merged
emit ref(base).metadata.name
`, ""},
		{"delayedmerge", `import "std:manifest" as manifest
let base = node:
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "cfg"
let merged = manifest.merge(ref(base), {data: {key:"value"}})
emit base
emit merged.data.key
`, ""},
		{"typedwhere", `rule pass(o: Any):
  require true
fn pred(n: Map<String, Any>) -> Bool:
  "name" in n
let s =
  name: "go"
emit s
validate descendants where pred using pass
`, ""},
		{"mutually constrained aliases", `type A = Int using isA
type B = Int using isB
rule isA(v: B):
  require true
rule isB(v: A):
  require true
emit 1
`, "cyclic"},
		{"where keeps Node identity", `type Config =
  name: String
rule pass(o: Node<Config>):
  require true
let cfg = node:
  name: "server"
emit cfg
validate descendants where fn(x) => "name" in x using pass
`, ""},
		{"invalidwhere", `rule pass(o: Any):
  require true
fn pred(n: Int) -> Bool:
  n == 2
emit [1,2]
validate descendants where pred minMatches 0 using pass
`, "must accept a Map"},
		{"badschema", `type Item =
  name: String
rule pass(o: Item):
  require true
let cfg =
  apiVersion: "unknown/v1"
  kind: "Missing"
  metadata:
    name: "api"
emit cfg
validate descendants by schema Item minMatches 0 using pass
`, "no schema"},
		{"unselected arm result type", `type A = "A" | "B"
let opt: A = "A"
let n: Int =
  match opt:
    case "A":
      1
    case "B":
      "bad"
emit n
`, "match case"},
		{"wrongguard", `type A =
  tag: "A"
  a: Int
type B =
  tag: "B"
  b: Int
type Combo = A | B
let x: Combo =
  tag: "A"
  a: 2
let n =
  if x.tag == "A" or true:
    x.a
  else:
    0
emit n
`, "field \"a\""},
		{"nestedreplace", `let a =
  b: 1
let changed = a with:
  cfg:
    enabled: replace(false)
emit changed
`, "replace requires"},
		{"computed replacement key", `let a =
  b: 1
let k = "b"
let changed = a with:
  [k]: replace("ok")
emit changed
`, ""},
		{"optionalbracket", `type Config =
  port?: Int
let cfg: Config = {}
emit cfg["port"] ?? 80
`, ""},
		{"nullablebracket", `type Config =
  port?: Int
let cfg: Config = {}
emit cfg.port ?? 80
`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) { t.Parallel(); evaluateFeature(t, tc.program, tc.err) })
	}
}

func TestInvalidLifecycleLiteralInUncalledFunction(t *testing.T) {
	t.Parallel()
	const source = "import \"std:lifecycle\" as lifecycle\nfn configure(input: Map<String, Any>) -> Map<String, Any>:\n  lifecycle.attach(input, {events: [\"main\"], priority: 0, wait: false, cleanup: []})\nemit 1\n"
	evaluateFeature(t, source, "does not match")
}
