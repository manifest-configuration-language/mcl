package languageservice

import (
	"context"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/manifest-configuration-language/mcl/internal/engine"
	"github.com/manifest-configuration-language/mcl/internal/sourceindex"
	"github.com/manifest-configuration-language/mcl/internal/syntax"
)

// CompletionItem is a completion candidate returned by the reusable completion API.
type CompletionItem struct {
	Label         string `json:"label"`
	Kind          int    `json:"kind"`
	InsertText    string `json:"insertText,omitzero"`
	Detail        string `json:"detail,omitzero"`
	Documentation string `json:"documentation,omitzero"`
}

// CompletionParams identifies a source position using zero-based UTF-16 coordinates.
type CompletionParams struct {
	ProjectRoot string
	Entrypoint  string
	Source      string
	Line        int
	Character   int
}

// CompletionsForProjectFS returns MCL completion candidates using files from projectFiles.
func CompletionsForProjectFS(params CompletionParams, projectFiles fs.FS) []CompletionItem {
	return CompletionsForProjectFSWithContext(context.Background(), params, projectFiles)
}

// CompletionsForProjectFSWithContext returns completion candidates using the supplied context.
func CompletionsForProjectFSWithContext(ctx context.Context, params CompletionParams, projectFiles fs.FS) []CompletionItem {
	snapshot, _, _ := projectSourceSnapshot(NavigationParams{Entrypoint: params.Entrypoint, Source: params.Source}, projectFiles)
	return completionsForSnapshot(ctx, snapshot, params, projectFiles, "", nil, nil)
}

// CompletionsForSnapshotWithContext returns completion candidates from a cached project snapshot.
func CompletionsForSnapshotWithContext(ctx context.Context, snapshot *ProjectSemanticSnapshot, params CompletionParams, resolveImport ReferenceImportResolver, readSource ReferenceSourceReader) []CompletionItem {
	return completionsForSnapshot(ctx, snapshot, params, nil, params.Entrypoint, resolveImport, readSource)
}

func completionsForSnapshot(ctx context.Context, snapshot *ProjectSemanticSnapshot, params CompletionParams, projectFiles fs.FS, sourcePath string, resolveImport ReferenceImportResolver, readSource ReferenceSourceReader) []CompletionItem {
	if snapshot != nil {
		if source, exists := snapshot.Source(params.Entrypoint); exists {
			params.Source = source
		}
		if resolveImport == nil {
			resolveImport = snapshot.ResolveImport
		}
		if readSource == nil {
			readSource = snapshot.Source
		}
	}
	return complete(ctx, params.Source, Position{Line: params.Line, Character: params.Character}, params.ProjectRoot, params.Entrypoint, projectFiles, sourcePath, resolveImport, readSource, snapshot)
}

// CompletionForSource returns completion candidates for a document backed by the host filesystem.
func CompletionForSource(source string, line, character int, sourcePath string) []CompletionItem {
	return CompletionForSourceWithContext(context.Background(), source, line, character, sourcePath)
}

// CompletionForSourceWithContext returns completion candidates using the supplied context.
func CompletionForSourceWithContext(ctx context.Context, source string, line, character int, sourcePath string) []CompletionItem {
	return complete(ctx, source, Position{Line: line, Character: character}, "", "", nil, sourcePath, nil, nil, nil)
}

// CompletionForSourceWithProjectImportsWithContext resolves imported function signatures from the source reader.
func CompletionForSourceWithProjectImportsWithContext(ctx context.Context, source string, line, character int, sourcePath string, resolveImport ReferenceImportResolver, readSource ReferenceSourceReader) []CompletionItem {
	return complete(ctx, source, Position{Line: line, Character: character}, "", sourcePath, nil, sourcePath, resolveImport, readSource, nil)
}

