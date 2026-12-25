package lsp

import (
	"context"
	"path/filepath"

	"github.com/manifest-configuration-language/mcl/internal/engine"
	"github.com/manifest-configuration-language/mcl/internal/languageservice"
	"github.com/manifest-configuration-language/mcl/internal/sourceindex"
	"go.lsp.dev/protocol"
	"go.lsp.dev/uri"
)

func resourceSchemaLocation(path, source string, position protocol.Position) (*protocol.Location, bool) {
	apiVersion, kind, _, found := languageservice.ResourceSchemaAt(source, languageservice.Position{
		Line: int(position.Line), Character: int(position.Character),
	})
	if !found {
		return nil, false
	}
	projectRoot := ""
	if path != "" {
		if discovered, err := engine.DiscoverProjectRoot(filepath.Dir(path)); err == nil {
			projectRoot = discovered
		}
	}
	schemaPath, ok := engine.EnsureKubernetesSchemaFile(projectRoot, apiVersion, kind)
	if !ok {
		return nil, false
	}
	targetURI := uri.URI(filePathToURI(schemaPath))
	return &protocol.Location{
		URI:   targetURI,
		Range: protocol.Range{Start: protocol.Position{Line: 0, Character: 0}, End: protocol.Position{Line: 0, Character: 0}},
	}, true
}

func (s *server) TypeDefinition(ctx context.Context, params *protocol.TypeDefinitionParams) (protocol.DefinitionResult, error) {
	if ctx.Err() != nil {
		return nil, protocol.ErrRequestCancelled
	}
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
		// 編集中の構文エラーなどでsnapshotを作れない場合はサーバー終了ではなく空結果を返す。
		return nil, nil //nolint:nilerr
	}
	definition := languageservice.TypeDefinitionForSnapshot(snapshot, path, languageservice.Position{
		Line: int(params.Position.Line), Character: int(params.Position.Character),
	})
	if !s.documentSnapshotIsCurrent(state) {
		return nil, protocol.ErrContentModified
	}
	if definition == nil {
		if loc, ok := resourceSchemaLocation(path, doc.Text, params.Position); ok {
			return loc, nil
		}
		return nil, nil
	}
	start, startOK := lspPosition(definition.Range.Start)
	end, endOK := lspPosition(definition.Range.End)
	if !startOK || !endOK {
		return nil, nil
	}
	targetURI := uri.URI(filePathToURI(definition.Path))
	if openURI, _, open := state.openDocumentForPath(definition.Path); open {
		targetURI = uri.URI(openURI)
	}
	return &protocol.Location{
		URI:   targetURI,
		Range: protocol.Range{Start: start, End: end},
	}, nil
}

func (s *server) DocumentLink(ctx context.Context, params *protocol.DocumentLinkParams) ([]protocol.DocumentLink, error) {
	if ctx.Err() != nil {
		return nil, protocol.ErrRequestCancelled
	}
	if params == nil {
		return []protocol.DocumentLink{}, nil
	}
	state := s.snapshotForRequest(ctx)
	key := string(params.TextDocument.URI)
	doc, ok := state.documents[key]
	if !ok || doc.SyncLost {
		return []protocol.DocumentLink{}, nil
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
		// 編集中の構文エラーなどでsnapshotを作れない場合はサーバー終了ではなく空結果を返す。
		return []protocol.DocumentLink{}, nil //nolint:nilerr
	}
	links := languageservice.DocumentLinksForSnapshot(snapshot, path)
	result := make([]protocol.DocumentLink, 0, len(links))
	for _, link := range links {
		start, startOK := lspPosition(link.Range.Start)
		end, endOK := lspPosition(link.Range.End)
		if !startOK || !endOK {
			continue
		}
		targetURI := uri.URI(filePathToURI(link.Path))
		if openURI, _, open := state.openDocumentForPath(link.Path); open {
			targetURI = uri.URI(openURI)
		}
		tooltip := link.Tooltip
		result = append(result, protocol.DocumentLink{
			Range:   protocol.Range{Start: start, End: end},
			Target:  &targetURI,
			Tooltip: &tooltip,
		})
	}
	if !s.documentSnapshotIsCurrent(state) {
		return nil, protocol.ErrContentModified
	}
	return result, nil
}

