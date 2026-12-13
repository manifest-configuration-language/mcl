package mcl

import (
	"context"

	"github.com/manifest-configuration-language/mcl/internal/dependency"
	"github.com/manifest-configuration-language/mcl/internal/engine"
)

// LockFormatVersion is the only dependency format accepted by this SDK.
const LockFormatVersion = dependency.LockFormatVersion

// ProjectEntry identifies a declarative inventory target and its concrete parameters.
type ProjectEntry = engine.ProjectEntry

// ProjectRoot checks an explicit directory, or discovers a project from the current directory.
func ProjectRoot(directory string) (string, error) { return engine.ProjectRoot(directory) }

// ProjectEntries expands mcl.toml without executing MCL or fetching dependencies.
func ProjectEntries(directory string) ([]ProjectEntry, error) {
	return engine.ProjectEntries(directory)
}

// ProjectRequest specifies a declared project, variant and resolution mode.
type ProjectRequest = engine.ProjectRequest
type ProjectResult = engine.ProjectResult

// UpdateProject builds a deterministic union of all selected dependencies.
func UpdateProject(ctx context.Context, req ProjectRequest) error {
	return engine.UpdateProject(ctx, req)
}

// EvaluateProject resolves all targets and optionally checks cross-entry references.
func EvaluateProject(ctx context.Context, req ProjectRequest, check bool) ([]ProjectResult, error) {
	return engine.EvaluateProject(ctx, req, check)
}

type ProjectChange = engine.ProjectChange

// DiffProjects compares independently evaluated project roots without disclosing values.
func DiffProjects(ctx context.Context, from, to string, req ProjectRequest) ([]ProjectChange, error) {
	return engine.DiffProjects(ctx, from, to, req)
}

// ProjectEntryFor resolves one declared entry without scanning other applications.
// It returns (nil,nil) for legacy projects and errors for unmatched or duplicate targets.
func ProjectEntryFor(directory, relativePath, variant string) (*ProjectEntry, error) {
	return engine.ProjectEntryFor(directory, relativePath, variant)
}
