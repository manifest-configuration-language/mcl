package project

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/manifest-configuration-language/mcl/internal/safepath"
)

const (
	MaxSourceBytes = 16 << 20
	MaxSourceFiles = 4096
	MaxSourceTotal = 64 << 20
	ConfigFileName = "mcl.toml"
)

// Filesystem exposes project files through root-relative io/fs paths.
// OS-backed filesystems resolve symlinks before opening so paths cannot escape the project root.
type Filesystem struct {
	root     string
	files    fs.FS
	osBacked bool
	reads    *readTrackingFS
}

type readTrackingFS struct {
	fs.FS
	mu         sync.Mutex
	seen       map[string]struct{}
	candidates map[string]struct{}
}

func (filesystem *readTrackingFS) Open(name string) (fs.File, error) {
	file, err := filesystem.FS.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		filesystem.RecordCandidate(name)
	}
	if err != nil {
		return nil, err
	}
	if info, statErr := file.Stat(); statErr == nil && !info.IsDir() {
		filesystem.record(name)
	}

	return file, nil
}

// RecordCandidate tracks possible dependencies independently of successful reads.
func (filesystem *readTrackingFS) RecordCandidate(name string) {
	if !validProjectPath(name) {
		return
	}
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()
	if filesystem.candidates == nil {
		filesystem.candidates = make(map[string]struct{})
	}
	filesystem.candidates[name] = struct{}{}
}

// WatchCandidates returns additional inputs whose creation may fix an evaluation.
func (filesystem *Filesystem) WatchCandidates() []string {
	reads := filesystem.reads
	reads.mu.Lock()
	defer reads.mu.Unlock()
	var result []string
	for name := range reads.candidates {
		if _, exists := reads.seen[name]; !exists {
			result = append(result, name)
		}
	}
	sort.Strings(result)
	return result
}

func (filesystem *readTrackingFS) record(name string) {
	clean := path.Clean(name)
	if clean != "." && fs.ValidPath(clean) {
		filesystem.mu.Lock()
		filesystem.seen[clean] = struct{}{}
		filesystem.mu.Unlock()
	}
}

func (filesystem *readTrackingFS) paths() []string {
	filesystem.mu.Lock()
	defer filesystem.mu.Unlock()

	paths := make([]string, 0, len(filesystem.seen))
	for name := range filesystem.seen {
		paths = append(paths, name)
	}
	sort.Strings(paths)

	return paths
}

type rootConfinedFS struct {
	files fs.FS
}

func (filesystem rootConfinedFS) Open(name string) (fs.File, error) {
	links, ok := filesystem.files.(fs.ReadLinkFS)
	if ok {
		current := ""
		for component := range strings.SplitSeq(name, "/") {
			current = path.Join(current, component)
			info, err := links.Lstat(current)
			if err != nil {
				return nil, err
			}
			if info.Mode()&fs.ModeSymlink != 0 {
				return nil, &fs.PathError{Op: "open", Path: name, Err: fmt.Errorf("symbolic link %q is not allowed: %w", current, fs.ErrPermission)}
			}
		}
	}

	return filesystem.files.Open(name)
}

type osRootFS struct {
	root string
}

func (filesystem osRootFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	localName, err := filepath.Localize(name)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return os.OpenInRoot(filesystem.root, localName)
}

// NewOSFilesystem creates a project filesystem rooted at an OS directory.
func NewOSFilesystem(root string) *Filesystem {
	root = filepath.Clean(root)
	return newFilesystem(root, osRootFS{root: root}, true)
}

// NewFilesystem confines a root-relative filesystem to its logical project root.
func NewFilesystem(root string, files fs.FS) *Filesystem {
	return newFilesystem(root, rootConfinedFS{files: files}, false)
}

func newFilesystem(root string, files fs.FS, osBacked bool) *Filesystem {
	reads := &readTrackingFS{FS: files, seen: make(map[string]struct{})}

	return &Filesystem{root: filepath.Clean(root), files: reads, osBacked: osBacked, reads: reads}
}

// Root returns the filesystem's absolute logical root.
func (filesystem *Filesystem) Root() string { return filesystem.root }

// OSBacked reports whether the filesystem resolves paths against the host OS.
func (filesystem *Filesystem) OSBacked() bool { return filesystem.osBacked }