func complete(ctx context.Context, source string, position Position, projectRoot, entrypoint string, projectFiles fs.FS, sourcePath string, resolveImport ReferenceImportResolver, readSource ReferenceSourceReader, projectSnapshot *ProjectSemanticSnapshot) []CompletionItem {
	items := []CompletionItem{
		{Label: "let", Kind: 14, Detail: "キーワード", Documentation: "現在のモジュールで値を宣言します。"},
		{Label: "include", Kind: 14, Detail: "キーワード", Documentation: "別ファイルの出力を同じ Bundle へ追加します。"},
		{Label: "resource", Kind: 14, Detail: "キーワード", Documentation: "GVK を指定して Kubernetes リソースを宣言します。"},
		{Label: "update", Kind: 14, Detail: "キーワード", Documentation: "with 内で List の要素を一つ選び、更新します。"},
		{Label: "emit", Kind: 14, Detail: "キーワード", Documentation: "値をレンダリング結果へ追加します。"},
		{Label: "true", Kind: 14, Detail: "真偽値"},
		{Label: "false", Kind: 14, Detail: "真偽値"},
		{Label: "null", Kind: 14, Detail: "null値"},
	}
	lines := strings.Split(source, "\n")
	if position.Line < 0 || position.Line >= len(lines) {
		return items
	}
	runes := []rune(lines[position.Line])
	end := RuneIndexAtUTF16(runes, position.Character)
	start := end
	for start > 0 && IsIdentifierRune(runes[start-1]) {
		start--
	}
	prefix := string(runes[start:end])
	if start > 0 && resolveImport != nil && strings.TrimSpace(string(runes[:start])) == "" && strings.Contains(source, "include ") {
		if params := includeParameterCompletions(lines, position.Line, string(runes[:start]), entrypoint, prefix, resolveImport, readSource); len(params) > 0 {
			return params
		}
	}
	if fields := literalSelectorItems(lines, position.Line, runes, start, end); len(fields) > 0 {
		return fields
	}
	if matches := matchCaseItems(lines, position.Line, string(runes[:end])); len(matches) > 0 {
		return matches
	}
	if start > 0 && runes[start-1] == '.' {
		aliasStart := start - 1
		for aliasStart > 0 && IsIdentifierRune(runes[aliasStart-1]) {
			aliasStart--
		}
		alias := string(runes[aliasStart : start-1])
		candidate := slices.Clone(lines)
		candidate[position.Line] = string(runes[:start]) + "member" + string(runes[end:])
		if parsed, err := AnalyzeSource(strings.Join(candidate, "\n")); err == nil {
			offset, _ := offsetAtUTF16(source, position)
			if decl := parsed.importAt(alias, offset); decl != nil && decl.Include {
				return includeCompletions(entrypoint, decl, prefix, nil, resolveImport, readSource)
			}
			if decl := parsed.importAt(alias, offset); decl != nil && strings.HasPrefix(decl.ModulePath, "std:") {
				var members []CompletionItem
				for _, fn := range engine.StandardLibraryFunctions() {
					if fn.Module == decl.ModulePath && strings.HasPrefix(fn.Name, prefix) {
						members = append(members, CompletionItem{Label: fn.Name, Kind: 3, Detail: standardLibrarySignature(alias+"."+fn.Name, fn), Documentation: fn.Documentation})
					}
				}
				return members
			}
			rootStart := aliasStart
			for rootStart > 0 && (IsIdentifierRune(runes[rootStart-1]) || runes[rootStart-1] == '.') {
				rootStart--
			}
			name := string(runes[rootStart : start-1])
			var base syntax.Expr
			if name != "" && !strings.HasPrefix(name, ".") {
				base = &syntax.ReferenceExpr{ExprBase: syntax.ExprBase{Span: syntax.SourceSpan{Start: offset - len(prefix) - len(name) - 1, End: offset - len(prefix) - 1}}, Name: name}
			}
			VisitModuleExpressions(parsed.Module, func(expr syntax.Expr) {
				if index, ok := expr.(*syntax.IndexExpr); ok && index.Key.ExprSpan().Start == offset-len(prefix) {
					base = index.Base
				}
			})
			if base != nil {
				if fields := engine.ReferenceFields(parsed.Module, base); fields != nil {
					var members []CompletionItem
					for _, field := range fields {
						if strings.HasPrefix(field.Name, prefix) && IsMCLIdentifier(field.Name) {
							members = append(members, CompletionItem{Label: field.Name, Kind: 10, Detail: completionTypeName(field.Type)})
						}
					}
					return members
				}
			}
		}
	}
	index, cached := projectSnapshot.SemanticIndex(entrypoint)
	var parseErr error
	if !cached {
		index, parseErr = AnalyzeSource(source)
	}
	if parseErr == nil {
		for _, name := range index.VisibleDeclarationNames(position.Line + 1) {
			items = append(items, CompletionItem{Label: name, Kind: 6, Detail: "モジュール宣言"})
		}
	} else {
		for lineNumber, line := range lines {
			if lineNumber >= position.Line {
				break
			}
			if name, _, ok := DeclaredName(line); ok {
				items = append(items, CompletionItem{Label: name, Kind: 6, Detail: "モジュール宣言"})
			}
		}
	}
	if projectFiles != nil && resolveImport == nil && readSource == nil {
		resolveImport = func(importer, modulePath string) (string, bool) {
			return ResolveProjectImport(importer, modulePath, projectFiles)
		}
		readSource = func(path string) (string, bool) {
			data, err := fs.ReadFile(projectFiles, path)

			return string(data), err == nil
		}
	}
	if namedArguments := namedArgumentCompletions(source, position, start, entrypoint, resolveImport, readSource, projectSnapshot); len(namedArguments) != 0 {
		items = append(namedArguments, items...)
	}
	if offset, err := offsetAtUTF16(source, position); err == nil {
		var bindings []LocalBinding
		if parseErr != nil {
			bindings = PartialLocalBindings(source, offset)
		} else {
			bindings = index.VisibleLocalBindings(offset)
		}
		for _, binding := range bindings {
			items = append(items, CompletionItem{Label: binding.Name, Kind: 6, Detail: "ローカル変数"})
		}
	}
	for _, function := range engine.StandardLibraryFunctions() {
		if engine.IsPrelude(function.Name) && function.Module == "" {
			items = append(items, CompletionItem{Label: function.Name, Kind: 3, Detail: standardLibrarySignature(function.Name, function), Documentation: function.Documentation})
		}
	}
	if fields := schemaFieldCompletions(ctx, position, lines, runes, end, projectRoot, entrypoint, projectFiles, sourcePath); len(fields) != 0 {
		items = appendFieldCompletions(items, fields)
	}
	if fields := helmSchemaFieldCompletions(ctx, position, lines, runes, end, projectRoot, entrypoint, projectFiles, sourcePath); len(fields) != 0 {
		items = appendFieldCompletions(items, fields)
	}
	if fields := standardOptionCompletions(position, lines, runes, end); len(fields) != 0 {
		items = append(items, fields...)
	}
	if fields := kubernetesSchemaFieldCompletions(position, lines, runes, end); len(fields) != 0 {
		items = append(fields, items...)
	}
	filtered := make([]CompletionItem, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if strings.HasPrefix(item.Label, prefix) && !seen[item.Label] {
			filtered = append(filtered, item)
			seen[item.Label] = true
		}
	}

	return filtered
}

