package lsp

import (
	"context"
	"slices"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/engine"
	"github.com/manifest-configuration-language/mcl/internal/languageservice"
	"github.com/manifest-configuration-language/mcl/internal/sourceindex"
	"github.com/manifest-configuration-language/mcl/internal/syntax"
	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

func (s *server) callAt(ctx context.Context, document protocol.TextDocumentIdentifier, position protocol.Position, partial bool) (*languageservice.CallSignature, error) {
	state := s.snapshotForRequest(ctx)
	key := string(document.URI)
	doc, ok := state.documents[key]
	if !ok || doc.SyncLost {
		return nil, nil
	}
	path := documentPath(key)
	if canonical, found := canonicalSourcePath(path); found {
		path = canonical
	}
	snapshot, err := state.semanticSnapshotForDocument(ctx, path, doc.Text)
	if ctx.Err() != nil {
		return nil, protocol.ErrRequestCancelled
	}
	if err != nil {
		return nil, err
	}
	sig := languageservice.SignatureAt(languageservice.NavigationParams{Entrypoint: path, Source: doc.Text, Line: int(position.Line), Character: int(position.Character)}, snapshot, partial)
	if !s.documentSnapshotIsCurrent(state) {
		return nil, protocol.ErrContentModified
	}
	return sig, nil
}

func (s *server) SignatureHelp(ctx context.Context, params *protocol.SignatureHelpParams) (*protocol.SignatureHelp, error) {
	if params == nil {
		return nil, nil
	}
	sig, err := s.callAt(ctx, params.TextDocument, params.Position, true)
	if err != nil || sig == nil {
		return nil, err
	}
	info := protocol.SignatureInformation{Label: sig.Label}
	if sig.Documentation != "" {
		info.Documentation = &protocol.MarkupContent{Kind: protocol.MarkupKindMarkdown, Value: sig.Documentation}
	}
	for _, name := range sig.Names {
		info.Parameters = append(info.Parameters, protocol.ParameterInformation{Label: protocol.String(name)})
	}
	result := &protocol.SignatureHelp{Signatures: []protocol.SignatureInformation{info}}
	if sig.Active >= 0 {
		result.ActiveParameter = protocol.NewNullable(protocolPosition(sig.Active))
	}
	return result, nil
}

func (s *server) CodeAction(ctx context.Context, params *protocol.CodeActionParams) ([]protocol.CommandOrCodeAction, error) {
	kind := protocol.CodeActionKindQuickFix
	if params == nil || len(params.Context.Only) > 0 && !slices.Contains(params.Context.Only, kind) {
		return nil, nil
	}
	state := s.snapshotForRequest(ctx)
	doc, ok := state.documents[string(params.TextDocument.URI)]
	if !ok || doc.SyncLost {
		return nil, nil
	}
	title := "Use positional required arguments and named defaults"
	var changes []languageservice.ArgumentEdit
	if _, err := syntax.ParseAST(doc.Text); err != nil {
		diagnostic, ok := syntax.SyntaxDiagnosticFromError(err)
		if !ok {
			return nil, nil
		}
		at := languageservice.SourceRangeAt(doc.Text, diagnostic.Span)
		if at.Start.Line > int(params.Range.End.Line) || at.End.Line < int(params.Range.Start.Line) {
			return nil, nil
		}
		span, text, found := syntax.SuggestSyntaxFix(doc.Text, diagnostic.Span)
		if !found {
			return nil, nil
		}
		changes = []languageservice.ArgumentEdit{{Range: languageservice.SourceRangeAt(doc.Text, span), NewText: text}}
		title = "Use canonical MCL block syntax"
	} else {
		sig, err := s.callAt(ctx, params.TextDocument, params.Range.Start, false)
		if err != nil || sig == nil || len(sig.Edits) == 0 {
			return nil, err
		}
		changes = sig.Edits
	}
	if ctx.Err() != nil {
		return nil, protocol.ErrRequestCancelled
	}
	if !s.documentSnapshotIsCurrent(state) {
		return nil, protocol.ErrContentModified
	}
	edits := make([]protocol.TextEdit, 0, len(changes))
	for _, edit := range changes {
		start, ok := lspPosition(edit.Range.Start)
		end, endOK := lspPosition(edit.Range.End)
		if !ok || !endOK {
			return nil, nil
		}
		edits = append(edits, protocol.TextEdit{Range: protocol.Range{Start: start, End: end}, NewText: edit.NewText})
	}
	workspace := &protocol.WorkspaceEdit{Changes: map[uri.URI][]protocol.TextEdit{params.TextDocument.URI: edits}}
	return []protocol.CommandOrCodeAction{&protocol.CodeAction{Title: title, Kind: &kind, Edit: workspace}}, nil
}

func (s *server) Hover(ctx context.Context, params *protocol.HoverParams) (*protocol.Hover, error) {
	if params == nil {
		return nil, nil
	}
	state := s.snapshotForRequest(ctx)
	key := string(params.TextDocument.URI)
	doc, ok := state.documents[key]
	if !ok || doc.SyncLost {
		return nil, nil
	}
	path := documentPath(key)
	if canonical, found := canonicalSourcePath(path); found {
		path = canonical
	}
	snapshot, err := state.semanticSnapshotForDocument(ctx, path, doc.Text)
	if ctx.Err() != nil {
		return nil, protocol.ErrRequestCancelled
	}
	if err != nil {
		return nil, err
	}
	result := languageservice.HoverForSnapshot(snapshot, path, languageservice.Position{Line: int(params.Position.Line), Character: int(params.Position.Character)})
	if !s.documentSnapshotIsCurrent(state) {
		return nil, protocol.ErrContentModified
	}
	if result == nil {
		pos := languageservice.Position{Line: int(params.Position.Line), Character: int(params.Position.Character)}
		if apiVersion, kind, _, found := languageservice.ResourceSchemaAt(doc.Text, pos); found {
			if _, summary, description, ok := engine.RenderKubernetesSchemaMCL(apiVersion, kind); ok {
				value := "```mcl\n" + summary + "\n```"
				if description != "" {
					value += "\n\n" + description
				}
				return &protocol.Hover{Contents: &protocol.MarkupContent{Kind: protocol.MarkupKindMarkdown, Value: value}}, nil
			}
		}
		if offset, err := sourceindex.New(doc.Text).OffsetAt(sourceindex.Position{Line: pos.Line, Character: pos.Character}); err == nil {
			if field, found := engine.KubernetesResourceFieldHover(doc.Text, offset); found {
				value := "```mcl\n" + field.Name + ": " + field.Type + "\n```"
				if field.Description != "" {
					value += "\n\n" + field.Description
				}
				if len(field.Enum) > 0 {
					value += "\n\nAllowed values: `" + strings.Join(field.Enum, "`, `") + "`"
				}
				return &protocol.Hover{Contents: &protocol.MarkupContent{Kind: protocol.MarkupKindMarkdown, Value: value}}, nil
			}
		}
		return nil, nil
	}
	value := "```mcl\n" + result.Contents + "\n```"
	if result.Documentation != "" {
		value += "\n\n" + result.Documentation
	}
	return &protocol.Hover{Contents: &protocol.MarkupContent{Kind: protocol.MarkupKindMarkdown, Value: value}}, nil
}
