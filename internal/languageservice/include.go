package languageservice

import (
	"slices"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/syntax"
)

func includeTarget(index *SemanticIndex, entrypoint string, offset int, snapshot *ProjectSemanticSnapshot) (navigationResult, bool) {
	for _, node := range index.Module.Nodes {
		decl, ok := node.(*syntax.ImportDeclaration)
		if !ok || !decl.Include {
			continue
		}
		pathClick := spanContains(decl.ModulePathSpan, offset)
		key := ""
		if inputs, ok := decl.Inputs.(*syntax.MapExpr); ok {
			for _, input := range inputs.Entries {
				if spanContains(input.KeySpan, offset) {
					key = input.Key
				}
			}
		}
		if !pathClick && key == "" {
			continue
		}
		target, ok := snapshot.ResolveImport(entrypoint, decl.ModulePath)
		if !ok {
			continue
		}
		source, exists := snapshot.Source(target)
		if !exists {
			continue
		}
		result := navigationResult{path: target, source: source}
		if pathClick {
			return result, true
		}
		module, ok := snapshot.Module(target)
		if !ok {
			continue
		}
		for _, item := range module.Nodes {
			if param, ok := item.(*syntax.LetDeclaration); ok && param.Parameter && param.Name == key {
				result.Span, result.node = param.NameSpan, param
				return result, true
			}
		}
	}
	return navigationResult{}, false
}

func includeCompletions(entrypoint string, decl *syntax.ImportDeclaration, prefix string, used map[string]bool, resolve ReferenceImportResolver, read ReferenceSourceReader) []CompletionItem {
	if resolve == nil || read == nil {
		return nil
	}
	path, ok := resolve(entrypoint, decl.ModulePath)
	if !ok {
		return nil
	}
	source, ok := read(path)
	if !ok {
		return nil
	}
	module, err := syntax.ParseAST(source)
	if err != nil {
		return nil
	}
	var result []CompletionItem
	for _, node := range module.Nodes {
		name, _, _, valid := ASTDeclarationInfo(node)
		if !valid || !strings.HasPrefix(name, prefix) {
			continue
		}
		if used != nil {
			if param, ok := node.(*syntax.LetDeclaration); ok && param.Parameter && !used[name] {
				result = append(result, CompletionItem{Label: name, Kind: 10, Detail: "include parameter", InsertText: name + ": ", Documentation: DeclarationHover(node, source)})
			}
		} else if ASTDeclarationExported(node) && !IsTypeDeclaration(node) {
			result = append(result, CompletionItem{Label: name, Kind: 6, Detail: "include export", Documentation: DeclarationHover(node, source)})
		}
	}
	return result
}

// Recover an incomplete parameter key using the real parser, without treating
// similarly indented object fields or unrelated maps as include parameters.
func includeParameterCompletions(lines []string, line int, indent, entrypoint, prefix string, resolve ReferenceImportResolver, read ReferenceSourceReader) []CompletionItem {
	const placeholder = "__mclIncludeCompletion"
	candidate := slices.Clone(lines)
	candidate[line] = indent + placeholder + ": null"
	module, err := syntax.ParseAST(strings.Join(candidate, "\n"))
	if err != nil {
		return nil
	}
	for _, node := range module.Nodes {
		decl, ok := node.(*syntax.ImportDeclaration)
		if !ok || !decl.Include {
			continue
		}
		inputs, ok := decl.Inputs.(*syntax.MapExpr)
		if !ok {
			continue
		}
		used := make(map[string]bool)
		for _, input := range inputs.Entries {
			used[input.Key] = true
		}
		if used[placeholder] {
			return includeCompletions(entrypoint, decl, prefix, used, resolve, read)
		}
	}
	return nil
}
