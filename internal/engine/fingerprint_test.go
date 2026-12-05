package engine

import "testing"

func TestEqualRuntimeValuesShareMergeKeyFingerprints(t *testing.T) {
	t.Parallel()
	item := func(text string) RuntimeValue {
		return RuntimeValue{Value: runtimeValueData{Kind: String, Text: text}}
	}
	list := RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{item("a")}}
	bundle := RuntimeValue{Value: runtimeValueData{Kind: AdapterBundle}, List: []RuntimeValue{item("a")}}
	nestedList := RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{{Key: "k", Value: list}}}
	nestedBundle := RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{{Key: "k", Value: bundle}}}
	for name, pair := range map[string][2]RuntimeValue{
		"list":   {list, bundle},
		"nested": {nestedList, nestedBundle},
	} {
		if !equalRuntimeValues(pair[0], pair[1]) {
			t.Fatalf("%s: values are not equal", name)
		}
		left, leftOK := runtimeMergeKeyFingerprint(pair[0])
		right, rightOK := runtimeMergeKeyFingerprint(pair[1])
		if !leftOK || !rightOK || left != right {
			t.Errorf("%s: fingerprints = %q (%v), %q (%v)", name, left, leftOK, right, rightOK)
		}
	}
}
