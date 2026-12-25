package languageservice

import (
	"fmt"
	"io/fs"
	"path"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/engine"
	"github.com/manifest-configuration-language/mcl/internal/sourceindex"
	"github.com/manifest-configuration-language/mcl/internal/syntax"
)

// NavigationParams identifies a source position in a project-relative MCL file.
type NavigationParams struct {
	Entrypoint string
	Source     string
	Line       int
	Character  int
}

// SourceRange is a source range in zero-based UTF-16 coordinates.
type SourceRange struct {
	Start Position `json:"start"`
	End   Position `json:"end"`
}

// Definition points to a declaration inside the in-memory project.
type Definition struct {
	Path  string      `json:"path"`
	Range SourceRange `json:"range"`
}

// Hover contains declaration information that is present in source syntax.
type Hover struct {
	Contents        string                        `json:"contents"`
	Documentation   string                        `json:"documentation,omitempty"`
	Range           SourceRange                   `json:"range"`
	StandardLibrary *StandardLibraryFunctionHover `json:"standardLibrary,omitempty"`
}

// DocumentLink identifies a clickable module path reference inside an MCL source file.
type DocumentLink struct {
	Range   SourceRange `json:"range"`
	Path    string      `json:"path"`
	Tooltip string      `json:"tooltip,omitempty"`
}

// DocumentSymbol describes a top-level declaration for editor outlines and breadcrumbs.
type DocumentSymbol struct {
	Name           string      `json:"name"`
	Detail         string      `json:"detail,omitempty"`
	Kind           int         `json:"kind"`
	Range          SourceRange `json:"range"`
	SelectionRange SourceRange `json:"selectionRange"`
}

// StandardLibraryFunctionHover identifies a standard-library function without parsing its display text.
type StandardLibraryFunctionHover struct {
	Module string `json:"module"`
	Name   string `json:"name"`
}

// DefinitionForProjectFS finds a local or imported declaration without reading host files.
func DefinitionForProjectFS(params NavigationParams, projectFiles fs.FS) *Definition {
	snapshot, _, ok := projectSourceSnapshot(params, projectFiles)
	if !ok {
		return nil
	}
	return DefinitionForSnapshot(snapshot, params.Entrypoint, Position{Line: params.Line, Character: params.Character})
}

// DefinitionForSnapshot finds a local or imported declaration using cached snapshot ASTs.
func DefinitionForSnapshot(snapshot *ProjectSemanticSnapshot, path string, position Position) *Definition {
	params, ok := navigationParamsForSnapshot(snapshot, path, position)
	if !ok {
		return nil
	}
	resolved, ok := navigationTarget(params, snapshot)
	if !ok {
		return nil
	}

	return &Definition{Path: resolved.path, Range: SourceRangeAt(resolved.source, resolved.Span)}
}

// TypeDefinitionForSnapshot jumps to the user-defined type declaration referenced by
// a function return type, parameter/variable annotation, or inferred binding type.
func TypeDefinitionForSnapshot(snapshot *ProjectSemanticSnapshot, path string, position Position) *Definition {
	params, ok := navigationParamsForSnapshot(snapshot, path, position)
	if !ok {
		return nil
	}
	resolved, ok := navigationTarget(params, snapshot)
	if !ok {
		return nil
	}
	targetModule, hasModule := snapshot.Module(resolved.path)
	if !hasModule {
		return nil
	}
	var candidateNames []string
	switch declaration := resolved.node.(type) {
	case *syntax.FunctionDeclaration:
		if declaration.Function != nil && declaration.Function.ReturnType != nil {
			collectTypeExprNames(*declaration.Function.ReturnType, &candidateNames)
		}
	case *syntax.LetDeclaration:
		if declaration.Annotation != nil {
			collectTypeExprNames(*declaration.Annotation, &candidateNames)
		} else if _, names, inferred := engine.InferredBindingType(targetModule, declaration.Name, declaration.NameSpan.Start); inferred {
			candidateNames = append(candidateNames, names...)
		}
	case *syntax.TypeDeclaration:
		if declaration.TypeSpec != nil {
			collectTypeExprNames(*declaration.TypeSpec, &candidateNames)
		}
		if len(candidateNames) == 0 {
			return &Definition{Path: resolved.path, Range: SourceRangeAt(resolved.source, resolved.Span)}
		}
	default:
		if resolved.Span.Start >= 0 && resolved.Span.End <= len(resolved.source) && resolved.Span.Start < resolved.Span.End {
			name := resolved.source[resolved.Span.Start:resolved.Span.End]
			if _, names, inferred := engine.InferredBindingType(targetModule, name, resolved.Span.Start); inferred {
				candidateNames = append(candidateNames, names...)
			}
		}
	}
	for _, typeName := range candidateNames {
		if def := resolveNamedTypeDefinition(snapshot, resolved.path, targetModule, typeName); def != nil {
			return def
		}
	}
	return nil
}

