package engine

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const lifecycleOptionsConstraint = "std:lifecycle.AttachOptions"

type domainConstraint struct {
	declaration SourceDiagnosticLocation
	rule        RuntimeRule
	state       *EvaluationState
}

func hasConstraint(t ResolvedType, types map[string]ResolvedType, seen map[string]bool) bool {
	if len(t.ConstraintIDs) > 0 {
		return true
	}
	if seen == nil {
		seen = make(map[string]bool)
	}
	if definition, ok := types[t.Name]; ok && !seen[t.Name] {
		seen[t.Name] = true
		if hasConstraint(definition, types, seen) {
			return true
		}
	}
	if t.Element != nil && hasConstraint(*t.Element, types, seen) {
		return true
	}
	for _, field := range t.Fields {
		if hasConstraint(field.Type, types, seen) {
			return true
		}
	}
	for _, option := range t.Options {
		if hasConstraint(option, types, seen) {
			return true
		}
	}
	for _, arg := range t.Arguments {
		if hasConstraint(arg, types, seen) {
			return true
		}
	}
	return false
}

func (analysis *TypeAnalysisContext) validateConstraint(id string, value RuntimeValue) error {
	if id == lifecycleOptionsConstraint {
		_, err := checkedLifecycle(runtimeNodeContents(value))
		return err
	}
	if analysis == nil {
		return fmt.Errorf("constraint %q has no defining context", id)
	}
	analysis.mu.RLock()
	constraint, ok := analysis.constraints[id]
	analysis.mu.RUnlock()
	if !ok {
		return fmt.Errorf("unknown constraint %q", id)
	}
	state := constraint.state
	var resolve func(*RuntimeValue) error
	resolve = func(v *RuntimeValue) error {
		if !v.IsDeferred() {
			return nil
		}
		d := v.Deferred
		if d.Rule == nil || len(d.Arguments) != 1 {
			return errors.New("type constraint cannot depend on output")
		}
		failures, err := invokeRuntimeRule(*d.Rule, d.Arguments[0], state, resolve)
		if err != nil {
			return err
		}
		*v = RuntimeValue{Value: v.Value, RuleResult: &runtimeRuleResult{Failures: failures}}
		return nil
	}
	err := validateRuntimeRule(RuntimeValidation{Rule: constraint.rule, Value: value}, state, resolve)
	if diagnostic, ok := SourceDiagnosticFromError(err); ok {
		diagnostic.Related = append(diagnostic.Related, constraint.declaration)
		return diagnostic
	}
	return err
}

// Only the dependency closure of constrained types is predeclared. Ordinary
// rules keep lexical capture and are invoked only by explicit validation.
func prepareDomainConstraints(module ModuleAST, state *EvaluationState, functions *functionCompilationContext, captures map[string]string) error {
	rules := map[string]*RuleDeclaration{}
	var constrained []*TypeDeclaration

	for _, node := range module.Nodes {
		switch decl := node.(type) {
		case *TypeDeclaration:
			if decl.Constraint != "" {
				constrained = append(constrained, decl)
			}
		case *RuleDeclaration:
			rules[decl.Name] = decl

		}
	}
	if len(constrained) == 0 {
		return nil
	}
	if state.Module == nil {
		state.Module = &ModuleContext{}
	}
	if state.Module.Analysis == nil {
		state.Module.Analysis = &TypeAnalysisContext{}
	}
	if state.ActiveRules == nil {
		state.ActiveRules = make(map[*runtimeRuleIdentity]bool)
	}
	analysis := state.Module.Analysis
	visiting := map[string]bool{}
	// Alias expansion and rule invocation are both type dependencies. Keep
	// them in a single graph so that mutually constrained aliases are caught
	// even if neither rule is ever invoked.
	dependencies := make(map[string][]string)
	for name, typ := range state.Types {
		dependencies[name] = typeReferenceNames(typ)
	}
	var owner string
	checkSignature := func(typ ResolvedType) error {
		dependencies[owner] = append(dependencies[owner], typeReferenceNames(typ)...)
		if constraintCycle(owner, owner, dependencies, map[string]bool{}) {
			return fmt.Errorf("cyclic constraint for %s", owner)
		}
		return nil
	}
	var prepare func(string) error
	prepare = func(name string) error {
		if visiting[name] {
			return fmt.Errorf("cyclic type constraint involving rule %q", name)
		}
		if helper := functions.declarations[name]; helper != nil {
			if err := checkSignature(state.StaticTypes[name].Type); err != nil {
				return err
			}
			visiting[name] = true
			defer delete(visiting, name)
			for _, ref := range functionDefinitionReferences(helper.Function) {
				if ref == name {
					continue
				}
				if err := prepare(ref); err != nil {
					return err
				}
			}
			for _, local := range helper.Function.Locals {
				if local.Annotation != nil {
					if err := checkSignature(semanticTypeFromSyntax(*local.Annotation)); err != nil {
						return err
					}
				}
			}
			return nil
		}
		decl := rules[name]
		if decl == nil {
			return nil
		}
		visiting[name] = true
		defer delete(visiting, name)
		for _, param := range decl.Rule.Parameters {
			if err := checkSignature(semanticTypeFromSyntax(param.Type)); err != nil {
				return err
			}
		}
		for _, ref := range ruleDefinitionReferences(decl.Rule) {
			if err := prepare(ref); err != nil {
				return err
			}
		}
		for _, req := range decl.Rule.Requirements {
			if err := functions.compileReferencedFunctions(req.Expression, 0, state); err != nil {
				return err
			}

		}
		if state.Environment[name].Rule != nil {
			return nil
		}
		_, err := compileRule(decl, state)
		return err
	}
	for _, decl := range constrained {
		owner = decl.Name
		if capture := captures[decl.Constraint]; capture != "" {
			return sourceDiagnostic(decl.SourcePath, decl.ConstraintSpan, fmt.Errorf("constraint %s cannot capture runtime input %q", decl.Constraint, capture))
		}
		root, path, _ := strings.Cut(decl.Constraint, ".")
		if err := prepare(root); err != nil {
			return sourceDiagnostic(decl.SourcePath, decl.ConstraintSpan, err)
		}
		value := state.Environment[root]
		if path != "" {
			value, _ = value.MapLookup(path)
		}
		if value.Rule == nil || len(value.Rule.ParameterDefinitions) != 1 {
			return sourceDiagnostic(decl.SourcePath, decl.ConstraintSpan, fmt.Errorf("%q must name a unary Rule", decl.Constraint))
		}
		param := value.Rule.ParameterDefinitions[0].Type
		base := state.Types[decl.Name]
		if len(base.ConstraintIDs) == 0 {
			return fmt.Errorf("missing constraint for %s", decl.Name)
		}
		id := base.ConstraintIDs[0]
		base.ConstraintIDs = nil
		if path != "" {
			if err := checkSignature(param); err != nil {
				return sourceDiagnostic(decl.SourcePath, decl.ConstraintSpan, err)
			}
		}
		if matches, known := staticTypeAssignable(base, param, state.Types, analysis); known && !matches {
			return sourceDiagnostic(decl.SourcePath, decl.ConstraintSpan, fmt.Errorf("constraint %s cannot accept %s", decl.Constraint, staticTypeName(base)))
		}
		analysis.mu.Lock()
		if analysis.constraints == nil {
			analysis.constraints = make(map[string]domainConstraint)
		}
		analysis.constraints[id] = domainConstraint{rule: *value.Rule, state: state, declaration: SourceDiagnosticLocation{Path: decl.SourcePath, Span: decl.ConstraintSpan, Message: "Constraint for " + decl.Name}}
		analysis.mu.Unlock()
	}
	return nil
}

