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
		entry.ReplaceDelimiters = call.Delimiters
		entry.Value = call.Arguments[0]
	}
	return nil
}

func validateSpecialForms(module ModuleAST) error {
	var err error
	bind := func(name string, span SourceSpan) {
		if name == "replace" && err == nil {
			err = syntaxDiagnostic(errors.New("replace is reserved for with: entries"), span)
		}
	}
	visit := func(expr Expr) {
		WalkExpr(expr, func(x Expr) {
			switch node := x.(type) {
			case *ReferenceExpr:
				if node.Name == "replace" && err == nil {
					err = syntaxDiagnostic(errors.New("replace(value) is only valid as an entry in a with: patch"), node.Span)
				}
			case *LambdaExpr:
				for i, name := range node.Parameters {
					bind(name, node.ParameterSpans[i])
				}
			case *ForExpr:
				bind(node.Variable, node.VariableSpan)
			}
		})
	}
	for _, decl := range module.Nodes {
		switch d := decl.(type) {
		case *ImportDeclaration:
			bind(d.Name, d.NameSpan)
		case *LetDeclaration:
			bind(d.Name, d.NameSpan)
			visit(d.Expression)
		case *EmitStatement:
			visit(d.Expression)
		case *ValidateStatement:
			visit(d.Expression)
			visit(d.RuleExpr)
			visit(d.QueryWhere)
		case *FunctionDeclaration:
			bind(d.Name, d.NameSpan)
			for _, param := range d.Function.Parameters {
				bind(param.Name, param.Span)
				visit(param.Default)
			}
			for _, local := range d.Function.Locals {
				bind(local.Name, local.NameSpan)
				visit(local.Expression)
			}
			visit(d.Function.Expression)
		case *RuleDeclaration:
			bind(d.Name, d.NameSpan)
			for _, param := range d.Rule.Parameters {
				bind(param.Name, param.Span)
			}
			for _, r := range d.Rule.Requirements {
				visit(r.Expression)
			}
		}
	}
	return err
}
