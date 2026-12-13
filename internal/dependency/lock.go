package dependency

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	contentutil "github.com/manifest-configuration-language/mcl/internal/content"
	"github.com/manifest-configuration-language/mcl/internal/netpolicy"
	"github.com/manifest-configuration-language/mcl/internal/safepath"
	"golang.org/x/sync/singleflight"
)

// LockFormatVersion is shared by the SDK, CLI and external renderers.
const LockFormatVersion = 5

const maxRemoteManifestSize = 16 << 20

const maxRemoteChartArchiveSize = 64 << 20

const maxRemoteHelmRepositoryIndexSize = 64 << 20

const maxRemoteGitTreeSize = 32 << 20

const maxRemoteRedirects = 10

const schemeHTTPS = "https"

// DefaultCacheMaxBytes limits the total size of cached dependencies to 1 GiB by default.
const DefaultCacheMaxBytes int64 = 1 << 30

const cacheMaxBytesEnvVar = "MCL_CACHE_MAX_BYTES"

var cachePruneLocks sync.Map

const (
	// MaxKustomizeSourceBytes limits the combined size of files in a Kustomize source.
	MaxKustomizeSourceBytes = 16 << 20
	// MaxKustomizeSourceFiles limits the number of files in a Kustomize source.
	MaxKustomizeSourceFiles = 10000
)

// ErrRemoteDependencyUnavailable marks a remote dependency that cannot be loaded from the local lock cache.
var ErrRemoteDependencyUnavailable = errors.New("remote dependency is unavailable offline")

type Lock struct {
	inflight       singleflight.Group
	previous       *Lock
	projectSchemas []ProjectSchema
	identity       ToolchainIdentity
	//nolint:containedctx // Lockは同一の依存更新処理で使う取得Contextを共有します。
	ctx               context.Context
	root              string
	cacheFilesystem   *rootFilesystem
	cacheMaxBytes     int64
	update            bool
	fetchLocked       bool
	lockFileRead      bool
	manifests         map[string]string
	schemas           map[string]string
	charts            map[string]string
	chartDependencies map[string]map[string]chartDependencyLock
	repositoryIndexes map[string][]byte
	helmRepositories  repositoryLocks
	ociCharts         map[string]map[string]ociChartLock
	gitSources        map[string]gitSourceLock
	fetched           map[string][]byte
	filesystem        *rootFilesystem
	remoteFetcher     func(context.Context, string, string) ([]byte, error)
	gitFetcher        func(context.Context, string, string, string) ([]byte, error)
	ociChartFetcher   func(context.Context, string, string) ([]byte, ociChartLock, error)
}

type ociChartLock struct {
	ManifestDigest   string `json:"manifestDigest"`
	ManifestSize     int64  `json:"manifestSize"`
	ChartLayerDigest string `json:"chartLayerDigest"`
	ChartLayerSize   int64  `json:"chartLayerSize"`
	ArchiveDigest    string `json:"archiveDigest"`
}

type gitSourceLock struct {
	Source        string `json:"source"`
	Revision      string `json:"revision"`
	Directory     string `json:"directory"`
	ArchiveDigest string `json:"archiveDigest"`
}

type lockFile struct {
	ProjectSchemas    []ProjectSchema                           `json:"projectSchemas,omitempty"`
	Version           int                                       `json:"version"`
	Toolchain         toolchainLock                             `json:"toolchain"`
	Manifests         map[string]string                         `json:"manifests"`
	Schemas           map[string]string                         `json:"schemas"`
	Charts            map[string]string                         `json:"charts"`
	HelmRepositories  repositoryLocks                           `json:"helmRepositories,omitempty"`
	ChartDependencies map[string]map[string]chartDependencyLock `json:"chartDependencies,omitempty"`
	OCICharts         map[string]map[string]ociChartLock        `json:"ociCharts"`
	GitSources        map[string]gitSourceLock                  `json:"gitSources"`
}

type chartDependencyLock struct {
	Source  string `json:"source"`
	Version string `json:"version"`
}

type toolchainLock struct {
	MCL            string `json:"mcl"`
	Revision       string `json:"revision"`
	Modified       string `json:"modified"`
	Go             string `json:"go"`
	Helm           string `json:"helm"`
	KustomizeAPI   string `json:"kustomizeAPI"`
	KustomizeKYAML string `json:"kustomizeKYAML"`
}

type ToolchainIdentity struct {
	MCL            string
	Revision       string
	Modified       string
	Go             string
	Helm           string
	KustomizeAPI   string
	KustomizeKYAML string
}

func Open(ctx context.Context, root string, update bool, identity ToolchainIdentity) (*Lock, error) {
	return openWithFilesystem(ctx, root, update, identity, newOSRootFilesystem(root))
}

// OpenUpdate opens a dependency lock for a fresh update without retaining stale entries from any existing mcl.lock.
func OpenUpdate(ctx context.Context, root string, identity ToolchainIdentity) (*Lock, error) {
	return openWithFilesystemOptions(ctx, root, true, false, false, identity, newOSRootFilesystem(root))
}

