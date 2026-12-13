package engine

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestArgumentBindingContract(t *testing.T) {
	t.Parallel()
	p := []FunctionTypeParameter{{Name: "a"}, {Name: "b", Optional: true}, {Name: "c", Optional: true}}
	for _, tc := range []struct {
		names   []string
		slots   []int
		failure string
	}{
		{[]string{""}, []int{0}, ""}, {[]string{"", "b", "c"}, []int{0, 1, 2}, ""}, {[]string{"", "c"}, []int{0, 2}, ""},
		{[]string{"a"}, nil, "positionally"}, {[]string{"", ""}, nil, "default"}, {[]string{"", "c", "b"}, nil, "declaration order"},
		{[]string{"", "a"}, nil, "more than once"}, {[]string{"", "d"}, nil, "unknown"}, {nil, nil, "missing required"},
	} {
		got, err := bindArguments(p, len(tc.names), tc.names)
		_, _, runtimeErr := functionCallRuntimeArguments(p, make([]RuntimeValue, len(tc.names)), tc.names)
		if tc.failure != "" {
			if err == nil || runtimeErr == nil || !strings.Contains(err.Error(), tc.failure) || err.Error() != runtimeErr.Error() {
				t.Errorf("%v: static %v runtime %v, want %s", tc.names, err, runtimeErr, tc.failure)
			}
		} else if err != nil || runtimeErr != nil || !slices.Equal(got, tc.slots) {
			t.Errorf("%v: slots %v error %v %v", tc.names, got, err, runtimeErr)
		}
	}
}

func TestBindingFailureSpans(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ call, span, message string }{
		{`len(typo="foo")`, "typo", "unknown argument"}, {`len("foo", value="bar")`, "value", "more than once"},
		{`len()`, "len()", "missing required"}, {`len("foo", "bar")`, `"bar"`, "too many"},
		{`id(typo="foo")`, "typo", "unknown argument"}, {`id(value="foo")`, "value", "positionally"},
	} {
		source := "fn id(value: String) -> String:\n  value\nemit " + test.call + "\n"
		_, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: &source}})
		d, ok := SourceDiagnosticFromError(err)
		if !ok || d.Code != "MCL-TYPE" || !strings.Contains(d.Message, test.message) || source[d.Span.Start:d.Span.End] != test.span || d.Path == "" {
			t.Errorf("%s: %+v err %v", test.call, d, err)
		}
	}
}

func TestNamedDefaultsUseEarlierBindings(t *testing.T) {
	t.Parallel()
	source := `fn join(a: String, b: String = a, c: String = b) -> String:
  a + b + c
let f = join
emit f("A", b = "B", c = "C")
emit join("A", c = "C")
`
	result, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: &source}})
	if err != nil {
		t.Fatal(err)
	}
	if a := result.Bundle.Artifacts; len(a) != 2 || a[0].Value.Text != "ABC" || a[1].Value.Text != "AAC" {
		t.Fatalf("unexpected defaults: %#v", a)
	}
}

func TestExplicitNullAndSuppliedDefaults(t *testing.T) {
	t.Parallel()
	source := `fn safe(n: Int = safe()) -> Int:
  n
fn nullable(value: String | Null = "fallback") -> String | Null:
  value
emit safe(n = 7)
emit nullable(value = null)
emit nullable()
`
	result, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: &source}})
	if err != nil {
		t.Fatal(err)
	}
	if a := result.Bundle.Artifacts; len(a) != 3 || a[0].Value.Text != "7" || a[1].Value.Kind != Null || a[2].Value.Text != "fallback" {
		t.Fatalf("explicit arguments: %+v", a)
	}
}

func TestRuntimeBindingPreservesDeferredArgumentSpan(t *testing.T) {
	t.Parallel()
	for _, callee := range []RuntimeValue{
		{Value: runtimeValueData{Kind: Function, Text: fnLen}},
		{Value: runtimeValueData{Kind: Function}, Lambda: &typedLambda{Parameters: []string{"value"}}},
	} {
		continuation := &runtimeCallContinuation{
			Callee: callee, Arguments: []RuntimeValue{{Value: runtimeValueData{Kind: String, Text: "not-a-diagnostic"}}}, Names: []string{"typo"},
			SourcePath: "caller.mcl", Span: SourceSpan{Start: 5, End: 40}, ArgSpans: []SourceSpan{{Start: 9, End: 13}},
		}
		_, err := resolveRuntimeCallContinuation(continuation, &EvaluationState{}, func(*RuntimeValue) error { return nil })
		d, ok := SourceDiagnosticFromError(err)
		if !ok || d.Span != continuation.ArgSpans[0] || d.Path != continuation.SourcePath || d.Code != "MCL-TYPE" || !strings.Contains(d.Message, "unknown argument") || strings.Contains(d.Message, "not-a-diagnostic") {
			t.Fatalf("deferred call returned %+v / %v", d, err)
		}
	}
}

func TestImportedCallBindingAndOptionalContract(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "helpers.mcl"), []byte("export fn withDefault(a: String, b: String = a) -> String:\n  a + b\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const prefix = "import \"./helpers.mcl\" as helpers\nlet f = helpers.withDefault\n"
	for _, tc := range []struct{ expr, want string }{
		{`emit f("A")`, "AA"},
		{`emit helpers.withDefault("A", b = "B")`, "AB"},
		{`emit f("A", typo = "B")`, "typo"},
		{`emit helpers.withDefault("A", typo = "B")`, "typo"},
		{"let g: Function<String, String, String> = f\nemit g(\"A\", \"B\")", "reject"},
	} {
		source := prefix + tc.expr + "\n"
		out, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl"), Source: &source}})
		switch tc.want {
		case "typo":
			d, ok := SourceDiagnosticFromError(err)
			if !ok || d.Code != "MCL-TYPE" || source[d.Span.Start:d.Span.End] != "typo" || !strings.Contains(d.Message, "unknown argument") {
				t.Errorf("%s: %+v %v", tc.expr, d, err)
			}
		case "reject":
			if err == nil {
				t.Error("function type assignment erased named defaults")
			}
		default:
			if err != nil || len(out.Bundle.Artifacts) != 1 || out.Bundle.Artifacts[0].Value.Text != tc.want {
				t.Errorf("%s: %+v %v", tc.expr, out.Bundle.Artifacts, err)
			}
		}
	}
}

func TestFunctionUnionAgreesOnSlots(t *testing.T) {
	t.Parallel()
	m, err := ParseAST(`emit apply("a", c = "C")`)
	if err != nil {
		t.Fatal(err)
	}
	call := m.Nodes[0].(*EmitStatement).Expression
	str := ResolvedType{Name: typeString}
	signature := func(second, third string) ResolvedType {
		return ResolvedType{Name: typeFunction, Parameters: []FunctionTypeParameter{{Name: "a", Type: str}, {Name: second, Type: str, Optional: true}, {Name: third, Type: str, Optional: true}}, ReturnType: &str}
	}
	for _, tc := range []struct {
		other   ResolvedType
		wantErr bool
	}{{signature("d", "c"), false}, {signature("c", "d"), true}} {
		bindings := map[string]TypeAnalysis{"apply": {Type: ResolvedType{Options: []ResolvedType{signature("b", "c"), tc.other}}}}
		_, known, err := inferStaticExprCall(call, bindings, nil)
		if tc.wantErr {
			if err == nil || !strings.Contains(err.Error(), "different parameter slots") {
				t.Errorf("disagreeing slots: %v", err)
			}
		} else if !known || err != nil {
			t.Errorf("equivalent slots: known=%v, err=%v", known, err)
		}
	}
}
