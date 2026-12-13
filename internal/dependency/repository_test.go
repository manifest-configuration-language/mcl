//go:build !js

package dependency

import (
	"context"
	"errors"
	"testing"

	"github.com/manifest-configuration-language/mcl/internal/content"
)

func TestRepositoryChartLockAndOffline(t *testing.T) {
	t.Parallel()
	const repository = "https://example.test/vendor/charts"
	const archive = repository + "/stable/widget-1.0.0.tgz"
	const index = `apiVersion: v1
entries:
  widget:
    - name: widget
      version: 1.0.1
      urls: [stable/widget-1.0.1.tgz]
    - name: widget
      version: 1.0.0
      urls: [stable/widget-1.0.0.tgz]
`
	root := t.TempDir()
	id := testToolchainIdentity()
	update, err := OpenUpdate(t.Context(), root, id)
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	update.remoteFetcher = func(_ context.Context, source, category string) ([]byte, error) {
		requests++
		switch {
		case source == repository+"/index.yaml" && category == "chart-index":
			return []byte(index), nil
		case source == archive && category == "chart":
			return []byte("verified"), nil
		default:
			return nil, errors.New("unexpected request: " + source)
		}
	}
	for _, version := range []string{"latest", "", "^1.0.0", "*", "1.x", ">= 1.0.0"} {
		if _, err := update.RepositoryChart(repository, "widget", version); err == nil {
			t.Errorf("accepted %q", version)
		}
	}
	for range 2 {
		if got, err := update.RepositoryChart(repository, "widget", "1.0.0"); err != nil || got != archive {
			t.Fatalf("resolution: %q, %v", got, err)
		}
	}
	if requests != 2 {
		t.Fatalf("made %d requests, want one index and one archive", requests)
	}
	if err := update.Save(); err != nil {
		t.Fatal(err)
	}
	offline, err := Open(t.Context(), root, false, id)
	if err != nil {
		t.Fatal(err)
	}
	offline.remoteFetcher = func(context.Context, string, string) ([]byte, error) {
		t.Fatal("offline render attempted a remote fetch")
		return nil, nil
	}
	got, err := offline.RepositoryChart(repository, "widget", "1.0.0")
	if err != nil || got != archive || offline.charts[got] != content.SHA256([]byte("verified")) {
		t.Fatalf("invalid archive or digest after reload: %q %v", got, err)
	}
	if data, err := offline.LoadChart(got); err != nil || string(data) != "verified" {
		t.Fatalf("offline load: %q %v", data, err)
	}
	if _, err := offline.RepositoryChart(repository, "widget", "1.0.1"); !errors.Is(err, ErrRemoteDependencyUnavailable) {
		t.Fatalf("unexpected offline resolution: %v", err)
	}
	next, err := OpenUpdate(t.Context(), root, id)
	if err != nil {
		t.Fatal(err)
	}
	next.inheritHelmRepositories(offline)
	next.helmRepositories.put(repository, "widget", "1.0.0", archive+".new")
	next.charts[archive+".new"] = content.SHA256([]byte("mutated"))
	if err := next.verifyHelmRepositories(offline); err == nil {
		t.Fatal("accepted different bytes for the same fixed chart version at a different URL")
	}
}