func collectTypeExprNames(expr syntax.TypeExpr, out *[]string) {
	if expr.Name != "" && !isBuiltinTypeName(expr.Name) {
		*out = append(*out, expr.Name)
	}
	if expr.Element != nil {
		collectTypeExprNames(*expr.Element, out)
	}
	for _, arg := range expr.Arguments {
		collectTypeExprNames(arg, out)
	}
	for _, opt := range expr.Options {
		collectTypeExprNames(opt, out)
	}
}

func isBuiltinTypeName(name string) bool {
	switch name {
	case "String", "Int", "Float", "Bool", "Null", "Any", "List", "Map", "Option", "Node":
		return true
	default:
		return false
	}
}

func resolveNamedTypeDefinition(snapshot *ProjectSemanticSnapshot, modulePath string, module syntax.ModuleAST, typeName string) *Definition {
	if alias, member, qualified := strings.Cut(typeName, "."); qualified {
		imp := findUniqueImport(module, alias)
		if imp == nil || strings.HasPrefix(imp.ModulePath, "std:") {
			return nil
		}
		targetPath, ok := snapshot.ResolveImport(modulePath, imp.ModulePath)
		if !ok {
			return nil
		}
		targetSource, exists := snapshot.Source(targetPath)
		if !exists {
			return nil
		}
		targetModule, exists := snapshot.Module(targetPath)
		if !exists {
			return nil
		}
		idx := TopLevelTypeDefinition(targetModule, member)
		if idx < 0 {
			return nil
		}
		decl := targetModule.Nodes[idx]
		if !ASTDeclarationExported(decl) {
			return nil
		}
		_, _, span, ok := ASTDeclarationInfo(decl)
		if !ok {
			return nil
		}
		return &Definition{Path: targetPath, Range: SourceRangeAt(targetSource, span)}
	}
	idx := TopLevelTypeDefinition(module, typeName)
	if idx < 0 {
		return nil
	}
	source, exists := snapshot.Source(modulePath)
	if !exists {
		return nil
	}
	_, _, span, ok := ASTDeclarationInfo(module.Nodes[idx])
	if !ok {
		return nil
	}
	return &Definition{Path: modulePath, Range: SourceRangeAt(source, span)}
}

// HoverForProjectFS returns syntax-level declaration information from the in-memory project.
func HoverForProjectFS(params NavigationParams, projectFiles fs.FS) *Hover {
	snapshot, _, ok := projectSourceSnapshot(params, projectFiles)
	if !ok {
		return nil
	}
	return HoverForSnapshot(snapshot, params.Entrypoint, Position{Line: params.Line, Character: params.Character})
}

// HoverForSnapshot returns syntax-level declaration information using cached snapshot ASTs.
func HoverForSnapshot(snapshot *ProjectSemanticSnapshot, path string, position Position) *Hover {
	params, ok := navigationParamsForSnapshot(snapshot, path, position)
	if !ok {
		return nil
	}
	resolved, ok := navigationTarget(params, snapshot)
	if !ok {
		return standardLibraryHover(params, snapshot)
	}
	contents := ""
	documentation := ""
	if resolved.node != nil {
		contents = DeclarationHover(resolved.node, resolved.source)
		if decl, isLet := resolved.node.(*syntax.LetDeclaration); isLet && decl.Annotation == nil {
			if targetModule, ok := snapshot.Module(resolved.path); ok {
				if inferred, _, hasType := engine.InferredBindingType(targetModule, decl.Name, decl.NameSpan.Start); hasType {
					contents += ": " + inferred
				}
			}
		}
		documentation = LeadingDocComment(resolved.source, resolved.node)
	} else if resolved.Span.Start >= 0 && resolved.Span.End <= len(resolved.source) && resolved.Span.Start < resolved.Span.End {
		name := resolved.source[resolved.Span.Start:resolved.Span.End]
		contents = "local " + name
		if targetModule, ok := snapshot.Module(resolved.path); ok {
			if inferred, _, hasType := engine.InferredBindingType(targetModule, name, resolved.Span.Start); hasType {
				contents += ": " + inferred
			} else if curModule, ok := snapshot.Module(path); ok {
				if offset, err := sourceindex.New(params.Source).OffsetAt(sourceindex.Position{Line: position.Line, Character: position.Character}); err == nil {
					ref := &syntax.ReferenceExpr{ExprBase: syntax.ExprBase{Span: syntax.SourceSpan{Start: offset, End: offset + len(name)}}, Name: name}
					if inferred, _, hasType := engine.ReferenceType(curModule, ref); hasType {
						contents += ": " + inferred
					}
				}
			}
		}
	}
	if contents == "" {
		return nil
	}

	return &Hover{Contents: contents, Documentation: documentation, Range: SourceRangeAt(resolved.source, resolved.Span)}
}

