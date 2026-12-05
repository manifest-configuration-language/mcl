package engine

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestNodeCollectionsSupportReadOnlyOperations(t *testing.T) {
	t.Parallel()
	source := `import "std:list" as lists
let xs = node:
  - 1
  - 2
let m = node:
  a: 1
let first = node:
  name: "a"
let second = node:
  name: "a"
let nodes =
  - first
emit first
emit second
emit {
  "len": len(xs),
  "in": 2 in xs,
  "contains": lists.contains(xs, 2),
  "mapped": lists.map(xs, fn(v) => v + 1),
  "filtered": lists.filter(xs, fn(v) => v > 1),
  "key": "a" in m,
  "mapLen": len(m),
  "identityHit": first in nodes,
  "identityMiss": second in nodes,
  "sameNode": first == first,
  "equalContentDifferentNode": first == second,
}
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
	for _, want := range []string{
		"len: 2", "in: true", "contains: true", "key: true", "mapLen: 1",
		"identityHit: true", "identityMiss: false", "sameNode: true", "equalContentDifferentNode: false",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}
