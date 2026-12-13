package syntax

import "strings"

// SuggestSyntaxFix returns one checked edit for a superseded spelling.
// An absent result type is never inferred here: a syntax-only fix must not
// change a function's contract or silently substitute Any.
func SuggestSyntaxFix(source string, at SourceSpan) (SourceSpan, string, bool) {
	noFix := func() (SourceSpan, string, bool) { return SourceSpan{}, "", false }
	if at.Start < 0 || at.Start >= len(source) || at.End < at.Start || at.End > len(source) {
		return noFix()
	}
	start := strings.LastIndexByte(source[:at.Start], '\n') + 1
	end := start
	for end < len(source) && source[end] != '\n' {
		end++
	}
	line := strings.TrimSuffix(source[start:end], "\r")
	indent := len(line) - len(strings.TrimLeft(line, " "))
	if at.Start < start+indent || at.Start >= start+len(line) {
		return noFix()
	}
	prefix := strings.TrimRight(source[start:at.Start], " ")
	rest := line[at.Start-start:]
	newline := "\n"
	if end > 0 && source[end-1] == '\r' {
		newline = "\r\n"
	}
	switch {
	case prefix == "validate":
		return validationEdit(source, at.Start, rest)
	case strings.HasPrefix(rest, "key"):
		return computedKeyEdit(source, at.Start, rest)
	case strings.HasPrefix(rest, "=") && (strings.HasPrefix(prefix, "fn ") || strings.HasPrefix(prefix, "export fn ")):
		rest = strings.TrimLeft(rest[1:], " ")
		prefix += ":"
		if rest == "" || strings.HasPrefix(rest, "#") {
			if rest != "" {
				prefix += " " + rest
			}
			return checkedSyntaxEdit(source, SourceSpan{Start: start, End: start + len(line)}, prefix)
		}
	case (strings.HasPrefix(rest, "if ") || strings.HasPrefix(rest, "for ")) && (strings.HasSuffix(prefix, "=") || strings.HasSuffix(prefix, ":") || strings.TrimSpace(prefix) == "-"):
	default:
		return noFix()
	}
	var replacement strings.Builder
	replacement.WriteString(prefix)
	replacement.WriteString(newline)
	replacement.WriteString(strings.Repeat(" ", indent+2))
	replacement.WriteString(rest)
	for end < len(source) {
		next := end + 1
		for next < len(source) && source[next] != '\n' {
			next++
		}
		child := source[end+1 : next]
		trimmed := strings.TrimSpace(child)
		depth := len(child) - len(strings.TrimLeft(child, " "))
		isElse := depth == indent && strings.HasPrefix(rest, "if ") && strings.HasPrefix(trimmed, "else:")
		if trimmed != "" && depth <= indent && !isElse {
			break
		}
		replacement.WriteString(newline)
		if trimmed != "" {
			replacement.WriteString("  ")
		}
		replacement.WriteString(strings.TrimSuffix(child, "\r"))
		end = next
	}
	if end > 0 && source[end-1] == '\r' {
		end--
	}
	return checkedSyntaxEdit(source, SourceSpan{Start: start, End: end}, replacement.String())
}

func checkedSyntaxEdit(source string, span SourceSpan, replacement string) (SourceSpan, string, bool) {
	// Reindenting a multiline string could change its value.
	if strings.Contains(replacement, `"""`) {
		return SourceSpan{}, "", false
	}
	if _, err := ParseAST(source[:span.Start] + replacement + source[span.End:]); err != nil {
		return SourceSpan{}, "", false
	}
	return span, replacement, true
}

// Keep nested calls and quoted parentheses intact by editing only the
// delimiters identified by the lexer. The result must still parse as a key.
func computedKeyEdit(source string, start int, text string) (SourceSpan, string, bool) {
	tokens, err := lexSource(text)
	if err != nil {
		return SourceSpan{}, "", false
	}
	cursor := sourceSpanLexemeCursor{tokens: tokens, bounds: SourceSpan{End: len(text)}}
	name, ok := cursor.next()
	if !ok || text[name.span.Start:name.span.End] != "key" {
		return SourceSpan{}, "", false
	}
	open, ok := cursor.next()
	if !ok || text[open.span.Start:open.span.End] != "(" {
		return SourceSpan{}, "", false
	}
	depth := 1
	for token, more := cursor.next(); more; token, more = cursor.next() {
		switch text[token.span.Start:token.span.End] {
		case "(":
			depth++
		case ")":
			depth--
			if depth != 0 {
				continue
			}
			colon, ok := cursor.next()
			if !ok || text[colon.span.Start:colon.span.End] != ":" {
				return SourceSpan{}, "", false
			}
			span := SourceSpan{Start: start, End: start + token.span.End}
			return checkedSyntaxEdit(source, span, "["+strings.TrimSpace(text[open.span.End:token.span.Start])+"]")
		}
	}
	return SourceSpan{}, "", false
}

func validationEdit(source string, start int, text string) (SourceSpan, string, bool) {
	tokens, err := lexSource(text)
	if err != nil {
		return SourceSpan{}, "", false
	}
	parser := Parser{source: text, tokens: tokens}
	words := parser.sourceTokenLexemesInSpan(SourceSpan{End: len(text)})
	separator := parser.headerWord(words, "using")
	if separator < 1 {
		return SourceSpan{}, "", false
	}
	if parser.sourceTokenLexemeText(words[0]) != "each" {
		return checkedSyntaxEdit(source, SourceSpan{Start: start, End: start}, "value ")
	}
	// Only the old positional type selector has an unambiguous equivalent.
	// Do not reinterpret a predicate, schema or named arguments as a type.
	if separator < 7 || parser.sourceTokenLexemeText(words[separator-1]) != ")" {
		return SourceSpan{}, "", false
	}
	for i, word := range []string{"each", "descendants", "(", "output", ","} {
		if parser.sourceTokenLexemeText(words[i]) != word {
			return SourceSpan{}, "", false
		}
	}
	selector := text[words[5].span.Start:words[separator-2].span.End]
	span := SourceSpan{Start: start, End: start + words[separator-1].span.End}
	return checkedSyntaxEdit(source, span, "descendants by type "+selector)
}
