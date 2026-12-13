package syntax

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestCanonicalSyntax(t *testing.T) {
	cases := []string{
		"type Port = Int using local.port\n",
		"type Endpoint =\n  spec?:\n    port: Int\n  name: String\n",
		"let apps =\n  for name in names:\n    name: name\nemit each apps\n",
		"let apps =\n  replicas:\n    if flag:\n      3\n    else:\n      1\n  name: name\nemit apps\n",
		"let apps =\n  if flag:\n    for name in names:\n      name: name\n  else:\n    []\nemit apps\n",
		"let apps =\n  -\n    if flag:\n      3\n    else:\n      1\n  - 5\n",
		"let apps =\n  match work.kind:\n    case \"Job\":\n      - x\n    case \"Other\":\n      - y\nemit each apps\n",
		"fn add(a: Int, b: Int = a) -> Int:\n  a + b\n",
		"fn labels(name: String) -> Map<String, String>:\n  let app = name\n  app: app\n  name: name\n",
		"fn build(a: String) -> Node<Any>:\n  node:\n    name: a\n",
		"fn build(a: String) -> Any:\n  let base =\n    foo: a\n  base with:\n    foo: replace(1)\n",
		"fn build(a: String) -> Any:\n  let base =\n    foo: a\n  if flag:\n    base with:\n      foo: replace(1)\n  else:\n    base\n",
		"let l =\n  - ...xs\n  - ...[]\n  - 3\nemit each l\n",
		"let labels =\n  [names[0]]: 1\n  app: 2\nemit labels?[name]?.network.port??80\n",
		"let clean = base without:\n  - .metadata.annotations[\"example.org/obsolete\"]\n  - .[\"a.b\"]\n",
		"emit output\nvalidate descendants by type List<Int> using ok\nvalidate value output using ok\nvalidate descendants by schema types.Item minMatches 0 using r.ok\nvalidate descendants where fn(x) => x.using == x.minMatches using yes\nvalidate descendants where mod.pred using r\n",
		"rule ok(x: Int):\n  require message \"bad\"\n    if x > 5:\n      true\n    else:\n      false\n  require true\nemit 1\n",
		"let apps =\n  - spec:\n      ports: ports\n    name: name\n",
		"let apps =\n  - spec:\n      ports: ports\n",
	}
	for _, src := range cases {
		t.Run(strings.Split(src, "\n")[0], func(t *testing.T) {
			if _, err := ParseAST(src); err != nil {
				t.Fatalf("%s: %v", src, err)
			}
			out, err := FormatSource(src)
			if err != nil {
				t.Fatalf("%s: %v", src, err)
			}
			again, err := FormatSource(out)
			if err != nil || out != again {
				t.Fatalf("not idempotent %q => %q (%v)", out, again, err)
			}
		})
	}
}

func TestRejectInvalidSyntax(t *testing.T) {
	for _, src := range []string{"fn f(x: Int) String = x", "fn f(x: Int) -> = x", "fn f(x: Int) -> Int: ignored\n  x", "fn f(x: Int):\n  x", "fn f(x: Int = 1, y: Int) -> Int:\n  y", "fn f(x: Int) -> Int:\n  x\n  x", "let x = if true:\n  1\nelse:\n  2", "let x = for i in a:\n  i", "emit ref()", "emit ref(a,b,c)", "emit ref(node = a)", "emit replace(3)", "let x =\n  key(name): 1", "let x =\n  app: 1\n  [\"app\"]: 2", "emit {[x]: 1, a: 2, \"a\": 3}", "let x = a without:\n  - .b[c]", "emit x\nvalidate x using r", "emit x\nvalidate each descendants(output, X) using r", "let x =\n  match a:\n    case \"a\":\n      1\n    case \"\\x61\":\n      2"} {
		if _, err := ParseAST(src + "\n"); err == nil {
			t.Errorf("accepted: %s", src)
		}
	}
	src := "emit ref(\n  a,\n  b,\n  typo,\n)"
	_, err := ParseAST(src)
	d, ok := errors.AsType[SyntaxDiagnosticError](err)
	if !ok || src[d.Span.Start:d.Span.End] != "typo" {
		t.Errorf("bad arity position: %+v", d)
	}
}