// OpenLockedFetchは記録済み依存だけを取得するLockを開きます。
func OpenLockedFetch(ctx context.Context, root string, identity ToolchainIdentity) (*Lock, error) {
	return openLockedFetchWithFilesystem(ctx, root, identity, newOSRootFilesystem(root))
}

// OpenWithFS loads the project lock and cached dependency content from a root-relative filesystem.
// Updates refresh dependencies reached by the current entrypoint and preserve entries for other entrypoints.
// Updates require files to implement AtomicFileWriter; read-only filesystems can
// still be used to evaluate projects that have an existing lock and cache.
func OpenWithFS(ctx context.Context, root string, update bool, identity ToolchainIdentity, files fs.FS) (*Lock, error) {
	if files == nil {
		return nil, errors.New("dependency filesystem is required")
	}
	if update {
		if _, ok := files.(AtomicFileWriter); !ok {
			return nil, errors.New("dependency updates require an atomic writable filesystem")
		}
	}

	return openWithFilesystem(ctx, root, update, identity, newRootFilesystem(root, files))
}

// OpenUpdateWithFS opens a dependency lock for a fresh update on an atomic writable filesystem.
func OpenUpdateWithFS(ctx context.Context, root string, identity ToolchainIdentity, files fs.FS) (*Lock, error) {
	writer, ok := files.(AtomicFileWriter)
	if !ok {
		return nil, errors.New("dependency updates require an atomic writable filesystem")
	}

	return OpenUpdateWithFSAndWriter(ctx, root, identity, files, writer)
}

// OpenUpdateWithFSAndWriter opens a dependency lock for a fresh update using separate read and atomic write filesystems.
func OpenUpdateWithFSAndWriter(ctx context.Context, root string, identity ToolchainIdentity, files fs.FS, writer AtomicFileWriter) (*Lock, error) {
	if files == nil {
		return nil, errors.New("dependency filesystem is required")
	}
	if writer == nil {
		return nil, errors.New("dependency updates require an atomic writable filesystem")
	}

	return openWithFilesystemOptions(ctx, root, true, false, false, identity, newRootFilesystemWithWriter(root, files, writer))
}

// OpenLockedFetchWithFSはproject filesystemから記録済み依存だけを取得するLockを開きます。
func OpenLockedFetchWithFS(ctx context.Context, root string, identity ToolchainIdentity, files fs.FS) (*Lock, error) {
	writer, ok := files.(AtomicFileWriter)
	if !ok {
		return nil, errors.New("locked dependency fetches require an atomic writable filesystem")
	}

	return OpenLockedFetchWithFSAndWriter(ctx, root, identity, files, writer)
}

// OpenLockedFetchWithFSAndWriter opens a locked-fetch dependency lock using separate read and atomic write filesystems.
func OpenLockedFetchWithFSAndWriter(ctx context.Context, root string, identity ToolchainIdentity, files fs.FS, writer AtomicFileWriter) (*Lock, error) {
	if files == nil {
		return nil, errors.New("dependency filesystem is required")
	}
	if writer == nil {
		return nil, errors.New("locked dependency fetches require an atomic writable filesystem")
	}

	return openWithFilesystemOptions(ctx, root, false, true, true, identity, newRootFilesystemWithWriter(root, files, writer))
}

// SetGitCredentialProvider configures credentials for HTTPS Git sources loaded by this lock.
func (lock *Lock) SetGitCredentialProvider(provider GitCredentialProvider) {
	if provider == nil {
		lock.gitFetcher = fetchGitTree

		return
	}
	lock.gitFetcher = func(ctx context.Context, source, revision, directory string) ([]byte, error) {
		return fetchGitTreeWithCredentials(ctx, source, revision, directory, provider)
	}
}

// SetOCICredentialProvider configures credentials for OCI Helm chart registries loaded by this lock.
func (lock *Lock) SetOCICredentialProvider(provider OCICredentialProvider) {
	if provider == nil {
		lock.ociChartFetcher = fetchOCIChart

		return
	}
	lock.ociChartFetcher = func(ctx context.Context, source, version string) ([]byte, ociChartLock, error) {
		return fetchOCIChartWithCredentials(ctx, source, version, provider)
	}
}

// HTTPCredentials contains authentication credentials for an HTTPS dependency request.
// When BearerToken is non-empty, Authorization: Bearer <BearerToken> is sent;
// otherwise, Username/Password are sent using HTTP Basic authentication.
type HTTPCredentials struct {
	Username    string
	Password    string
	BearerToken string
}

// HTTPCredentialProvider retrieves credentials for a specific HTTPS dependency URL.
type HTTPCredentialProvider func(context.Context, string) (HTTPCredentials, error)

// SetHTTPCredentialProvider configures credentials for HTTPS manifests, schemas, and Helm repositories loaded by this lock.
func (lock *Lock) SetHTTPCredentialProvider(provider HTTPCredentialProvider) {
	if provider == nil {
		lock.remoteFetcher = fetchRemote

		return
	}
	lock.remoteFetcher = func(ctx context.Context, source, category string) ([]byte, error) {
		return fetchRemoteWithCredentials(ctx, source, category, provider)
	}
}

