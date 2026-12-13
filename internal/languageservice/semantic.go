package languageservice

import (
	"slices"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/syntax"
)

func AnalyzeSource(source string) (*SemanticIndex, error) {
	module, err := syntax.ParseAST(source)
	if err != nil {
		return nil, err
	}

	return AnalyzeModule(module), nil
}

// SemanticIndexは1つのASTに含まれる宣言、参照、local scopeを共有する。
type SemanticIndex struct {
	Module         syntax.ModuleAST
	Declarations   map[string][]int
	References     []SourceReference
	NamedArguments []NamedArgumentReference
	Locals         []ScopedLocalBinding
	Qualified      []QualifiedReference
	QualifiedType  []QualifiedReference
}

func AnalyzeModule(module syntax.ModuleAST) *SemanticIndex {
	index := &SemanticIndex{
		Module:        module,
		Declarations:  make(map[string][]int),
		References:    SourceReferences(module),
		Locals:        ScopedLocalBindings(module),
		Qualified:     QualifiedSourceReferences(module),
		QualifiedType: QualifiedTypeReferences(module),
	}
	for declarationIndex, node := range module.Nodes {
		name, _, span, ok := ASTDeclarationInfo(node)
		if !ok || span.End <= span.Start {
			continue
		}
		index.Declarations[name] = append(index.Declarations[name], declarationIndex)
	}

	index.NamedArguments = NamedArgumentReferences(index)
	return index
}

func (index *SemanticIndex) DeclarationAt(name string, offset int) int {
	for _, declarationIndex := range index.Declarations[name] {
		declarationName, _, span, ok := ASTDeclarationInfo(index.Module.Nodes[declarationIndex])
		if ok && declarationName == name && span.Start <= offset && offset <= span.End {
			return declarationIndex
		}
	}

	return -1
}

func (index *SemanticIndex) ResolveTopLevel(name string, offset int, typeName bool) int {
	if typeName {
		return TopLevelTypeDefinition(index.Module, name)
	}
	definition := -1
	for _, declarationIndex := range index.Declarations[name] {
		node := index.Module.Nodes[declarationIndex]
		declarationName, _, nameSpan, ok := ASTDeclarationInfo(node)
		if !ok || IsTypeDeclaration(node) || declarationName != name || !IsRenameableASTDeclaration(node) {
			continue
		}
		if _, isFunction := node.(*syntax.FunctionDeclaration); !isFunction && nameSpan.Start > offset {
			continue
		}
		definition = declarationIndex
	}

	return definition
}

// TopLevelReferences returns references that resolve to one declaration in this module.
func (index *SemanticIndex) TopLevelReferences(name string, declarationIndex int, typeName bool) []SourceReference {
	var references []SourceReference
	for _, reference := range index.References {
		if reference.Name != name || reference.TypeName != typeName {
			continue
		}
		if !typeName && index.LocalAt(name, reference.Span.Start).Found {
			continue
		}
		if index.ResolveTopLevel(name, reference.Span.Start, typeName) == declarationIndex {
			references = append(references, reference)
		}
	}

	return references
}

func (index *SemanticIndex) LocalAt(name string, offset int) LocalBindingMatch {
	return LocalBindingAt(index.Locals, name, offset)
}

func (index *SemanticIndex) VisibleLocalBindings(offset int) []LocalBinding {
	bindings := make([]ScopedLocalBinding, 0)
	for _, binding := range index.Locals {
		insideDeclaration := offset >= binding.Declaration.Start && offset <= binding.Declaration.End
		insideScope := offset >= binding.Scope.Start && offset <= binding.Scope.End
		if insideDeclaration || insideScope {
			bindings = append(bindings, binding)
		}
	}
	slices.SortFunc(bindings, func(left, right ScopedLocalBinding) int {
		return (left.Scope.End - left.Scope.Start) - (right.Scope.End - right.Scope.Start)
	})
	result := make([]LocalBinding, len(bindings))
	for index, binding := range bindings {
		result[index] = LocalBinding{Name: binding.Name, Declaration: binding.Declaration}
	}

	return result
}

func (index *SemanticIndex) VisibleDeclarationNames(line int) []string {
	var names []string
	for name, declarationIndexes := range index.Declarations {
		for _, declarationIndex := range declarationIndexes {
			node := index.Module.Nodes[declarationIndex]
			_, declarationLine, _, ok := ASTDeclarationInfo(node)
			_, isFunction := node.(*syntax.FunctionDeclaration)
			if ok && (isFunction || declarationLine < line) {
				names = append(names, name)

				break
			}
		}
	}
	slices.Sort(names)

	return names
}

// callableReference follows only unambiguous, immutable name aliases. Type-
// erased values, expressions, and shadowing locals cannot authorize an edit.
func (index *SemanticIndex) callableReference(call *syntax.CallExpr) (*syntax.ReferenceExpr, bool) {
	ref, ok := call.Callee.(*syntax.ReferenceExpr)
	for steps := 0; ok && steps <= len(index.Module.Nodes); steps++ {
		name, _, qualified := strings.Cut(ref.Name, ".")
		offset := ref.ExprSpan().Start
		if index.LocalAt(name, offset).Found || len(index.Declarations[name]) > 1 {
			return nil, false
		}
		if qualified {
			return ref, true
		}
		at := index.ResolveTopLevel(name, offset, false)
		if at < 0 {
			return ref, true
		}
		decl, alias := index.Module.Nodes[at].(*syntax.LetDeclaration)
		if !alias {
			return ref, true
		}
		if decl.Annotation != nil || decl.Parameter || decl.NameSpan.Start >= offset {
			return nil, false
		}
		ref, ok = decl.Expression.(*syntax.ReferenceExpr)
	}
	return nil, false
}
