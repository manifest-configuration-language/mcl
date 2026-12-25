package syntax

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const printWidth = 100

// FormatSource prints from the syntax tree. Trivia and raw string bodies are
// taken from the token stream, never reconstructed from trimmed source lines.
func FormatSource(source string) (string, error) {
	module, tokens, err := ParseASTWithTokens(source)
	if err != nil {
		return "", err
	}
	p := sourcePrinter{source: source}
	for _, t := range tokens {
		switch t.Kind {
		case TokenTrivia:
			p.trivia = append(p.trivia, t)
		case TokenLexeme:
			p.lexemes = append(p.lexemes, t)
		case TokenNewline, TokenIndent, TokenDedent:
			// Reconstructed from the AST.
		}
	}
	for _, n := range module.Nodes {
		p.declaration(n)
	}
	p.comments(len(source)+1, 0)
	out := strings.TrimRight(strings.Join(p.lines, "\n"), "\n") + "\n"
	out = strings.ReplaceAll(out, "\r\n", "\n")
	if _, err := ParseAST(out); err != nil {
		return "", fmt.Errorf("formatter produced invalid MCL: %w", err)
	}
	return out, nil
}

type sourcePrinter struct {
	source          string
	lexemes, trivia []Token
	lines           []string
}

func (p *sourcePrinter) lexemeAt(pos int) int {
	return sort.Search(len(p.lexemes), func(i int) bool { return p.lexemes[i].Span.Start >= pos })
}

func (p *sourcePrinter) comments(pos, depth int) {
	for len(p.trivia) > 0 && p.trivia[0].Span.Start < pos {
		t := p.trivia[0]
		p.trivia = p.trivia[1:]
		text := strings.TrimSpace(t.TriviaText)
		switch {
		case text == "":
			if len(p.lines) > 0 && p.lines[len(p.lines)-1] != "" {
				p.lines = append(p.lines, "")
			}
		case !t.TriviaOnly && len(p.lines) > 0:
			p.lines[len(p.lines)-1] += " " + text
		default:
			p.lines = append(p.lines, strings.Repeat("  ", depth)+text)
		}
	}
}

func (p *sourcePrinter) line(depth, pos int, text string) {
	p.comments(pos, depth)
	p.lines = append(p.lines, strings.Repeat("  ", depth)+text)
}

func exported(b bool) string {
	if b {
		return "export "
	}
	return ""
}
func optionalMark(b bool) string {
	if b {
		return "?"
	}
	return ""
}
func formatKey(s string) string {
	if identifier(s) {
		return s
	}
	return strconv.Quote(s)
}