// SetCacheDirectory configures a shared filesystem directory for digest-addressed dependency content.
// An empty directory keeps the project-local cache, while a configured directory must be absolute.
func (lock *Lock) SetCacheDirectory(directory string) error {
	if directory == "" {
		return nil
	}
	if !filepath.IsAbs(directory) {
		return errors.New("dependency cache directory must be absolute")
	}
	if lock.filesystem == nil || !lock.filesystem.osBacked {
		return errors.New("shared dependency cache requires an OS-backed project filesystem")
	}
	directory = filepath.Clean(directory)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create dependency cache directory: %w", err)
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return fmt.Errorf("inspect dependency cache directory: %w", err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("dependency cache path must be a directory, not a symbolic link")
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		return fmt.Errorf("resolve dependency cache directory: %w", err)
	}
	lock.cacheFilesystem = newOSRootFilesystem(resolved)

	return nil
}

// SetCacheMaxBytes overrides the maximum total byte size retained in the dependency cache.
// Non-positive values fall back to MCL_CACHE_MAX_BYTES or DefaultCacheMaxBytes.
func (lock *Lock) SetCacheMaxBytes(maxBytes int64) {
	lock.cacheMaxBytes = maxBytes
}

func (lock *Lock) effectiveCacheMaxBytes() int64 {
	if lock.cacheMaxBytes > 0 {
		return lock.cacheMaxBytes
	}
	if raw := strings.TrimSpace(os.Getenv(cacheMaxBytesEnvVar)); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			return parsed
		}
	}

	return DefaultCacheMaxBytes
}

func openLockedFetchWithFilesystem(ctx context.Context, root string, identity ToolchainIdentity, files *rootFilesystem) (*Lock, error) {
	return openWithFilesystemOptions(ctx, root, false, true, true, identity, files)
}

func openWithFilesystem(ctx context.Context, root string, update bool, identity ToolchainIdentity, files *rootFilesystem) (*Lock, error) {
	return openWithFilesystemOptions(ctx, root, update, false, true, identity, files)
}

