package engine

import (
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