func navigationParamsForSnapshot(snapshot *ProjectSemanticSnapshot, path string, position Position) (NavigationParams, bool) {
	if snapshot == nil {
		return NavigationParams{}, false
	}
	source, exists := snapshot.Source(path)
	if !exists {
		return NavigationParams{}, false
	}
	return NavigationParams{Entrypoint: path, Source: source, Line: position.Line, Character: position.Character}, true
}

func standardLibraryHover(params NavigationParams, snapshot *ProjectSemanticSnapshot) *Hover {
	if snapshot == nil || params.Entrypoint == "" {
		return nil
	}
	index, exists := snapshot.SemanticIndex(params.Entrypoint)
	if !exists {
		return nil
	}
	offset, err := sourceindex.New(params.Source).OffsetAt(sourceindex.Position{
		Line: params.Line, Character: params.Character,
	})
	if err != nil {
		return nil
	}

	for _, reference := range index.Qualified {
		if !spanContains(reference.Span, offset) || index.LocalAt(reference.Alias, reference.Span.Start).Found {
			continue
		}
		for _, node := range index.Module.Nodes {
			declaration, ok := node.(*syntax.ImportDeclaration)
			if !ok || declaration.Name != reference.Alias || !strings.HasPrefix(declaration.ModulePath, "std:") {
				continue
			}
			function, found := standardLibraryFunction(declaration.ModulePath, reference.Member)
			if !found {
				continue
			}

			return &Hover{
				Contents:        standardLibrarySignature(reference.Alias+"."+function.Name, function),
				Documentation:   function.Documentation,
				Range:           SourceRangeAt(params.Source, reference.Span),
				StandardLibrary: &StandardLibraryFunctionHover{Module: declaration.ModulePath, Name: function.Name},
			}
		}
	}

	for _, reference := range index.References {
		if !spanContains(reference.Span, offset) {
			continue
		}
		if index.LocalAt(reference.Name, offset).Found || index.ResolveTopLevel(reference.Name, offset, false) >= 0 {
			continue
		}
		function, found := standardLibraryFunction("", reference.Name)
		if !found {
			continue
		}

		return &Hover{
			Contents:        standardLibrarySignature(function.Name, function),
			Documentation:   function.Documentation,
			Range:           SourceRangeAt(params.Source, reference.Span),
			StandardLibrary: &StandardLibraryFunctionHover{Module: "", Name: function.Name},
		}
	}

	return nil
}

func standardLibraryFunction(module, name string) (engine.StandardLibraryFunction, bool) {
	return engine.LookupStandardLibraryFunction(module, name)
}

func standardLibrarySignature(name string, function engine.StandardLibraryFunction) string {
	parameters := make([]string, 0, len(function.Parameters))
	for i, param := range function.Parameters {
		if i < len(function.ParameterTypes) && function.ParameterTypes[i] != "" {
			parameters = append(parameters, param+": "+function.ParameterTypes[i])
			continue
		}
		parameters = append(parameters, param)
	}
	signature := fmt.Sprintf("%s(%s)", name, strings.Join(parameters, ", "))
	if function.ReturnType != "" {
		signature += " -> " + function.ReturnType
	}
	return signature
}

type navigationResult struct {
	path   string
	source string
	Span   syntax.SourceSpan
	node   syntax.ASTNode
}