func openWithFilesystemOptions(ctx context.Context, root string, update, fetchLocked, loadExisting bool, identity ToolchainIdentity, files *rootFilesystem) (*Lock, error) {
	if ctx == nil {
		return nil, errors.New("dependency context is required")
	}
	lock := &Lock{
		ctx: ctx, root: root, update: update, fetchLocked: fetchLocked, identity: identity,
		manifests: make(map[string]string), schemas: make(map[string]string), charts: make(map[string]string), chartDependencies: make(map[string]map[string]chartDependencyLock), repositoryIndexes: make(map[string][]byte), helmRepositories: make(repositoryLocks),
		ociCharts: make(map[string]map[string]ociChartLock), gitSources: make(map[string]gitSourceLock),
		fetched: make(map[string][]byte), filesystem: files, remoteFetcher: fetchRemote, gitFetcher: fetchGitTree, ociChartFetcher: fetchOCIChart,
	}
	info, err := files.stat("mcl.lock")
	if errors.Is(err, fs.ErrNotExist) {
		return lock, nil
	}
	if err != nil {
		return nil, fmt.Errorf("stat dependency lock: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("dependency lock must be a regular file")
	}
	if !loadExisting {
		return lock, nil
	}
	data, err := files.readLimitedFile("mcl.lock", maxRemoteManifestSize)
	if err != nil {
		return nil, fmt.Errorf("read dependency lock: %w", err)
	}
	lock.lockFileRead = true
	var content lockFile
	if err := json.Unmarshal(data, &content, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("decode dependency lock: %w", err)
	}
	if content.Version != LockFormatVersion {
		return nil, fmt.Errorf("unsupported dependency lock version %d; expected %d, run mcl update --all", content.Version, LockFormatVersion)
	}
	if err := validateSchemaIndex(content.ProjectSchemas); err != nil {
		return nil, err
	}
	lock.projectSchemas = content.ProjectSchemas
	for source, digest := range content.Manifests {
		if _, err := ValidatedManifestURL(source); err != nil {
			return nil, fmt.Errorf("invalid URL in dependency lock: %w", err)
		}
		if !contentutil.IsSHA256(digest) {
			return nil, fmt.Errorf("invalid SHA-256 digest for %q", source)
		}
		lock.manifests[source] = digest
	}
	for source, digest := range content.Schemas {
		contentURL, _, err := SchemaSourceURL(source)
		if err != nil || contentURL != source {
			return nil, fmt.Errorf("invalid URL in dependency lock for Schema %q", source)
		}
		if !contentutil.IsSHA256(digest) {
			return nil, fmt.Errorf("invalid SHA-256 digest for Schema %q", source)
		}
		lock.schemas[source] = digest
	}
	for source, digest := range content.Charts {
		if _, err := ValidatedManifestURL(source); err != nil {
			return nil, fmt.Errorf("invalid URL in dependency lock for Helm Chart %q", source)
		}
		if !contentutil.IsSHA256(digest) {
			return nil, fmt.Errorf("invalid SHA-256 digest for Helm Chart %q", source)
		}
		lock.charts[source] = digest
	}
	if err := lock.loadRepositories(content.HelmRepositories); err != nil {
		return nil, err
	}
	for parentDigest, dependencies := range content.ChartDependencies {
		if !contentutil.IsSHA256(parentDigest) {
			return nil, fmt.Errorf("invalid parent digest for Helm Chart dependencies %q", parentDigest)
		}
		lock.chartDependencies[parentDigest] = make(map[string]chartDependencyLock, len(dependencies))
		for alias, entry := range dependencies {
			if alias == "" || entry.Version == "" || validateChartDependencySource(entry.Source) != nil {
				return nil, fmt.Errorf("invalid Helm Chart dependency lock for alias %q", alias)
			}
			lock.chartDependencies[parentDigest][alias] = entry
		}
	}
	for source, versions := range content.OCICharts {
		if err := ValidateOCIChartSource(source); err != nil {
			return nil, fmt.Errorf("invalid OCI Helm Chart source in dependency lock: %w", err)
		}
		lock.ociCharts[source] = make(map[string]ociChartLock, len(versions))
		for version, entry := range versions {
			if version == "" || !validOCIDigest(entry.ManifestDigest) || entry.ManifestSize <= 0 || entry.ManifestSize > 1<<20 || !validOCIDigest(entry.ChartLayerDigest) || entry.ChartLayerSize <= 0 || entry.ChartLayerSize > maxRemoteChartArchiveSize || !contentutil.IsSHA256(entry.ArchiveDigest) {
				return nil, fmt.Errorf("invalid OCI Helm Chart lock for %q version %q", source, version)
			}
			lock.ociCharts[source][version] = entry
		}
	}
	for _, dependencies := range lock.chartDependencies {
		for alias, entry := range dependencies {
			if strings.HasPrefix(entry.Source, "oci://") {
				if _, exists := lock.ociCharts[entry.Source][entry.Version]; !exists {
					return nil, fmt.Errorf("helm Chart dependency %q is missing its OCI archive lock", alias)
				}
			} else if _, exists := lock.charts[entry.Source]; !exists {
				return nil, fmt.Errorf("helm Chart dependency %q is missing its archive lock", alias)
			}
		}
	}
	for key, entry := range content.GitSources {
		if err := ValidateGitSource(entry.Source); err != nil || !ValidGitRevision(entry.Revision) || ValidateGitDirectory(entry.Directory) != nil || key != GitSourceKey(entry.Source, entry.Revision, entry.Directory) || !contentutil.IsSHA256(entry.ArchiveDigest) {
			return nil, fmt.Errorf("invalid Git source lock for %q", key)
		}
		lock.gitSources[key] = entry
	}

	return lock, nil
}

func (lock *Lock) LoadManifest(source string) ([]byte, error) {
	if _, err := ValidatedManifestURL(source); err != nil {
		return nil, err
	}

	return lock.loadRemote(source, "manifest", lock.manifests)
}

func (lock *Lock) LoadSchema(source string) ([]byte, error) {
	contentURL, _, err := SchemaSourceURL(source)
	if err != nil {
		return nil, err
	}

	return lock.loadRemote(contentURL, "schema", lock.schemas)
}

func (lock *Lock) LoadChart(source string) ([]byte, error) {
	if _, err := ValidatedManifestURL(source); err != nil {
		return nil, err
	}

	return lock.loadRemote(source, "chart", lock.charts)
}

// ResolveChartDependency resolves a repository-pinned Helm dependency during update.
func (lock *Lock) ResolveChartDependency(repository, name, version string) (string, []byte, error) {
	if !lock.update {
		return "", nil, errors.New("helm Chart dependencies can only be resolved during update")
	}
	if version == "" || name == "" {
		return "", nil, errors.New("helm Chart dependency name and version are required")
	}
	if strings.HasPrefix(repository, "oci://") {
		reference, err := url.JoinPath(repository, name)
		if err != nil {
			return "", nil, fmt.Errorf("resolve OCI Helm Chart dependency: %w", err)
		}
		archive, err := lock.LoadOCIChart(reference, version)
		if err != nil {
			return "", nil, err
		}

		return reference, archive, nil
	}
	repositoryURL, err := ValidatedManifestURL(repository)
	if err != nil || repositoryURL.RawQuery != "" {
		return "", nil, errors.New("helm Chart dependency repository must be an HTTPS repository URL without query or fragment")
	}
	indexURL, err := resolveRepositoryURL(repository, "index.yaml")
	if err != nil {
		return "", nil, fmt.Errorf("resolve Helm Chart repository index: %w", err)
	}
	indexData, found := lock.repositoryIndexes[indexURL]
	if !found {
		indexData, err = lock.remoteFetcher(lock.ctx, indexURL, "chart-index")
		if err != nil {
			return "", nil, fmt.Errorf("fetch Helm Chart repository index: %w", err)
		}
		lock.repositoryIndexes[indexURL] = indexData
	}
	archiveURL, err := chartArchiveURL(indexData, repository, name, version)
	if err != nil {
		return "", nil, err
	}
	archive, err := lock.LoadChart(archiveURL)
	if err != nil {
		return "", nil, err
	}

	return archiveURL, archive, nil
}

func resolveRepositoryURL(repository, reference string) (string, error) {
	base, err := url.Parse(repository)
	if err != nil {
		return "", err
	}
	ref, err := url.Parse(reference)
	if err != nil {
		return "", err
	}
	if ref.IsAbs() {
		return ref.String(), nil
	}
	base.Path = strings.TrimRight(base.Path, "/") + "/"

	return base.ResolveReference(ref).String(), nil
}

// LoadChartDependency returns the locked archive source for one alias.
func (lock *Lock) LoadChartDependency(parentDigest, alias string) (string, string, bool) {
	entry, found := lock.chartDependencies[parentDigest][alias]

	return entry.Source, entry.Version, found
}

// SaveChartDependency records a resolved dependency source by its parent archive digest and alias.
func (lock *Lock) SaveChartDependency(parentDigest, alias, source, version string) error {
	if !lock.update {
		return errors.New("helm Chart dependencies can only be saved during update")
	}
	if !contentutil.IsSHA256(parentDigest) || alias == "" || version == "" || validateChartDependencySource(source) != nil {
		return errors.New("invalid Helm Chart dependency lock entry")
	}
	if lock.chartDependencies[parentDigest] == nil {
		lock.chartDependencies[parentDigest] = make(map[string]chartDependencyLock)
	}
	lock.chartDependencies[parentDigest][alias] = chartDependencyLock{Source: source, Version: version}

	return nil
}

func validateChartDependencySource(source string) error {
	if strings.HasPrefix(source, "oci://") {
		return ValidateOCIChartSource(source)
	}
	_, err := ValidatedManifestURL(source)

	return err
}

func (lock *Lock) LoadOCIChart(source, version string) ([]byte, error) {
	if err := ValidateOCIChartSource(source); err != nil {
		return nil, err
	}
	if version == "" {
		return nil, errors.New("OCI Helm Chart version is required")
	}
	if lock.fetchLocked {
		return lock.loadOnce("oci\x00"+source+"\x00"+version, func() ([]byte, error) {
			entry, exists := lock.ociCharts[source][version]
			if !exists {
				return nil, fmt.Errorf("OCI Helm Chart %q version %q is not locked; run mcl update", source, version)
			}
			if archive, err := lock.readCache(entry.ArchiveDigest, maxRemoteChartArchiveSize); err == nil && validOCIArchive(archive, entry) {
				return archive, nil
			}
			archive, metadata, err := lock.ociChartFetcher(lock.ctx, source, version)
			if err != nil {
				return nil, err
			}
			metadata.ArchiveDigest = contentutil.SHA256(archive)
			if metadata != entry {
				return nil, fmt.Errorf("fetched OCI Helm Chart %q version %q does not match its locked digests", source, version)
			}
			if err := lock.writeCache(entry.ArchiveDigest, archive); err != nil {
				return nil, err
			}

			return archive, nil
		})
	}
	if lock.update {
		key := "oci-chart\x00" + source + "\x00" + version
		if data, exists := lock.fetched[key]; exists {
			return data, nil
		}
		archive, metadata, err := lock.ociChartFetcher(lock.ctx, source, version)
		if err != nil {
			return nil, err
		}
		metadata.ArchiveDigest = contentutil.SHA256(archive)
		if err := lock.writeCache(metadata.ArchiveDigest, archive); err != nil {
			return nil, err
		}
		if lock.ociCharts[source] == nil {
			lock.ociCharts[source] = make(map[string]ociChartLock)
		}
		lock.ociCharts[source][version] = metadata
		lock.fetched[key] = archive

		return archive, nil
	}
	entry, exists := lock.ociCharts[source][version]
	if !exists {
		return nil, fmt.Errorf("OCI Helm Chart %q version %q is not locked; run mcl update", source, version)
	}
	archive, err := lock.readCache(entry.ArchiveDigest, maxRemoteChartArchiveSize)
	if err != nil {
		return nil, err
	}
	if contentutil.SHA256(archive) != entry.ArchiveDigest {
		return nil, fmt.Errorf("cached OCI Helm Chart %q version %q does not match its locked archive SHA-256 digest", source, version)
	}
	if int64(len(archive)) != entry.ChartLayerSize || "sha256:"+contentutil.SHA256(archive) != entry.ChartLayerDigest {
		return nil, fmt.Errorf("cached OCI Helm Chart %q version %q does not match its locked layer digest or size", source, version)
	}

	return archive, nil
}

func validOCIArchive(archive []byte, entry ociChartLock) bool {
	return contentutil.SHA256(archive) == entry.ArchiveDigest && int64(len(archive)) == entry.ChartLayerSize && "sha256:"+contentutil.SHA256(archive) == entry.ChartLayerDigest
}

func (lock *Lock) LoadGitSource(source, revision, directory string) ([]byte, error) {
	if err := ValidateGitSource(source); err != nil {
		return nil, err
	}
	if !ValidGitRevision(revision) {
		return nil, errors.New("kustomize Git revision must be a complete 40-character lowercase commit SHA-1")
	}
	if err := ValidateGitDirectory(directory); err != nil {
		return nil, err
	}
	key := GitSourceKey(source, revision, directory)
	if lock.fetchLocked {
		return lock.loadOnce("git\x00"+key, func() ([]byte, error) {
			entry, exists := lock.gitSources[key]
			if !exists {
				return nil, fmt.Errorf("kustomize Git source %q revision %q directory %q is not locked; run mcl update", source, revision, directory)
			}
			if archive, err := lock.readCache(entry.ArchiveDigest, maxRemoteGitTreeSize); err == nil && contentutil.SHA256(archive) == entry.ArchiveDigest {
				return archive, nil
			}
			archive, err := lock.gitFetcher(lock.ctx, source, revision, directory)
			if err != nil {
				return nil, err
			}
			if contentutil.SHA256(archive) != entry.ArchiveDigest {
				return nil, fmt.Errorf("fetched Kustomize Git source %q does not match its locked SHA-256 digest", source)
			}
			if err := lock.writeCache(entry.ArchiveDigest, archive); err != nil {
				return nil, err
			}

			return archive, nil
		})
	}
	if lock.update {
		fetchKey := "git-source\x00" + key
		if data, exists := lock.fetched[fetchKey]; exists {
			return data, nil
		}
		archive, err := lock.gitFetcher(lock.ctx, source, revision, directory)
		if err != nil {
			return nil, err
		}
		digest := contentutil.SHA256(archive)
		if err := lock.writeCache(digest, archive); err != nil {
			return nil, err
		}
		lock.gitSources[key] = gitSourceLock{Source: source, Revision: revision, Directory: directory, ArchiveDigest: digest}
		lock.fetched[fetchKey] = archive

		return archive, nil
	}
	entry, exists := lock.gitSources[key]
	if !exists {
		return nil, fmt.Errorf("kustomize Git source %q revision %q directory %q is not locked; run mcl update", source, revision, directory)
	}
	archive, err := lock.readCache(entry.ArchiveDigest, maxRemoteGitTreeSize)
	if err != nil {
		return nil, err
	}
	if contentutil.SHA256(archive) != entry.ArchiveDigest {
		return nil, fmt.Errorf("cached Kustomize Git source %q does not match its locked SHA-256 digest", source)
	}

	return archive, nil
}

func (lock *Lock) loadRemote(source, category string, entries map[string]string) ([]byte, error) {
	if lock.fetchLocked {
		return lock.loadOnce(category+"\x00"+source, func() ([]byte, error) {
			digest, exists := entries[source]
			if !exists {
				return nil, fmt.Errorf("%s %q is not locked; run mcl update", category, source)
			}
			maximumSize := remoteMaximumSize(category)
			if data, err := lock.readCache(digest, maximumSize); err == nil && contentutil.SHA256(data) == digest {
				return data, nil
			}
			data, err := lock.remoteFetcher(lock.ctx, source, category)
			if err != nil {
				return nil, err
			}
			if contentutil.SHA256(data) != digest {
				return nil, fmt.Errorf("fetched %s %q does not match its locked SHA-256 digest", category, source)
			}
			if err := lock.writeCache(digest, data); err != nil {
				return nil, err
			}

			return data, nil
		})
	}
	if lock.update {
		key := category + "\x00" + source
		if data, exists := lock.fetched[key]; exists {
			return data, nil
		}
		data, err := lock.remoteFetcher(lock.ctx, source, category)
		if err != nil {
			return nil, err
		}
		digest := contentutil.SHA256(data)
		if err := lock.writeCache(digest, data); err != nil {
			return nil, err
		}
		entries[source] = digest
		lock.fetched[key] = data

		return data, nil
	}
	digest, exists := entries[source]
	if !exists {
		return nil, fmt.Errorf("%w: %s URL %q is not locked; run mcl update", ErrRemoteDependencyUnavailable, category, source)
	}
	maximumSize := remoteMaximumSize(category)
	data, err := lock.readCache(digest, maximumSize)
	if err != nil {
		return nil, err
	}
	if contentutil.SHA256(data) != digest {
		return nil, fmt.Errorf("cached %s %q does not match its locked SHA-256 digest", category, source)
	}

	return data, nil
}

func remoteMaximumSize(category string) int64 {
	if category == "chart" {
		return maxRemoteChartArchiveSize
	}

	return maxRemoteManifestSize
}

func (lock *Lock) Save() error {
	if lock.filesystem == nil {
		return errors.New("dependency filesystem is required")
	}
	if err := lock.verifyProjectDependencies(lock.previous); err != nil {
		return err
	}
	content := lockFile{ProjectSchemas: lock.projectSchemas, Version: LockFormatVersion, Toolchain: lock.identity.lock(), Manifests: lock.manifests, Schemas: lock.schemas, Charts: lock.charts, ChartDependencies: lock.chartDependencies, HelmRepositories: lock.helmRepositories, OCICharts: lock.ociCharts, GitSources: lock.gitSources}
	data, err := json.Marshal(content, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("encode dependency lock: %w", err)
	}
	formatted := jsontext.Value(data)
	if err := formatted.Indent(jsontext.WithIndent("  ")); err != nil {
		return fmt.Errorf("format dependency lock: %w", err)
	}

	return lock.saveChanged(append(formatted, '\n'))
}

func (identity ToolchainIdentity) lock() toolchainLock {
	return toolchainLock(identity)
}

func (lock *Lock) IsUpdate() bool { return lock.update }

func (lock *Lock) IsLockedFetch() bool { return lock.fetchLocked }

// LockFileRead reports whether an existing mcl.lock file was read when opening this lock.
func (lock *Lock) LockFileRead() bool { return lock.lockFileRead }

func (lock *Lock) cachePath(digest string) string {
	if lock.cacheFilesystem != nil {
		return filepath.Join(lock.cacheFilesystem.root, "sha256", digest)
	}

	return filepath.Join(lock.root, ".mcl", "cache", "sha256", digest)
}

func (lock *Lock) readCache(digest string, maximumSize int64) ([]byte, error) {
	cachePath := lock.cachePath(digest)
	filesystem := lock.filesystem
	cacheRoot := lock.root
	if lock.cacheFilesystem != nil {
		filesystem = lock.cacheFilesystem
		cacheRoot = filesystem.root
	}
	relative, err := filepath.Rel(cacheRoot, cachePath)
	if err != nil || relative == ".." || filepath.IsAbs(relative) || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return nil, errors.New("cached dependency path escapes its cache directory")
	}
	relative = filepath.ToSlash(relative)
	if filesystem == nil {
		return nil, errors.New("dependency filesystem is required")
	}
	info, err := filesystem.stat(relative)
	if err == nil && !info.Mode().IsRegular() {
		return nil, errors.New("cached Manifest must be a regular file")
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		if errors.Is(err, safepath.ErrOutsideRoot) {
			return nil, errors.New("cached Manifest escapes the project directory")
		}

		return nil, fmt.Errorf("stat cached Manifest: %w", err)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: cached Manifest with SHA-256 %s is missing; run mcl update", ErrRemoteDependencyUnavailable, digest)
	}
	if filesystem.osBacked {
		if _, err := safepath.ResolveWithin(cacheRoot, cachePath); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("%w: cached Manifest with SHA-256 %s is missing; run mcl update", ErrRemoteDependencyUnavailable, digest)
			}
			if errors.Is(err, safepath.ErrOutsideRoot) {
				return nil, errors.New("cached dependency escapes its cache directory")
			}

			return nil, fmt.Errorf("resolve cached Manifest: %w", err)
		}
	}
	data, err := filesystem.readLimitedFile(relative, maximumSize)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: cached Manifest with SHA-256 %s is missing; run mcl update", ErrRemoteDependencyUnavailable, digest)
		}

		return nil, fmt.Errorf("read cached Manifest: %w", err)
	}
	if filesystem.osBacked {
		filesystem.touchFile(relative)
	}

	return data, nil
}