func formatType(t TypeExpr) string {
	var parts []string
	switch {
	case t.ConstantStringKnown:
		return strconv.Quote(t.ConstantString)
	case t.SchemaPath != "":
		return "schema(" + strconv.Quote(t.SchemaPath) + ")"
	case len(t.Options) > 0:
		for _, opt := range t.Options {
			parts = append(parts, formatType(opt))
		}
		return strings.Join(parts, " | ")
	case t.Fields != nil:
		for _, f := range t.Fields {
			parts = append(parts, f.Name+optionalMark(f.Optional)+": "+formatType(f.Type))
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case t.Element != nil:
		if t.Name == typeMap {
			parts = append(parts, typeString)
		}
		parts = append(parts, formatType(*t.Element))
	case t.ReturnType != nil:
		for _, param := range t.Parameters {
			parts = append(parts, formatType(param.Type))
		}
		parts = append(parts, formatType(*t.ReturnType))
	default:
		for _, arg := range t.Arguments {
			parts = append(parts, formatType(arg))
		}
	}
	if len(parts) > 0 {
		return t.Name + "<" + strings.Join(parts, ", ") + ">"
	}
	return t.Name
}

func (p *sourcePrinter) record(depth, pos int, prefix string, t TypeExpr) {
	if len(t.Fields) == 0 {
		p.line(depth, pos, prefix+" "+formatType(t))
		return
	}
	p.line(depth, pos, prefix)
	for _, f := range t.Fields {
		p.record(depth+1, f.NameSpan.Start, f.Name+optionalMark(f.Optional)+":", f.Type)
	}
}

func (p *sourcePrinter) params(parameters []RuleParameter) string {
	parts := make([]string, len(parameters))
	for i, v := range parameters {
		parts[i] = v.Name + ": " + formatType(v.Type)
		if v.Default != nil {
			parts[i] += " = " + p.inline(v.Default, 0)
		}
	}
	return "(" + strings.Join(parts, ", ") + ")"
}

func (p *sourcePrinter) binding(depth int, d *LetDeclaration) {
	prefix := exported(d.Exported) + "let " + d.Name
	if d.Parameter {
		prefix = exported(d.Exported) + "param " + d.Name
	}
	if d.Annotation != nil {
		prefix += ": " + formatType(*d.Annotation)
	}
	if d.Expression == nil {
		p.line(depth, d.Span.Start, prefix)
		return
	}
	if d.Parameter {
		p.simple(depth, d.Span.Start, prefix+" = ", d.Expression, "")
		return
	}
	p.value(depth, d.Span.Start, prefix+" =", d.Expression)
}

func (p *sourcePrinter) declaration(n ASTNode) {
	switch d := n.(type) {
	case *ImportDeclaration:
		if d.Include {
			prefix := "include " + strconv.Quote(d.ModulePath)
			if d.Name != "" {
				prefix += " as " + d.Name
			}
			if d.Inputs != nil {
				prefix += " with:"
			}
			p.line(0, d.Span.Start, prefix)
			if d.Inputs != nil {
				p.body(1, d.Inputs)
			}
			return
		}
		kind := "import "
		if d.Text {
			kind += "text "
		}
		p.line(0, d.Span.Start, kind+strconv.Quote(d.ModulePath)+" as "+d.Name)
	case *TypeDeclaration:
		prefix := exported(d.Exported) + "type " + d.Name
		if len(d.TypeSpec.TypeParameters) > 0 {
			prefix += "<" + strings.Join(d.TypeSpec.TypeParameters, ", ") + ">"
		}
		if d.Constraint != "" {
			p.line(0, d.Span.Start, prefix+" = "+formatType(*d.TypeSpec)+" using "+d.Constraint)
		} else {
			p.record(0, d.Span.Start, prefix+" =", *d.TypeSpec)
		}
	case *LetDeclaration:
		p.binding(0, d)
	case *FunctionDeclaration:
		f := d.Function
		p.line(0, d.Span.Start, exported(d.Exported)+"fn "+d.Name+p.params(f.Parameters)+" -> "+formatType(*f.ReturnType)+":")
		for i := range f.Locals {
			p.binding(1, &f.Locals[i])
		}
		p.body(1, f.Expression)
	case *RuleDeclaration:
		p.line(0, d.Span.Start, exported(d.Exported)+"rule "+d.Name+p.params(d.Rule.Parameters)+":")
		for _, r := range d.Rule.Requirements {
			suffix := ""
			if r.Message != "" {
				suffix = " message " + strconv.Quote(r.Message)
			}
			switch r.Expression.(type) {
			case *ConditionalExpr, *MatchExpr:
				p.line(1, r.HeaderSpan.Start, "require"+suffix)
				p.body(2, r.Expression)
			default:
				p.simple(1, r.HeaderSpan.Start, "require ", r.Expression, suffix)
			}
		}
	case *EmitStatement:
		prefix := "emit"
		if d.Each {
			prefix += " each"
		}
		switch d.Expression.(type) {
		case *OverlayExpr, *RemovalExpr, *NodeExpr:
			p.value(0, d.Span.Start, prefix, d.Expression)
		default:
			p.simple(0, d.Span.Start, prefix+" ", d.Expression, "")
		}
	case *ValidateStatement:
		target := ""
		switch {
		case d.Output:
			target = "output"
		case d.Each:
			target = "descendants "
			switch {
			case d.QueryType != nil:
				target += "by type " + formatType(*d.QueryType)
			case d.QuerySchema != nil:
				target += "by schema " + formatType(*d.QuerySchema)
			default:
				target += "where " + p.inline(d.QueryWhere, 0)
			}
			if d.QueryMinMatchesSet && d.QueryMinMatches != 1 {
				target += " minMatches " + strconv.Itoa(d.QueryMinMatches)
			}
		default:
			target = "value " + p.inline(d.Expression, 0)
		}
		p.line(0, d.Span.Start, "validate "+target+" using "+p.inline(d.RuleExpr, 0))
	}
}

func (p *sourcePrinter) entryKey(e ExprMapEntry) string {
	if e.KeyExpr != nil {
		return "[" + p.inline(e.KeyExpr, 0) + "]"
	}
	if e.Key == "node" {
		return strconv.Quote(e.Key)
	}
	return formatKey(e.Key)
}

func (p *sourcePrinter) mapping(depth int, m *MapExpr) {
	for _, clause := range m.Updates {
		p.line(depth, clause.Header.Start, "update "+clause.Variable+" where "+p.inline(clause.Predicate, 0)+":")
		p.mapping(depth+1, clause.Body)
	}
	for _, e := range m.Entries {
		key := p.entryKey(e) + ":"
		if e.Replace {
			// Reuse call layout so comments and long replacement values keep
			// their position inside replace(...), rather than after the patch.
			replacement := &CallExpr{
				Callee:        &ReferenceExpr{Name: "replace"},
				Delimiters:    e.ReplaceDelimiters,
				Arguments:     []Expr{e.Value},
				ArgumentNames: []string{""},
			}
			p.simple(depth, e.KeySpan.Start, key+" ", replacement, "")
		} else {
			p.value(depth, e.KeySpan.Start, key, e.Value)
		}
	}
}

func (p *sourcePrinter) list(depth int, l *ListExpr) {
	for i, item := range l.Items {
		pos := item.ExprSpan().Start
		if i < len(l.ItemSpans) {
			pos = l.ItemSpans[i].Start
		}
		if i < len(l.Spreads) && l.Spreads[i] {
			p.simple(depth, pos, "- ...", item, "")
			continue
		}
		if m, ok := item.(*MapExpr); ok {
			p.comments(pos, depth)
			if len(p.trivia) > 0 && p.trivia[0].Span.Start < m.Entries[0].KeySpan.Start {
				p.line(depth, pos, "-")
				p.mapping(depth+1, m)
				continue
			}
			first := len(p.lines)
			p.mapping(depth+1, m)
			p.lines[first] = strings.Repeat("  ", depth) + "- " + strings.TrimLeft(p.lines[first], " ")
			continue
		}
		p.value(depth, pos, "-", item)
	}
}

func (p *sourcePrinter) body(depth int, e Expr) {
	pos := e.ExprSpan().Start
	switch n := e.(type) {
	case *MapExpr:
		p.mapping(depth, n)
	case *ListExpr:
		p.list(depth, n)
	case *ConditionalExpr:
		p.simple(depth, pos, "if ", n.Condition, ":")
		p.body(depth+1, n.Then)
		p.line(depth, n.ElseSpan.Start, "else:")
		p.body(depth+1, n.Else)
	case *ForExpr:
		p.simple(depth, pos, "for "+n.Variable+" in ", n.Iterable, ":")
		p.body(depth+1, n.Body)
	case *MatchExpr:
		p.line(depth, pos, "match "+n.Subject.Name+":")
		for _, arm := range n.Cases {
			p.line(depth+1, arm.TagSpan.Start, "case "+strconv.Quote(arm.Tag)+":")
			p.body(depth+2, arm.Body)
		}
	default:
		p.value(depth, pos, "", e)
	}
}

func (p *sourcePrinter) value(depth, pos int, prefix string, e Expr) {
	p.comments(pos, depth)
	// An intervening comment anchors the value to its own block even for a scalar.
	if prefix != "" && len(p.trivia) > 0 && p.trivia[0].Span.Start < e.ExprSpan().Start {
		p.line(depth, pos, prefix)
		p.body(depth+1, e)
		return
	}
	lead := prefix
	if lead != "" {
		lead += " "
	}
	switch n := e.(type) {
	case *ListExpr, *MapExpr, *ConditionalExpr, *ForExpr, *MatchExpr:
		p.line(depth, pos, prefix)
		p.body(depth+1, e)
	case *NodeExpr:
		if n.Resource != "" {
			p.line(depth, pos, lead+"resource "+strconv.Quote(n.Resource)+":")
			if fields, ok := n.Body.(*MapExpr); ok && len(fields.Entries) >= 2 {
				p.mapping(depth+1, &MapExpr{Entries: fields.Entries[2:]})
			}
			return
		}
		p.line(depth, pos, lead+"node:")
		p.body(depth+1, n.Body)
	case *OverlayExpr:
		p.simple(depth, pos, lead, n.Base, " with:")
		p.body(depth+1, n.Patch)
	case *RemovalExpr:
		p.simple(depth, pos, lead, n.Base, " without:")
		for i, path := range n.Paths {
			p.line(depth+1, n.PathSpans[i].Start, "- "+formatPath(path))
		}
	default:
		p.simple(depth, pos, lead, e, "")
	}
}

func formatPath(path []string) string {
	var b strings.Builder
	for i, key := range path {
		if identifier(key) {
			b.WriteString("." + key)
		} else {
			if i == 0 {
				b.WriteByte('.')
			}
			b.WriteString("[" + strconv.Quote(key) + "]")
		}
	}
	return b.String()
}

func (p *sourcePrinter) simple(depth, pos int, prefix string, e Expr, suffix string) {
	p.printSimple(depth, pos, prefix, e, suffix, false)
}

func (p *sourcePrinter) printSimple(depth, pos int, prefix string, e Expr, suffix string, forceBreak bool) {
	p.comments(pos, depth)
	text := p.inline(e, 0)
	call, ok := e.(*CallExpr)
	if ref, isRef := e.(*DeferredReferenceExpr); isRef {
		call = &CallExpr{Callee: &ReferenceExpr{Name: "ref"}, Delimiters: ref.Delimiters, Arguments: []Expr{ref.Target}}
		if ref.Child != nil {
			call.Arguments = append(call.Arguments, ref.Child)
		}
		suffixPath := formatPath(ref.Path)
		if suffixPath != "" {
			text = strings.TrimSuffix(text, suffixPath)
			suffix = suffixPath + suffix
		}
		ok = true
	}
	overflow := forceBreak || depth*2+utf8.RuneCountInString(prefix+text+suffix) > printWidth
	if ok && (p.hasTriviaBefore(call.Delimiters.Close.Start) || len(call.Arguments) > 0 && (strings.Contains(text, "\n") || overflow)) {
		p.line(depth, pos, prefix+p.inline(call.Callee, 0)+"(")
		for i, arg := range call.Arguments {
			name := ""
			if i < len(call.ArgumentNames) && call.ArgumentNames[i] != "" {
				name = call.ArgumentNames[i] + " = "
			}
			p.simple(depth+1, arg.ExprSpan().Start, name, arg, ",")
		}
		p.comments(call.Delimiters.Close.Start, depth+1)
		p.line(depth, call.Delimiters.Close.Start, ")"+suffix)
		return
	}
	if !ok && (overflow || strings.Contains(text, "\n") || p.hasTriviaBefore(e.ExprSpan().End)) {
		text = p.inlineAt(depth, e, 0, overflow)
	}
	p.line(depth, pos, prefix+text+suffix)
}

func (p *sourcePrinter) hasTriviaBefore(end int) bool {
	return len(p.trivia) > 0 && p.trivia[0].Span.Start < end
}

// A comment inside a delimited operand cannot move to the end of the
// enclosing expression. Keep the delimiters and print the operand's own
// children with the normal source-ordered trivia cursor.
func (p *sourcePrinter) delimited(depth int, e Expr, overflow bool) string {
	part := *p
	part.lines = nil
	span := e.ExprSpan()
	switch n := e.(type) {
	case *MapExpr:
		part.line(depth, span.Start, "{")
		for _, entry := range n.Entries {
			part.simple(depth+1, entry.KeySpan.Start, part.entryKey(entry)+": ", entry.Value, ",")
		}
		part.line(depth, span.End-1, "}")
	case *ListExpr:
		part.line(depth, span.Start, "[")
		for i, item := range n.Items {
			prefix := ""
			if i < len(n.Spreads) && n.Spreads[i] {
				prefix = "..."
			}
			part.simple(depth+1, item.ExprSpan().Start, prefix, item, ",")
		}
		part.line(depth, span.End-1, "]")
	default:
		part.printSimple(depth, span.Start, "", e, "", overflow)
	}
	p.trivia = part.trivia
	return strings.TrimPrefix(strings.Join(part.lines, "\n"), strings.Repeat("  ", depth))
}

// inline measures the flat spelling without consuming comments.
func (p *sourcePrinter) inline(e Expr, parent int) string {
	return p.inlineAt(-1, e, parent, false)
}

func (p *sourcePrinter) inlineAt(depth int, e Expr, parent int, overflow bool) string {
	if depth >= 0 {
		switch e.(type) {
		case *CallExpr, *DeferredReferenceExpr:
			// A call used as an operand or selector base shares the surrounding
			// line's width budget, even when the call itself is short.
			return p.delimited(depth, e, overflow)
		case *ListExpr, *MapExpr:
			if p.hasTriviaBefore(e.ExprSpan().End) {
				return p.delimited(depth, e, overflow)
			}
		}
	}
	renderChild := func(child Expr, precedence int) string {
		return p.inlineAt(depth, child, precedence, overflow)
	}
	switch n := e.(type) {
	case *BoolExpr:
		return strconv.FormatBool(n.Value)
	case *IntegerExpr:
		return n.Value
	case *DecimalExpr:
		return n.Value
	case *NullExpr:
		return "null"
	case *StringExpr:
		for i := p.lexemeAt(n.Span.Start); i < len(p.lexemes) && p.lexemes[i].Span.Start < n.Span.End; i++ {
			t := p.lexemes[i]
			if t.Lexeme.Kind == LexemeLiteral {
				return p.source[t.Span.Start:t.Span.End]
			}
		}
		return strconv.Quote(n.Value)
	case *EmptyMapExpr:
		return "{}"
	case *EmptyListExpr:
		return "[]"
	case *ReferenceExpr:
		return n.Name
	case *PathExpr:
		return formatPath(n.Keys)
	case *LambdaExpr:
		text := "fn(" + strings.Join(n.Parameters, ", ") + ") => " + renderChild(n.Body, 0)
		if parent > 0 {
			return "(" + text + ")"
		}
		return text
	case *CallExpr:
		parts := make([]string, len(n.Arguments))
		for i, arg := range n.Arguments {
			if n.ArgumentNames[i] != "" {
				parts[i] = n.ArgumentNames[i] + " = "
			}
			parts[i] += renderChild(arg, 0)
		}
		return renderChild(n.Callee, 9) + "(" + strings.Join(parts, ", ") + ")"
	case *DeferredReferenceExpr:
		result := "ref(" + renderChild(n.Target, 0)
		if n.Child != nil {
			result += ", " + renderChild(n.Child, 0)
		}
		return result + ")" + formatPath(n.Path)
	case *BinaryExpr:
		precedence := operatorPrecedence(n.Operator)
		text := renderChild(n.Left, precedence) + " " + n.Operator + " " + renderChild(n.Right, precedence+1)
		if precedence < parent {
			return "(" + text + ")"
		}
		return text
	case *UnaryExpr:
		text := n.Operator + " " + renderChild(n.Operand, 8)
		if parent > 8 {
			return "(" + text + ")"
		}
		return text
	case *IndexExpr:
		lead := renderChild(n.Base, 9) + optionalMark(n.Optional)
		if lit, ok := n.Key.(*StringExpr); ok && identifier(lit.Value) {
			return lead + "." + lit.Value
		}
		return lead + "[" + renderChild(n.Key, 0) + "]"
	case *ListExpr:
		parts := make([]string, len(n.Items))
		for i, item := range n.Items {
			if i < len(n.Spreads) && n.Spreads[i] {
				parts[i] = "..."
			}
			parts[i] += renderChild(item, 0)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case *MapExpr:
		parts := make([]string, len(n.Entries))
		for i, entry := range n.Entries {
			parts[i] = p.entryKey(entry) + ": " + renderChild(entry.Value, 0)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return p.source[e.ExprSpan().Start:e.ExprSpan().End]
}
