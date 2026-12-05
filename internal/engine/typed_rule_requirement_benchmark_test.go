package engine

import "testing"

func benchmarkTypedRule() RuntimeValue {
	unit := &typedUnit{}
	id := unit.addNode(typedNode{kind: typedExpressionBool, bool: true})
	for range 64 {
		rightID := unit.addNode(typedNode{kind: typedExpressionBool, bool: true})
		id = unit.addNode(typedNode{
			kind: typedExpressionBinary, operator: typedOperatorAnd,
			left: childRef(id), right: childRef(rightID),
		})
	}

	return RuntimeValue{
		Value: runtimeValueData{Kind: Rule},
		Rule: &RuntimeRule{
			Name: "benchmark",
			Requirements: []typedRuleRequirement{{
				Expression: typedExpressionRef{Unit: unit, ID: id}, Source: "expression", SourcePath: "benchmark.mcl", Line: 1,
			}},
		},
	}
}

func BenchmarkCloneArenaBackedRuleRequirement(b *testing.B) {
	rule := benchmarkTypedRule()
	b.ReportAllocs()
	for b.Loop() {
		_ = cloneRuntimeValueGraph(rule, nil)
	}
}