func (lock *Lock) writeCache(digest string, data []byte) error {
	filesystem := lock.filesystem
	cacheRoot := lock.root
	if lock.cacheFilesystem != nil {
		filesystem = lock.cacheFilesystem
		cacheRoot = filesystem.root
	}
	if filesystem == nil {
		return errors.New("dependency filesystem is required")
	}
	path := lock.cachePath(digest)
	relative, err := filepath.Rel(cacheRoot, path)
	if err != nil || relative == ".." || filepath.IsAbs(relative) || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("dependency cache path escapes its cache directory")
	}

	if err := filesystem.writeFileAtomic(filepath.ToSlash(relative), data); err != nil {
		return fmt.Errorf("write dependency cache: %w", err)
	}
	if filesystem.osBacked {
		lock.pruneCache(filesystem, cacheRoot, digest)
	}

	return nil
}

type cacheEntry struct {
	name    string
	relPath string
	size    int64
	modTime time.Time
}

func cachePruneMutex(cacheRoot string) *sync.Mutex {
	mutex, _ := cachePruneLocks.LoadOrStore(cacheRoot, &sync.Mutex{})

	return mutex.(*sync.Mutex)
}

func (lock *Lock) pruneCache(filesystem *rootFilesystem, cacheRoot, keepDigest string) {
	if !filesystem.osBacked {
		return
	}
	maxBytes := lock.effectiveCacheMaxBytes()
	if maxBytes <= 0 {
		return
	}
	mutex := cachePruneMutex(cacheRoot)
	mutex.Lock()
	defer mutex.Unlock()

	root, err := os.OpenRoot(cacheRoot)
	if err != nil {
		return
	}
	defer func() {
		_ = root.Close()
	}()

	sha256Rel := "sha256"
	if lock.cacheFilesystem == nil {
		sha256Rel = filepath.Join(".mcl", "cache", "sha256")
	}
	dir, err := root.Open(sha256Rel)
	if err != nil {
		return
	}
	entries, readErr := dir.ReadDir(-1)
	_ = dir.Close()
	if readErr != nil && len(entries) == 0 {
		return
	}

	var totalSize int64
	candidates := make([]cacheEntry, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !contentutil.IsSHA256(name) {
			continue
		}
		relPath := filepath.Join(sha256Rel, name)
		info, err := root.Lstat(relPath)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		size := info.Size()
		totalSize += size
		candidates = append(candidates, cacheEntry{
			name:    name,
			relPath: relPath,
			size:    size,
			modTime: info.ModTime(),
		})
	}
	if totalSize <= maxBytes {
		return
	}

	slices.SortFunc(candidates, func(a, b cacheEntry) int {
		return cmp.Or(a.modTime.Compare(b.modTime), cmp.Compare(a.name, b.name))
	})
	for _, candidate := range candidates {
		if totalSize <= maxBytes {
			break
		}
		if candidate.name == keepDigest {
			continue
		}
		if err := root.Remove(candidate.relPath); err == nil || errors.Is(err, fs.ErrNotExist) {
			totalSize -= candidate.size
		}
	}
}

