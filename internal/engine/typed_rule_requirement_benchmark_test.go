package engine

import "testing"

func benchmarkTypedRule() RuntimeValue {
	expression := typedExpression{kind: typedExpressionBool, bool: true}
	for range 64 {
		previous := expression
		expression = typedExpression{
			kind: typedExpressionBinary, operator: typedOperatorAnd,
			left: &previous, right: &typedExpression{kind: typedExpressionBool, bool: true},
		}
	}

	return RuntimeValue{
		Value: runtimeValueData{Kind: Rule},
		Rule: &RuntimeRule{
			Name: "benchmark",
			Requirements: []typedRuleRequirement{{
				Expression: newTypedExpressionRef(expression), Source: "expression", SourcePath: "benchmark.mcl", Line: 1,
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