func (s *server) DocumentSymbol(ctx context.Context, params *protocol.DocumentSymbolParams) (protocol.DocumentSymbolResult, error) {
	if ctx.Err() != nil {
		return nil, protocol.ErrRequestCancelled
	}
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
		// 編集中の構文エラーなどでsnapshotを作れない場合はサーバー終了ではなく空結果を返す。
		return nil, nil //nolint:nilerr
	}
	symbols := languageservice.DocumentSymbolsForSnapshot(snapshot, path)
	result := make([]protocol.DocumentSymbol, 0, len(symbols))
	for _, symbol := range symbols {
		start, startOK := lspPosition(symbol.Range.Start)
		end, endOK := lspPosition(symbol.Range.End)
		selStart, selStartOK := lspPosition(symbol.SelectionRange.Start)
		selEnd, selEndOK := lspPosition(symbol.SelectionRange.End)
		if !startOK || !endOK || !selStartOK || !selEndOK {
			continue
		}
		if symbol.Kind < 0 || uint64(symbol.Kind) > uint64(^uint32(0)) {
			continue
		}
		item := protocol.DocumentSymbol{
			Name:           symbol.Name,
			Kind:           protocol.SymbolKind(symbol.Kind),
			Range:          protocol.Range{Start: start, End: end},
			SelectionRange: protocol.Range{Start: selStart, End: selEnd},
		}
		if symbol.Detail != "" {
			detail := symbol.Detail
			item.Detail = &detail
		}
		result = append(result, item)
	}
	if !s.documentSnapshotIsCurrent(state) {
		return nil, protocol.ErrContentModified
	}
	return protocol.DocumentSymbolSlice(result), nil
}

func (s *server) PrepareRename(ctx context.Context, params *protocol.PrepareRenameParams) (protocol.PrepareRenameResult, error) {
	if ctx.Err() != nil {
		return nil, protocol.ErrRequestCancelled
	}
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
		// 編集中の構文エラーなどでsnapshotを作れない場合はサーバー終了ではなく空結果を返す。
		return nil, nil //nolint:nilerr
	}
	target, ok := languageservice.ReferenceTargetAtSnapshotWithContext(ctx, snapshot, path, languageservice.Position{
		Line: int(params.Position.Line), Character: int(params.Position.Character),
	})
	if !s.documentSnapshotIsCurrent(state) {
		return nil, protocol.ErrContentModified
	}
	if !ok {
		return nil, nil
	}
	index := sourceindex.New(doc.Text)
	offset, err := index.OffsetAt(sourceindex.Position{
		Line: int(params.Position.Line), Character: int(params.Position.Character),
	})
	if err != nil {
		// 編集中の構文エラーなどでsnapshotを作れない場合はサーバー終了ではなく空結果を返す。
		return nil, nil //nolint:nilerr
	}
	nameStart := offset
	for nameStart > 0 && isIdentifierChar(doc.Text[nameStart-1]) {
		nameStart--
	}
	nameEnd := offset
	for nameEnd < len(doc.Text) && isIdentifierChar(doc.Text[nameEnd]) {
		nameEnd++
	}
	if nameEnd <= nameStart {
		return nil, nil
	}
	start := index.PositionAt(nameStart)
	end := index.PositionAt(nameEnd)
	lspStart, startOK := lspPosition(languageservice.Position{Line: start.Line, Character: start.Character})
	lspEnd, endOK := lspPosition(languageservice.Position{Line: end.Line, Character: end.Character})
	if !startOK || !endOK {
		return nil, nil
	}
	_ = target
	return &protocol.PrepareRenamePlaceholder{
		Range:       protocol.Range{Start: lspStart, End: lspEnd},
		Placeholder: doc.Text[nameStart:nameEnd],
	}, nil
}

func isIdentifierChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}
