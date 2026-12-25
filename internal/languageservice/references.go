package languageservice

import (
	"context"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/sourceindex"
	"github.com/manifest-configuration-language/mcl/internal/syntax"
)

// ReferenceTarget identifies a declaration resolved from an editor position.
type ReferenceTarget struct {
	Path              string
	Name              string
	TypeName          bool
	Declaration       syntax.SourceSpan
	Local             bool
	FunctionParameter bool
	Exported          bool
	ImportAlias       bool
}

// Reference is a source location that resolves to a declaration.
type Reference struct {
	Path  string
	Range SourceRange
}

// ReferenceImportResolver resolves an import path relative to its importing file.
type ReferenceImportResolver func(importer, modulePath string) (string, bool)

// ReferenceSourceReader reads the current project version of a source file.
type ReferenceSourceReader func(path string) (string, bool)

// ReferenceTargetAt resolves the declaration at a source position, including imported exports.
func ReferenceTargetAt(path, source string, position Position, resolveImport ReferenceImportResolver, readSource ReferenceSourceReader) (ReferenceTarget, bool) {
	return ReferenceTargetAtWithContext(context.Background(), path, source, position, resolveImport, readSource)
}

// ReferenceTargetAtWithContext resolves the declaration at a source position with cancellation support.
func ReferenceTargetAtWithContext(ctx context.Context, path, source string, position Position, resolveImport ReferenceImportResolver, readSource ReferenceSourceReader) (ReferenceTarget, bool) {
	return referenceTargetAtWithSnapshot(ctx, path, source, position, resolveImport, readSource, nil)
}

// ReferenceTargetAtSnapshot resolves the declaration at a position using a project snapshot.
func ReferenceTargetAtSnapshot(snapshot *ProjectSemanticSnapshot, path string, position Position) (ReferenceTarget, bool) {
	return ReferenceTargetAtSnapshotWithContext(context.Background(), snapshot, path, position)
}

// ReferenceTargetAtSnapshotWithContext resolves a declaration from cached snapshot ASTs with cancellation support.
func ReferenceTargetAtSnapshotWithContext(ctx context.Context, snapshot *ProjectSemanticSnapshot, path string, position Position) (ReferenceTarget, bool) {
	if snapshot == nil {
		return ReferenceTarget{}, false
	}
	source, exists := snapshot.Source(path)
	if !exists {
		return ReferenceTarget{}, false
	}
	return referenceTargetAtWithSnapshot(ctx, path, source, position, snapshot.ResolveImport, snapshot.Source, snapshot)
}

