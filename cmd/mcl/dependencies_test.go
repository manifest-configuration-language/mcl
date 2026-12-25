package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDependencyCommandsWithMultipleEntrypoints(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(name, source string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	write("mcl.toml", "")
	const source = "param name: String\nemit name\n"
	a := write("apps/one/deployment.mcl", source)
	b := write("apps/two/nested/service.mcl", source)
	write("apps/.mcl/cache/ignored.mcl", "invalid")
	write("apps/.git/ignored.mcl", "invalid")
	write("apps/one/helper.mcl", "export let suffix = \"ok\"\n")
	apps := filepath.Join(root, "apps")
	lock := filepath.Join(root, "mcl.lock")
	readLock := func() []byte {
		t.Helper()
		data, err := os.ReadFile(lock)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	common := []string{"--parameter", `name="ok"`, "--operation", "create"}
	for _, args := range [][]string{
		{"update", apps, a},
		{"fetch", "--locked", b, a},
		{"update", b, a, b},
		{"fetch", "--locked", apps},
	} {
		if err := run(t.Context(), append(args, common...)); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	original := readLock()
	write("apps/two/nested/service.mcl", "emit invalidIdentifier\n")
	for _, args := range [][]string{{"update", apps}, {"fetch", "--locked", apps}} {
		if err := run(t.Context(), append(args, common...)); err == nil || !strings.Contains(err.Error(), filepath.Base(b)) {
			t.Fatalf("%v did not report failing target %q: %v", args, b, err)
		}
		if !bytes.Equal(readLock(), original) {
			t.Fatalf("%v changed the lock on failure", args)
		}
	}
	write("apps/two/nested/service.mcl", source)
	write("apps/two/mcl.toml", "")
	for _, args := range [][]string{{"update", apps}, {"fetch", "--locked", apps}, {"update", a, b}, {"fetch", "--locked", b, a}} {
		if err := run(t.Context(), append(args, common...)); err == nil || !strings.Contains(err.Error(), "MCL project") {
			t.Fatalf("%v failed to reject mixed roots: %v", args, err)
		}
	}
	if !bytes.Equal(readLock(), original) {
		t.Fatal("mixed roots changed the lock")
	}
	if _, err := os.Stat(filepath.Join(root, "apps", "two", "mcl.lock")); !os.IsNotExist(err) {
		t.Fatalf("unexpected nested lock: %v", err)
	}
	if err := run(t.Context(), []string{"update", t.TempDir()}); err == nil || !strings.Contains(err.Error(), "no .mcl files") {
		t.Fatalf("empty directory: %v", err)
	}
}