func navigationTarget(params NavigationParams, snapshot *ProjectSemanticSnapshot) (navigationResult, bool) {
	if snapshot == nil || params.Entrypoint == "" {
		return navigationResult{}, false
	}
	index, exists := snapshot.SemanticIndex(params.Entrypoint)
	if !exists {
		return navigationResult{}, false
	}
	position := sourceindex.Position{Line: params.Line, Character: params.Character}
	offset, err := sourceindex.New(params.Source).OffsetAt(position)
	if err != nil {
		return navigationResult{}, false
	}
	if target, ok := importPathTarget(index, params.Entrypoint, offset, snapshot); ok {
		return target, true
	}
	if target, ok := includeTarget(index, params.Entrypoint, offset, snapshot); ok {
		return target, true
	}
	for _, reference := range index.NamedArguments {
		if spanContains(reference.Span, offset) {
			return navigationResult{path: params.Entrypoint, source: params.Source, Span: reference.Declaration}, true
		}
	}
	for _, reference := range namedArgumentReferencesForSnapshot(params.Entrypoint, index, snapshot.ResolveImport, snapshot.Source, snapshot) {
		if spanContains(reference.Span, offset) {
			targetSource, exists := snapshot.Source(reference.DeclarationPath)
			if !exists {
				return navigationResult{}, false
			}
			targetModule, exists := snapshot.Module(reference.DeclarationPath)
			if !exists {
				return navigationResult{}, false
			}
			for _, node := range targetModule.Nodes {
				if function, ok := node.(*syntax.FunctionDeclaration); ok && function.Exported && function.Function != nil {
					for _, parameter := range function.Function.Parameters {
						if parameter.Span == reference.Declaration {
							return navigationResult{path: reference.DeclarationPath, source: targetSource, Span: reference.Declaration, node: function}, true
						}
					}
				}
			}

			return navigationResult{path: reference.DeclarationPath, source: targetSource, Span: reference.Declaration}, true
		}
	}
	if target, found := importedNavigationTarget(params, snapshot, index, offset); found {
		return target, true
	}
	for _, binding := range index.VisibleLocalBindings(offset) {
		if spanContains(binding.Declaration, offset) {
			return navigationResult{path: params.Entrypoint, source: params.Source, Span: binding.Declaration}, true
		}
	}
	for _, node := range index.Module.Nodes {
		_, _, span, ok := ASTDeclarationInfo(node)
		if ok && spanContains(span, offset) {
			return navigationResult{path: params.Entrypoint, source: params.Source, Span: span, node: node}, true
		}
	}
	for _, reference := range index.References {
		if !spanContains(reference.Span, offset) {
			continue
		}
		if local := index.LocalAt(reference.Name, offset); local.Found {
			return navigationResult{path: params.Entrypoint, source: params.Source, Span: local.Binding.Declaration}, true
		}
		declarationIndex := index.ResolveTopLevel(reference.Name, offset, reference.TypeName)
		if declarationIndex >= 0 {
			node := index.Module.Nodes[declarationIndex]
			_, _, span, ok := ASTDeclarationInfo(node)
			if ok {
				return navigationResult{path: params.Entrypoint, source: params.Source, Span: span, node: node}, true
			}
		}
	}

	return navigationResult{}, false
}

func importedNavigationTarget(params NavigationParams, snapshot *ProjectSemanticSnapshot, index *SemanticIndex, offset int) (navigationResult, bool) {
	references := append(append([]QualifiedReference(nil), index.Qualified...), index.QualifiedType...)
	for _, reference := range references {
		if index.LocalAt(reference.Alias, reference.Span.Start).Found {
			continue
		}
		if aliasSpan, ok := qualifiedAliasSpan(params.Source, reference.Alias, reference.Span); ok && spanContains(aliasSpan, offset) {
			if declaration := findUniqueImport(index.Module, reference.Alias); declaration != nil {
				return navigationResult{
					path:   params.Entrypoint,
					source: params.Source,
					Span:   declaration.NameSpan,
					node:   declaration,
				}, true
			}
			continue
		}
		if !spanContains(reference.Span, offset) {
			continue
		}
		for _, node := range index.Module.Nodes {
			declaration, ok := node.(*syntax.ImportDeclaration)
			if !ok || declaration.Name != reference.Alias || strings.HasPrefix(declaration.ModulePath, "std:") {
				continue
			}
			targetPath, resolved := snapshot.ResolveImport(params.Entrypoint, declaration.ModulePath)
			if !resolved {
				return navigationResult{}, false
			}
			source, exists := snapshot.Source(targetPath)
			if !exists {
				return navigationResult{}, false
			}
			module, exists := snapshot.Module(targetPath)
			if !exists {
				return navigationResult{}, false
			}
			var result navigationResult
			found := false
			for _, candidate := range module.Nodes {
				name, _, span, valid := ASTDeclarationInfo(candidate)
				if !valid || name != reference.Member || !ASTDeclarationExported(candidate) {
					continue
				}
				if found {
					return navigationResult{}, false
				}
				result = navigationResult{path: targetPath, source: source, Span: span, node: candidate}
				found = true
			}

			return result, found
		}
	}

	return navigationResult{}, false
}

