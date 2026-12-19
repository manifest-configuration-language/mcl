package mcl_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
)

func TestEvaluateAndUpdateLockValidateRequestsBeforeEvaluation(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	missingFile := filepath.Join(root, "missing.mcl")
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()

	var nilFileInput *mcl.FileInput
	var nilProjectInput *mcl.ProjectInput

	for _, test := range []struct {
		name     string
		nilCtx   bool
		canceled bool
		req      mcl.EvaluationRequest
		want     string
	}{
		{
			name:   "nil context",
			nilCtx: true,
			req:    mcl.EvaluationRequest{Input: mcl.FileInput{Path: missingFile}},
			want:   "evaluation context is required",
		},
		{
			name:     "canceled context",
			canceled: true,
			req:      mcl.EvaluationRequest{Input: mcl.FileInput{Path: missingFile}},
			want:     context.Canceled.Error(),
		},
		{
			name: "nil input",
			req:  mcl.EvaluationRequest{},
			want: "FileInput or ProjectInput",
		},
		{
			name: "typed nil file input",
			req:  mcl.EvaluationRequest{Input: nilFileInput},
			want: "evaluation input is required",
		},
		{
			name: "typed nil project input",
			req:  mcl.EvaluationRequest{Input: nilProjectInput},
			want: "evaluation input is required",
		},
		{
			name: "empty file path",
			req:  mcl.EvaluationRequest{Input: mcl.FileInput{}},
			want: "file input path is required",
		},
		{
			name: "unknown operation",
			req:  mcl.EvaluationRequest{Input: mcl.FileInput{Path: missingFile}, Operation: mcl.Operation("bogus")},
			want: `unknown operation "bogus"`,
		},
		{
			name: "invalid dependency mode",
			req:  mcl.EvaluationRequest{Input: mcl.FileInput{Path: missingFile}, DependencyMode: mcl.DependencyMode(99)},
			want: "unsupported dependency mode",
		},
		{
			name: "invalid kubernetes version",
			req: mcl.EvaluationRequest{
				Input:   mcl.FileInput{Path: missingFile},
				Options: mcl.EvaluationOptions{KubernetesVersion: "v99.0.0"},
			},
			want: "unsupported Kubernetes schema version",
		},
		{
			name: "relative cache directory",
			req: mcl.EvaluationRequest{
				Input:   mcl.FileInput{Path: missingFile},
				Options: mcl.EvaluationOptions{CacheDirectory: "relative-cache"},
			},
			want: "must be absolute",
		},
		{
			name: "cache directory with project input",
			req: mcl.EvaluationRequest{
				Input: mcl.ProjectInput{
					ProjectRoot: "/virtual-project",
					Entrypoint:  "main.mcl",
					FS:          fstest.MapFS{"main.mcl": &fstest.MapFile{Data: []byte(`emit "ok"`)}},
				},
				Options: mcl.EvaluationOptions{CacheDirectory: filepath.Join(root, "cache")},
			},
			want: "requires FileInput",
		},
		{
			name: "locked fetch with readonly project input",
			req: mcl.EvaluationRequest{
				Input: mcl.ProjectInput{
					ProjectRoot: "/virtual-project",
					Entrypoint:  "main.mcl",
					FS:          fstest.MapFS{"main.mcl": &fstest.MapFile{Data: []byte(`emit "ok"`)}},
				},
				DependencyMode: mcl.DependencyModeLockedFetch,
			},
			want: "atomic writable filesystem",
		},
		{
			name: "project input missing fs",
			req: mcl.EvaluationRequest{
				Input: mcl.ProjectInput{ProjectRoot: "/virtual-project", Entrypoint: "main.mcl"},
			},
			want: "project filesystem is required",
		},
		{
			name: "project input relative root",
			req: mcl.EvaluationRequest{
				Input: mcl.ProjectInput{ProjectRoot: "relative", Entrypoint: "main.mcl", FS: fstest.MapFS{}},
			},
			want: "must be absolute",
		},
		{
			name: "project input invalid entrypoint",
			req: mcl.EvaluationRequest{
				Input: mcl.ProjectInput{ProjectRoot: "/virtual-project", Entrypoint: "../escape.mcl", FS: fstest.MapFS{}},
			},
			want: "invalid project entry path",
		},
		{
			name: "project input invalid overlay path",
			req: mcl.EvaluationRequest{
				Input: mcl.ProjectInput{
					ProjectRoot: "/virtual-project",
					Entrypoint:  "main.mcl",
					FS:          fstest.MapFS{},
					Source:      new(`emit "ok"`),
					Overlays:    map[string]string{"../escape.mcl": `emit "bad"`},
				},
			},
			want: "invalid project overlay path",
		},
	} {
		t.Run("Evaluate/"+test.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			if test.nilCtx {
				ctx = nil
			} else if test.canceled {
				ctx = canceledCtx
			}
			_, err := mcl.Evaluate(ctx, test.req)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Evaluate() error = %v, want substring %q", err, test.want)
			}
		})
	}

	for _, test := range []struct {
		name string
		req  mcl.UpdateLockRequest
		want string
	}{
		{
			name: "unknown operation",
			req:  mcl.UpdateLockRequest{Input: mcl.FileInput{Path: missingFile}, Operations: []mcl.Operation{"invalid"}},
			want: `unknown operation "invalid"`,
		},
		{
			name: "source override disallowed",
			req:  mcl.UpdateLockRequest{Input: mcl.FileInput{Path: missingFile, Source: new(`emit "ok"`)}},
			want: "does not support source or overlay overrides",
		},
		{
			name: "overlay override disallowed",
			req:  mcl.UpdateLockRequest{Input: mcl.FileInput{Path: missingFile, Overlays: map[string]string{missingFile: "x"}}},
			want: "does not support source or overlay overrides",
		},
		{
			name: "readonly project input disallowed",
			req: mcl.UpdateLockRequest{
				Input: mcl.ProjectInput{
					ProjectRoot: "/virtual-project",
					Entrypoint:  "main.mcl",
					FS:          fstest.MapFS{"main.mcl": &fstest.MapFile{Data: []byte(`emit "ok"`)}},
				},
			},
			want: "atomic writable filesystem",
		},
	} {
		t.Run("UpdateLock/"+test.name, func(t *testing.T) {
			t.Parallel()
			err := mcl.UpdateLock(t.Context(), test.req)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("UpdateLock() error = %v, want substring %q", err, test.want)
			}
		})
	}
}

