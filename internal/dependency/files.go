package dependency

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	contentutil "github.com/manifest-configuration-language/mcl/internal/content"
	"github.com/manifest-configuration-language/mcl/internal/safepath"
)

type rootFilesystem struct {
	root     string
	files    fs.FS
	writer   AtomicFileWriter
	osBacked bool
}

// AtomicFileWriter creates missing parent directories and writes a root-relative
// file atomically, replacing any existing file only after the complete new
// content is available. Implementers must reject paths that are not valid
// io/fs paths and must keep writes within the filesystem root.
type AtomicFileWriter interface {
	WriteFileAtomic(name string, data []byte) error
}

func newOSRootFilesystem(root string) *rootFilesystem {
	return &rootFilesystem{root: filepath.Clean(root), files: os.DirFS(root), osBacked: true}
}

func newRootFilesystem(root string, files fs.FS) *rootFilesystem {
	writer, _ := files.(AtomicFileWriter)

	return newRootFilesystemWithWriter(root, files, writer)
}

func newRootFilesystemWithWriter(root string, files fs.FS, writer AtomicFileWriter) *rootFilesystem {
	return &rootFilesystem{root: filepath.Clean(root), files: files, writer: writer}
}

func (filesystem *rootFilesystem) writeFileAtomic(name string, data []byte) error {
	if !fs.ValidPath(name) || name == "." {
		return fs.ErrInvalid
	}
	if filesystem.osBacked {
		root, err := os.OpenRoot(filesystem.root)
		if err != nil {
			return err
		}
		defer func() {
			err = errors.Join(err, root.Close())
		}()

		relative := filepath.FromSlash(name)
		directory := filepath.Dir(relative)
		if err := ensureRootDirectory(root, directory); err != nil {
			return err
		}

		return contentutil.WriteFileAtomicRoot(root, relative, data)
	}
	if filesystem.writer == nil {
		return errors.New("dependency filesystem does not support atomic writes")
	}

	return filesystem.writer.WriteFileAtomic(name, data)
}

func ensureRootDirectory(root *os.Root, relative string) error {
	if relative == "." {
		return nil
	}
	current := ""
	for part := range strings.SplitSeq(relative, string(filepath.Separator)) {
		current = filepath.Join(current, part)
		info, err := root.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			if err := root.Mkdir(current, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, err = root.Lstat(current)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("cache path contains a non-directory or symbolic link")
		}
	}

	return nil
}

func (filesystem *rootFilesystem) stat(name string) (info fs.FileInfo, err error) {
	if !fs.ValidPath(name) {
		return nil, fs.ErrInvalid
	}
	if filesystem.osBacked {
		path := filepath.Join(filesystem.root, filepath.FromSlash(name))
		if _, err := safepath.ResolveWithin(filesystem.root, path); errors.Is(err, safepath.ErrOutsideRoot) {
			return nil, err
		}
		root, err := os.OpenRoot(filesystem.root)
		if err != nil {
			return nil, err
		}
		defer func() {
			err = errors.Join(err, root.Close())
		}()

		return root.Lstat(filepath.FromSlash(name))
	}

	return fs.Stat(filesystem.files, name)
}

func (filesystem *rootFilesystem) readLimitedFile(name string, maximumSize int64) (data []byte, err error) {
	if !fs.ValidPath(name) {
		return nil, fs.ErrInvalid
	}
	var root *os.Root
	if filesystem.osBacked {
		root, err = os.OpenRoot(filesystem.root)
		if err != nil {
			return nil, err
		}
		defer func() {
			err = errors.Join(err, root.Close())
		}()
	}
	var file fs.File
	if root != nil {
		file, err = root.Open(filepath.FromSlash(name))
	} else {
		file, err = filesystem.files.Open(name)
	}
	if err != nil {
		return nil, err
	}
	data, exceeded, readErr := contentutil.ReadAllLimited(file, maximumSize)
	closeErr := file.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return nil, err
	}
	if exceeded {
		return nil, fmt.Errorf("file %q exceeds the %d-byte limit", name, maximumSize)
	}

	return data, nil
}

func (filesystem *rootFilesystem) touchFile(name string) {
	if !filesystem.osBacked || !fs.ValidPath(name) {
		return
	}
	root, err := os.OpenRoot(filesystem.root)
	if err != nil {
		return
	}
	defer func() {
		_ = root.Close()
	}()
	relative := filepath.FromSlash(name)
	info, err := root.Lstat(relative)
	if err != nil || !info.Mode().IsRegular() {
		return
	}
	now := time.Now()
	_ = root.Chtimes(relative, now, now)
}