func standardOptionCompletions(position Position, lines []string, runes []rune, cursor int) []CompletionItem {
	line := lines[position.Line]
	const placeholder = "__mcl_option_completion__"
	start := cursor
	for start > 0 && IsIdentifierRune(runes[start-1]) {
		start--
	}
	lineRunes := []rune(line)
	replacement := placeholder
	hasAssignment := cursor < len(lineRunes) && lineRunes[cursor] == ':'
	if !hasAssignment {
		replacement += ": null"
	}
	candidateLines := slices.Clone(lines)
	candidateLines[position.Line] = string(lineRunes[:start]) + replacement + string(lineRunes[cursor:])
	index, err := AnalyzeSource(strings.Join(candidateLines, "\n"))
	if err != nil {
		return nil
	}
	var fields []engine.TypeField
	usedOptions := make(map[string]bool)
	VisitModuleExpressions(index.Module, func(expression syntax.Expr) {
		call, ok := expression.(*syntax.CallExpr)
		if !ok || len(call.Arguments) != 2 {
			return
		}
		callee, ok := call.Callee.(*syntax.ReferenceExpr)
		if !ok {
			return
		}
		alias, member, qualified := strings.Cut(callee.Name, ".")
		imp := index.importAt(alias, callee.ExprSpan().Start)
		if !qualified || imp == nil {
			return
		}
		options, ok := call.Arguments[1].(*syntax.MapExpr)
		if !ok {
			return
		}
		if !slices.ContainsFunc(options.Entries, func(entry syntax.ExprMapEntry) bool { return entry.Key == placeholder }) {
			return
		}
		switch {
		case imp.ModulePath == "std:helm" && member == "render":
			fields = engine.HelmRenderOptionFields()
		case imp.ModulePath == "std:lifecycle" && member == "attach":
			fields = engine.LifecycleOptionFields()
		default:
			return
		}
		for _, entry := range options.Entries {
			if entry.Key == placeholder {
				continue
			}
			usedOptions[entry.Key] = true
		}
	})
	if len(fields) == 0 {
		return nil
	}

	items := make([]CompletionItem, 0, len(fields))
	for _, field := range fields {
		if usedOptions[field.Name] {
			continue
		}
		insertText := field.Name + ": "
		if hasAssignment {
			insertText = field.Name
		}
		items = append(items, CompletionItem{
			Label: field.Name, Kind: 10, InsertText: insertText, Detail: completionTypeName(field.Type),
		})
	}

	return items
}