func TestEvaluateFileAndProjectInputsShareUnifiedOptionsAndReadFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	files := map[string]string{
		"mcl.toml": "",
		"mcl.lock": `{"version":5}`,
		"child.mcl": `export let prefix = "sample"
`,
		"chart/Chart.yaml": `apiVersion: v2
name: demo
version: 1.0.0
`,
		"chart/templates/configmap.yaml": `apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}
data:
  isInstall: "{{ .Release.IsInstall }}"
`,
		"main.mcl": `import "std:helm" as helm
import "./child.mcl" as child
param suffix: String

let options =
  releaseName: child.prefix + "-" + suffix
  namespace: "default"
  kubeVersion: "1.36.0"
  apiVersions: []
let resources = helm.render("./chart", options)

let workload = node:
  apiVersion: "scheduling.k8s.io/v1alpha2"
  kind: "Workload"
  metadata:
    name: "sample"
  spec:
    podGroupTemplates:
      - name: "basic"
        schedulingPolicy:
          basic: {}
emit resources
emit workload
`,
	}

	mapFS := make(fstest.MapFS, len(files))
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		mapFS[rel] = &fstest.MapFile{Data: []byte(content)}
	}

	params := map[string]jsontext.Value{"suffix": jsontext.Value(`"prod"`)}
	opts := mcl.EvaluationOptions{KubernetesVersion: "v1.36.4"}

	fileResult, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:      mcl.FileInput{Path: filepath.Join(root, "main.mcl")},
		Operation:  mcl.OperationDelete,
		Parameters: params,
		Options:    opts,
	})
	if err != nil {
		t.Fatalf("Evaluate(FileInput) error = %v", err)
	}
	projectResult, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:      mcl.ProjectInput{ProjectRoot: "/virtual-project", Entrypoint: "main.mcl", FS: mapFS},
		Operation:  mcl.OperationDelete,
		Parameters: params,
		Options:    opts,
	})
	if err != nil {
		t.Fatalf("Evaluate(ProjectInput) error = %v", err)
	}

	fileYAML, err := mcl.Render(fileResult.Bundle)
	if err != nil {
		t.Fatalf("Render(FileInput) error = %v", err)
	}
	projectYAML, err := mcl.Render(projectResult.Bundle)
	if err != nil {
		t.Fatalf("Render(ProjectInput) error = %v", err)
	}
	if string(fileYAML) != string(projectYAML) {
		t.Fatalf("FileInput vs ProjectInput YAML mismatch:\nfile:\n%s\nproject:\n%s", fileYAML, projectYAML)
	}
	if !strings.Contains(string(fileYAML), `name: "sample-prod"`) || !strings.Contains(string(fileYAML), `isInstall: "false"`) {
		t.Fatalf("rendered YAML missing expected parameter or operation output:\n%s", fileYAML)
	}
	if !slices.Equal(fileResult.ReadFiles, projectResult.ReadFiles) {
		t.Fatalf("ReadFiles mismatch:\nfile:    %v\nproject: %v", fileResult.ReadFiles, projectResult.ReadFiles)
	}
	for _, want := range []string{"chart/Chart.yaml", "chart/templates/configmap.yaml", "child.mcl", "main.mcl", "mcl.lock", "mcl.toml"} {
		if !slices.Contains(fileResult.ReadFiles, want) {
			t.Errorf("ReadFiles = %v, missing %q", fileResult.ReadFiles, want)
		}
	}

	// Verify KubernetesVersion is honored on ProjectInput too (v1.37.1 removes scheduling.k8s.io/v1alpha2 Workload).
	if _, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:      mcl.ProjectInput{ProjectRoot: "/virtual-project", Entrypoint: "main.mcl", FS: mapFS},
		Operation:  mcl.OperationDelete,
		Parameters: params,
		Options:    mcl.EvaluationOptions{KubernetesVersion: "v1.37.1"},
	}); err == nil || !strings.Contains(err.Error(), "no schema is registered") {
		t.Fatalf("Evaluate(ProjectInput, v1.37.1) error = %v, want missing Workload schema", err)
	}
}

