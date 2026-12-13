package engine

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestUnionBinarySameBindingAcceptedAndIndependentRejected(t *testing.T) {
	t.Parallel()

	t.Run("accepted same-binding union operations", func(t *testing.T) {
		t.Parallel()

		source := `type Num = Int | Decimal

fn double(x: Int | Decimal) -> Int | Decimal:
  x + x
fn doubleAlias(x: Num) -> Num:
  x + x
fn subtractSelf(x: Int | Decimal) -> Int | Decimal:
  x - x
fn multiplySelf(x: Int | Decimal) -> Int | Decimal:
  x * x
fn compareSelf(x: Int | Decimal) -> Bool:
  x < x
fn doubleField(r: { value: Int | Decimal }) -> Int | Decimal:
  r.value + r.value
fn addSameIntOrString(x: Int | String) -> Int | String:
  x + x
fn compareSameIntOrString(x: Int | String) -> Bool:
  x <= x
fn equalIndependent(x: Int | Decimal, y: Int | Decimal) -> Bool:
  x == y

let a: Int | Decimal = 2
let b: Int | Decimal = 1.5
let rec: { value: Int | Decimal } = { value: 3 }
emit {
  doubleInt: double(2),
  doubleDec: double(1.5),
  alias: doubleAlias(a),
  sub: subtractSelf(b),
  mul: multiplySelf(2),
  cmp: compareSelf(a),
  field: doubleField(rec),
  strOrInt: addSameIntOrString("hi"),
  cmpStr: compareSameIntOrString("a"),
  eq: equalIndependent(a, b),
}
`
		evaluated, err := Evaluate(t.Context(), EvaluationRequest{
			Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)},
		})
		if err != nil {
			t.Fatalf("Evaluate() error = %v", err)
		}
		rendered, err := Render(evaluated.Bundle)
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		for _, want := range []string{
			"doubleInt: 4",
			"doubleDec: !!float 3",
			"alias: 4",
			"sub: !!float 0",
			"mul: 4",
			"cmp: false",
			"field: 6",
			`strOrInt: "hihi"`,
			"cmpStr: true",
			"eq: false",
		} {
			if !strings.Contains(string(rendered), want) {
				t.Errorf("rendered output missing %q:\n%s", want, rendered)
			}
		}
	})

	for _, testCase := range []struct {
		name    string
		source  string
		wantErr string
	}{
		{
			name: "independent Int|Decimal addition",
			source: `fn add(x: Int | Decimal, y: Int | Decimal) -> Int | Decimal:
  x + y
emit add(1, 2.0)
`,
			wantErr: "operator + expects two numeric operands of the same type",
		},
		{
			name: "independent aliased union subtraction",
			source: `type Num = Int | Decimal
fn sub(x: Num, y: Num) -> Num:
  x - y
emit sub(1, 2.0)
`,
			wantErr: "operator - expects operands of the same numeric type",
		},
		{
			name: "independent union ordered comparison",
			source: `fn cmp(x: Int | Decimal, y: Int | Decimal) -> Bool:
  x < y
emit cmp(1, 2)
`,
			wantErr: "cannot compare Int with Decimal",
		},
		{
			name: "syntactically identical call expressions do not correlate",
			source: `let initNum: Int | Decimal = 1
fn getNum() -> Int | Decimal:
  initNum
emit getNum() + getNum()
`,
			wantErr: "operator + expects two numeric operands of the same type",
		},
		{
			name: "syntactically identical index expressions do not correlate",
			source: `let xs: List<Int | Decimal> = [1, 2.5]
emit xs[0] + xs[0]
`,
			wantErr: "operator + expects two numeric operands of the same type",
		},
		{
			name: "same binding with incompatible union member",
			source: `fn bad(x: Int | Bool) -> Int | Bool:
  x + x
emit bad(1)
`,
			wantErr: "operator + expects two numeric operands of the same type",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := Evaluate(t.Context(), EvaluationRequest{
				Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(testCase.source)},
			})
			if err == nil || !strings.Contains(err.Error(), testCase.wantErr) {
				t.Fatalf("Evaluate() error = %v, want substring %q", err, testCase.wantErr)
			}
		})
	}
}