func completionTypeName(typeExpr engine.ResolvedType) string {
	if len(typeExpr.Options) != 0 {
		values := make([]string, 0, len(typeExpr.Options))
		for _, option := range typeExpr.Options {
			if option.StringLiteralKnown {
				values = append(values, option.StringLiteral)
			}
		}
		if len(values) != 0 {
			return strings.Join(values, " | ")
		}

		return "String"
	}
	if typeExpr.Name == "List" && typeExpr.Element != nil {
		return "List<" + completionTypeName(*typeExpr.Element) + ">"
	}
	if typeExpr.Name == "Map" && typeExpr.Element != nil {
		return "Map<String, " + completionTypeName(*typeExpr.Element) + ">"
	}

	return typeExpr.Name
}

func namedArgumentCompletions(source string, position Position, prefixStart int, entrypoint string, resolveImport ReferenceImportResolver, readSource ReferenceSourceReader, projectSnapshot *ProjectSemanticSnapshot) []CompletionItem {
	lines := strings.Split(source, "\n")
	if position.Line < 0 || position.Line >= len(lines) {
		return nil
	}
	runes := []rune(lines[position.Line])
	startCharacter := len(utf16.Encode(runes[:prefixStart]))
	startOffset, err := offsetAtUTF16(source, Position{Line: position.Line, Character: startCharacter})
	if err != nil {
		return nil
	}
	cursor := RuneIndexAtUTF16(runes, position.Character)
	tokenEnd := cursor
	for tokenEnd < len(runes) && IsIdentifierRune(runes[tokenEnd]) {
		tokenEnd++
	}
	endCharacter := len(utf16.Encode(runes[:tokenEnd]))
	endOffset, err := offsetAtUTF16(source, Position{Line: position.Line, Character: endCharacter})
	if err != nil || startOffset > endOffset {
		return nil
	}
	following := strings.TrimLeft(source[endOffset:], " \t\r\n")
	nameContext := strings.HasPrefix(following, "=")
	if !nameContext {
		before := strings.TrimRight(source[:startOffset], " \t\r\n")
		after := strings.TrimLeft(source[endOffset:], " \t\r\n")
		nameContext = len(before) > 0 && (before[len(before)-1] == '(' || before[len(before)-1] == ',') && len(after) > 0 && (after[0] == ')' || after[0] == ',')
	}
	if !nameContext {
		return nil
	}
	const placeholder = "__mcl_named_argument_completion__"
	placeholderArgument := placeholder
	hasAssignment := strings.HasPrefix(following, "=")
	if !hasAssignment {
		placeholderArgument += " = null"
	}
	candidate := source[:startOffset] + placeholderArgument + source[endOffset:]
	index, err := AnalyzeSource(candidate)
	cursorOffset := startOffset + len(placeholder)
	if err != nil {
		if candidateWithComma, inserted := addCompletionArgumentComma(candidate, cursorOffset); inserted {
			candidate = candidateWithComma
			index, err = AnalyzeSource(candidate)
		}
	}
	if err != nil {
		return nil
	}
	selected := innermostCall(index, cursorOffset)
	if selected == nil {
		return nil
	}
	signature := resolveSignature(index, selected, candidate, entrypoint, resolveImport, readSource, projectSnapshot)
	parameters := signature.parameters
	currentArgument := -1
	for argumentIndex, argument := range selected.Arguments {
		if argumentIndex < len(selected.ArgumentNameSpans) && spanContains(selected.ArgumentNameSpans[argumentIndex], cursorOffset) || spanContains(argument.ExprSpan(), cursorOffset) {
			currentArgument = argumentIndex

			break
		}
	}
	if currentArgument < 0 {
		return nil
	}
	names := slices.Clone(selected.ArgumentNames)
	var items []CompletionItem
	for _, parameter := range parameters {
		if parameter.Default == nil {
			continue
		}
		names[currentArgument] = parameter.Name
		if !engine.ValidCallArguments(parameters, names) {
			continue
		}
		insertText := parameter.Name + " = "
		if hasAssignment {
			insertText = parameter.Name
		}
		items = append(items, CompletionItem{Label: parameter.Name, Kind: 5, InsertText: insertText, Detail: "名前付き引数"})
	}

	return items
}

