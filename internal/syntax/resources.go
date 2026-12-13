package syntax

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
)

func (p *Parser) resource(span SourceSpan, indent, line int) (parsedValue, error) {
	tokens := p.sourceTokenLexemesInSpan(span)
	if len(tokens) != 3 || tokens[1].lexeme.kind != sourceLexemeLiteral || p.sourceTokenLexemeText(tokens[2]) != ":" {
		return parsedValue{}, syntaxDiagnostic(errors.New("expected resource \"apiVersion/Kind\": followed by a body"), span)
	}
	gvk, err := strconv.Unquote(p.sourceTokenLexemeText(tokens[1]))
	split := strings.LastIndexByte(gvk, '/')
	if err != nil || split <= 0 || split == len(gvk)-1 {
		return parsedValue{}, syntaxDiagnostic(errors.New("expected a Kubernetes apiVersion/Kind literal"), tokens[1].span)
	}
	api, kind := gvk[:split], gvk[split+1:]
	gv, err := schema.ParseGroupVersion(api)
	if err != nil || gv.String() != api || len(validation.IsDNS1035Label(gv.Version)) != 0 || (gv.Group != "" && len(validation.IsDNS1123Subdomain(gv.Group)) != 0) || len(validation.IsCIdentifier(kind)) != 0 || len(validation.IsDNS1035Label(strings.ToLower(kind))) != 0 {
		return parsedValue{}, syntaxDiagnostic(fmt.Errorf("invalid Kubernetes resource %q", gvk), tokens[1].span)
	}
	body, err := p.nodeBody(indent, line)
	if err != nil {
		return parsedValue{}, err
	}
	fields, ok := body.(*MapExpr)
	if !ok {
		return parsedValue{}, syntaxDiagnostic(errors.New("resource body must be a Map"), body.ExprSpan())
	}
	for _, entry := range fields.Entries {
		if entry.Key == "apiVersion" || entry.Key == "kind" {
			return parsedValue{}, syntaxDiagnostic(fmt.Errorf("resource body cannot redeclare %s", entry.Key), entry.KeySpan)
		}
	}
	// Surface the same literal GVK to type inference, schema completion and evaluation as an explicit node.
	field := func(name, v string) ExprMapEntry {
		return ExprMapEntry{Key: name, KeySpan: tokens[1].span, Value: &StringExpr{ExprBase: ExprBase{Span: tokens[1].span}, Value: v}}
	}
	fields.Entries = append([]ExprMapEntry{field("apiVersion", api), field("kind", kind)}, fields.Entries...)
	return parsedValue{Expression: &NodeExpr{ExprBase: ExprBase{Span: span}, Resource: gvk, Body: fields}}, nil
}

func hasInclude(module ModuleAST) bool {
	for _, decl := range module.Nodes {
		if imp, ok := decl.(*ImportDeclaration); ok && imp.Include {
			return true
		}
	}
	return false
}

func (p *Parser) include(line sourceToken, tokens []sourceToken) (*ImportDeclaration, error) {
	if len(tokens) == 0 || tokens[0].lexeme.kind != sourceLexemeLiteral {
		return nil, errors.New("include requires a literal local module path")
	}
	path, err := strconv.Unquote(p.sourceTokenLexemeText(tokens[0]))
	if err != nil || path == "" || strings.ContainsAny(path, ":\\") || strings.HasPrefix(path, "/") {
		return nil, errors.New("include requires a relative local module path")
	}
	decl := &ImportDeclaration{NodeMetadata: NodeMetadata{Line: line.lineNumber, Span: p.statementSpan(line, tokens[len(tokens)-1].span)}, Include: true, ModulePath: path, ModulePathSpan: tokens[0].span}
	tokens = tokens[1:]
	if len(tokens) >= 2 && p.sourceTokenLexemeText(tokens[0]) == "as" {
		if tokens[1].lexeme.kind != sourceLexemeIdentifier {
			return nil, errors.New("expected an include alias after as")
		}
		decl.Name, decl.NameSpan = p.sourceTokenLexemeText(tokens[1]), tokens[1].span
		tokens = tokens[2:]
	}
	if len(tokens) == 0 {
		return decl, nil
	}
	if len(tokens) != 2 || p.sourceTokenLexemeText(tokens[0]) != "with" || p.sourceTokenLexemeText(tokens[1]) != ":" {
		return nil, errors.New("expected include \"path\" [as alias] [with:]")
	}
	params, err := p.indentedValueWithExpression(line.lineNumber)
	if err != nil {
		return nil, err
	}
	if !params.isMap() {
		return nil, errors.New("include with: expects a parameter map")
	}
	decl.Inputs = params.Expression
	decl.Span.End = p.expressionTreeSpan(decl.Inputs).End
	return decl, nil
}
