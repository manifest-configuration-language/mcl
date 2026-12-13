package main

import (
	"bytes"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/manifest-configuration-language/mcl/pkg/mcl"
)

func projectWrite(t *testing.T, dir, name, body string) string {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

func projectRead(t *testing.T, dir, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

const inventoryTOML = `[project]
kind = "kubernetes"
[project.kubernetes_versions]
red = "v1.37.1"
blue = "v1.35.10"
[[project.entries]]
glob = "apps/**/main.mcl"
inventory = "app.json"
variants_path = "clusters"
variant_parameter = "cluster"
namespace_path = "namespace"
`
const appInventory = `{"namespace":"team","clusters":{"red":{},"blue":{}}}`
const mapSource = `param cluster: String
let cm =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: cluster
emit cm
`

func projectRun(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := newRootCommand(args)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := cmd.ExecuteContext(t.Context())
	return out.String(), err
}

func TestProjectCommands(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projectWrite(t, root, "mcl.toml", inventoryTOML)
	for _, name := range []string{"alpha", "nested/beta"} {
		projectWrite(t, root, "apps/"+name+"/main.mcl", strings.Replace(mapSource, "name: cluster", "name: \""+filepath.Base(name)+"\"", 1))
		projectWrite(t, root, "apps/"+name+"/app.json", appInventory)
	}
	projectWrite(t, root, "apps/.mcl/cache/main.mcl", "invalid")
	entries, err := mcl.ProjectEntries(root)
	if err != nil || len(entries) != 4 || entries[0].Variant != "blue" || entries[1].Variant != "red" || entries[2].Path != "apps/nested/beta/main.mcl" || entries[1].Namespace != "team" {
		t.Fatalf("entries = %v, %v", entries, err)
	}
	snapshots := filepath.Join(root, "snapshots")
	for _, args := range [][]string{{"entries", "--format", "json"}, {"update", "--jobs", "2"}, {"fetch", "--locked"}, {"check", "--jobs", "2"}, {"lint", "--jobs", "2"}, {"render", "--output-dir", snapshots}, {"render", "--output-dir", snapshots, "--variant", "blue", "--format", "json"}} {
		if _, err := projectRun(t, append(args, "--all", "--project-dir", root)...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	lock := projectRead(t, root, "mcl.lock")
	file := "blue/apps/alpha/main.json"
	snapshot := projectRead(t, snapshots, file)
	if !bytes.Contains(snapshot, []byte("alpha")) {
		t.Fatalf("wrong render: %s", snapshot)
	}
	projectWrite(t, root, "apps/nested/beta/app.json", `{"namespace":"team","clusters":{"blue":{"bad":true}}}`)
	for _, args := range [][]string{{"update"}, {"render", "--output-dir", snapshots}, {"check", "--variant", "purple"}, {"check", "--parameter", `cluster="red"`}, {"update", "apps"}, {"fetch"}} {
		if _, err := projectRun(t, append(args, "--all", "--project-dir", root)...); err == nil {
			t.Fatalf("expected error: %v", args)
		}
	}
	if !bytes.Equal(projectRead(t, root, "mcl.lock"), lock) || !bytes.Equal(projectRead(t, snapshots, file), snapshot) {
		t.Fatal("failed evaluation changed outputs")
	}
	projectWrite(t, root, "apps/nested/beta/app.json", appInventory)
	projectWrite(t, snapshots, "unmanaged", "do not overwrite")
	if _, err := projectRun(t, "render", "--all", "--project-dir", root, "--output-dir", snapshots); err == nil {
		t.Fatal("clobbered unmanaged output")
	}
	if string(projectRead(t, snapshots, "unmanaged")) != "do not overwrite" {
		t.Fatal("user file changed")
	}
	projectWrite(t, root, "apps/alpha/app.json", `{"namespace":"team","clusters":{"blue":{"cluster":"red"}}}`)
	if _, err := mcl.ProjectEntries(root); err == nil {
		t.Fatal("duplicate parameter accepted")
	}
	for _, config := range []string{inventoryTOML + strings.Split(inventoryTOML, "[[project.entries]]")[0] + "\n", inventoryTOML + "\n[[project.entries]]\nglob=\"apps/alpha/main.mcl\"\nvariant=\"blue\"\n", strings.Replace(inventoryTOML, "apps/**", "none/*", 1), strings.Replace(inventoryTOML, "apps/**", "../other", 1)} {
		projectWrite(t, root, "apps/alpha/app.json", appInventory)
		projectWrite(t, root, "mcl.toml", config)
		if _, err := mcl.ProjectEntries(root); err == nil {
			t.Fatalf("accepted bad entry: %s", config)
		}
	}
}

func TestProjectSchemaAndColdIndividualRender(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projectWrite(t, root, "mcl.toml", inventoryTOML)
	for _, app := range []string{"provider", "consumer"} {
		projectWrite(t, root, "apps/"+app+"/app.json", appInventory)
	}
	provider := `param cluster: String
let crd =
  apiVersion: "apiextensions.k8s.io/v1"
  kind: "CustomResourceDefinition"
  metadata:
    name: "widgets.example.test"
  spec:
    group: "example.test"
    scope: "Namespaced"
    names:
      plural: "widgets"
      singular: "widget"
      kind: "Widget"
      listKind: "WidgetList"
    versions:
      - name: "v1"
        served: true
        storage: true
        schema:
          openAPIV3Schema:
            description: cluster
            type: "object"
            properties:
              spec:
                type: "object"
                properties:
                  value:
                    type: "string"
emit crd
`
	projectWrite(t, root, "apps/provider/main.mcl", provider)
	consumer := `param cluster: String
let obj =
  apiVersion: "example.test/v1"
  kind: "Widget"
  metadata:
    name: "test"
  spec:
    value: cluster
emit obj
`
	entry := projectWrite(t, root, "apps/consumer/main.mcl", consumer)
	if _, err := projectRun(t, "update", "--all", "--project-dir", root); err != nil {
		t.Fatal(err)
	}
	if _, err := projectRun(t, "check", "--all", "--project-dir", root); err != nil {
		t.Fatal(err)
	}
	lock := projectRead(t, root, "mcl.lock")
	if !bytes.Contains(lock, []byte("projectSchemas")) || bytes.Contains(lock, []byte("openAPIV3Schema")) {
		t.Fatalf("invalid schema lock: %s", lock)
	}
	for _, args := range [][]string{{"update", "--all", "--project-dir", root, "--variant", "red"}, {"update", entry, "--parameter", `cluster="red"`}} {
		if _, err := projectRun(t, args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !bytes.Equal(lock, projectRead(t, root, "mcl.lock")) {
			t.Fatalf("partial update %v lost a provider or another variant", args)
		}
	}
	if err := os.RemoveAll(filepath.Join(root, ".mcl")); err != nil {
		t.Fatal(err)
	}
	if _, err := projectRun(t, "check", entry, "--parameter", `cluster="red"`); err != nil {
		t.Fatalf("cold render: %v", err)
	}
	if _, err := projectRun(t, "fetch", "--locked", entry, "--parameter", `cluster="red"`); err != nil {
		t.Fatal(err)
	}
	projectWrite(t, root, "apps/provider/main.mcl", "invalid source\n")
	if _, err := projectRun(t, "check", entry, "--parameter", `cluster="red"`); err != nil {
		t.Fatalf("warm render read provider: %v", err)
	}
	projectWrite(t, root, "apps/consumer/main.mcl", strings.Replace(consumer, "value: cluster", "value: true", 1))
	if _, err := projectRun(t, "check", entry, "--parameter", `cluster="red"`); err == nil {
		t.Fatal("invalid custom resource accepted")
	}
	projectWrite(t, root, "apps/consumer/main.mcl", consumer)
	projectWrite(t, root, "apps/provider/main.mcl", provider)
	projectWrite(t, root, "apps/extra/app.json", appInventory)
	projectWrite(t, root, "apps/extra/main.mcl", strings.Replace(provider, "description: cluster", "description: \"other\"", 1))
	if _, err := projectRun(t, "update", "--all", "--project-dir", root); err == nil || !strings.Contains(err.Error(), "conflicting schemas") {
		t.Fatalf("schema conflict: %v", err)
	}
	if !bytes.Equal(lock, projectRead(t, root, "mcl.lock")) {
		t.Fatal("schema conflict changed lock")
	}
}

func TestProjectReferencesRulesAndOwnerDiff(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	stock := `[[project.entries]]
glob = "*.mcl"
variant = "red"
`
	projectWrite(t, root, "mcl.toml", stock)
	source := `let obj =
  apiVersion: "v1"
  kind: "Pod"
  metadata:
    name: "worker"
  spec:
    serviceAccountName: "builder"
    containers:
      - name: "worker"
        image: "example.org/worker:1"
emit obj
`
	projectWrite(t, root, "a.mcl", source)
	check := func() error { _, err := projectRun(t, "check", "--all", "--project-dir", root); return err }
	if err := check(); err == nil || !strings.Contains(err.Error(), "missing core/ServiceAccount") {
		t.Fatalf("missing reference: %v", err)
	}
	ext := `
[[validation.external_resources]]
variant = "red"
api_version = "v1"
kind = "ServiceAccount"
namespace = "default"
name = "builder"
reason = "created by operator"
[[validation.rules]]
module = "policy/ownership.mcl"
scope = "variant"
rule = "owns"
`
	projectWrite(t, root, "mcl.toml", stock+ext)
	projectWrite(t, root, "policy/ownership.mcl", "export rule owns(items: List<Any>):\n  require len(items) == 1\n")
	if err := check(); err != nil {
		t.Fatal(err)
	}
	projectWrite(t, root, "b.mcl", source)
	if err := check(); err == nil || !strings.Contains(err.Error(), "duplicate resource") {
		t.Fatalf("duplicate owner: %v", err)
	}
	projectWrite(t, root, "b.mcl", strings.Replace(source, "\"worker\"", "\"another\"", 1))
	if err := check(); err == nil || !strings.Contains(err.Error(), "owns") {
		t.Fatalf("variant rule: %v", err)
	}
	before, after := t.TempDir(), t.TempDir()
	for _, dir := range []string{before, after} {
		projectWrite(t, dir, "mcl.toml", stock)
		payload := "unprintable-secret-one"
		owner := "old"
		if dir == after {
			payload = "unprintable-secret-two"
			owner = "new"
		}
		projectWrite(t, dir, owner+".mcl", `let obj =
  apiVersion: "v1"
  kind: "Secret"
  metadata:
    name: "opaque"
  stringData:
    token: "`+payload+`"
emit obj
`)
		if dir == before {
			projectWrite(t, dir, "ns.mcl", "let ns =\n  apiVersion: \"v1\"\n  kind: \"Namespace\"\n  metadata:\n    name: \"lost\"\nemit ns\n")
		}
		if _, err := projectRun(t, "update", "--all", "--project-dir", dir); err != nil {
			t.Fatal(err)
		}
	}
	output, err := projectRun(t, "diff", "--all", "--from", before, "--to", after, "--format", "json")
	if err != nil {
		t.Fatal(err)
	}
	var changes []mcl.ProjectChange
	if err := json.Unmarshal([]byte(output), &changes); err != nil || len(changes) != 3 || !changes[0].ProtectedDeletion || strings.Contains(output, "unprintable-secret") || strings.Contains(output, "token") || !strings.Contains(output, `"change":"owner"`) {
		t.Fatalf("redaction/diff: %v: %s", err, output)
	}
}

func TestProjectEntryForPartialCheckout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	projectWrite(t, root, "mcl.toml", "")
	entry, err := mcl.ProjectEntryFor(root, "apps/only/main.mcl", "red")
	if entry != nil || err != nil {
		t.Fatalf("legacy project = %v, %v", entry, err)
	}
	projectWrite(t, root, "mcl.toml", inventoryTOML+"\n[[project.entries]]\nglob=\"other/main.mcl\"\nvariant=\"blue\"\n")
	projectWrite(t, root, "apps/only/main.mcl", "invalid syntax: inventory lookup must not parse this\n")
	projectWrite(t, root, "apps/only/app.json", appInventory)
	entry, err = mcl.ProjectEntryFor(root, "apps/only/main.mcl", "red")
	if err != nil || entry == nil || entry.Inventory != "apps/only/app.json" || string(entry.Parameters["cluster"]) != "\"red\"" {
		t.Fatalf("target = %v, %v", entry, err)
	}
	if _, err := mcl.ProjectEntries(root); err == nil {
		t.Fatal("full expansion ignored a missing declaration")
	}
	for _, item := range []struct{ path, variant string }{
		{"apps/only/main.mcl", "other"}, {"../main.mcl", "red"}, {"mcl.toml", "red"}, {"apps/only/other.mcl", "red"},
	} {
		if _, err := mcl.ProjectEntryFor(root, item.path, item.variant); err == nil {
			t.Fatalf("accepted %v", item)
		}
	}
	projectWrite(t, root, "mcl.toml", inventoryTOML+"\n[[project.entries]]\nglob=\"apps/only/main.mcl\"\nvariant=\"red\"\n")
	if _, err := mcl.ProjectEntryFor(root, "apps/only/main.mcl", "red"); err == nil {
		t.Fatal("ambiguous entry accepted")
	}
}
