package languageservice

import (
	"slices"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/engine"
	"github.com/manifest-configuration-language/mcl/internal/syntax"
)

// CallSignature describes a resolved call. Active is -1 when no slot applies.
type CallSignature struct {
	Label         string
	Documentation string
	Names         []string
	Active        int
	Edits         []ArgumentEdit
	parameters    []syntax.RuleParameter
}

type ArgumentEdit struct {
	Range   SourceRange
	NewText string
}

func innermostCall(index *SemanticIndex, offset int) *syntax.CallExpr {
	var selected *syntax.CallExpr
	VisitModuleExpressions(index.Module, func(expression syntax.Expr) {
		call, ok := expression.(*syntax.CallExpr)
		if !ok || !spanContains(call.ExprSpan(), offset) {
			return
		}
		if selected == nil || call.ExprSpan().End-call.ExprSpan().Start < selected.ExprSpan().End-selected.ExprSpan().Start {
			selected = call
		}
	})
	return selected
}

func resolveSignature(index *SemanticIndex, call *syntax.CallExpr, source, path string, resolve ReferenceImportResolver, read ReferenceSourceReader, snapshot *ProjectSemanticSnapshot) CallSignature {
	ref, ok := index.callableReference(call)
	if !ok {
		return CallSignature{}
	}
	name, member, qualified := strings.Cut(ref.Name, ".")
	offset := ref.ExprSpan().Start
	var node syntax.ASTNode
	if at := index.ResolveTopLevel(name, offset, false); at >= 0 {
		node = index.Module.Nodes[at]
	}
	var fn *syntax.FunctionDeclaration
	if qualified {
		imp := index.importAt(name, offset)
		if imp == nil || strings.Contains(member, ".") {
			return CallSignature{}
		}
		if strings.HasPrefix(imp.ModulePath, "std:") {
			return standardSignature(imp.ModulePath, member, ref.Name)
		}
		var imported importedFunctionModule
		if snapshot != nil {
			imported = loadImportedFunctionModuleFromSnapshot(path, imp.ModulePath, snapshot)
			source, _ = snapshot.Source(imported.path)
		} else if resolve != nil && read != nil {
			imported = loadImportedFunctionModuleUsing(path, imp.ModulePath, resolve, read)
			if imported.path != "" {
				source, _ = read(imported.path)
			}
		}
		fn = imported.functions[member]
	} else {
		if node == nil && engine.IsPrelude(name) {
			return standardSignature("", name, name)
		}
		fn, _ = node.(*syntax.FunctionDeclaration)
	}
	if fn == nil || fn.Function == nil {
		return CallSignature{}
	}
	sig := CallSignature{
		Label:         DeclarationHover(fn, source),
		Documentation: LeadingDocComment(source, fn),
		parameters:    fn.Function.Parameters,
	}
	for _, p := range sig.parameters {
		sig.Names = append(sig.Names, p.Name)
	}
	return sig
}

func standardSignature(module, member, name string) CallSignature {
	fn, ok := engine.LookupStandardLibraryFunction(module, member)
	if !ok {
		return CallSignature{}
	}
	sig := CallSignature{
		Label:         standardLibrarySignature(name, fn),
		Documentation: fn.Documentation,
		Names:         fn.Parameters,
	}
	for _, p := range fn.Parameters {
		sig.parameters = append(sig.parameters, syntax.RuleParameter{Name: p})
	}
	return sig
}

// SignatureAt uses the same AST and declaration resolution as completion. Partial
// calls may be completed for display only; never make edits from a repaired AST.
func SignatureAt(params NavigationParams, snapshot *ProjectSemanticSnapshot, allowPartial bool) *CallSignature {
	source := params.Source
	offset, err := offsetAtUTF16(source, Position{Line: params.Line, Character: params.Character})
	if err != nil {
		return nil
	}
	index, err := AnalyzeSource(source)
	complete := err == nil
	if !complete && allowPartial {
		for _, suffix := range []string{"null", "null)", ")"} {
			index, err = AnalyzeSource(source[:offset] + suffix + source[offset:])
			if err == nil {
				break
			}
		}
	}
	if err != nil {
		return nil
	}
	call := innermostCall(index, offset)
	if call == nil {
		return nil
	}
	sig := resolveSignature(index, call, source, params.Entrypoint, nil, nil, snapshot)
	if sig.Label == "" {
		return nil
	}
	sig.Active = 0
	for i, arg := range call.Arguments {
		if i < len(call.ArgumentNames) && call.ArgumentNames[i] != "" {
			sig.Active = slices.Index(sig.Names, call.ArgumentNames[i])
		}
		if offset <= arg.ExprSpan().End || sig.Active < 0 {
			break
		}
		sig.Active++
	}
	if sig.Active >= len(sig.Names) {
		sig.Active = -1
	}
	if complete && !allowPartial {
		sig.Edits = sig.canonicalEdits(call, source)
	}
	return &sig
}

// Never reorder expressions, move comments, guess unknown labels or rewrite a
// shadowed function. The resulting call must pass the runtime's slot contract.
func (s CallSignature) canonicalEdits(call *syntax.CallExpr, source string) []ArgumentEdit {
	if len(call.Arguments) > len(s.parameters) {
		return nil
	}
	names := make([]string, len(call.Arguments))
	copy(names, call.ArgumentNames)
	var edits []ArgumentEdit
	for i, arg := range call.Arguments {
		p := s.parameters[i]
		start := arg.ExprSpan().Start
		span := syntax.SourceSpan{Start: start, End: start}
		text := ""
		switch {
		case names[i] == "" && p.Default != nil:
			names[i] = p.Name
			text = p.Name + " = "
		case names[i] != "" && p.Default == nil:
			if names[i] != p.Name || i >= len(call.ArgumentNameSpans) {
				return nil
			}
			name := call.ArgumentNameSpans[i]
			if name.End > start || strings.TrimSpace(source[name.End:start]) != "=" {
				return nil
			}
			span.Start = name.Start
			names[i] = ""
		default:
			continue
		}
		edits = append(edits, ArgumentEdit{Range: SourceRangeAt(source, span), NewText: text})
	}
	if !engine.ValidCallArguments(s.parameters, names) {
		return nil
	}
	return edits
}

func (index *SemanticIndex) importAt(name string, offset int) *syntax.ImportDeclaration {
	if len(index.Declarations[name]) != 1 || index.LocalAt(name, offset).Found {
		return nil
	}
	decl, ok := index.Module.Nodes[index.Declarations[name][0]].(*syntax.ImportDeclaration)
	if !ok || decl.Text || decl.NameSpan.Start > offset {
		return nil
	}
	return decl
}
