package syntax

import "errors"

// A replacement is an operation on a patch entry, never a first-class value.
func markReplacements(patch *MapExpr) error {
	for i := range patch.Entries {
		entry := &patch.Entries[i]
		if nested, ok := entry.Value.(*MapExpr); ok {
			if err := markReplacements(nested); err != nil {
				return err
			}
			continue
		}
		call, ok := entry.Value.(*CallExpr)
		if !ok {
			continue
		}
		callee, ok := call.Callee.(*ReferenceExpr)
		if !ok || callee.Name != "replace" {
			continue
		}
		if len(call.Arguments) != 1 || call.ArgumentNames[0] != "" {
			return syntaxDiagnostic(errors.New("replace expects one positional value"), call.Span)
		}
		entry.Replace = true
		entry.Value = call.Arguments[0]
	}
	return nil
}

func visitExpressions(module ModuleAST, visit func(Expr)) {
	for _, decl := range module.Nodes {
		switch d := decl.(type) {
		case *LetDeclaration:
			visit(d.Expression)
		case *EmitStatement:
			visit(d.Expression)
		case *ValidateStatement:
			visit(d.Expression)
			visit(d.RuleExpr)
			visit(d.QueryWhere)
		case *FunctionDeclaration:
			for _, p := range d.Function.Parameters {
				visit(p.Default)
			}
			for _, local := range d.Function.Locals {
				visit(local.Expression)
			}
			visit(d.Function.Expression)
		case *RuleDeclaration:
			for _, r := range d.Rule.Requirements {
				visit(r.Expression)
			}
		}
	}
}

func validateSpecialForms(module ModuleAST) error {
	var err error
	visitExpressions(module, func(expr Expr) {
		WalkExpr(expr, func(x Expr) {
			if ref, ok := x.(*ReferenceExpr); ok && ref.Name == "replace" && err == nil {
				err = syntaxDiagnostic(errors.New("replace(value) is only valid as an entry in a with: patch"), ref.Span)
			}
		})
	})
	return err
}
