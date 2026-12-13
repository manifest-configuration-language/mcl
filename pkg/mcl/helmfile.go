package mcl

import (
	"context"

	"github.com/manifest-configuration-language/mcl/internal/engine"
)

// ExportHelmfile writes the verified, offline bootstrap release set to an empty directory.
func ExportHelmfile(ctx context.Context, filename, destination string) error {
	return engine.ExportHelmfile(ctx, filename, destination)
}

// ExportChart writes a bootstrap chart and its verified dependencies to an empty directory.
func ExportChart(ctx context.Context, directory, destination string) error {
	return engine.ExportChart(ctx, directory, destination)
}
