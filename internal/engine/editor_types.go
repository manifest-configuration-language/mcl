package engine

import (
	"maps"
	"slices"
)

// editorReference uses static inference only; incomplete edits must not execute
// adapters, evaluate parameter values or perform external reads.
func editorReference(module ModuleAST, ref Expr) (ResolvedType, map[string]ResolvedType, bool) {
	types, err := collectTypeDefinitionsAST(module)
	if err != nil {
		return ResolvedType{}, nil, false
	}
	bindings := make(map[string]TypeAnalysis)
	bind := func(decl *LetDeclaration) {
		if decl.Annotation != nil {
			bindings[decl.Name] = TypeAnalysis{Type: semanticTypeFromSyntax(*decl.Annotation)}
			return
		}
		if decl.Expression == nil || decl.Expression.ExprSpan().End >= ref.ExprSpan().Start {
			return
		}
		if info, known, err := inferStaticExprAnalysis(decl.Expression, bindings, types); err == nil && known {
			bindings[decl.Name] = info
		}
	}
	for _, node := range module.Nodes {
		switch decl := node.(type) {
		case *LetDeclaration:
			if decl.NameSpan.Start < ref.ExprSpan().Start {
				bind(decl)
			}
		case *FunctionDeclaration:
			if decl.Function == nil || decl.Function.Expression == nil || decl.NameSpan.Start >= ref.ExprSpan().Start || decl.Function.Expression.ExprSpan().End < ref.ExprSpan().Start {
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
	resolved, known, err := inferStaticExprType(ref, bindings, types)
	if err != nil || !known {
		return ResolvedType{}, nil, false
	}
	resolved, known = resolveStaticAlias(resolved, types, make(map[string]bool))
	return resolved, types, known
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
