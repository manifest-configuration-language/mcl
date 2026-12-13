package dependency

import (
	"errors"
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"
)

type repositoryLocks map[string]map[string]map[string]string

func ValidateRepositorySource(repository, name, version string) error {
	u, err := ValidatedManifestURL(repository)
	if err != nil || u.RawQuery != "" || u.ForceQuery {
		return errors.New("Helm repository must be an HTTPS URL without query or fragment")
	}
	return ValidateFixedChart(name, version)
}

func ValidateFixedChart(name, version string) error {
	if name == "" || strings.ContainsAny(name, "/\\: \n\t") || name == ".." || name == "." {
		return errors.New("Helm chart requires a single chart name")
	}
	if _, err := semver.StrictNewVersion(strings.TrimPrefix(version, "v")); err != nil {
		return fmt.Errorf("Helm chart requires a fixed semantic version, got %q", version)
	}
	return nil
}

func (r repositoryLocks) put(repository, name, version, archive string) {
	if r[repository] == nil {
		r[repository] = make(map[string]map[string]string)
	}
	if r[repository][name] == nil {
		r[repository][name] = make(map[string]string)
	}
	r[repository][name][version] = archive
}

func (lock *Lock) loadRepositories(entries repositoryLocks) error {
	for repository, charts := range entries {
		for name, versions := range charts {
			for version, archive := range versions {
				if err := ValidateRepositorySource(repository, name, version); err != nil {
					return fmt.Errorf("invalid Helm repository lock: %w", err)
				}
				if _, ok := lock.charts[archive]; !ok {
					return fmt.Errorf("missing locked chart digest for %q", archive)
				}
				lock.helmRepositories.put(repository, name, version, archive)
			}
		}
	}
	return nil
}

// RepositoryChart returns the pinned archive URL. Only update can consult an index.
func (lock *Lock) RepositoryChart(repository, name, version string) (string, error) {
	if lock == nil {
		return "", errors.New("Helm repository requires dependency locking")
	}
	if err := ValidateRepositorySource(repository, name, version); err != nil {
		return "", err
	}
	if !lock.update {
		archive := lock.helmRepositories[repository][name][version]
		if archive == "" {
			return "", fmt.Errorf("%w: Helm repository chart %q %q is not locked; run mcl update", ErrRemoteDependencyUnavailable, name, version)
		}
		return archive, nil
	}
	archive, _, err := lock.ResolveChartDependency(repository, name, version)
	if err != nil {
		return "", err
	}
	lock.helmRepositories.put(repository, name, version, archive)
	return archive, nil
}

func (lock *Lock) verifyHelmRepositories(previous *Lock) error {
	if previous == nil {
		return nil
	}
	for repo, charts := range lock.helmRepositories {
		for name, versions := range charts {
			for version, archive := range versions {
				old := previous.helmRepositories[repo][name][version]
				if old != "" && previous.charts[old] != lock.charts[archive] {
					return fmt.Errorf("Helm repository %q chart %q version %q changed SHA-256 digest", repo, name, version)
				}
			}
		}
	}
	return nil
}

func (lock *Lock) inheritHelmRepositories(previous *Lock) {
	if previous == nil {
		return
	}
	for repo, charts := range previous.helmRepositories {
		for name, versions := range charts {
			for version, archive := range versions {
				lock.helmRepositories.put(repo, name, version, archive)
			}
		}
	}
}