func TestCanonicalFormat(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input, want string
	}{
		{"let f=fn(x,)=>x+  1\nemit f(1,)", "let f = fn(x) => x + 1\nemit f(1)\n"},
		{"let f = fn(x) => (x + 1)\r\nemit f(\r\n  1,\r\n)\r\n\r\n", "let f = fn(x) => x + 1\nemit f(1)\n"},
		{"let x= -2- -1\nemit x* (2+1)", "let x = -2 - -1\nemit x * (2 + 1)\n"},
		{"let value : List<Int> = [1,-2,3]\nemit value[0]<value[1]", "let value: List<Int> =\n  - 1\n  - -2\n  - 3\nemit value[0] < value[1]\n"},
		{"type App={spec?:{ports:List<Int>}}\nlet x=([{spec:{ports:[1,...xs]}}])", "type App =\n  spec?:\n    ports: List<Int>\nlet x =\n  - spec:\n      ports:\n        - 1\n        - ...xs\n"},
		{"let x = app[\"key\"]?.spec?[\"name.x\"]??nil", "let x = app.key?.spec?[\"name.x\"] ?? nil\n"},
		{"emit f(\n  1, 2,\n)", "emit f(1, 2)\n"},
		{"emit f(\n   # first\n   \"#,=\", # last\n) # end", "emit f(\n  # first\n  \"#,=\", # last\n) # end\n"},
		{"let app= # header\n   # leading\n   5", "let app = # header\n  # leading\n  5\n"},
		{"let x=foo(\n  \"\"\"\n  prefix, # value\n  \"\"\",\n) # good", "let x = foo(\n  \"\"\"\n  prefix, # value\n  \"\"\",\n) # good\n"},
		{"emit using\nvalidate value using + 2 using using", "emit using\nvalidate value using + 2 using using\n"},
		{"emit x\nvalidate descendants by type List<Int> minMatches 1 using ok", "emit x\nvalidate descendants by type List<Int> using ok\n"},
	} {
		t.Run(tc.input, func(t *testing.T) {
			t.Parallel()
			checkCanonical(t, tc.input, tc.want)
		})
	}
}

func checkCanonical(t *testing.T, input, want string) {
	t.Helper()
	first, err := FormatSource(input)
	if err != nil || first != want {
		t.Fatalf("FormatSource(%q) = %q, %v; want %q", input, first, err, want)
	}
	second, err := FormatSource(first)
	if err != nil || second != first {
		t.Fatalf("not stable: %q => %q, %v", first, second, err)
	}
	before, err := ParseAST(input)
	if err != nil {
		t.Fatal(err)
	}
	after, err := ParseAST(first)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(normalizeModuleAST(before), normalizeModuleAST(after)) {
		t.Fatalf("AST changed: %q => %q", input, first)
	}
}

func TestCallWidthCountsUnicodeCodePoints(t *testing.T) {
	t.Parallel()
	for _, width := range []int{99, 100, 101} {
		payload := strings.Repeat("あ", width-len(`emit f("")`))
		input := "emit f(\"" + payload + "\")"
		want := input + "\n"
		if width > 100 {
			want = "emit f(\n  \"" + payload + "\",\n)\n"
		}
		checkCanonical(t, input, want)
	}
	arg := "\"" + strings.Repeat("x", 100) + "\""
	checkCanonical(t, "emit outer(inner("+arg+"),1)", "emit outer(\n  inner(\n    "+arg+",\n  ),\n  1,\n)\n")
	checkCanonical(t, "rule valid(x: Any):\n  require ok("+arg+") message \"bad\"", "rule valid(x: Any):\n  require ok(\n    "+arg+",\n  ) message \"bad\"\n")
}

func TestSyntaxDiagnosticPointsAtInvalidToken(t *testing.T) {
	for _, tc := range []struct{ input, token string }{
		{"fn f(x: Int) String = x", "String"},
		{"fn f(x: Int) -> = x", "="},
		{"fn f(x: Int) -> Int: ignored\n  x", "ignored"},
		{"fn f(x: Int) -> {x: Int} = node:\n  x: x", "="},
		{"emit ref()", ")"},
		{"emit ref(a, b, c, d)", "c"},
		{"emit ref(a, b, nested(c))", "nested(c)"},
	} {
		_, err := ParseAST(tc.input)
		d, ok := errors.AsType[SyntaxDiagnosticError](err)
		if !ok || tc.input[d.Span.Start:d.Span.End] != tc.token {
			t.Errorf("%q: expected %q, got %#v", tc.input, tc.token, d)
		}
		if _, err := FormatSource(tc.input); err == nil {
			t.Errorf("formatter accepted %q", tc.input)
		}
	}
}

