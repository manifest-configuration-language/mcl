package syntax

import "testing"

func TestSuggestSyntaxFix(t *testing.T) {
	for _, tt := range []struct{ source, want string }{
		{"let a =\n  key(label(\")\")): 4 # keep\n", "let a =\n  [label(\")\")]: 4 # keep\n"},
		{"let a = {key(q.name): 1}\n", "let a = {[q.name]: 1}\n"},
		{"emit x\nvalidate x using r # keep\n", "emit x\nvalidate value x using r # keep\n"},
		{"emit x\nvalidate each descendants(output, List<mod.Name>) using mod.r\n", "emit x\nvalidate descendants by type List<mod.Name> using mod.r\n"},
		{"emit x\nvalidate each descendants(output, where = fn(x) => true) using r\n", ""},
		{"fn id(x: Int) -> Int = x # result\nemit id(1)\n", "fn id(x: Int) -> Int:\n  x # result\nemit id(1)\n"},
		{"export fn id(x: Int) -> Int = # result\n  x\n", "export fn id(x: Int) -> Int: # result\n  x\n"},
		{"fn id(x: Int) -> Int =\r\n  x\r\n", "fn id(x: Int) -> Int:\r\n  x\r\n"},
		{"fn id(x: Int) = x\n", ""},
		{"fn id(x: Int) -> = x\n", ""},
		{"let names = for x in xs:\n  name: x\nemit names\n", "let names =\n  for x in xs:\n    name: x\nemit names\n"},
		{"let app =\n  replicas: if enabled:\n    2\n  else:\n    0\n  port: 80\n", "let app =\n  replicas:\n    if enabled:\n      2\n    else:\n      0\n  port: 80\n"},
	} {
		_, err := ParseAST(tt.source)
		d, ok := SyntaxDiagnosticFromError(err)
		if !ok {
			t.Errorf("%q: %v", tt.source, err)
			continue
		}
		span, edit, ok := SuggestSyntaxFix(tt.source, d.Span)
		if !ok && tt.want == "" {
			continue
		}
		if !ok || tt.source[:span.Start]+edit+tt.source[span.End:] != tt.want {
			t.Errorf("%q, %v: returned %v, %q, %v; want %q", tt.source, d, span, edit, ok, tt.want)
		}
	}
}