func findUniqueImport(module syntax.ModuleAST, alias string) *syntax.ImportDeclaration {
	var found *syntax.ImportDeclaration
	for _, node := range module.Nodes {
		declaration, ok := node.(*syntax.ImportDeclaration)
		if !ok || declaration.Name != alias {
			continue
		}
		if found != nil {
			return nil
		}
		found = declaration
	}
	return found
}

func importPathTarget(index *SemanticIndex, entrypoint string, offset int, snapshot *ProjectSemanticSnapshot) (navigationResult, bool) {
	for _, node := range index.Module.Nodes {
		declaration, ok := node.(*syntax.ImportDeclaration)
		if !ok || declaration.Text || strings.HasPrefix(declaration.ModulePath, "std:") {
			continue
		}
		if !spanContains(declaration.ModulePathSpan, offset) {
			continue
		}
		target, ok := snapshot.ResolveImport(entrypoint, declaration.ModulePath)
		if !ok {
			continue
		}
		source, exists := snapshot.Source(target)
		if !exists {
			continue
		}
		return navigationResult{path: target, source: source}, true
	}
	return navigationResult{}, false
}

// DocumentLinksForSnapshot returns clickable links for resolved import and include paths.
func DocumentLinksForSnapshot(snapshot *ProjectSemanticSnapshot, path string) []DocumentLink {
	if snapshot == nil || path == "" {
		return nil
	}
	source, exists := snapshot.Source(path)
	if !exists {
		return nil
	}
	module, exists := snapshot.Module(path)
	if !exists {
		return nil
	}
	var links []DocumentLink
	for _, node := range module.Nodes {
		declaration, ok := node.(*syntax.ImportDeclaration)
		if !ok || declaration.Text || strings.HasPrefix(declaration.ModulePath, "std:") {
			continue
		}
		span := unquotedSpan(source, declaration.ModulePathSpan)
		if span.End <= span.Start {
			continue
		}
		target, resolved := snapshot.ResolveImport(path, declaration.ModulePath)
		if !resolved {
			continue
		}
		links = append(links, DocumentLink{
			Range:   SourceRangeAt(source, span),
			Path:    target,
			Tooltip: declaration.ModulePath,
		})
	}
	return links
}

func unquotedSpan(source string, span syntax.SourceSpan) syntax.SourceSpan {
	if span.Start < 0 || span.End > len(source) || span.End <= span.Start {
		return span
	}
	if span.End-span.Start >= 2 && source[span.Start] == '"' && source[span.End-1] == '"' {
		return syntax.SourceSpan{Start: span.Start + 1, End: span.End - 1}
	}
	return span
}