func TestLockedFetchNonDefaultOperationAdapterChainingWithoutPreEvaluationPass(t *testing.T) {
	const createOnlyYAML = `apiVersion: v1
kind: ConfigMap
metadata:
  name: create-only
data:
  phase: create
`
	const deleteOnlyYAML = `apiVersion: v1
kind: ConfigMap
metadata:
  name: delete-only
data:
  phase: delete
`

	var createHits, deleteHits atomic.Int32
	var tamperDeleteResponse atomic.Bool

	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/create-only.yaml":
			createHits.Add(1)
			_, _ = writer.Write([]byte(createOnlyYAML))
		case "/delete-only.yaml":
			deleteHits.Add(1)
			if tamperDeleteResponse.Load() {
				_, _ = writer.Write([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: tampered\n"))
				return
			}
			_, _ = writer.Write([]byte(deleteOnlyYAML))
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()

	parsedURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(parsedURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCL_DANGEROUS_ALLOWED_PRIVATE_DESTINATIONS", host+"/32:"+port)
	t.Setenv("MCL_EXTERNAL_CA_FILE", caPath)

	root := t.TempDir()
	entryPath := filepath.Join(root, "main.mcl")
	projectFiles := map[string]string{
		"mcl.toml": "",
		"chart/Chart.yaml": `apiVersion: v2
name: adapter-chain
version: 1.0.0
`,
		"chart/templates/mode.yaml": `apiVersion: v1
kind: ConfigMap
metadata:
  name: release-mode
data:
  mode: {{ if .Release.IsInstall }}"install"{{ else if .Release.IsUpgrade }}"upgrade"{{ else }}"lifecycle"{{ end }}
`,
		"main.mcl": `import "std:helm" as helm
import "std:manifest" as manifest

let options =
  releaseName: "chain"
  namespace: "default"
  kubeVersion: "1.36.0"
  apiVersions: []
let rendered = helm.render("./chart", options)

fn lifecycleURL(mode: String) -> String:
  if mode == "lifecycle":
    "` + server.URL + `/delete-only.yaml"
  else:
    "` + server.URL + `/create-only.yaml"

fn manifestURL(mode: String) -> String:
  if mode == "install":
    "` + server.URL + `/create-only.yaml"
  else:
    lifecycleURL(mode)

let selected = manifest.load(manifestURL(rendered[0].data.mode))
emit each selected
`,
	}
	for rel, content := range projectFiles {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Seed a stale lock entry to verify UpdateLock prunes entries not referenced by requested operations.
	staleDigest := sha256Hex([]byte("stale"))
	staleLock := `{"version":5,"toolchain":{},"manifests":{"https://example.test/stale.yaml":"` + staleDigest + `"}}` + "\n"
	lockPath := filepath.Join(root, "mcl.lock")
	if err := os.WriteFile(lockPath, []byte(staleLock), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. UpdateLock with default operations (all lifecycle operations) locks both create-only and delete-only and prunes stale.yaml.
	if err := mcl.UpdateLock(t.Context(), mcl.UpdateLockRequest{Input: mcl.FileInput{Path: entryPath}}); err != nil {
		t.Fatalf("UpdateLock(default operations) error = %v", err)
	}
	lockBytes, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	var lockJSON struct {
		Manifests map[string]string `json:"manifests"`
	}
	if err := json.Unmarshal(lockBytes, &lockJSON); err != nil {
		t.Fatalf("unmarshal mcl.lock: %v", err)
	}
	if _, hasStale := lockJSON.Manifests["https://example.test/stale.yaml"]; hasStale {
		t.Fatalf("mcl.lock retained stale entry after UpdateLock: %s", lockBytes)
	}
	if lockJSON.Manifests[server.URL+"/create-only.yaml"] != sha256Hex([]byte(createOnlyYAML)) {
		t.Fatalf("mcl.lock missing or wrong create-only digest: %#v", lockJSON.Manifests)
	}
	if lockJSON.Manifests[server.URL+"/delete-only.yaml"] != sha256Hex([]byte(deleteOnlyYAML)) {
		t.Fatalf("mcl.lock missing or wrong delete-only digest: %#v", lockJSON.Manifests)
	}

	// 2. Cold cache: remove .mcl/cache and reset server counters.
	if err := os.RemoveAll(filepath.Join(root, ".mcl")); err != nil {
		t.Fatal(err)
	}
	createHits.Store(0)
	deleteHits.Store(0)

	// Offline mode must fail on cold cache without touching network.
	if _, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:          mcl.FileInput{Path: entryPath},
		Operation:      mcl.OperationDelete,
		DependencyMode: mcl.DependencyModeOffline,
	}); err == nil {
		t.Fatal("Evaluate(Offline) succeeded on cold cache")
	}
	if createHits.Load() != 0 || deleteHits.Load() != 0 {
		t.Fatalf("Offline evaluation accessed network: create=%d delete=%d", createHits.Load(), deleteHits.Load())
	}

	// LockedFetch for OperationDelete evaluates once, fetches delete-only.yaml on cache miss, does NOT hit create-only.yaml, and keeps mcl.lock untouched.
	deleteResult, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:          mcl.FileInput{Path: entryPath},
		Operation:      mcl.OperationDelete,
		DependencyMode: mcl.DependencyModeLockedFetch,
	})
	if err != nil {
		t.Fatalf("Evaluate(OperationDelete, LockedFetch) error = %v", err)
	}
	if createHits.Load() != 0 || deleteHits.Load() != 1 {
		t.Fatalf("LockedFetch(OperationDelete) network hits = (create=%d, delete=%d), want (0, 1) with no pre-evaluation pass", createHits.Load(), deleteHits.Load())
	}
	renderedDelete, err := mcl.Render(deleteResult.Bundle)
	if err != nil {
		t.Fatalf("Render(deleteResult) error = %v", err)
	}
	if !strings.Contains(string(renderedDelete), `name: "delete-only"`) {
		t.Fatalf("OperationDelete output = %s, want delete-only ConfigMap", renderedDelete)
	}
	if !slices.Contains(deleteResult.ReadFiles, "mcl.lock") || !slices.Contains(deleteResult.ReadFiles, "main.mcl") {
		t.Fatalf("OperationDelete ReadFiles = %v, want main.mcl and mcl.lock", deleteResult.ReadFiles)
	}
	afterLockBytes, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterLockBytes) != string(lockBytes) {
		t.Fatalf("LockedFetch mutated mcl.lock:\nbefore: %s\nafter:  %s", lockBytes, afterLockBytes)
	}

	// Second call hits cache with zero network requests.
	if _, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:          mcl.FileInput{Path: entryPath},
		Operation:      mcl.OperationVerify,
		DependencyMode: mcl.DependencyModeLockedFetch,
	}); err != nil {
		t.Fatalf("Evaluate(OperationVerify, LockedFetch) error = %v", err)
	}
	if createHits.Load() != 0 || deleteHits.Load() != 1 {
		t.Fatalf("second LockedFetch did not hit cache: create=%d delete=%d", createHits.Load(), deleteHits.Load())
	}

	// 3. Cold cache + tampered remote response must fail digest verification without caching or mutating mcl.lock.
	if err := os.RemoveAll(filepath.Join(root, ".mcl")); err != nil {
		t.Fatal(err)
	}
	tamperDeleteResponse.Store(true)
	_, err = mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:          mcl.FileInput{Path: entryPath},
		Operation:      mcl.OperationDelete,
		DependencyMode: mcl.DependencyModeLockedFetch,
	})
	if err == nil || !strings.Contains(err.Error(), "does not match its locked SHA-256 digest") {
		t.Fatalf("tampered LockedFetch error = %v, want SHA-256 mismatch", err)
	}
	tamperDeleteResponse.Store(false)
	cacheEntry := filepath.Join(root, ".mcl", "cache", "sha256", sha256Hex([]byte(deleteOnlyYAML)))
	if _, statErr := os.Stat(cacheEntry); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("tampered fetch wrote cache entry %q (stat err = %v)", cacheEntry, statErr)
	}

	// 4. Explicit Operations on UpdateLock restricts mcl.lock to only the requested operation set.
	if err := mcl.UpdateLock(t.Context(), mcl.UpdateLockRequest{
		Input:      mcl.FileInput{Path: entryPath},
		Operations: []mcl.Operation{mcl.OperationCreate},
	}); err != nil {
		t.Fatalf("UpdateLock([create]) error = %v", err)
	}
	createOnlyLockBytes, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	deleteHits.Store(0)
	if _, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:          mcl.FileInput{Path: entryPath},
		Operation:      mcl.OperationDelete,
		DependencyMode: mcl.DependencyModeLockedFetch,
	}); err == nil || !strings.Contains(err.Error(), "is not locked") {
		t.Fatalf("LockedFetch(OperationDelete) after UpdateLock([create]) error = %v, want unlocked dependency error", err)
	}
	if deleteHits.Load() != 0 {
		t.Fatalf("unlocked dependency triggered %d network request(s)", deleteHits.Load())
	}
	if got, err := os.ReadFile(lockPath); err != nil || string(got) != string(createOnlyLockBytes) {
		t.Fatalf("failed LockedFetch changed mcl.lock: %v", err)
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

func TestFacadeHTTPCredentialProviderAndCacheMaxBytes(t *testing.T) {
	const bearerToken = "facade-secret-bearer-token"
	const manifestYAML = `apiVersion: v1
kind: ConfigMap
metadata:
  name: private-cm
data:
  key: value
`
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Header.Get("Authorization") != "Bearer "+bearerToken {
			writer.WriteHeader(http.StatusUnauthorized)

			return
		}
		_, _ = writer.Write([]byte(manifestYAML))
	}))
	t.Cleanup(server.Close)

	parsedURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(parsedURL.Host)
	if err != nil {
		t.Fatal(err)
	}
	caPath := filepath.Join(t.TempDir(), "ca.pem")
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(caPath, caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCL_DANGEROUS_ALLOWED_PRIVATE_DESTINATIONS", host+"/32:"+port)
	t.Setenv("MCL_EXTERNAL_CA_FILE", caPath)

	root := t.TempDir()
	cacheDir := filepath.Join(t.TempDir(), "shared-cache")
	entryPath := filepath.Join(root, "main.mcl")
	if err := os.WriteFile(filepath.Join(root, "mcl.toml"), []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	source := "import \"std:manifest\" as manifest\nlet docs = manifest.load(\"" + server.URL + "/manifest.yaml\")\nemit each docs\n"
	if err := os.WriteFile(entryPath, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := mcl.UpdateLock(t.Context(), mcl.UpdateLockRequest{
		Input: mcl.FileInput{Path: entryPath},
	}); err == nil {
		t.Fatal("UpdateLock() succeeded without HTTPCredentialProvider")
	}

	opts := mcl.EvaluationOptions{
		CacheDirectory: cacheDir,
		CacheMaxBytes:  1024 * 1024,
		HTTPCredentialProvider: func(_ context.Context, target string) (mcl.HTTPCredentials, error) {
			if target != server.URL+"/manifest.yaml" {
				t.Fatalf("HTTPCredentialProvider target = %q", target)
			}

			return mcl.HTTPCredentials{BearerToken: bearerToken}, nil
		},
	}
	if err := mcl.UpdateLock(t.Context(), mcl.UpdateLockRequest{
		Input:   mcl.FileInput{Path: entryPath},
		Options: opts,
	}); err != nil {
		t.Fatalf("UpdateLock() with HTTPCredentialProvider error = %v", err)
	}

	if err := os.RemoveAll(cacheDir); err != nil {
		t.Fatal(err)
	}
	res, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:          mcl.FileInput{Path: entryPath},
		Options:        opts,
		DependencyMode: mcl.DependencyModeLockedFetch,
	})
	if err != nil {
		t.Fatalf("Evaluate(LockedFetch) with HTTPCredentialProvider error = %v", err)
	}
	if len(res.Bundle.Artifacts) != 1 {
		t.Fatalf("Artifacts = %d, want 1", len(res.Bundle.Artifacts))
	}
}