func TestCoalesceTypeCheckingAndShortCircuit(t *testing.T) {
	t.Parallel()

	t.Run("short-circuits and infers non-null LHS | RHS", func(t *testing.T) {
		t.Parallel()

		source := `type MaybeNum = Int | Null

let nonNull: Int = 1 ?? "fallback"
let onlyNull: String = null ?? "fallback"
let maybeOne: MaybeNum = 2
let maybeNull: MaybeNum = null
let unionVal1: Int | String = maybeOne ?? "fallback"
let unionVal2: Int | String = maybeNull ?? "fallback"
let unionNonNullSource: Int | String = 7
let unionNonNullResult: Int | String = unionNonNullSource ?? true
let shortCircuitList: List<Int> = [1]
let shortCircuitDiv: Int = 1 ?? (1 / 0)
let shortCircuitIndex: Int = 1 ?? shortCircuitList[99]

emit {
  nonNull: nonNull,
  onlyNull: onlyNull,
  unionVal1: unionVal1,
  unionVal2: unionVal2,
  unionNonNullResult: unionNonNullResult,
  shortCircuitDiv: shortCircuitDiv,
  shortCircuitIndex: shortCircuitIndex,
}
`
		evaluated, err := Evaluate(t.Context(), EvaluationRequest{
			Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)},
		})
		if err != nil {
			t.Fatalf("Evaluate() error = %v", err)
		}
		rendered, err := Render(evaluated.Bundle)
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		for _, want := range []string{
			"nonNull: 1",
			`onlyNull: "fallback"`,
			"unionVal1: 2",
			`unionVal2: "fallback"`,
			"unionNonNullResult: 7",
			"shortCircuitDiv: 1",
			"shortCircuitIndex: 1",
		} {
			if !strings.Contains(string(rendered), want) {
				t.Errorf("rendered output missing %q:\n%s", want, rendered)
			}
		}
	})

	t.Run("unreachable RHS is still typechecked individually", func(t *testing.T) {
		t.Parallel()

		_, err := Evaluate(t.Context(), EvaluationRequest{
			Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(`emit 1 ?? (1 + "bad")`)},
		})
		if err == nil || !strings.Contains(err.Error(), "operator +") {
			t.Fatalf("Evaluate() error = %v, want type error on RHS", err)
		}
	})

	t.Run("membership operator checks types consistently", func(t *testing.T) {
		t.Parallel()

		source := `emit {
  inList: 2 in [1, 2, 3],
  inMap: "a" in {a: 1, b: 2},
}
`
		evaluated, err := Evaluate(t.Context(), EvaluationRequest{
			Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)},
		})
		if err != nil {
			t.Fatalf("Evaluate() error = %v", err)
		}
		rendered, err := Render(evaluated.Bundle)
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		for _, want := range []string{"inList: true", "inMap: true"} {
			if !strings.Contains(string(rendered), want) {
				t.Errorf("rendered output missing %q:\n%s", want, rendered)
			}
		}

		for _, bad := range []string{
			`emit "x" in [1, 2]`,
			`emit 1 in {a: 1}`,
		} {
			if _, err := Evaluate(t.Context(), EvaluationRequest{
				Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(bad)},
			}); err == nil {
				t.Errorf("Evaluate(%q) succeeded, want type error", bad)
			}
		}
	})
}

func TestGenericLambdaBinarySpecializationParity(t *testing.T) {
	t.Parallel()

	t.Run("generic specialization preserves same-binding union correlation and coalesce", func(t *testing.T) {
		t.Parallel()

		source := `import "std:list" as lists

let double = fn(x) => x + x
let coalesce = fn(x, y) => x ?? y
let has = fn(item, container) => item in container

let intOrDecA: Int | Decimal = 2
let intOrDecB: Int | Decimal = 1.5
let unionItems: List<Int | Decimal> = [2, 1.5]
let maybeNum: Int | Null = null
let intItems: List<Int> = [10, 20]

let a: Int = coalesce(1, "fallback")
let b: String = coalesce(null, "fallback")
let c: Int | String = coalesce(maybeNum, "fallback")
let mappedInts: List<Int> = lists.map(intItems, fn(x) => x ?? "dead")
let mappedDoubled: List<Int | Decimal> = lists.map(unionItems, fn(x) => x + x)

emit {
  doubleA: double(intOrDecA),
  doubleB: double(intOrDecB),
  mappedDoubled: mappedDoubled,
  a: a,
  b: b,
  c: c,
  mappedInts: mappedInts,
  found: has("k", {k: 1}),
}
`
		evaluated, err := Evaluate(t.Context(), EvaluationRequest{
			Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)},
		})
		if err != nil {
			t.Fatalf("Evaluate() error = %v", err)
		}
		rendered, err := Render(evaluated.Bundle)
		if err != nil {
			t.Fatalf("Render() error = %v", err)
		}
		for _, want := range []string{
			"doubleA: 4",
			"doubleB: !!float 3",
			"a: 1",
			`b: "fallback"`,
			`c: "fallback"`,
			"found: true",
		} {
			if !strings.Contains(string(rendered), want) {
				t.Errorf("rendered output missing %q:\n%s", want, rendered)
			}
		}
	})

	for _, testCase := range []struct {
		name    string
		source  string
		wantErr string
	}{
		{
			name: "generic lambda rejects independent Int|Decimal arguments",
			source: `let add = fn(x, y) => x + y
let a: Int | Decimal = 1
let b: Int | Decimal = 2.0
emit add(a, b)
`,
			wantErr: "operator +",
		},
		{
			name: "generic lambda rejects invalid membership element type",
			source: `let has = fn(item, container) => item in container
emit has(1, ["a", "b"])
`,
			wantErr: "list membership expects String, got Int",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := Evaluate(t.Context(), EvaluationRequest{
				Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(testCase.source)},
			})
			if err == nil || !strings.Contains(err.Error(), testCase.wantErr) {
				t.Fatalf("Evaluate() error = %v, want substring %q", err, testCase.wantErr)
			}
		})
	}
}
