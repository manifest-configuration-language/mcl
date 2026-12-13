package engine

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/manifest-configuration-language/mcl/internal/dependency"
	"github.com/manifest-configuration-language/mcl/internal/helmrender"
)

// ExportChart materializes an offline wrapper with its original, digest-verified
// dependency archives. Chart.yaml is published last, after all writes succeed.
func ExportChart(ctx context.Context, directory, destination string) error {
	if destination == "" {
		return errors.New("export chart requires --output-dir")
	}
	dir, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	root, err := discoverProjectRoot(dir)
	if err != nil {
		return err
	}
	lock, err := dependency.Open(ctx, root, false, dependencyToolchainIdentity())
	if err != nil {
		return err
	}
	if !lock.LockFileRead() {
		return errors.New("export requires mcl.lock; run mcl update and mcl fetch --locked")
	}
	files, err := helmrender.LocalFilesForExport(helmrender.LoadRequest{
		Source: ".", ProjectRoot: root, SourcePath: filepath.Join(dir, "Chart.yaml"), Lock: lock,
	})
	if err != nil {
		return err
	}
	out, err := emptyExportDirectory(destination)
	if err != nil {
		return err
	}
	defer out.Close()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if name == "Chart.yaml" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		dir := filepath.Dir(filepath.FromSlash(name))
		if dir != "." {
			if err := out.MkdirAll(dir, 0o700); err != nil {
				return err
			}
		}
		if err := writeExport(out, filepath.FromSlash(name), files[name]); err != nil {
			return err
		}
	}
	return writeExport(out, "Chart.yaml", files["Chart.yaml"])
}

func emptyExportDirectory(destination string) (*os.Root, error) {
	if err := os.MkdirAll(destination, 0o700); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(destination)
	if err != nil {
		return nil, err
	}
	if len(entries) > 0 {
		return nil, errors.New("export requires an empty output directory")
	}
	return os.OpenRoot(destination)
}