func TestDependencyEntrypointUnionIsAtomic(t *testing.T) {
	var firstRequests atomic.Int32
	var changed atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/first.yaml":
			firstRequests.Add(1)
			if changed.Load() {
				_, _ = w.Write([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: different\n"))
				return
			}
			_, _ = w.Write([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: first\n"))
		case "/second.yaml":
			_, _ = w.Write([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: second\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	host, port, err := net.SplitHostPort(server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	caPath := filepath.Join(root, "ca.pem")
	if err := os.WriteFile(caPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCL_DANGEROUS_ALLOWED_PRIVATE_DESTINATIONS", host+"/32:"+port)
	t.Setenv("MCL_EXTERNAL_CA_FILE", caPath)
	if err := os.WriteFile(filepath.Join(root, "mcl.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	entry := func(name string) string {
		t.Helper()
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "main.mcl")
		source := "import \"std:manifest\" as manifest\nemit manifest.loadOne(\"" + server.URL + "/" + name + ".yaml\")\n"
		if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	a, b := entry("first"), entry("second")
	readLock := func() string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, "mcl.lock"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	request := mcl.DependencyRequest{Paths: []string{root}, Operations: []mcl.Operation{mcl.OperationCreate}}
	if err := mcl.UpdateLock(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	union := readLock()
	for _, name := range []string{"first", "second"} {
		if !strings.Contains(union, server.URL+"/"+name+".yaml") {
			t.Fatalf("missing %s: %s", name, union)
		}
	}
	if err := os.RemoveAll(filepath.Join(root, ".mcl")); err != nil {
		t.Fatal(err)
	}
	request.Paths = []string{b, a, a}
	if err := mcl.FetchLocked(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{a, b} {
		if _, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{Input: mcl.FileInput{Path: path}}); err != nil {
			t.Fatalf("not cached: %v", err)
		}
	}
	if readLock() != union {
		t.Fatal("fetch changed lock")
	}
	if err := os.WriteFile(b, []byte("emit missing\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mcl.UpdateLock(t.Context(), request); err == nil {
		t.Fatal("invalid second entrypoint accepted")
	}
	if readLock() != union {
		t.Fatal("failed update left partial lock")
	}
	request.Paths = []string{a}
	if err := mcl.UpdateLock(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readLock(), "/second.yaml") {
		t.Fatal("single-entry update retained stale dependencies")
	}

	// Project updates retain other targets on partial refreshes and discard only
	// dependencies proven stale after a complete inventory evaluation.
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	first := `[[project.entries]]
glob = "first/main.mcl"
variant = "red"
[project.entries.parameters]
cluster = "red"
[[project.entries]]
glob = "first/main.mcl"
variant = "blue"
[project.entries.parameters]
cluster = "blue"
`
	config := filepath.Join(root, "mcl.toml")
	write(config, first+"\n[[project.entries]]\nglob=\"second/main.mcl\"\nvariant=\"blue\"\n")
	write(a, "import \"std:manifest\" as manifest\nparam cluster: String\nemit manifest.loadOne(\""+server.URL+"/first.yaml\")\n")
	entry("second")
	all := mcl.ProjectRequest{Directory: root, Jobs: 2, Operation: mcl.OperationCreate}
	firstRequests.Store(0)
	if err := mcl.UpdateProject(t.Context(), all); err != nil {
		t.Fatal(err)
	}
	if firstRequests.Load() != 1 {
		t.Fatalf("shared source requested %d times", firstRequests.Load())
	}
	locked := readLock()
	if !strings.Contains(locked, "/second.yaml") {
		t.Fatal("project did not lock second entry")
	}
	red := all
	red.Variant = "red"
	if err := mcl.UpdateProject(t.Context(), red); err != nil {
		t.Fatal(err)
	}
	if readLock() != locked {
		t.Fatal("partial variant update removed another variant's dependencies")
	}
	request.Parameters = map[string]jsontext.Value{"cluster": jsontext.Value(`"red"`)}
	if err := mcl.UpdateLock(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	if readLock() != locked {
		t.Fatal("individual update removed another entry's dependencies")
	}
	if err := os.RemoveAll(filepath.Join(root, ".mcl")); err != nil {
		t.Fatal(err)
	}
	firstRequests.Store(0)
	fetch := all
	fetch.DependencyMode = mcl.DependencyModeLockedFetch
	if _, err := mcl.EvaluateProject(t.Context(), fetch, false); err != nil {
		t.Fatal(err)
	}
	if firstRequests.Load() != 1 || readLock() != locked {
		t.Fatalf("locked fetch made %d requests or modified lock", firstRequests.Load())
	}
	changed.Store(true)
	if err := mcl.UpdateProject(t.Context(), all); err == nil || !strings.Contains(err.Error(), "digest changed") {
		t.Fatalf("changed pin: %v", err)
	}
	if readLock() != locked {
		t.Fatal("changed dependency modified lock")
	}
	changed.Store(false)
	write(config, first)
	if err := mcl.UpdateProject(t.Context(), all); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readLock(), "/second.yaml") {
		t.Fatal("full update retained an unreferenced dependency")
	}
}

func TestEvaluateOperationDependentAndDisableHelmSourceMapping(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write("mcl.toml", "")
	write("plain/main.mcl", `emit resource "v1/ConfigMap":
  metadata:
    name: "plain"
`)
	plainRes, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:     mcl.FileInput{Path: filepath.Join(root, "plain/main.mcl")},
		Operation: mcl.OperationCreate,
	})
	if err != nil {
		t.Fatalf("plain evaluate failed: %v", err)
	}
	if plainRes.OperationDependent {
		t.Fatal("plain module reported OperationDependent=true, want false")
	}

	write("helm/chart/Chart.yaml", "apiVersion: v2\nname: sample\nversion: 0.1.0\n")
	write("helm/chart/templates/cm.yaml", `apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}
data:
  install: {{ .Release.IsInstall | quote }}
`)
	write("helm/main.mcl", `import "std:helm" as helm

emit each helm.render("./chart", {
  releaseName: "demo",
  namespace: "default",
  kubeVersion: "v1.35.10",
  apiVersions: [],
},)
`)

	withoutMapping, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:     mcl.FileInput{Path: filepath.Join(root, "helm/main.mcl")},
		Operation: mcl.OperationCreate,
		Options:   mcl.EvaluationOptions{DisableHelmSourceMapping: true},
	})
	if err != nil {
		t.Fatalf("helm evaluate (DisableHelmSourceMapping=true) failed: %v", err)
	}
	if !withoutMapping.OperationDependent {
		t.Fatal("helm module reported OperationDependent=false, want true")
	}

	withMapping, err := mcl.Evaluate(t.Context(), mcl.EvaluationRequest{
		Input:     mcl.FileInput{Path: filepath.Join(root, "helm/main.mcl")},
		Operation: mcl.OperationCreate,
		Options:   mcl.EvaluationOptions{DisableHelmSourceMapping: false},
	})
	if err != nil {
		t.Fatalf("helm evaluate (DisableHelmSourceMapping=false) failed: %v", err)
	}

	yamlA, err := mcl.RenderOperation(withoutMapping.Bundle, string(mcl.OperationCreate))
	if err != nil {
		t.Fatal(err)
	}
	yamlB, err := mcl.RenderOperation(withMapping.Bundle, string(mcl.OperationCreate))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(yamlA, yamlB, func(a, b mcl.RenderedFile) bool {
		return a.Name == b.Name && slices.Equal(a.Content, b.Content)
	}) {
		t.Fatalf("rendered manifests differ with DisableHelmSourceMapping:\n%v\nvs\n%v", yamlA, yamlB)
	}
}
