package syntax

import (
	"errors"
	"fmt"
)

// ListUpdate is an ordered clause inside a with: patch, not a standalone value.
type ListUpdate struct {
	Variable     string
	VariableSpan SourceSpan
	Header       SourceSpan
	Predicate    Expr
	Body         *MapExpr
}

func (p *Parser) startsUpdate(line sourceToken) bool {
	tokens := p.sourceTokenLexemesInSpan(line.span)
	return len(tokens) > 1 && p.sourceTokenLexemeText(tokens[0]) == "update" && tokens[1].lexeme.kind == sourceLexemeIdentifier
}

func (p *Parser) listUpdates(indent int) (parsedValue, error) {
	block := &MapExpr{}
	for {
		line, found, _, err := p.nextBlockEntry(indent, false)
		if err != nil {
			return parsedValue{}, err
		}
		if !found {
			break
		}
		tokens := p.sourceTokenLexemesInSpan(line.span)
		if !p.startsUpdate(line) || len(tokens) < 5 || p.sourceTokenLexemeText(tokens[2]) != "where" || p.sourceTokenLexemeText(tokens[len(tokens)-1]) != ":" {
			return parsedValue{}, syntaxDiagnostic(errors.New("expected update item where predicate:; cannot mix a List update and replacement"), line.span)
		}
		predicateSource, err := p.expressionSourceForSpan(SourceSpan{Start: tokens[3].span.Start, End: tokens[len(tokens)-2].span.End})
		if err != nil {
			return parsedValue{}, err
		}
		predicate, err := parseExpressionSource(predicateSource)
		if err != nil {
			return parsedValue{}, fmt.Errorf("line %d: %w", line.lineNumber, err)
		}
		if err = p.consumeLine(line); err != nil {
			return parsedValue{}, err
		}
		child, found, err := p.peekParserToken()
		if err != nil {
			return parsedValue{}, err
		}
		if !found || child.indent <= indent {
			return parsedValue{}, syntaxDiagnostic(errors.New("expected an indented Map after update"), line.span)
		}
		body, err := p.indentedValueWithExpression(line.lineNumber)
		if err != nil {
			return parsedValue{}, err
		}
		mapping, ok := body.Expression.(*MapExpr)
		if !ok || len(mapping.Updates) != 0 {
			return parsedValue{}, syntaxDiagnostic(errors.New("List update requires a Map body"), line.span)
		}
		if len(block.Updates) == 0 {
			block.Span.Start = tokens[0].span.Start
		}
		block.Span.End = mapping.Span.End
		block.Updates = append(block.Updates, ListUpdate{Variable: p.sourceTokenLexemeText(tokens[1]), VariableSpan: tokens[1].span, Header: line.span, Predicate: predicate, Body: mapping})
	}
	return parsedValue{Expression: block}, nil
}
