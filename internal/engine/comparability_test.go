package engine

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestEqualityRejectsIncomparableValues(t *testing.T) {
	t.Parallel()
	prelude := "import \"std:list\" as lists\nfn identity(value: Int) -> Int = value\n"
	for name, body := range map[string]string{
		"function equality":   "emit identity == identity\n",
		"function inequality": "emit identity != identity\n",
		"list with function":  "emit [identity] == [identity]\n",
		"map with function":   "emit {\"f\": identity} == {\"f\": identity}\n",
		"in":                  "emit identity in [identity]\n",
		"contains":            "emit lists.contains([identity], identity)\n",
		"union":               "emit lists.union([identity], [identity])\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(prelude + body)}})
			if err == nil || !strings.Contains(err.Error(), "cannot be compared") {
				t.Fatalf("Evaluate() error = %v, want comparability error", err)
			}
		})
	}
}

func TestEqualityKeepsComparableValues(t *testing.T) {
	t.Parallel()
	source := `let holder = node:
  f: 1
emit holder
emit {"nodes": holder == holder, "mixed": 1 == "1", "lists": [1, {"a": null}] == [1, {"a": null}]}
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle
	out, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"nodes: true", "mixed: false", "lists: true"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}
