package engine

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/manifest-configuration-language/mcl/internal/content"
	"github.com/manifest-configuration-language/mcl/internal/dependency"
	"helm.sh/helm/v4/pkg/chart/common"
	v2 "helm.sh/helm/v4/pkg/chart/v2"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
)

func TestStaticHelmfileOfflineRenderAndExport(t *testing.T) {
	t.Parallel()
	const repository = "https://example.test/charts"
	const archiveURL = "https://cdn.example.test/verified.tgz"
	const template = `---
# an empty helm document
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: {{ .Release.Name }}
  namespace: {{ .Release.Namespace }}
data:
  text: {{ .Values.message | quote }}
  count: {{ .Values.count | quote }}
---
`
	const manifest = `repositories:
  - name: examples
    url: https://example.test/charts
releases:
  - name: app
    namespace: tools
    wait: true
    chart: examples/widget
    version: 1.2.3
    values:
      - ./values.yaml
      - message: final
`
	const source = `import "std:helm" as helm
let release = helm.releaseFromHelmfile("./bootstrap/helmfile.yaml", "app", "tools")
let options = release.options with:
  kubeVersion: "1.36.4"
  apiVersions: []
let rendered = helm.render(release.source, options)
let updated = rendered with:
  update item where item.kind == "ConfigMap" and item.metadata.name == "app":
    metadata:
      labels:
        patched: "true"
emit each updated
`
	root := t.TempDir()
	write := func(path string, data []byte) {
		t.Helper()
		name := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	write("mcl.toml", nil)
	write("bootstrap/helmfile.yaml", []byte(manifest))
	write("bootstrap/values.yaml", []byte("count: 7\nmessage: original\n"))
	write("main.mcl", []byte(source))
	archiveFile, err := chartutil.Save(&v2.Chart{
		Metadata:  &v2.Metadata{Name: "widget", Version: "1.2.3", APIVersion: v2.APIVersionV2},
		Templates: []*common.File{{Name: "templates/resource.yaml", Data: []byte(template)}},
	}, root)
	if err != nil {
		t.Fatal(err)
	}
	archive := read(filepath.Base(archiveFile))
	digest := content.SHA256(archive)
	write(".mcl/cache/sha256/"+digest, archive)
	lock, err := dependency.OpenUpdate(t.Context(), root, dependencyToolchainIdentity())
	if err != nil {
		t.Fatal(err)
	}
	if err := lock.Save(); err != nil {
		t.Fatal(err)
	}
	var fixture map[string]any
	if err := json.Unmarshal(read("mcl.lock"), &fixture); err != nil {
		t.Fatal(err)
	}
	fixture["charts"] = map[string]string{archiveURL: digest}
	fixture["helmRepositories"] = map[string]map[string]map[string]string{repository: {"widget": {"1.2.3": archiveURL}}}
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	write("mcl.lock", data)
	rendered, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl")}})
	if err != nil {
		t.Fatal(err)
	}
	out, _, err := RenderWithSourceMap(rendered.Bundle)
	if err != nil || len(rendered.Bundle.Artifacts) != 1 {
		t.Fatalf("Helm output %q: %v", out, err)
	}
	for _, expected := range []string{`name: "app"`, `text: "final"`, `count: "7"`, `patched: "true"`} {
		if !strings.Contains(string(out), expected) {
			t.Fatalf("missing %q in %s", expected, out)
		}
	}
	dst := filepath.Join(root, "out")
	path := filepath.Join(root, "bootstrap/helmfile.yaml")
	if err := ExportHelmfile(t.Context(), path, dst); err != nil {
		t.Fatal(err)
	}
	exported := string(read("out/helmfile.yaml"))
	if !strings.Contains(exported, "./"+digest+".tgz") || !strings.Contains(exported, "wait: true") || strings.Contains(exported, "https://") || !bytes.Equal(archive, read("out/"+digest+".tgz")) {
		t.Fatalf("export lost locked archive or bootstrap settings: %s", exported)
	}
	if values := string(read("out/values-0.json")); values != `{"count":7,"message":"final"}` {
		t.Fatalf("incorrect values: %s", values)
	}
	if err := ExportHelmfile(t.Context(), path, dst); err == nil {
		t.Fatal("overwrote an existing export")
	}
	const wrapper = `apiVersion: v2
name: fleet
version: 0.1.0
dependencies:
  - name: widget
    version: 1.2.3
    repository: https://example.test/charts
`
	write("wrapper/Chart.yaml", []byte(wrapper))
	write("wrapper/values.yaml", []byte("widget:\n  message: wrapper\n  count: 3\n"))
	write("main.mcl", []byte(`import "std:helm" as helm
let options =
  kubeVersion: "1.36.4"
  apiVersions: []
emit each helm.render("./wrapper", options)
`))
	wrapped, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl")}})
	if err != nil {
		t.Fatal(err)
	}
	renderedWrapper, _, err := RenderWithSourceMap(wrapped.Bundle)
	if err != nil || !strings.Contains(string(renderedWrapper), `text: "wrapper"`) {
		t.Fatalf("wrapper render got %q, %v", renderedWrapper, err)
	}
	wrapperDir := filepath.Join(root, "wrapper")
	if err := ExportChart(t.Context(), wrapperDir, filepath.Join(root, "standalone")); err != nil {
		t.Fatal(err)
	}
	if string(read("standalone/Chart.yaml")) != wrapper || !bytes.Equal(archive, read("standalone/charts/widget-1.2.3.tgz")) {
		t.Fatal("chart export changed chart metadata or dependency bytes")
	}
	write("wrapper/Chart.yaml", []byte(strings.Replace(wrapper, "1.2.3", "1.x", 1)))
	if err := ExportChart(t.Context(), wrapperDir, filepath.Join(root, "ranged")); err == nil {
		t.Fatal("accepted a version range without Chart.lock")
	}
	write(".mcl/cache/sha256/"+digest, []byte("tampered"))
	if err := ExportHelmfile(t.Context(), path, filepath.Join(root, "bad")); err == nil {
		t.Fatal("exported a modified archive")
	}
}

// A narrowed plugin tarball may lack the provider and its inventory. Static
// CRDs must be recoverable directly from a digest-verified chart archive.
func TestProjectColdStaticCRDUsesPinnedArchiveOnly(t *testing.T) {
	t.Parallel()
	const crd = `apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: widgets.example.test
spec:
  group: example.test
  scope: Namespaced
  names:
    plural: widgets
    kind: Widget
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            spec:
              type: object
              properties:
                value:
                  type: string
`
	const schema = `{"properties":{"spec":{"properties":{"value":{"type":"string"}},"type":"object"}},"type":"object"}`
	root := t.TempDir()
	archiveFile, err := chartutil.Save(&v2.Chart{
		Metadata: &v2.Metadata{Name: "widget-operator", Version: "1.0.0", APIVersion: v2.APIVersionV2},
		Files:    []*common.File{{Name: "crds/widgets.yaml", Data: []byte(crd)}},
	}, root)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(archiveFile)
	if err != nil {
		t.Fatal(err)
	}
	digest := content.SHA256(archive)
	write := func(name string, data []byte) {
		t.Helper()
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".mcl/cache/sha256/"+digest, archive)
	pin := dependency.ProjectSchema{Variant: "red", Group: "steady", Provider: "operators/main.mcl", Kind: "Widget", APIVersion: "example.test/v1", Plural: "widgets", Scope: "Namespaced", SHA256: content.SHA256([]byte(schema)), ChartDigest: digest}
	fixture := map[string]any{"version": dependency.LockFormatVersion, "charts": map[string]string{"https://example.test/widget-operator-1.0.0.tgz": digest}, "projectSchemas": []dependency.ProjectSchema{pin}}
	data, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	write("mcl.lock", data)
	write("mcl.toml", []byte(`[[project.entries]]
glob = "operators/main.mcl"
inventory = "app.json"
variants_path = "clusters"
variant_parameter = "cluster"
[[project.entries]]
glob = "main.mcl"
variant = "red"
`))
	source := `let item = resource "example.test/v1/Widget":
  metadata:
    name: "sample"
  spec:
    value: "valid"
emit item
`
	entry := filepath.Join(root, "main.mcl")
	check := func(body string) error {
		write("main.mcl", []byte(body))
		_, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: entry}})
		return err
	}
	if err := check(source); err != nil {
		t.Fatal(err)
	}
	if err := check(strings.Replace(source, `"valid"`, "42", 1)); err == nil {
		t.Fatal("invalid CR accepted without the locked schema")
	}
	write(".mcl/cache/sha256/"+digest, []byte("invalid archive"))
	if err := check(source); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("corrupt chart accepted: %v", err)
	}
}