func constraintCycle(name, current string, dependencies map[string][]string, visited map[string]bool) bool {
	if visited[current] {
		return false
	}
	visited[current] = true
	for _, ref := range dependencies[current] {
		if ref == name || constraintCycle(name, ref, dependencies, visited) {
			return true
		}
	}
	return false
}

// constraintCaptures records a single cause per declaration, not an entire
// closure. Only declarations reached from a type constraint are rejected.
// Propagating the cause through module exports prevents an imported helper
// from hiding an adapter read or an output dependency.
func constraintCaptures(module ModuleAST, state *EvaluationState) map[string]string {
	captures := make(map[string]string)
	dependents := make(map[string][]string)
	imported := make(map[string]bool)
	for _, node := range module.Nodes {
		switch decl := node.(type) {
		case *ImportDeclaration:
			imported[decl.Name] = true
			if decl.Text {
				captures[decl.Name] = decl.Name
			}
			for _, entry := range state.Environment[decl.Name].Map {
				key := decl.Name + "." + entry.Key
				if entry.constraintCapture != "" {
					captures[key] = entry.constraintCapture
				}
				if item, ok := builtinByName(entry.Value.Value.Text); ok && entry.Value.Kind() == Function && (item.evaluation == builtinEvaluationAdapter || item.name == fnManifestMerge) {
					captures[key] = key
				}
			}
		case *LetDeclaration:
			captures[decl.Name] = decl.Name
		}
	}
	for _, node := range module.Nodes {
		var name string
		var refs []string
		var expressions []Expr
		switch decl := node.(type) {
		case *RuleDeclaration:
			name = decl.Name
			refs = ruleDefinitionReferences(decl.Rule)
			if decl.Rule != nil {
				for _, req := range decl.Rule.Requirements {
					expressions = append(expressions, req.Expression)
				}
			}
		case *FunctionDeclaration:
			name = decl.Name
			fn := decl.Function
			if fn == nil {
				continue
			}
			refs = functionDefinitionReferences(fn)
			expressions = append(expressions, fn.Expression)
			for _, local := range fn.Locals {
				expressions = append(expressions, local.Expression)
			}
			for _, param := range fn.Parameters {
				expressions = append(expressions, param.Default)
			}
		default:
			continue
		}
		for _, ref := range refs {
			dependents[ref] = append(dependents[ref], name)
		}
		for _, expr := range expressions {
			if isNilExpr(expr) {
				continue
			}
			WalkExpr(expr, func(expr Expr) {
				switch e := expr.(type) {
				case *DeferredReferenceExpr:
					captures[name] = "ref"
				case *ReferenceExpr:
					root := referenceRoot(e.Name)
					if imported[root] && slices.Contains(refs, root) {
						if e.Name == root {
							captures[name] = root
						}
						dependents[e.Name] = append(dependents[e.Name], name)
					}
				}
			})
		}
	}
	pending := slices.Sorted(maps.Keys(captures))
	for len(pending) > 0 {
		source := pending[0]
		pending = pending[1:]
		for _, dependent := range dependents[source] {
			if captures[dependent] == "" {
				captures[dependent] = captures[source]
				pending = append(pending, dependent)
			}
		}
	}
	return captures
}
