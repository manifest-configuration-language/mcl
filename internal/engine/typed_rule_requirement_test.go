package engine

import "testing"

func TestCloneRuleSharesRequirementArena(t *testing.T) {
	unit, id := newTypedUnit(typedExpression{
		kind:  typedExpressionBinary,
		left:  &typedExpression{kind: typedExpressionString, text: "value"},
		right: &typedExpression{kind: typedExpressionString, text: "expected"},
	})
	rule := RuntimeValue{
		Value: runtimeValueData{Kind: Rule},
		Rule: &RuntimeRule{
			Name: "matches",
			Requirements: []typedRuleRequirement{{
				Expression: typedExpressionRef{Unit: unit, ID: id},
				Source:     `value == "expected"`,
				SourcePath: "rules.mcl",
				Line:       2,
				Span:       SourceSpan{Start: 42, End: 64},
			}},
		},
	}

	cloned := cloneRuntimeValueGraph(rule, nil)
	requirement := cloned.Rule.Requirements[0]
	if requirement.Expression.Unit != unit || requirement.Expression.ID != id {
		t.Fatalf("cloned requirement ref = (%p, %d), want (%p, %d)", requirement.Expression.Unit, requirement.Expression.ID, unit, id)
	}
	if requirement.Source != `value == "expected"` || requirement.SourcePath != "rules.mcl" || requirement.Line != 2 || requirement.Span != (SourceSpan{Start: 42, End: 64}) {
		t.Fatalf("cloned requirement provenance = %#v, want source metadata unchanged", requirement)
	}
}