func referenceTargetAtWithSnapshot(ctx context.Context, path, source string, position Position, resolveImport ReferenceImportResolver, readSource ReferenceSourceReader, snapshot *ProjectSemanticSnapshot) (ReferenceTarget, bool) {
	if ctx.Err() != nil {
		return ReferenceTarget{}, false
	}
	var index *SemanticIndex
	if snapshot != nil {
		var exists bool
		index, exists = snapshot.SemanticIndex(path)
		if !exists {
			return ReferenceTarget{}, false
		}
	} else {
		var err error
		index, err = AnalyzeSource(source)
		if err != nil {
			return ReferenceTarget{}, false
		}
	}
	if ctx.Err() != nil {
		return ReferenceTarget{}, false
	}
	offset, err := sourceindex.New(source).OffsetAt(sourceindex.Position{Line: position.Line, Character: position.Character})
	if err != nil {
		return ReferenceTarget{}, false
	}
	for _, reference := range index.NamedArguments {
		if spanContains(reference.Span, offset) {
			return ReferenceTarget{Path: path, Name: reference.Name, Declaration: reference.Declaration, Local: true, FunctionParameter: true}, true
		}
	}
	for _, reference := range namedArgumentReferencesForSnapshot(path, index, resolveImport, readSource, snapshot) {
		if spanContains(reference.Span, offset) {
			return ReferenceTarget{Path: reference.DeclarationPath, Name: reference.Name, Declaration: reference.Declaration, Local: true, FunctionParameter: true}, true
		}
	}
	name, selected, ok := identifierAt(source, offset)
	if !ok {
		return ReferenceTarget{}, false
	}
	for _, node := range index.Module.Nodes {
		if ctx.Err() != nil {
			return ReferenceTarget{}, false
		}
		declaration, ok := node.(*syntax.ImportDeclaration)
		if !ok || declaration.Name != name || !spanContains(declaration.NameSpan, offset) {
			continue
		}
		for _, candidate := range index.Module.Nodes {
			other, ok := candidate.(*syntax.ImportDeclaration)
			if ok && other.Name == name && other.NameSpan != declaration.NameSpan {
				return ReferenceTarget{}, false
			}
		}

		return ReferenceTarget{Path: path, Name: name, Declaration: declaration.NameSpan, ImportAlias: true}, true
	}

	for _, reference := range append(append([]QualifiedReference(nil), index.Qualified...), index.QualifiedType...) {
		if ctx.Err() != nil {
			return ReferenceTarget{}, false
		}
		if index.LocalAt(reference.Alias, reference.Span.Start).Found {
			continue
		}
		if aliasSpan, ok := qualifiedAliasSpan(source, reference.Alias, reference.Span); ok && spanContains(aliasSpan, offset) {
			if declaration := findUniqueImport(index.Module, reference.Alias); declaration != nil {
				return ReferenceTarget{Path: path, Name: reference.Alias, Declaration: declaration.NameSpan, ImportAlias: true}, true
			}
			continue
		}
		if !spanContains(reference.Span, offset) {
			continue
		}
		for _, node := range index.Module.Nodes {
			if ctx.Err() != nil {
				return ReferenceTarget{}, false
			}
			declaration, ok := node.(*syntax.ImportDeclaration)
			if !ok || declaration.Name != reference.Alias || strings.HasPrefix(declaration.ModulePath, "std:") {
				continue
			}
			targetPath, ok := resolveImport(path, declaration.ModulePath)
			if !ok {
				return ReferenceTarget{}, false
			}
			targetSource, ok := readSource(targetPath)
			if !ok {
				return ReferenceTarget{}, false
			}
			var targetModule syntax.ModuleAST
			if snapshot != nil {
				var exists bool
				targetModule, exists = snapshot.Module(targetPath)
				if !exists {
					return ReferenceTarget{}, false
				}
			} else {
				var err error
				targetModule, err = syntax.ParseAST(targetSource)
				if err != nil {
					return ReferenceTarget{}, false
				}
			}
			var target ReferenceTarget
			found := false
			for _, candidate := range targetModule.Nodes {
				if ctx.Err() != nil {
					return ReferenceTarget{}, false
				}
				candidateName, _, span, valid := ASTDeclarationInfo(candidate)
				if !valid || candidateName != reference.Member || !ASTDeclarationExported(candidate) {
					continue
				}
				if found {
					return ReferenceTarget{}, false
				}
				target = ReferenceTarget{Path: targetPath, Name: candidateName, TypeName: IsTypeDeclaration(candidate), Declaration: span, Exported: true}
				found = true
			}

			return target, found
		}
	}

	if local := index.LocalAt(name, offset); local.Found {
		return ReferenceTarget{
			Path: path, Name: name, Declaration: local.Binding.Declaration, Local: true,
			FunctionParameter: isFunctionParameter(index.Module, local.Binding.Declaration),
		}, true
	}
	target, typeName, found := declarationAt(index, name, offset, selected)
	if !found {
		return ReferenceTarget{}, false
	}
	_, _, declaration, ok := ASTDeclarationInfo(index.Module.Nodes[target])
	if !ok {
		return ReferenceTarget{}, false
	}

	return ReferenceTarget{Path: path, Name: name, TypeName: typeName, Declaration: declaration, Exported: ASTDeclarationExported(index.Module.Nodes[target])}, true
}