func fetchRemote(ctx context.Context, source, category string) ([]byte, error) {
	return fetchRemoteWithCredentials(ctx, source, category, nil)
}

func fetchRemoteWithCredentials(ctx context.Context, source, category string, provider HTTPCredentialProvider) ([]byte, error) {
	return fetchRemoteWithCredentialsAndTransport(ctx, source, category, provider, nil)
}

func fetchRemoteWithCredentialsAndTransport(ctx context.Context, source, category string, provider HTTPCredentialProvider, transport http.RoundTripper) ([]byte, error) {
	if transport == nil {
		var err error
		transport, err = netpolicy.NewExternalHTTPTransport()
		if err != nil {
			return nil, err
		}
	}
	if token := strings.TrimSpace(os.Getenv("GITHUB_TOKEN")); token != "" {
		if data, handled, err := fetchGitHubReleaseAsset(ctx, source, token, transport, githubAPIBaseURL, remoteResponseLimit(category)); handled {
			return data, err
		}
	}
	client := &http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(request *http.Request, via []*http.Request) error {
			if err := checkRemoteRedirect(request, via); err != nil {
				return err
			}
			if len(via) > 0 && request.URL.Host != via[0].URL.Host {
				request.Header.Del("Authorization")
			}

			return nil
		},
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, fmt.Errorf("create %s request: %w", category, err)
	}
	if provider != nil {
		credentials, err := provider(ctx, source)
		if err != nil {
			return nil, fmt.Errorf("get %s credentials for %q: %w", category, source, err)
		}
		if credentials.BearerToken != "" {
			request.Header.Set("Authorization", "Bearer "+credentials.BearerToken)
		} else if credentials.Username != "" || credentials.Password != "" {
			request.SetBasicAuth(credentials.Username, credentials.Password)
		}
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetch %s %q: %w", category, source, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s %q: unexpected HTTP status %s", category, source, response.Status)
	}
	data, err := readRemoteResponse(response.Body, category, remoteResponseLimit(category))
	if err != nil {
		return nil, err
	}

	return data, nil
}