func addCompletionArgumentComma(source string, anchor int) (string, bool) {
	tokens, err := syntax.Lex(source)
	if err != nil {
		return "", false
	}
	type delimiter struct {
		text string
		span syntax.SourceSpan
	}
	var open []delimiter
	for _, token := range tokens {
		if token.Kind != syntax.TokenLexeme || token.Lexeme.Kind != syntax.LexemeSymbol || token.Span.Start >= anchor {
			continue
		}
		text := source[token.Span.Start:token.Span.End]
		switch text {
		case "(", "[", "{":
			open = append(open, delimiter{text: text, span: token.Span})
		case ")", "]", "}":
			if len(open) != 0 && matchingDelimiter(open[len(open)-1].text, text) {
				open = open[:len(open)-1]
			}
		}
	}
	if len(open) == 0 || open[len(open)-1].text != "(" {
		return "", false
	}

	depth := make([]string, 0, 4)
	argumentEnd := anchor
	for _, token := range tokens {
		if token.Kind != syntax.TokenLexeme || token.Span.Start <= open[len(open)-1].span.Start {
			continue
		}
		text := source[token.Span.Start:token.Span.End]
		if token.Lexeme.Kind != syntax.LexemeSymbol {
			if token.Span.Start >= anchor && len(depth) == 0 {
				argumentEnd = token.Span.End
			}

			continue
		}
		switch text {
		case "(", "[", "{":
			depth = append(depth, text)
			if token.Span.Start >= anchor {
				argumentEnd = token.Span.End
			}
		case ",":
			if token.Span.Start >= anchor && len(depth) == 0 {
				return source, false
			}
		case ")", "]", "}":
			if len(depth) == 0 {
				if text != ")" || !strings.Contains(source[argumentEnd:token.Span.Start], "\n") {
					return "", false
				}

				return source[:argumentEnd] + "," + source[argumentEnd:], true
			}
			if matchingDelimiter(depth[len(depth)-1], text) {
				depth = depth[:len(depth)-1]
				if token.Span.Start >= anchor && len(depth) == 0 {
					argumentEnd = token.Span.End
				}
			}
		default:
			if token.Span.Start >= anchor && len(depth) == 0 {
				argumentEnd = token.Span.End
			}
		}
	}

	return "", false
}

