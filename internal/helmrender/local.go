package helmrender

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/dependency"
	v2 "helm.sh/helm/v4/pkg/chart/v2"
)

// Fixed wrapper charts can use mcl.lock directly. Never run an implicit
// dependency update, synthesize Chart.lock, or guess the repository's URL.
func loadLocalDependencies(parent *v2.Chart, digest string, request LoadRequest) (string, error) {
	if parent.Lock != nil || len(parent.Metadata.Dependencies) == 0 || len(parent.Dependencies()) != 0 {
		return loadLockedDependencies(parent, digest, request.Lock)
	}
	if request.Lock == nil {
		return "", errors.New("local Helm Chart dependencies require a lock; run mcl update")
	}
	digests := make([]chartDependencyDigest, 0, len(parent.Metadata.Dependencies))
	for _, requirement := range parent.Metadata.Dependencies {
		if requirement == nil {
			return "", errors.New("missing Helm Chart dependency metadata")
		}
		uri, err := localDependencySource(request.Lock, requirement)
		if err != nil {
			return "", fmt.Errorf("local Helm Chart dependency %q: %w", requirement.Name, err)
		}
		child, err := Load(LoadRequest{Source: uri, Version: requirement.Version, Lock: request.Lock})
		if err != nil {
			return "", fmt.Errorf("local Helm Chart dependency %q: %w", requirement.Name, err)
		}
		if !child.MatchesName(requirement.Name) {
			return "", fmt.Errorf("locked archive does not contain Helm Chart %q", requirement.Name)
		}
		parent.AddDependency(child.source.(*v2.Chart))
		alias := requirement.Alias
		if alias == "" {
			alias = requirement.Name
		}
		digests = append(digests, chartDependencyDigest{Alias: alias, Digest: child.ContentDigest})
		if request.exportFiles != nil {
			if child.RemoteDigest != child.ContentDigest {
				return "", fmt.Errorf("dependency %q requires additional, unbundled subcharts; cannot export its original archive for offline Helm", requirement.Name)
			}
			var data []byte
			if strings.HasPrefix(uri, "oci://") {
				data, err = request.Lock.LoadOCIChart(uri, requirement.Version)
			} else {
				data, err = request.Lock.LoadChart(uri)
			}
			if err != nil {
				return "", err
			}
			name := "charts/" + requirement.Name + "-" + requirement.Version + ".tgz"
			if !fs.ValidPath(name) {
				return "", fmt.Errorf("invalid Helm archive filename %q", name)
			}
			request.exportFiles[name] = data
		}
	}
	return compositeChartDigest(digest, digests)
}

func localDependencySource(lock *dependency.Lock, requirement *v2.Dependency) (string, error) {
	if strings.HasPrefix(requirement.Repository, "oci://") {
		if err := dependency.ValidateFixedChart(requirement.Name, requirement.Version); err != nil {
			return "", err
		}
		uri, err := url.JoinPath(requirement.Repository, requirement.Name)
		if err != nil {
			return "", err
		}
		return uri, dependency.ValidateOCIChartSource(uri)
	}
	return lock.RepositoryChart(requirement.Repository, requirement.Name, requirement.Version)
}

// LocalFilesForExport returns local files accepted by Helm's loader plus verified
// archives, so checkout contents and the dependency cache are never modified.
func LocalFilesForExport(request LoadRequest) (map[string][]byte, error) {
	if request.Lock == nil || request.Lock.IsUpdate() || request.Lock.IsLockedFetch() {
		return nil, errors.New("helm chart export requires an offline dependency lock")
	}
	request.exportFiles = make(map[string][]byte)
	loaded, err := Load(request)
	if err != nil {
		return nil, err
	}
	if loaded.LocalPath == "" {
		return nil, errors.New("chart export requires a local chart directory")
	}
	current := loaded.source.(*v2.Chart)
	for _, file := range current.Raw {
		if !fs.ValidPath(file.Name) {
			return nil, fmt.Errorf("invalid local chart file %q", file.Name)
		}
		if _, exists := request.exportFiles[file.Name]; exists {
			return nil, fmt.Errorf("duplicate local chart file %q", file.Name)
		}
		request.exportFiles[file.Name] = file.Data
	}
	if current.Lock != nil && len(current.Metadata.Dependencies) != 0 && !hasBundledCharts(request.exportFiles) {
		return nil, errors.New("unbundled Chart.lock-based charts require helm dependency build before standalone export")
	}
	return request.exportFiles, nil
}

func hasBundledCharts(files map[string][]byte) bool {
	for name := range files {
		if strings.HasPrefix(name, "charts/") {
			return true
		}
	}
	return false
}