// FS returns the root-relative filesystem used to read project files.
func (filesystem *Filesystem) FS() fs.FS { return filesystem.files }

// ReadPaths returns root-relative paths opened through this filesystem in lexical order.
func (filesystem *Filesystem) ReadPaths() []string { return filesystem.reads.paths() }

// RecordRead adds a root-relative path to the read set.
func (filesystem *Filesystem) RecordRead(name string) { filesystem.reads.record(name) }

func (filesystem *Filesystem) relativePath(filename string) (string, error) {
	return filesystem.RelativePath(filename)
}

func (filesystem *Filesystem) readLimitedFile(filename string) ([]byte, error) {
	return filesystem.ReadLimitedFile(filename, MaxSourceBytes)
}

// RelativePath converts an absolute filename to a validated root-relative slash path.
func (filesystem *Filesystem) RelativePath(filename string) (string, error) {
	absolute, err := filepath.Abs(filename)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(filesystem.root, absolute)
	if (err != nil || relative == ".." || filepath.IsAbs(relative) || strings.HasPrefix(relative, ".."+string(filepath.Separator))) && filesystem.osBacked {
		if resolved, symErr := filepath.EvalSymlinks(absolute); symErr == nil {
			relative, err = filepath.Rel(filesystem.root, resolved)
		} else if resolvedDir, dirErr := filepath.EvalSymlinks(filepath.Dir(absolute)); dirErr == nil {
			relative, err = filepath.Rel(filesystem.root, filepath.Join(resolvedDir, filepath.Base(absolute)))
		}
	}
	if err != nil || relative == ".." || filepath.IsAbs(relative) || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path %q is outside project root %q", filename, filesystem.root)
	}
	relative = filepath.ToSlash(relative)
	if !fs.ValidPath(relative) {
		return "", fmt.Errorf("invalid project path %q", relative)
	}

	return relative, nil
}

// ResolveReadPath validates and resolves an absolute project filename.
func (filesystem *Filesystem) ResolveReadPath(filename string) (string, error) {
	relative, err := filesystem.RelativePath(filename)
	if err != nil {
		return "", err
	}
	if filesystem.osBacked {
		resolved, err := safepath.ResolveWithin(filesystem.root, filepath.Join(filesystem.root, filepath.FromSlash(relative)))
		if errors.Is(err, fs.ErrNotExist) {
			filesystem.reads.RecordCandidate(relative)
		}
		return resolved, err
	}
	if _, err := fs.Stat(filesystem.files, relative); err != nil {
		return "", err
	}

	return filepath.Join(filesystem.root, filepath.FromSlash(relative)), nil
}

// ResolveModuleImport resolves a module path relative to importer while enforcing the project root.
func (filesystem *Filesystem) ResolveModuleImport(importer, modulePath string) (string, error) {
	if filepath.IsAbs(modulePath) || path.IsAbs(modulePath) {
		return "", errors.New("absolute module paths are not allowed")
	}
	importerPath := importer
	if filesystem.osBacked {
		absoluteImporter, err := filepath.Abs(importer)
		if err != nil {
			return "", err
		}
		canonicalImporter, err := filepath.EvalSymlinks(absoluteImporter)
		if err != nil {
			canonicalDirectory, directoryErr := filepath.EvalSymlinks(filepath.Dir(absoluteImporter))
			if directoryErr != nil {
				return "", fmt.Errorf("resolve importer directory: %w", directoryErr)
			}
			canonicalImporter = filepath.Join(canonicalDirectory, filepath.Base(absoluteImporter))
		}
		importerPath = canonicalImporter
	}
	importerRelative, err := filesystem.RelativePath(importerPath)
	if err != nil {
		return "", fmt.Errorf("resolve importer: %w", err)
	}
	joined := path.Clean(path.Join(path.Dir(importerRelative), filepath.ToSlash(filepath.FromSlash(modulePath))))
	if !fs.ValidPath(joined) {
		return "", fmt.Errorf("module path %q escapes the project directory", modulePath)
	}
	candidate := filepath.Join(filesystem.root, filepath.FromSlash(joined))
	if filesystem.osBacked {
		canonical, err := safepath.ResolveWithin(filesystem.root, candidate)
		if errors.Is(err, fs.ErrNotExist) {
			filesystem.reads.RecordCandidate(joined)
		}
		if err != nil {
			if errors.Is(err, safepath.ErrOutsideRoot) {
				return "", fmt.Errorf("module path %q escapes the project directory", modulePath)
			}

			return "", fmt.Errorf("resolve module %q: %w", modulePath, err)
		}
		if err := filesystem.recordReadPath(joined); err != nil {
			return "", fmt.Errorf("inspect module path %q: %w", modulePath, err)
		}

		return canonical, nil
	}
	if _, err := fs.Stat(filesystem.files, joined); err != nil {
		return "", fmt.Errorf("resolve module %q: %w", modulePath, err)
	}

	return candidate, nil
}

