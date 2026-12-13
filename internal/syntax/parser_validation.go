package syntax

import (
	"errors"
	"fmt"
	"strconv"
)

func tokenRange(tokens []sourceToken) SourceSpan {
	if len(tokens) == 0 {
		return SourceSpan{}
	}
	return SourceSpan{Start: tokens[0].span.Start, End: tokens[len(tokens)-1].span.End}
}

// headerWord recognizes a separate keyword, never a field name or a nested expression.
func (p *Parser) headerWord(tokens []sourceToken, word string) int {
	depth, found := 0, -1
	for i, t := range tokens {
		text := p.sourceTokenLexemeText(t)
		if depth == 0 && text == word && (i == 0 || tokens[i-1].span.End < t.span.Start) && i+1 < len(tokens) && t.span.End < tokens[i+1].span.Start {
			found = i
		}
		switch text {
		case "(", "[", "{":
			depth++
		case ")", "]", "}":
			depth--
		}
	}
	return found
}

func (p *Parser) validation(line sourceToken, tokens []sourceToken) (*ValidateStatement, error) {
	bad := errors.New("expected validate value expr using rule, validate output using rule, or validate descendants by type T using rule")
	// The target kind is mandatory; the argument itself may be named 'using'.
	if len(tokens) < 3 {
		return nil, bad
	}
	i := p.headerWord(tokens[1:], "using")
	if i < 0 {
		return nil, bad
	}
	i++
	ruleSpan := tokenRange(tokens[i+1:])
	name := p.source[ruleSpan.Start:ruleSpan.End]
	if !qualifiedIdentifier(name) {
		return nil, syntaxDiagnostic(errors.New("expected rule reference after using"), ruleSpan)
	}
	v := &ValidateStatement{NodeMetadata: NodeMetadata{Line: line.lineNumber, Span: p.statementSpan(line, ruleSpan)}, RuleExpr: &ReferenceExpr{ExprBase: ExprBase{Span: ruleSpan}, Name: name}}
	if identifier(name) {
		v.RuleName = name
	}
	args := tokens[1:i]
	switch p.sourceTokenLexemeText(tokens[0]) {
	case "value":
		if len(args) == 0 {
			return nil, bad
		}
		var err error
		v.Expression, err = p.parseExpressionSourceSpan(tokenRange(args))
		if err != nil {
			return nil, err
		}
	case "output":
		if len(args) != 0 {
			return nil, bad
		}
		v.Output = true
	case "descendants":
		v.Each = true
		if len(args) < 2 {
			return nil, bad
		}
		// Parse only a trailing count. A lambda can refer to fields or variables
		// called minMatches, including in arithmetic expressions.
		if at := p.headerWord(args, "minMatches"); at >= 2 && (at == len(args)-2 || at == len(args)-3 && p.sourceTokenLexemeText(args[at+1]) == "-") {
			count := tokenRange(args[at+1:])
			minimum, err := strconv.Atoi(p.source[count.Start:count.End])
			if args[at+1].lexeme.kind != sourceLexemeNumber || err != nil || minimum < 0 || minimum > maxIterations {
				return nil, syntaxDiagnostic(fmt.Errorf("descendants minMatches must be between 0 and %d", maxIterations), count)
			}
			if minimum != 1 {
				v.QueryMinMatches, v.QueryMinMatchesSet = minimum, true
			}
			args = args[:at]
		}
		switch p.sourceTokenLexemeText(args[0]) {
		case "by":
			if len(args) < 3 {
				return nil, bad
			}
			span := tokenRange(args[2:])
			selector, err := p.parseTypeExpressionSourceSpan(span)
			if err != nil {
				return nil, syntaxDiagnostic(err, span)
			}
			switch p.sourceTokenLexemeText(args[1]) {
			case "type":
				v.QueryType = &selector
			case "schema":
				v.QuerySchema = &selector
			default:
				return nil, bad
			}
		case "where":
			span := tokenRange(args[1:])
			predicate, err := p.parseExpressionSourceSpan(span)
			if err != nil {
				return nil, err
			}
			lambda, isLambda := predicate.(*LambdaExpr)
			if _, ref := predicate.(*ReferenceExpr); !ref && (!isLambda || len(lambda.Parameters) != 1) {
				return nil, syntaxDiagnostic(errors.New("descendants where expects a one-argument lambda or function name"), span)
			}
			v.QueryWhere = predicate
		default:
			return nil, bad
		}
	default:
		return nil, syntaxDiagnostic(bad, tokens[0].span)
	}
	return v, nil
}