func remoteResponseLimit(category string) int64 {
	switch category {
	case "chart":
		return maxRemoteChartArchiveSize
	case "chart-index":
		return maxRemoteHelmRepositoryIndexSize
	default:
		return maxRemoteManifestSize
	}
}

func readRemoteResponse(reader io.Reader, category string, maximumSize int64) ([]byte, error) {
	data, exceeded, err := contentutil.ReadAllLimited(reader, maximumSize)
	if err != nil {
		return nil, fmt.Errorf("read %s response: %w", category, err)
	}
	if exceeded {
		return nil, fmt.Errorf("%s response exceeds %d bytes", category, maximumSize)
	}

	return data, nil
}

func checkRemoteRedirect(request *http.Request, via []*http.Request) error {
	if len(via) >= maxRemoteRedirects {
		return errors.New("remote dependency exceeds the redirect limit")
	}
	if request.URL.Scheme != schemeHTTPS {
		return errors.New("remote dependency redirects must use HTTPS")
	}

	return nil
}

func ValidatedManifestURL(source string) (*url.URL, error) {
	parsed, err := url.Parse(source)
	if err != nil {
		return nil, fmt.Errorf("invalid Manifest URL: %w", err)
	}
	if parsed.Scheme != schemeHTTPS || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" || parsed.Opaque != "" {
		return nil, errors.New("manifest URL must be an absolute HTTPS URL without user information or a fragment")
	}

	return parsed, nil
}

func SchemaSourceURL(source string) (string, string, error) {
	parsed, err := url.Parse(source)
	if err != nil {
		return "", "", fmt.Errorf("invalid Schema URL: %w", err)
	}
	if parsed.Scheme != schemeHTTPS || parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" {
		return "", "", errors.New("schema URL must be an absolute HTTPS URL without user information")
	}
	resourceURL := parsed.String()
	content := parsed.Clone()
	content.Fragment = ""
	content.RawFragment = ""

	return content.String(), resourceURL, nil
}

func validOCIDigest(digest string) bool {
	value, found := strings.CutPrefix(digest, "sha256:")

	return found && contentutil.IsSHA256(value)
}

// loadOnce coalesces concurrent cache misses across project targets. Include
// the adapter and all coordinates, not just the content digest: OCI metadata
// and chart-layer checks must not be skipped by an unrelated request.
func (lock *Lock) loadOnce(key string, read func() ([]byte, error)) ([]byte, error) {
	value, err, _ := lock.inflight.Do(key, func() (any, error) { return read() })
	if err != nil {
		return nil, err
	}
	return value.([]byte), nil
}