// DocumentSymbolsForSnapshot returns top-level declarations for editor outlines.
func DocumentSymbolsForSnapshot(snapshot *ProjectSemanticSnapshot, path string) []DocumentSymbol {
	if snapshot == nil || path == "" {
		return nil
	}
	source, exists := snapshot.Source(path)
	if !exists {
		return nil
	}
	module, exists := snapshot.Module(path)
	if !exists {
		return nil
	}
	const (
		symbolKindModule   = 2
		symbolKindFunction = 12
		symbolKindVariable = 13
		symbolKindConstant = 14
		symbolKindStruct   = 23
		symbolKindEvent    = 24
	)
	symbols := make([]DocumentSymbol, 0, len(module.Nodes))
	for _, node := range module.Nodes {
		name, _, nameSpan, ok := ASTDeclarationInfo(node)
		if !ok || strings.TrimSpace(name) == "" || nameSpan.End <= nameSpan.Start {
			continue
		}
		fullSpan := astNodeSpan(node)
		if fullSpan.End <= fullSpan.Start || fullSpan.Start > nameSpan.Start || fullSpan.End < nameSpan.End {
			fullSpan = nameSpan
		}
		kind := symbolKindVariable
		detail := ""
		switch declaration := node.(type) {
		case *syntax.ImportDeclaration:
			kind = symbolKindModule
			detail = declaration.ModulePath
		case *syntax.TypeDeclaration:
			kind = symbolKindStruct
			detail = TypeText(source, declaration.TypeSpec)
		case *syntax.LetDeclaration:
			if declaration.Parameter {
				kind = symbolKindConstant
			}
			if declaration.Annotation != nil {
				detail = TypeText(source, declaration.Annotation)
			}
		case *syntax.FunctionDeclaration:
			kind = symbolKindFunction
			detail = DeclarationHover(declaration, source)
		case *syntax.RuleDeclaration:
			kind = symbolKindEvent
			detail = DeclarationHover(declaration, source)
		}
		symbols = append(symbols, DocumentSymbol{
			Name:           name,
			Detail:         detail,
			Kind:           kind,
			Range:          SourceRangeAt(source, fullSpan),
			SelectionRange: SourceRangeAt(source, nameSpan),
		})
	}
	return symbols
}

// LeadingDocComment extracts contiguous `#` comment lines directly above a declaration.
func LeadingDocComment(source string, node syntax.ASTNode) string {
	if node == nil {
		return ""
	}
	span := astNodeSpan(node)
	if span.Start < 0 || span.Start > len(source) {
		return ""
	}
	lineStart := strings.LastIndexByte(source[:span.Start], '\n') + 1
	if lineStart <= 0 {
		return ""
	}
	var collected []string
	cursor := lineStart - 1
	for cursor >= 0 {
		prevStart := strings.LastIndexByte(source[:cursor], '\n') + 1
		line := strings.TrimSpace(source[prevStart:cursor])
		if !strings.HasPrefix(line, "#") {
			break
		}
		text := strings.TrimPrefix(line, "#")
		text = strings.TrimPrefix(text, " ")
		collected = append(collected, text)
		if prevStart == 0 {
			break
		}
		cursor = prevStart - 1
	}
	if len(collected) == 0 {
		return ""
	}
	for i, j := 0, len(collected)-1; i < j; i, j = i+1, j-1 {
		collected[i], collected[j] = collected[j], collected[i]
	}
	return strings.TrimSpace(strings.Join(collected, "\n"))
}

func astNodeSpan(node syntax.ASTNode) syntax.SourceSpan {
	switch declaration := node.(type) {
	case *syntax.ImportDeclaration:
		return declaration.Span
	case *syntax.TypeDeclaration:
		return declaration.Span
	case *syntax.LetDeclaration:
		return declaration.Span
	case *syntax.FunctionDeclaration:
		return declaration.Span
	case *syntax.RuleDeclaration:
		return declaration.Span
	default:
		return syntax.SourceSpan{}
	}
}