func matchingDelimiter(open, closing string) bool {
	switch open {
	case "(":
		return closing == ")"
	case "[":
		return closing == "]"
	case "{":
		return closing == "}"
	default:
		return false
	}
}

func schemaFieldCompletions(ctx context.Context, position Position, lines []string, runes []rune, cursor int, projectRoot, entrypoint string, projectFiles fs.FS, sourcePath string) []string {
	line := lines[position.Line]
	indent := len(line) - len(strings.TrimLeft(line, " "))
	if indent == 0 || strings.Contains(string(runes[:cursor]), ":") {
		return nil
	}
	const placeholder = "__mcl_completion__"
	candidateLines := slices.Clone(lines[:position.Line+1])
	candidateLines[len(candidateLines)-1] = strings.Repeat(" ", indent) + placeholder + ": null"
	if projectFiles != nil {
		fields, _ := engine.SchemaFieldCompletionsWithErrorForProjectFSWithContext(ctx, projectRoot, entrypoint, strings.Join(candidateLines, "\n"), placeholder, projectFiles)

		return fields
	}
	if sourcePath != "" {
		fields, _ := engine.SchemaFieldCompletionsWithContext(ctx, sourcePath, strings.Join(candidateLines, "\n"), placeholder)

		return fields
	}

	return nil
}

func helmSchemaFieldCompletions(ctx context.Context, position Position, lines []string, runes []rune, cursor int, projectRoot, entrypoint string, projectFiles fs.FS, sourcePath string) []string {
	line := lines[position.Line]
	indent := len(line) - len(strings.TrimLeft(line, " "))
	if indent == 0 || strings.Contains(string(runes[:cursor]), ":") {
		return nil
	}
	const placeholder = "__mcl_helm_completion__"
	candidateLines := slices.Clone(lines)
	candidateLines[position.Line] = strings.Repeat(" ", indent) + placeholder + ": null"

	if projectFiles != nil {
		return engine.HelmSchemaFieldCompletionsForProjectFSWithContext(ctx, projectRoot, entrypoint, strings.Join(candidateLines, "\n"), placeholder, projectFiles)
	}
	if sourcePath != "" {
		return engine.HelmSchemaFieldCompletionsWithContext(ctx, sourcePath, strings.Join(candidateLines, "\n"), placeholder)
	}

	return nil
}

func kubernetesSchemaFieldCompletions(position Position, lines []string, runes []rune, cursor int) []CompletionItem {
	line := lines[position.Line]
	indent := len(line) - len(strings.TrimLeft(line, " "))
	if indent == 0 {
		return nil
	}
	const placeholder = "__mcl_kubernetes_completion__"
	key, rawValue, completingValue := strings.Cut(strings.TrimSpace(string(runes[:cursor])), ":")
	key = strings.TrimSpace(key)
	if completingValue && !IsMCLIdentifier(key) {
		return nil
	}
	candidateLines := slices.Clone(lines[:position.Line+1])
	candidateLines[len(candidateLines)-1] = strings.Repeat(" ", indent) + placeholder + ": null"
	fields := engine.KubernetesSchemaCompletionDetails(strings.Join(candidateLines, "\n"), placeholder)
	items := make([]CompletionItem, 0, len(fields))
	for _, field := range fields {
		if completingValue {
			if field.Name == key {
				for _, text := range field.Enum {
					insert := strconv.Quote(text)
					if strings.HasPrefix(strings.TrimSpace(rawValue), "\"") {
						insert = text
					}
					items = append(items, CompletionItem{Label: text, InsertText: insert, Kind: 20, Detail: field.Type, Documentation: field.Description})
				}
			}
			continue
		}
		item := CompletionItem{Label: field.Name, Kind: 10, Detail: field.Type, Documentation: field.Description}
		if !IsMCLIdentifier(field.Name) {
			item.InsertText = strconv.Quote(field.Name)
		}
		if len(field.Enum) > 0 {
			item.Detail += " (" + strings.Join(field.Enum, " | ") + ")"
		}
		items = append(items, item)
	}
	return items
}

