package syntax

import "strings"

// SuggestSyntaxFix returns one checked edit for a superseded block spelling.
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
