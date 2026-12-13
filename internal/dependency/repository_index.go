//go:build !js

package dependency

import (
	"fmt"

	repo "helm.sh/helm/v4/pkg/repo/v1"
	"sigs.k8s.io/yaml"
)

func chartArchiveURL(indexData []byte, repository, name, version string) (string, error) {
	var index repo.IndexFile
	if err := yaml.Unmarshal(indexData, &index); err != nil {
		return "", fmt.Errorf("decode Helm Chart repository index: %w", err)
	}
	for _, entry := range index.Entries[name] {
		if entry == nil || entry.Metadata == nil {
			return "", fmt.Errorf("invalid Helm Chart repository entry for %q", name)
		}
	}
	chart, err := index.Get(name, version)
	if err != nil || chart.Version != version || len(chart.URLs) == 0 || chart.URLs[0] == "" {
		return "", fmt.Errorf("helm Chart dependency %q version %q has no archive URL", name, version)
	}
	archive, err := repo.ResolveReferenceURL(repository, chart.URLs[0])
	if err != nil {
		return "", fmt.Errorf("resolve Helm Chart dependency archive URL: %w", err)
	}
	if _, err := ValidatedManifestURL(archive); err != nil {
		return "", fmt.Errorf("helm Chart dependency archive URL: %w", err)
	}
	return archive, nil
}
