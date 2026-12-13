package dependency

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	contentutil "github.com/manifest-configuration-language/mcl/internal/content"
)

// ProjectSchema identifies a served CRD version by content, without embedding
// OpenAPI bodies in mcl.lock. The provider is a reproducible cold-cache recipe.
type ProjectSchema struct {
	ChartDigest string                    `json:"chartDigest,omitempty"`
	Variant     string                    `json:"variant"`
	Group       string                    `json:"group"`
	APIVersion  string                    `json:"apiVersion"`
	Kind        string                    `json:"kind"`
	Scope       string                    `json:"scope"`
	Plural      string                    `json:"plural"`
	Provider    string                    `json:"provider"`
	Parameters  map[string]jsontext.Value `json:"parameters"`
	SHA256      string                    `json:"sha256"`
}

func compareProjectSchema(a, b ProjectSchema) int {
	return cmp.Or(strings.Compare(a.Variant, b.Variant), strings.Compare(a.Group, b.Group), strings.Compare(a.APIVersion, b.APIVersion), strings.Compare(a.Kind, b.Kind))
}

func validateSchemaIndex(index []ProjectSchema) error {
	for i, s := range index {
		if (s.ChartDigest != "" && !contentutil.IsSHA256(s.ChartDigest)) || !fs.ValidPath(s.Provider) || strings.ContainsAny(s.Provider, ":\\") || !strings.HasSuffix(s.Provider, ".mcl") || !contentutil.IsSHA256(s.SHA256) || !strings.Contains(s.APIVersion, "/") || s.Kind == "" || s.Plural == "" || (s.Scope != "Namespaced" && s.Scope != "Cluster") || (s.Group != "steady" && s.Group != "bootstrap") {
			return fmt.Errorf("invalid project schema for %s %s", s.APIVersion, s.Kind)
		}
		if i > 0 && compareProjectSchema(index[i-1], s) >= 0 {
			return errors.New("project schema index must be sorted and unique")
		}
	}
	return nil
}

// SchemaIndex returns the immutable, ordered list of project CRD providers.
func (lock *Lock) SchemaIndex() []ProjectSchema { return lock.projectSchemas }

// SetSchemaIndex records the complete index, or replaces only a single variant.
func (lock *Lock) SetSchemaIndex(index []ProjectSchema, variant string) error {
	if !lock.update {
		return errors.New("cannot modify schema index outside an update")
	}
	if variant != "" {
		for _, schema := range lock.projectSchemas {
			if schema.Variant != variant {
				index = append(index, schema)
			}
		}
	}
	slices.SortFunc(index, compareProjectSchema)
	if err := validateSchemaIndex(index); err != nil {
		return err
	}
	lock.projectSchemas = index
	return nil
}

// ReadProjectSchema reads a verified digest from either the shared or local cache.
func (lock *Lock) ReadProjectSchema(digest string) ([]byte, error) {
	if !contentutil.IsSHA256(digest) {
		return nil, errors.New("invalid project schema digest")
	}
	data, err := lock.readCache(digest, maxRemoteManifestSize)
	if err != nil {
		return nil, err
	}
	if contentutil.SHA256(data) != digest {
		return nil, fmt.Errorf("cached project schema %s does not match its digest", digest)
	}
	return data, nil
}

// CacheProjectSchema populates the content cache, never a lock, on a verified fetch.
func (lock *Lock) CacheProjectSchema(digest string, data []byte) error {
	if contentutil.SHA256(data) != digest || len(data) > maxRemoteManifestSize {
		return errors.New("project schema digest or size mismatch")
	}
	if !lock.update && !lock.fetchLocked {
		return nil
	}
	return lock.writeCache(digest, data)
}

// BeginProjectUpdate retains the previous lock as an integrity baseline. A
// partial refresh must additionally retain all unvisited dependencies.
func (lock *Lock) BeginProjectUpdate(partial bool) error {
	if !lock.update {
		return errors.New("not updating dependencies")
	}
	previous, err := openWithFilesystem(lock.ctx, lock.root, false, lock.identity, lock.filesystem)
	if err != nil {
		if !partial {
			data, readErr := lock.filesystem.readLimitedFile("mcl.lock", maxRemoteManifestSize)
			var v struct {
				Version int `json:"version"`
			}
			if readErr == nil && json.Unmarshal(data, &v) == nil && v.Version > 0 && v.Version < LockFormatVersion {
				return nil
			}
		}
		return err
	}
	lock.previous = previous
	if partial {
		lock.inheritHelmRepositories(previous)
		lock.manifests = maps.Clone(previous.manifests)
		lock.schemas = maps.Clone(previous.schemas)
		lock.charts = maps.Clone(previous.charts)
		lock.chartDependencies = cloneNested(previous.chartDependencies)
		lock.ociCharts = cloneNested(previous.ociCharts)
		lock.gitSources = maps.Clone(previous.gitSources)
		lock.projectSchemas = slices.Clone(previous.projectSchemas)
	}
	return nil
}

func cloneNested[T any](source map[string]map[string]T) map[string]map[string]T {
	result := make(map[string]map[string]T, len(source))
	for key, values := range source {
		result[key] = maps.Clone(values)
	}
	return result
}

func (lock *Lock) verifyProjectDependencies(previous *Lock) error {
	if previous == nil {
		return nil
	}
	if err := lock.verifyHelmRepositories(previous); err != nil {
		return err
	}
	check := func(now, old map[string]string) error {
		for key, digest := range now {
			if value, ok := old[key]; ok && value != digest {
				return fmt.Errorf("digest changed for pinned dependency %q", key)
			}
		}
		return nil
	}
	if err := check(lock.manifests, previous.manifests); err != nil {
		return err
	}
	if err := check(lock.schemas, previous.schemas); err != nil {
		return err
	}
	if err := check(lock.charts, previous.charts); err != nil {
		return err
	}
	for source, versions := range lock.ociCharts {
		for version, entry := range versions {
			if old, ok := previous.ociCharts[source][version]; ok && old != entry {
				return fmt.Errorf("digest changed for pinned OCI dependency %q version %q", source, version)
			}
		}
	}
	for key, entry := range lock.gitSources {
		if old, ok := previous.gitSources[key]; ok && old != entry {
			return fmt.Errorf("digest changed for pinned Git dependency %q", key)
		}
	}
	return nil
}

func (lock *Lock) saveChanged(data []byte) error {
	if lock.previous != nil {
		prior, err := lock.filesystem.readLimitedFile("mcl.lock", maxRemoteManifestSize)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if bytes.Equal(prior, data) {
			return nil
		}
	}
	return lock.filesystem.writeFileAtomic("mcl.lock", data)
}

// ProjectChartArchive retrieves only archives already pinned by this lock.
func (lock *Lock) ProjectChartArchive(digest string) ([]byte, error) {
	for url, sha := range lock.charts {
		if sha == digest {
			return lock.LoadChart(url)
		}
	}
	for source, versions := range lock.ociCharts {
		for version, meta := range versions {
			if meta.ArchiveDigest == digest {
				return lock.LoadOCIChart(source, version)
			}
		}
	}
	return nil, fmt.Errorf("unknown project chart digest %q", digest)
}