func isFunctionParameter(module syntax.ModuleAST, declaration syntax.SourceSpan) bool {
	for _, node := range module.Nodes {
		function, ok := node.(*syntax.FunctionDeclaration)
		if !ok || function.Function == nil {
			continue
		}
		for _, parameter := range function.Function.Parameters {
			if parameter.Span == declaration {
				return true
			}
		}
	}

	return false
}

// ReferencesForProject finds references to a resolved target in the supplied project snapshot.
func ReferencesForProject(target ReferenceTarget, sources map[string]string, resolveImport ReferenceImportResolver, includeDeclaration bool) []Reference {
	return ReferencesForProjectWithContext(context.Background(), target, sources, resolveImport, includeDeclaration)
}

// ReferencesForProjectWithContext finds references in a project snapshot with cancellation support.
func ReferencesForProjectWithContext(ctx context.Context, target ReferenceTarget, sources map[string]string, resolveImport ReferenceImportResolver, includeDeclaration bool) []Reference {
	return referencesForProjectWithSnapshot(ctx, target, sources, resolveImport, includeDeclaration, nil)
}

// ReferencesForSnapshotWithContext finds references using cached indexes from a project snapshot.
func ReferencesForSnapshotWithContext(ctx context.Context, snapshot *ProjectSemanticSnapshot, target ReferenceTarget, includeDeclaration bool) []Reference {
	if snapshot == nil {
		return nil
	}
	return ReferencesForSnapshotSourcesWithContext(ctx, snapshot, target, snapshot.Sources(), includeDeclaration)
}

// ReferencesForSnapshotSourcesWithContext searches only the supplied source set while reusing snapshot indexes.
func ReferencesForSnapshotSourcesWithContext(ctx context.Context, snapshot *ProjectSemanticSnapshot, target ReferenceTarget, sources map[string]string, includeDeclaration bool) []Reference {
	if snapshot == nil {
		return nil
	}
	return referencesForProjectWithSnapshot(ctx, target, sources, snapshot.ResolveImport, includeDeclaration, snapshot)
}

