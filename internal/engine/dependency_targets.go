package engine

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Resolve every input before fetching anything: a single lock cannot describe
// multiple project roots, even when they are nested in one directory tree.
func dependencyTargets(ctx context.Context, request DependencyRequest, mode DependencyMode, update bool) ([]preparedEvaluationTarget, error) {
	if len(request.Paths) == 0 {
		target, err := prepareEvaluationTarget(ctx, request.Input, request.Options, mode, update)
		if err != nil {
			return nil, err
		}
		return []preparedEvaluationTarget{target}, nil
	}
	if request.Input != nil {
		return nil, errors.New("specify either a dependency input or paths, not both")
	}
	if ctx == nil {
		return nil, errors.New("evaluation context is required")
	}
	paths := make(map[string]struct{})
	for _, path := range request.Paths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if path == "" {
			return nil, errors.New("file input path is required")
		}
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		canonical, err := filepath.EvalSymlinks(absolute)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(canonical)
		if err != nil {
			return nil, err
		}
		switch {
		case info.IsDir():
			if err := discoverDependencyEntries(ctx, canonical, paths); err != nil {
				return nil, err
			}
		case info.Mode().IsRegular():
			paths[canonical] = struct{}{}
		default:
			return nil, fmt.Errorf("dependency input %q must be a regular file or directory", path)
		}
	}
	entries := slices.Sorted(maps.Keys(paths))
	targets := make([]preparedEvaluationTarget, 0, len(entries))
	for _, path := range entries {
		target, err := prepareEvaluationTarget(ctx, FileInput{Path: path}, request.Options, mode, update)
		if err != nil {
			return nil, err
		}
		if len(targets) > 0 && targets[0].root != target.root {
			return nil, fmt.Errorf("dependency inputs must share one MCL project root: %q and %q", targets[0].root, target.root)
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func discoverDependencyEntries(ctx context.Context, directory string, paths map[string]struct{}) error {
	found := false
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if path != directory && (entry.Name() == ".git" || entry.Name() == ".mcl") {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.Name() == projectConfigFileName && filepath.Dir(path) != directory {
			return fmt.Errorf("nested MCL project %q: update or fetch each project separately", filepath.Dir(path))
		}
		if !strings.HasPrefix(entry.Name(), ".") && strings.HasSuffix(entry.Name(), ".mcl") && entry.Type().IsRegular() {
			paths[filepath.Dir(path)] = struct{}{}
			found = true
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("no .mcl files in %q", directory)
	}
	return nil
}