func appendFieldCompletions(items []CompletionItem, fields []string) []CompletionItem {
	existing := make(map[string]struct{}, len(items))
	for _, item := range items {
		existing[item.Label] = struct{}{}
	}
	for _, field := range fields {
		if _, ok := existing[field]; ok {
			continue
		}
		item := CompletionItem{Label: field, Kind: 10, Detail: "スキーマフィールド"}
		if !IsMCLIdentifier(field) {
			item.InsertText = strconv.Quote(field)
		}
		items = append(items, item)
		existing[field] = struct{}{}
	}

	return items
}

func offsetAtUTF16(source string, position Position) (int, error) {
	return sourceindex.New(source).OffsetAt(sourceindex.Position{Line: position.Line, Character: position.Character})
}

func matchCaseItems(lines []string, line int, before string) []CompletionItem {
	trimmed := strings.TrimLeft(before, " ")
	if !strings.HasPrefix(trimmed, "case ") && trimmed != "" {
		return nil
	}
	if !strings.Contains(strings.Join(lines[:line], "\n"), "match ") {
		return nil
	}
	indent := before[:len(before)-len(trimmed)]
	if len(indent) == 0 {
		return nil
	}
	const marker = "__mcl_case_completion__"
	candidate := slices.Clone(lines)
	candidate[line] = indent + "case \"" + marker + "\":\n" + indent + "  null"
	index, err := AnalyzeSource(strings.Join(candidate, "\n"))
	if err != nil {
		return nil
	}
	var items []CompletionItem
	VisitModuleExpressions(index.Module, func(expression syntax.Expr) {
		match, ok := expression.(*syntax.MatchExpr)
		if !ok || !slices.ContainsFunc(match.Cases, func(arm syntax.MatchCase) bool { return arm.Tag == marker }) {
			return
		}
		for _, tag := range engine.UnhandledMatchTags(index.Module, match) {
			insert := strconv.Quote(tag) + ":"
			if trimmed == "" {
				insert = "case " + insert
			}
			if strings.HasPrefix(trimmed, "case \"") {
				insert = strings.TrimPrefix(insert, "\"")
			}
			items = append(items, CompletionItem{Label: tag, InsertText: insert, Detail: "未処理のケース", Kind: 12})
		}
	})
	return items
}

// Fill the selector with a non-identifier literal so it remains an IndexExpr.
// Do not suggest a field for a list literal or an arbitrary computed key.
func literalSelectorItems(lines []string, line int, runes []rune, start, end int) []CompletionItem {
	before := string(runes[:start])
	quoted := strings.HasSuffix(before, "[\"")
	if !quoted && (!strings.HasSuffix(before, "[") || start != end) {
		return nil
	}
	const marker = "__mcl.key.completion__"
	tail := string(runes[end:])
	closing := "]"
	if quoted && strings.HasPrefix(tail, "\"") {
		tail = tail[1:]
	}
	if strings.HasPrefix(tail, "]") {
		closing = ""
		tail = tail[1:]
	}
	candidate := slices.Clone(lines)
	candidate[line] = strings.TrimSuffix(before, "\"") + strconv.Quote(marker) + "]" + tail
	module, err := syntax.ParseAST(strings.Join(candidate, "\n"))
	if err != nil {
		return nil
	}
	var items []CompletionItem
	VisitModuleExpressions(module, func(expr syntax.Expr) {
		index, ok := expr.(*syntax.IndexExpr)
		if !ok {
			return
		}
		key, ok := index.Key.(*syntax.StringExpr)
		if !ok || key.Value != marker {
			return
		}
		for _, field := range engine.ReferenceFields(module, index.Base) {
			if !strings.HasPrefix(field.Name, string(runes[start:end])) {
				continue
			}
			insert := strconv.Quote(field.Name)
			if quoted {
				insert = insert[1:]
				if end < len(runes) && runes[end] == '"' {
					insert = strings.TrimSuffix(insert, "\"")
					closing = ""
				}
			}
			items = append(items, CompletionItem{Label: field.Name, InsertText: insert + closing, Kind: 10, Detail: completionTypeName(field.Type)})
		}
	})
	return items
}