func TestFormatRetainsCommentsInsideExpressions(t *testing.T) {
	t.Parallel()
	const source = `emit outer(
  {
    name: "web", # belongs to name
    ports: [
      80, # HTTP
      # encrypted
      443,
    ],
  },
) == lookup(
  key, # belongs to key
).value # result
`
	checkCanonical(t, source, source)
	const nested = `let selected = each(
  values,
  fn(x) => not test(
    x, # keep on argument
    true,
  ),
)
`
	checkCanonical(t, nested, nested)
}

func TestReservedReplacementBindings(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"let replace = fn(x) => x",
		"param replace: String",
		"import \"std:string\" as replace",
		"fn replace(x: Int) -> Int:\n  x",
		"fn f(replace: Int) -> Int:\n  1",
		"fn f() -> Int:\n  let replace = 0\n  1",
		"rule replace(x: Int):\n  require true",
		"rule ok(replace: Int):\n  require true",
		"let f = fn(replace) => 1",
		"let items =\n  for replace in values:\n    1",
	} {
		_, err := ParseAST(source + "\n")
		d, ok := SyntaxDiagnosticFromError(err)
		if !ok || source[d.Span.Start:d.Span.End] != "replace" {
			t.Errorf("%q: expected a diagnostic on the reserved name, got %v", source, err)
		}
	}
	checkCanonical(t, "let obj =\n  replace: 1\nemit obj.replace\n", "let obj =\n  replace: 1\nemit obj.replace\n")
}

func TestDescendantsMinimumDiagnostic(t *testing.T) {
	t.Parallel()
	for _, count := range []string{"-1", "100001", "1.5", "abc"} {
		source := "emit x\nvalidate descendants by type List<X> minMatches " + count + " using ok\n"
		_, err := ParseAST(source)
		d, ok := SyntaxDiagnosticFromError(err)
		if !ok || source[d.Span.Start:d.Span.End] != count || !strings.Contains(err.Error(), "minMatches") {
			t.Errorf("expected diagnostic on %q, got %v", count, err)
		}
	}
}

func TestCallLayoutInOperandsAndSelectors(t *testing.T) {
	t.Parallel()
	arg := "\"" + strings.Repeat("界", 90) + "\""
	for _, expr := range []struct{ prefix, suffix string }{
		{"emit ", " == true"},
		{"emit x == ", ""},
		{"emit ", "?.name"},
		{"let isValid = fn(x) => ", ""},
	} {
		checkCanonical(t, expr.prefix+"f("+arg+")"+expr.suffix+"\n", expr.prefix+"f(\n  "+arg+",\n)"+expr.suffix+"\n")
	}
	checkCanonical(t, "emit foo(\n  # no arguments\n)\n", "emit foo(\n  # no arguments\n)\n")
}

func TestReferenceSelectorSpans(t *testing.T) {
	t.Parallel()
	const input = "emit cfg[\"network\"].http[\"p\\x6frt\"]\n"
	module, err := ParseAST(input)
	if err != nil {
		t.Fatal(err)
	}
	ref, ok := module.Nodes[0].(*EmitStatement).Expression.(*ReferenceExpr)
	if !ok || ref.Name != "cfg.network.http.port" || len(ref.FieldSpans) != 3 {
		t.Fatalf("reference: %+v", ref)
	}
	for i, want := range []string{`"network"`, "http", `"p\x6frt"`} {
		span := ref.FieldSpans[i]
		if got := input[span.Start:span.End]; got != want {
			t.Errorf("selector %d = %q, want %q", i, got, want)
		}
	}
	checkCanonical(t, input, "emit cfg.network.http.port\n")
}

func TestFormatReplacementComments(t *testing.T) {
	t.Parallel()
	const source = `let updated = cfg with:
  field: replace(
    # keep
    "value", # quoted
  ) # operation
emit updated
`
	checkCanonical(t, source, source)
}
