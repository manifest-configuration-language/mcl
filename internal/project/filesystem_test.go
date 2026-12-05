package project

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const (
	linkModuleName   = "link.mcl"
	targetModuleName = "target.mcl"
)

func TestOSFilesystemReadsProjectFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "manifests"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "manifests", "deployment.yaml"), []byte("kind: Deployment\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	filesystem := NewOSFilesystem(root)
	data, err := fs.ReadFile(filesystem.FS(), "manifests/deployment.yaml")
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if got, want := string(data), "kind: Deployment\n"; got != want {
		t.Fatalf("ReadFile() = %q, want %q", got, want)
	}
	entries, err := fs.ReadDir(filesystem.FS(), "manifests")
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "deployment.yaml" {
		t.Fatalf("ReadDir() entries = %v, want [deployment.yaml]", entries)
	}
}

func TestResolveModuleImportTracksSymlinkAndTargetPaths(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(root, targetModuleName)
	if err := os.WriteFile(targetPath, []byte("export let value = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkPath := filepath.Join(root, linkModuleName)
	if err := os.Symlink(targetModuleName, linkPath); err != nil {
		t.Fatal(err)
	}

	filesystem := NewOSFilesystem(root)
	resolved, err := filesystem.ResolveModuleImport(filepath.Join(root, "main.mcl"), "./link.mcl")
	if err != nil {
		t.Fatalf("ResolveModuleImport() error = %v", err)
	}
	if _, err := filesystem.ReadLimitedFile(resolved, MaxSourceBytes); err != nil {
		t.Fatalf("ReadLimitedFile() error = %v", err)
	}
	if got, want := filesystem.ReadPaths(), []string{linkModuleName, targetModuleName}; !slices.Equal(got, want) {
		t.Fatalf("ReadPaths() = %q, want %q", got, want)
	}
}

func TestResolveModuleImportTracksSymlinkedDirectoryPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	realDirectory := filepath.Join(root, "real")
	if err := os.Mkdir(realDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(realDirectory, targetModuleName)
	if err := os.WriteFile(targetPath, []byte("export let value = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, "linked-dir")); err != nil {
		t.Fatal(err)
	}

	filesystem := NewOSFilesystem(root)
	resolved, err := filesystem.ResolveModuleImport(filepath.Join(root, "main.mcl"), "./linked-dir/"+targetModuleName)
	if err != nil {
		t.Fatalf("ResolveModuleImport() error = %v", err)
	}
	if _, err := filesystem.ReadLimitedFile(resolved, MaxSourceBytes); err != nil {
		t.Fatalf("ReadLimitedFile() error = %v", err)
	}
	if got, want := filesystem.ReadPaths(), []string{"linked-dir", "linked-dir/" + targetModuleName, "real/" + targetModuleName}; !slices.Equal(got, want) {
		t.Fatalf("ReadPaths() = %q, want %q", got, want)
	}
}

func TestReadLimitedFileTracksSymlinkedDirectoryPath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	realDirectory := filepath.Join(root, "real")
	if err := os.Mkdir(realDirectory, 0o700); err != nil {
		t.Fatal(err)
	}
	targetPath := filepath.Join(realDirectory, targetModuleName)
	if err := os.WriteFile(targetPath, []byte("schema"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(root, "linked-dir")); err != nil {
		t.Fatal(err)
	}

	filesystem := NewOSFilesystem(root)
	if _, err := filesystem.ReadLimitedFile(filepath.Join(root, "linked-dir", targetModuleName), MaxSourceBytes); err != nil {
		t.Fatalf("ReadLimitedFile() error = %v", err)
	}
	if got, want := filesystem.ReadPaths(), []string{"linked-dir", "linked-dir/" + targetModuleName, "real/" + targetModuleName}; !slices.Equal(got, want) {
		t.Fatalf("ReadPaths() = %q, want %q", got, want)
	}
}
