package engine

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestDeferredCollectionComparisons(t *testing.T) {
	t.Parallel()
	source := `let target = node:
  count: 2
  items:
    - 1
    - 2
let actualMap =
  count: ref(target).count
let expectedMap =
  count: 2
let actualList =
  - ref(target).count
  - 3
let expectedList =
  - 2
  - 3
let actualMapOfList =
  items: ref(target).items
let expectedMapOfList =
  items:
    - 1
    - 2
emit target
emit {"eqMap": actualMap == expectedMap}
emit {"neqMap": actualMap != expectedMap}
emit {"eqList": actualList == expectedList}
emit {"inList": expectedMap in [actualMap]}
emit {"nested": actualMapOfList == expectedMapOfList}
emit {"different": actualMap == {"count": 3}}
emit {"nodeIdentity": ref(target) == ref(target)}
emit {"coalesce": actualMap ?? {"count": 9}}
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
		"eqMap: true", "neqMap: false", "eqList: true", "inList: true",
		"nested: true", "different: false", "nodeIdentity: true",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}
