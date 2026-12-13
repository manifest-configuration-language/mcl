package engine

import (
	"errors"
	"fmt"
	"slices"

	"github.com/manifest-configuration-language/mcl/internal/syntax"
)

type argumentBindingError struct {
	index   int
	message string
}

func (e argumentBindingError) Error() string { return e.message }

// bindArguments maps expressions in evaluation order to declaration slots. A
// missing slot is different from a supplied null; defaults run in the callee.
func bindArguments(parameters []FunctionTypeParameter, count int, names []string) ([]int, error) {
	if len(names) != 0 && len(names) != count {
		return nil, errors.New("inconsistent call argument metadata")
	}
	indices := make([]int, count)
	next := 0
	for i := range count {
		var name string
		if len(names) > 0 {
			name = names[i]
		}
		if name == "" {
			if next >= len(parameters) {
				return nil, argumentBindingError{i, fmt.Sprintf("too many positional arguments: expected at most %d", len(parameters))}
			}
			if parameters[next].Optional {
				return nil, argumentBindingError{i, fmt.Sprintf("argument %q has a default and must be supplied by name", parameters[next].Name)}
			}
			indices[i] = next
			next++
			continue
		}
		slot := slices.IndexFunc(parameters, func(p FunctionTypeParameter) bool { return p.Name == name })
		switch {
		case slot < 0:
			return nil, argumentBindingError{i, fmt.Sprintf("unknown argument %q", name)}
		case slot < next && slices.Contains(indices[:i], slot):
			return nil, argumentBindingError{i, fmt.Sprintf("argument %q was provided more than once", name)}
		case !parameters[slot].Optional:
			return nil, argumentBindingError{i, fmt.Sprintf("required argument %q must be supplied positionally", name)}
		case slot < next:
			return nil, argumentBindingError{i, fmt.Sprintf("named argument %q must follow declaration order", name)}
		case next < len(parameters) && !parameters[next].Optional:
			return nil, argumentBindingError{-1, fmt.Sprintf("missing required argument %q", parameters[next].Name)}
		}
		indices[i] = slot
		next = slot + 1
	}
	if next < len(parameters) && !parameters[next].Optional {
		return nil, argumentBindingError{-1, fmt.Sprintf("missing required argument %q", parameters[next].Name)}
	}
	return indices, nil
}

func bindCall(parameters []FunctionTypeParameter, call *CallExpr) ([]int, error) {
	indices, err := bindArguments(parameters, len(call.Arguments), call.ArgumentNames)
	if err == nil {
		return indices, nil
	}
	return nil, bindingDiagnostic("", call.ExprSpan(), argumentSpans(call), err)
}

// Store each offending source token, not its runtime value or the entire AST.
// Deferred calls can fail long after their caller's frame has gone away.
func argumentSpans(call *CallExpr) []SourceSpan {
	spans := make([]SourceSpan, len(call.Arguments))
	for i, arg := range call.Arguments {
		spans[i] = arg.ExprSpan()
		if i < len(call.ArgumentNameSpans) && call.ArgumentNameSpans[i].End > call.ArgumentNameSpans[i].Start {
			spans[i] = call.ArgumentNameSpans[i]
		}
	}
	return spans
}

func bindingDiagnostic(path string, span SourceSpan, spans []SourceSpan, err error) error {
	failure, ok := errors.AsType[argumentBindingError](err)
	if !ok {
		return err
	}
	if _, located := SourceDiagnosticFromError(err); located {
		return err
	}
	if failure.index >= 0 && failure.index < len(spans) {
		span = spans[failure.index]
	}
	return sourceDiagnostic(path, span, typeDiagnostic(err))
}

func orderArguments[T any](args []T, indices []int, size int) []T {
	ordered := make([]T, size)
	for i, slot := range indices {
		ordered[slot] = args[i]
	}
	return ordered
}

func staticExprFunctionCallArguments(parameters []FunctionTypeParameter, arguments []Expr, names []string) ([]Expr, bool) {
	indices, err := bindArguments(parameters, len(arguments), names)
	if err != nil {
		return nil, false
	}
	return orderArguments(arguments, indices, len(parameters)), true
}

func functionCallRuntimeArguments(parameters []FunctionTypeParameter, args []RuntimeValue, names []string) ([]RuntimeValue, []bool, error) {
	indices, err := bindArguments(parameters, len(args), names)
	if err != nil {
		return nil, nil, typeDiagnostic(err)
	}
	assigned := make([]bool, len(parameters))
	for _, slot := range indices {
		assigned[slot] = true
	}
	return orderArguments(args, indices, len(parameters)), assigned, nil
}

// ValidCallArguments checks an editor candidate against the same signature rules as evaluation.
func ValidCallArguments(parameters []syntax.RuleParameter, names []string) bool {
	signature := make([]FunctionTypeParameter, len(parameters))
	for i, p := range parameters {
		signature[i] = FunctionTypeParameter{Name: p.Name, Optional: p.Default != nil}
	}
	_, err := bindArguments(signature, len(names), names)
	return err == nil
}