// ReadLimitedFile reads an absolute project file up to maximum bytes.
func (filesystem *Filesystem) ReadLimitedFile(filename string, maximum int64) ([]byte, error) {
	requestedRelative, err := filesystem.RelativePath(filename)
	if err != nil {
		return nil, err
	}
	resolved, err := filesystem.ResolveReadPath(filename)
	if err != nil {
		return nil, err
	}
	relative, err := filesystem.RelativePath(resolved)
	if err != nil {
		return nil, err
	}
	file, err := filesystem.files.Open(relative)
	if err != nil {
		return nil, err
	}
	if err := filesystem.recordReadPath(requestedRelative); err != nil {
		return nil, errors.Join(err, file.Close())
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maximum+1))
	closeErr := file.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, err
	}
	if int64(len(data)) > maximum {
		return nil, fmt.Errorf("file %q exceeds the %d-byte limit", filename, maximum)
	}

	return data, nil
}

// IsDir reports whether the resolved project path is a directory.
func (filesystem *Filesystem) IsDir(filename string) (bool, error) {
	relative, err := filesystem.RelativePath(filename)
	if err != nil {
		return false, err
	}
	if filesystem.osBacked {
		resolved, err := safepath.ResolveWithin(filesystem.root, filepath.Join(filesystem.root, filepath.FromSlash(relative)))
		if err != nil {
			return false, err
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return false, err
		}

		return info.IsDir(), nil
	}
	info, err := fs.Stat(filesystem.files, relative)
	if err != nil {
		return false, err
	}

	return info.IsDir(), nil
}

// ListMCLFiles returns the absolute paths of regular non-hidden .mcl files
// directly inside dir, merged with any in-memory overlay files in that directory,
// sorted in lexical order.
func (filesystem *Filesystem) ListMCLFiles(dir string, overlays map[string]string) ([]string, error) {
	relative, err := filesystem.RelativePath(dir)
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(filesystem.files, relative)
	if err != nil && (!errors.Is(err, fs.ErrNotExist) || len(overlays) == 0) {
		return nil, err
	}
	seen := make(map[string]struct{})
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".mcl") {
			continue
		}
		if !entry.Type().IsRegular() {
			continue
		}
		full := filepath.Join(filesystem.root, filepath.FromSlash(path.Join(relative, name)))
		seen[full] = struct{}{}
	}
	cleanDir := filepath.Clean(dir)
	for overlayPath := range overlays {
		cleanOverlay := filepath.Clean(overlayPath)
		if filepath.Dir(cleanOverlay) != cleanDir {
			continue
		}
		base := filepath.Base(cleanOverlay)
		if strings.HasPrefix(base, ".") || !strings.HasSuffix(base, ".mcl") {
			continue
		}
		seen[cleanOverlay] = struct{}{}
	}
	result := make([]string, 0, len(seen))
	for file := range seen {
		result = append(result, file)
	}
	sort.Strings(result)

	return result, nil
}

func (filesystem *Filesystem) recordReadPath(name string) error {
	if filesystem.osBacked {
		current := filesystem.root
		prefix := ""
		for component := range strings.SplitSeq(name, "/") {
			prefix = path.Join(prefix, component)
			current = filepath.Join(current, filepath.FromSlash(component))
			info, err := os.Lstat(current)
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				filesystem.RecordRead(prefix)
			}
		}
	}
	filesystem.RecordRead(name)

	return nil
}

func validProjectPath(name string) bool {
	return fs.ValidPath(name) && name != "." && filepath.IsLocal(filepath.FromSlash(name)) && !strings.Contains(name, `\`)
}
