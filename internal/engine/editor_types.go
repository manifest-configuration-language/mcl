package engine

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// editorReference uses static inference only; incomplete edits must not execute
// adapters, evaluate parameter values or perform external reads.
func editorReference(module ModuleAST, ref Expr) (ResolvedType, map[string]ResolvedType, bool) {
	resolved, types, ok := editorReferenceUnresolved(module, ref)
	if !ok {
		return ResolvedType{}, nil, false
	}
	resolved, known := resolveStaticAlias(resolved, types, make(map[string]bool))
	return resolved, types, known
}

func editorReferenceUnresolved(module ModuleAST, ref Expr) (ResolvedType, map[string]ResolvedType, bool) {
	types, err := collectTypeDefinitionsAST(module)
	if err != nil {
		return ResolvedType{}, nil, false
	}
	bindings := editorBindingsAt(module, ref.ExprSpan().Start, types)
	resolved, known, err := inferStaticExprType(ref, bindings, types)
	if err != nil || !known {
		return ResolvedType{}, nil, false
	}
	return resolved, types, true
}

func editorBindingsAt(module ModuleAST, offset int, types map[string]ResolvedType) map[string]TypeAnalysis {
	bindings := make(map[string]TypeAnalysis)
	bind := func(decl *LetDeclaration) {
		if decl.Annotation != nil {
			bindings[decl.Name] = TypeAnalysis{Type: semanticTypeFromSyntax(*decl.Annotation)}
			return
		}
		if decl.Expression == nil || decl.Expression.ExprSpan().End >= offset {
			return
		}
		if info, known, err := inferStaticExprAnalysis(decl.Expression, bindings, types); err == nil && known {
			bindings[decl.Name] = info
		}
	}
	for _, node := range module.Nodes {
		switch decl := node.(type) {
		case *LetDeclaration:
			if decl.NameSpan.Start < offset {
				bind(decl)
			}
		case *FunctionDeclaration:
			if decl.Function == nil || decl.Function.Expression == nil || decl.NameSpan.Start >= offset || decl.Function.Expression.ExprSpan().End < offset {
				continue
			}
			for _, parameter := range decl.Function.Parameters {
				bindings[parameter.Name] = TypeAnalysis{Type: semanticTypeFromSyntax(parameter.Type)}
			}
			for i := range decl.Function.Locals {
				bind(&decl.Function.Locals[i])
			}
		}
	}
	return bindings
}

// ReferenceType returns the statically inferred display type and referenced type names for ref.
func ReferenceType(module ModuleAST, ref Expr) (string, []string, bool) {
	resolved, _, ok := editorReferenceUnresolved(module, ref)
	if !ok {
		return "", nil, false
	}
	return formatEditorType(resolved), typeReferenceNames(resolved), true
}

// InferredBindingType infers the type of a let declaration expression or a binding visible at offset.
func InferredBindingType(module ModuleAST, name string, offset int) (string, []string, bool) {
	types, err := collectTypeDefinitionsAST(module)
	if err != nil {
		return "", nil, false
	}
	bindings := editorBindingsAt(module, offset, types)
	if info, exists := bindings[name]; exists {
		return formatEditorType(info.Type), typeReferenceNames(info.Type), true
	}
	for _, node := range module.Nodes {
		if decl, ok := node.(*LetDeclaration); ok && decl.Name == name && decl.NameSpan.Start <= offset && offset <= decl.NameSpan.End {
			if decl.Annotation != nil {
				t := semanticTypeFromSyntax(*decl.Annotation)
				return formatEditorType(t), typeReferenceNames(t), true
			}
			if decl.Expression == nil {
				return "", nil, false
			}
			if resolved, known, err := inferStaticExprType(decl.Expression, bindings, types); err == nil && known {
				return formatEditorType(resolved), typeReferenceNames(resolved), true
			}
			return "", nil, false
		}
	}
	return "", nil, false
}

func formatEditorType(t ResolvedType) string {
	switch {
	case t.Name == typeList && t.Element != nil:
		return "List<" + formatEditorType(*t.Element) + ">"
	case t.Name == typeMap && t.Element != nil:
		return "Map<String, " + formatEditorType(*t.Element) + ">"
	case len(t.Options) > 0:
		parts := make([]string, 0, len(t.Options))
		for _, opt := range t.Options {
			parts = append(parts, formatEditorType(opt))
		}
		return strings.Join(parts, " | ")
	case t.Name != "":
		return t.Name
	case len(t.Fields) > 0:
		limit := min(len(t.Fields), 6)
		parts := make([]string, 0, limit+1)
		for _, field := range t.Fields[:limit] {
			parts = append(parts, fmt.Sprintf("%s: %s", field.Name, formatEditorType(field.Type)))
		}
		if len(t.Fields) > limit {
			parts = append(parts, "...")
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	default:
		return "Any"
	}
}

// UnhandledMatchTags shares the compiler's closed-union test and tag extraction.
func UnhandledMatchTags(module ModuleAST, expr *MatchExpr) []string {
	t, types, ok := editorReference(module, expr.Subject)
	if !ok {
		return nil
	}
	tags := make(map[string]bool)
	if matchTags(t, types, tags) != nil {
		return nil
	}
	for _, arm := range expr.Cases {
		delete(tags, arm.Tag)
	}
	return slices.Sorted(maps.Keys(tags))
}

// ReferenceFields gives the resulting record, including replace and remove.
func ReferenceFields(module ModuleAST, ref Expr) []TypeField {
	typ, _, ok := editorReference(module, ref)
	if !ok {
		return nil
	}
	typ, _ = removeNullStaticType(typ)
	return typ.Fields
}