func referencesForProjectWithSnapshot(ctx context.Context, target ReferenceTarget, sources map[string]string, resolveImport ReferenceImportResolver, includeDeclaration bool, snapshot *ProjectSemanticSnapshot) []Reference {
	paths := make([]string, 0, len(sources))
	for path := range sources {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	var result []Reference
	for _, path := range paths {
		if ctx.Err() != nil {
			return nil
		}
		source := sources[path]
		var index *SemanticIndex
		if snapshot != nil {
			var exists bool
			index, exists = snapshot.SemanticIndex(path)
			if !exists {
				continue
			}
		} else {
			var err error
			index, err = AnalyzeSource(source)
			if err != nil {
				continue
			}
		}
		if ctx.Err() != nil {
			return nil
		}
		if path == target.Path {
			if includeDeclaration {
				result = append(result, Reference{Path: path, Range: SourceRangeAt(source, target.Declaration)})
			}
			if target.ImportAlias {
				for _, reference := range append(append([]QualifiedReference(nil), index.Qualified...), index.QualifiedType...) {
					if ctx.Err() != nil {
						return nil
					}
					if reference.Alias == target.Name && !index.LocalAt(target.Name, reference.Span.Start).Found {
						result = append(result, Reference{Path: path, Range: SourceRangeAt(source, reference.Span)})
					}
				}

				continue
			}
			if target.Local {
				for _, reference := range index.References {
					if ctx.Err() != nil {
						return nil
					}
					if reference.Name != target.Name || reference.TypeName {
						continue
					}
					resolved := index.LocalAt(target.Name, reference.Span.Start)
					if resolved.Found && resolved.Binding.Declaration == target.Declaration {
						result = append(result, Reference{Path: path, Range: SourceRangeAt(source, reference.Span)})
					}
				}
				for _, reference := range index.NamedArguments {
					if reference.Declaration == target.Declaration {
						result = append(result, Reference{Path: path, Range: SourceRangeAt(source, reference.Span)})
					}
				}
				if target.FunctionParameter {
					readSource := func(sourcePath string) (string, bool) {
						source, exists := sources[sourcePath]

						return source, exists
					}
					for _, reference := range namedArgumentReferencesForSnapshot(path, index, resolveImport, readSource, snapshot) {
						if reference.DeclarationPath == target.Path && reference.Declaration == target.Declaration {
							result = append(result, Reference{Path: path, Range: SourceRangeAt(source, reference.Span)})
						}
					}
				}

				continue
			}
			declarationIndex := -1
			for i, node := range index.Module.Nodes {
				if ctx.Err() != nil {
					return nil
				}
				_, _, span, ok := ASTDeclarationInfo(node)
				if ok && span == target.Declaration {
					declarationIndex = i

					break
				}
			}
			if declarationIndex >= 0 {
				for _, reference := range index.TopLevelReferences(target.Name, declarationIndex, target.TypeName) {
					result = append(result, Reference{Path: path, Range: SourceRangeAt(source, reference.Span)})
				}
			}

			continue
		}
		if target.Local {
			if target.FunctionParameter {
				readSource := func(sourcePath string) (string, bool) {
					source, exists := sources[sourcePath]

					return source, exists
				}
				for _, reference := range namedArgumentReferencesForSnapshot(path, index, resolveImport, readSource, snapshot) {
					if reference.DeclarationPath == target.Path && reference.Declaration == target.Declaration {
						result = append(result, Reference{Path: path, Range: SourceRangeAt(source, reference.Span)})
					}
				}
			}

			continue
		}
		aliases := make(map[string]struct{})
		for _, node := range index.Module.Nodes {
			if ctx.Err() != nil {
				return nil
			}
			declaration, ok := node.(*syntax.ImportDeclaration)
			if !ok || strings.HasPrefix(declaration.ModulePath, "std:") {
				continue
			}
			resolved, ok := resolveImport(path, declaration.ModulePath)
			if ok && filepath.Clean(resolved) == filepath.Clean(target.Path) {
				aliases[declaration.Name] = struct{}{}
			}
		}
		for _, reference := range index.Qualified {
			if ctx.Err() != nil {
				return nil
			}
			if _, ok := aliases[reference.Alias]; !ok || reference.Member != target.Name || index.LocalAt(reference.Alias, reference.Span.Start).Found {
				continue
			}
			result = append(result, Reference{Path: path, Range: SourceRangeAt(source, reference.Span)})
		}
		if target.TypeName {
			for _, reference := range index.QualifiedType {
				if ctx.Err() != nil {
					return nil
				}
				if _, ok := aliases[reference.Alias]; !ok || reference.Member != target.Name || index.LocalAt(reference.Alias, reference.Span.Start).Found {
					continue
				}
				result = append(result, Reference{Path: path, Range: SourceRangeAt(source, reference.Span)})
			}
		}
	}

	return result
}

// ReferencesForProjectFS finds references to the symbol at the requested position
// using only files available in projectFiles and the supplied entrypoint source.
func ReferencesForProjectFS(params NavigationParams, projectFiles fs.FS, includeDeclaration bool) []Reference {
	return ReferencesForProjectFSWithContext(context.Background(), params, projectFiles, includeDeclaration)
}

// ReferencesForProjectFSWithContext finds references in a project filesystem with cancellation support.
func ReferencesForProjectFSWithContext(ctx context.Context, params NavigationParams, projectFiles fs.FS, includeDeclaration bool) []Reference {
	if ctx.Err() != nil {
		return nil
	}
	snapshot, _, ok := projectSourceSnapshot(params, projectFiles)
	if !ok {
		return nil
	}
	target, found := ReferenceTargetAtSnapshotWithContext(ctx, snapshot, params.Entrypoint, Position{Line: params.Line, Character: params.Character})
	if !found {
		return nil
	}

	return ReferencesForSnapshotWithContext(ctx, snapshot, target, includeDeclaration)
}
