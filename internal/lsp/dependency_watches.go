package lsp

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"go.lsp.dev/protocol"
)

type dependencyWatches struct {
	paths      []string
	id         string
	generation uint64
	pending    bool
}

var escapeGlob = strings.NewReplacer("[", "[[]", "]", "[]]", "*", "[*]", "?", "[?]", "{", "[{]", "}", "[}]")

func dependencyWatchPaths(documents map[string]documentState) []string {
	var paths []string
	for _, doc := range documents {
		for _, path := range doc.Dependencies {
			if !filepath.IsAbs(path) || filepath.Ext(path) == ".mcl" || filepath.Base(path) == "mcl.toml" || filepath.Base(path) == "mcl.lock" {
				continue
			}
			paths = append(paths, path)
		}
	}
	return normalizePaths(paths)
}

func (s *server) dependencyPattern(path string) any {
	if s.relativeWatchPatterns {
		return map[string]string{"baseUri": filePathToURI(filepath.Dir(path)), "pattern": escapeGlob.Replace(filepath.Base(path))}
	}
	for _, root := range s.workspaceRoots {
		if relative, err := filepath.Rel(root, path); err == nil && filepath.IsLocal(relative) {
			return escapeGlob.Replace(filepath.ToSlash(relative))
		}
	}
	return "**/" + escapeGlob.Replace(filepath.Base(path))
}

// Keep one replaceable registration for the union of open documents' dependencies.
// Requests are serialized, but RPCs must not hold the server mutex while awaiting a reply.
func (s *server) syncDependencyWatchesLocked() {
	state := &s.dependencyWatches
	if !s.canWatchMCLFiles || s.callback == nil || state.pending {
		return
	}
	paths := dependencyWatchPaths(s.documents)
	if slices.Equal(paths, state.paths) {
		return
	}
	oldID := state.id
	state.generation++
	state.pending = true
	newID := ""
	var watchers []map[string]any
	if len(paths) > 0 {
		newID = fmt.Sprintf("mcl-dependencies-%d", state.generation)
		for _, path := range paths {
			watchers = append(watchers, map[string]any{globPatternKey: s.dependencyPattern(path), "kind": 7})
		}
	}
	go func() {
		var err error
		if newID != "" {
			err = s.callback("client/registerCapability", map[string]any{"registrations": []map[string]any{{
				"id": newID, "method": workspaceWatchedFilesMethod, "registerOptions": map[string]any{"watchers": watchers},
			}}})
		}
		if err == nil && oldID != "" {
			// "unregisterations" is the spelling defined by LSP, including 3.17.
			_ = s.callback("client/unregisterCapability", protocol.UnregistrationParams{Unregisterations: []protocol.Unregistration{{ID: oldID, Method: workspaceWatchedFilesMethod}}})
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		state.pending = false
		if err == nil {
			state.paths = paths
			state.id = newID
			s.syncDependencyWatchesLocked()
		}
	}()
}