func ResolveProjectImport(importer, modulePath string, projectFiles fs.FS) (string, bool) {
	if path.IsAbs(modulePath) || strings.Contains(modulePath, `\`) {
		return "", false
	}
	resolved := path.Clean(path.Join(path.Dir(importer), modulePath))
	if !fs.ValidPath(resolved) {
		return "", false
	}
	if _, err := fs.Stat(projectFiles, resolved); err != nil {
		return "", false
	}

	return resolved, true
}

func SourceRangeAt(source string, span syntax.SourceSpan) SourceRange {
	index := sourceindex.New(source)
	start := index.PositionAt(span.Start)
	end := index.PositionAt(span.End)

	return SourceRange{
		Start: Position{Line: start.Line, Character: start.Character},
		End:   Position{Line: end.Line, Character: end.Character},
	}
}

func spanContains(span syntax.SourceSpan, offset int) bool {
	return span.Start <= offset && offset <= span.End
}

func DeclarationHover(node syntax.ASTNode, source string) string {
	switch declaration := node.(type) {
	case *syntax.ImportDeclaration:
		return "module " + declaration.Name + " = \"" + declaration.ModulePath + "\""
	case *syntax.TypeDeclaration:
		prefix := "type "
		if declaration.Exported {
			prefix = "export " + prefix
		}

		text := prefix + declaration.Name + " = " + TypeText(source, declaration.TypeSpec)
		if declaration.Constraint != "" {
			text += " using " + declaration.Constraint
		}
		return text
	case *syntax.LetDeclaration:
		prefix := "let "
		if declaration.Parameter {
			prefix = "param "
		}
		if declaration.Exported {
			prefix = "export " + prefix
		}
		contents := prefix + declaration.Name
		if declaration.Annotation != nil {
			contents += ": " + TypeText(source, declaration.Annotation)
		}

		return contents
	case *syntax.FunctionDeclaration:
		if declaration.Function == nil {
			return ""
		}
		prefix := "fn "
		if declaration.Exported {
			prefix = "export " + prefix
		}
		parameters := make([]string, 0, len(declaration.Function.Parameters))
		for _, parameter := range declaration.Function.Parameters {
			text := parameter.Name + ": " + browserTypeExprText(source, parameter.Type)
			if parameter.Default != nil {
				span := parameter.Default.ExprSpan()
				if span.Start >= 0 && span.End <= len(source) && span.Start < span.End {
					text += " = " + strings.TrimSpace(source[span.Start:span.End])
				}
			}
			parameters = append(parameters, text)
		}
		contents := prefix + declaration.Name + "(" + strings.Join(parameters, ", ") + ")"
		if declaration.Function.ReturnType != nil {
			contents += " -> " + TypeText(source, declaration.Function.ReturnType)
		}

		return contents
	case *syntax.RuleDeclaration:
		if declaration.Rule == nil {
			return ""
		}
		prefix := "rule "
		if declaration.Exported {
			prefix = "export " + prefix
		}
		parameters := make([]string, 0, len(declaration.Rule.Parameters))
		for _, parameter := range declaration.Rule.Parameters {
			parameters = append(parameters, parameter.Name+": "+browserTypeExprText(source, parameter.Type))
		}

		return prefix + declaration.Name + "(" + strings.Join(parameters, ", ") + ")"
	default:
		return ""
	}
}

func TypeText(source string, typeExpr *syntax.TypeExpr) string {
	if typeExpr == nil {
		return ""
	}

	return browserTypeExprText(source, *typeExpr)
}

func browserTypeExprText(source string, typeExpr syntax.TypeExpr) string {
	span := typeExpr.Span
	if span.Start < 0 || span.End > len(source) || span.Start >= span.End {
		return ""
	}

	return strings.TrimSpace(source[span.Start:span.End])
}

// ResourceSchemaAt extracts (apiVersion, kind) when position is inside a
// `resource "<apiVersion>/<kind>"` string literal.
func ResourceSchemaAt(source string, position Position) (apiVersion, kind string, span syntax.SourceSpan, ok bool) {
	offset, err := sourceindex.New(source).OffsetAt(sourceindex.Position{Line: position.Line, Character: position.Character})
	if err != nil {
		return "", "", syntax.SourceSpan{}, false
	}
	lineStart := strings.LastIndexByte(source[:offset], '\n') + 1
	lineEnd := strings.IndexByte(source[offset:], '\n')
	if lineEnd < 0 {
		lineEnd = len(source)
	} else {
		lineEnd += offset
	}
	line := source[lineStart:lineEnd]
	rel := offset - lineStart
	keyword := "resource \""
	searchFrom := 0
	for {
		idx := strings.Index(line[searchFrom:], keyword)
		if idx < 0 {
			return "", "", syntax.SourceSpan{}, false
		}
		start := searchFrom + idx + len(keyword)
		endRel := strings.IndexByte(line[start:], '"')
		if endRel < 0 {
			return "", "", syntax.SourceSpan{}, false
		}
		end := start + endRel
		if rel >= start-1 && rel <= end+1 {
			value := line[start:end]
			slash := strings.LastIndexByte(value, '/')
			if slash <= 0 || slash == len(value)-1 {
				return "", "", syntax.SourceSpan{}, false
			}
			return value[:slash], value[slash+1:], syntax.SourceSpan{Start: lineStart + start, End: lineStart + end}, true
		}
		searchFrom = end + 1
	}
}
