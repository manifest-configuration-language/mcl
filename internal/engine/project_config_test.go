package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json/v2"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/manifest-configuration-language/mcl/internal/content"
	"github.com/manifest-configuration-language/mcl/internal/dependency"
)

func TestLoadCRDSchemaCatalogUsesLockedHTTPSGitAndOCIInputs(t *testing.T) {
	t.Parallel()

	root := filepath.Join(string(filepath.Separator), "virtual-project")
	httpsSource := "https://schemas.example.test/widget.yaml"
	gitSource := "git+https://github.com/example/operator.git"
	gitRevision := "0123456789abcdef0123456789abcdef01234567"
	gitDirectory := "config/crd/bases"
	ociSource := "oci://ghcr.io/example/operator-chart"
	ociVersion := "1.2.3"
	httpsCRD := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: ignored\n---\n" + projectCRD("https.example.test", "HTTPSWidget", "httpswidgets")
	gitCRD := projectCRD("git.example.test", "GitWidget", "gitwidgets")
	gitSecondCRD := projectCRD("git.example.test", "GitGadget", "gitgadgets")
	ociCRD := projectCRD("oci.example.test", "OCIWidget", "ociwidgets")
	gitArchive := projectCRDArchive(t, map[string][]byte{"widget.yaml": []byte(gitCRD), "gadget.yaml": []byte(gitSecondCRD)})
	ociArchive := projectHelmChartArchive(t, "operator-chart", ociVersion, map[string][]byte{"widget.yaml": []byte(ociCRD)})
	gitDigest := content.SHA256(gitArchive)
	ociDigest := content.SHA256(ociArchive)
	identity := dependencyToolchainIdentity()
	lockData, err := json.Marshal(map[string]any{
		testLockVersionField: dependency.LockFormatVersion,
		"toolchain": map[string]string{
			"mcl": identity.MCL, testLockRevisionField: identity.Revision, "modified": identity.Modified,
			"go": identity.Go, "helm": identity.Helm, "kustomizeAPI": identity.KustomizeAPI, "kustomizeKYAML": identity.KustomizeKYAML,
		},
		"schemas": map[string]string{httpsSource: content.SHA256([]byte(httpsCRD))},
		"gitSources": map[string]any{
			dependency.GitSourceKey(gitSource, gitRevision, gitDirectory): map[string]string{
				"source": gitSource, "revision": gitRevision, "directory": gitDirectory, "archiveDigest": gitDigest,
			},
		},
		"ociCharts": map[string]any{
			ociSource: map[string]any{
				ociVersion: map[string]any{
					"manifestDigest": "sha256:" + content.SHA256([]byte("manifest")), "manifestSize": int64(len("manifest")),
					"chartLayerDigest": "sha256:" + ociDigest, "chartLayerSize": int64(len(ociArchive)), "archiveDigest": ociDigest,
				},
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{
		projectConfigFileName: {Data: []byte(fmt.Sprintf(`[[crd_schemas]]
source = %q

[[crd_schemas]]
source = %q
revision = %q
directory = %q
files = ["widget.yaml"]

[[crd_schemas]]
source = %q
revision = %q
directory = %q
files = ["gadget.yaml"]

[[crd_schemas]]
source = %q
version = %q
files = ["widget.yaml"]
`, httpsSource, gitSource, gitRevision, gitDirectory, gitSource, gitRevision, gitDirectory, ociSource, ociVersion))},
		testLockFilename: {Data: lockData},
		filepath.ToSlash(filepath.Join(".mcl", "cache", "sha256", content.SHA256([]byte(httpsCRD)))): {Data: []byte(httpsCRD)},
		filepath.ToSlash(filepath.Join(".mcl", "cache", "sha256", gitDigest)):                        {Data: gitArchive},
		filepath.ToSlash(filepath.Join(".mcl", "cache", "sha256", ociDigest)):                        {Data: ociArchive},
	}
	dependencies, err := dependency.OpenWithFS(t.Context(), root, false, identity, files)
	if err != nil {
		t.Fatalf("open dependency lock: %v", err)
	}
	catalog, err := loadCRDSchemaCatalog(t.Context(), newProjectFilesystem(root, files), dependencies)
	if err != nil {
		t.Fatalf("load CRD schema catalog: %v", err)
	}
	for _, key := range []customResourceDefinitionKey{
		{group: "https.example.test", version: "v1", kind: "HTTPSWidget"},
		{group: "git.example.test", version: "v1", kind: "GitWidget"},
		{group: "git.example.test", version: "v1", kind: "GitGadget"},
		{group: "oci.example.test", version: "v1", kind: "OCIWidget"},
	} {
		if _, exists := catalog[key]; !exists {
			t.Errorf("CRD schema catalog is missing %s/%s/%s", key.group, key.version, key.kind)
		}
		if schema := catalog[key]; schema.validator != nil || schema.structural != nil || schema.cel != nil || schema.openAPISchemaNode == nil {
			t.Errorf("CRD schema %s/%s/%s was not retained as an uncompiled YAML node", key.group, key.version, key.kind)
		}
	}
}

func TestUpdateLoadsCRDSchemaCatalogForBuiltinOnlyBundle(t *testing.T) {
	t.Parallel()
	root := filepath.Join(string(filepath.Separator), "virtual-project")
	files := newProjectFilesystem(root, lockedHTTPSCRDFiles(t, []byte("apiVersion: [\n")))
	dependencies, err := dependency.OpenWithFS(t.Context(), root, false, dependencyToolchainIdentity(), files.files)
	if err != nil {
		t.Fatalf("open dependency lock: %v", err)
	}
	sources, err := configuredCRDSchemaSources(files)
	if err != nil {
		t.Fatalf("configuredCRDSchemaSources() error = %v", err)
	}
	resource, err := decodeRuntimeYAMLDocuments([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: sample\n"), "resource.yaml")
	if err != nil {
		t.Fatal(err)
	}
	bundle := &RuntimeBundle{Artifacts: []RuntimeArtifact{{Value: resource.List[0]}}}
	if catalog, err := loadCRDSchemaCatalogForRuntimeBundle(t.Context(), dependencies, sources, nil, bundle, "v1.37.1", false); err != nil || catalog != nil {
		t.Fatalf("loadCRDSchemaCatalogForRuntimeBundle() without update = (%v, %v), want no catalog load", catalog, err)
	}
	if _, err := loadCRDSchemaCatalogForRuntimeBundle(t.Context(), dependencies, sources, nil, bundle, "v1.37.1", true); err == nil || !strings.Contains(err.Error(), "decode CRD schema") {
		t.Fatalf("loadCRDSchemaCatalogForRuntimeBundle() with update error = %v, want configured source load", err)
	}
}

func TestExternalCRDSchemaCatalogLoadsDuringUpdate(t *testing.T) {
	t.Parallel()
	resource, err := decodeRuntimeYAMLDocuments([]byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: sample\n"), "resource.yaml")
	if err != nil {
		t.Fatal(err)
	}
	bundle := &RuntimeBundle{Artifacts: []RuntimeArtifact{{Value: resource.List[0]}}}
	external := []projectExternalCRD{{
		APIVersion: "example.test/v1", Kind: "Widget", Scope: "Namespaced",
		Plural: "widgets", Reason: "The operator generates this CRD at runtime",
	}}
	catalog, err := loadCRDSchemaCatalogForRuntimeBundle(t.Context(), nil, nil, external, bundle, "v1.37.1", true)
	if err != nil {
		t.Fatalf("loadCRDSchemaCatalogForRuntimeBundle() error = %v", err)
	}
	registered, exists := catalog[customResourceDefinitionKey{group: "example.test", version: "v1", kind: "Widget"}]
	if !exists || !registered.external || registered.openAPISchemaNode == nil {
		t.Fatalf("external CRD schema = %#v, registered %t", registered, exists)
	}
}

func TestGroupCRDSchemaSourcesRejectsAllAndPartialFileSelection(t *testing.T) {
	t.Parallel()
	source := projectCRDSchemaSource{Source: "oci://example.org/operator", Version: "1.0.0"}
	for _, sources := range [][]indexedCRDSchemaSource{
		{
			{index: 1, source: source},
			{index: 2, source: projectCRDSchemaSource{Source: source.Source, Version: source.Version, Files: []string{"widgets.yaml"}}},
		},
		{
			{index: 1, source: projectCRDSchemaSource{Source: source.Source, Version: source.Version, Files: []string{"widgets.yaml"}}},
			{index: 2, source: source},
		},
	} {
		if _, err := groupCRDSchemaSources(sources); err == nil {
			t.Fatal("groupCRDSchemaSources() succeeded, want mixed all-file and selected-file declarations to fail")
		}
	}
}

func TestValidateCRDSchemaSourceFormats(t *testing.T) {
	t.Parallel()
	validHTTPS := projectCRDSchemaSource{
		Source: "https://schemas.example.test/virtualmachine_v1.json",
		Format: crdSchemaFormatJSONSchema, Scope: "Namespaced", Plural: "virtualmachines",
	}
	validGit := projectCRDSchemaSource{
		Source:   "git+https://github.com/example/schemas.git",
		Revision: "0123456789abcdef0123456789abcdef01234567", Directory: "schemas", Files: []string{"vm.json"},
		Format: crdSchemaFormatJSONSchema, Scope: "Cluster", Plural: "virtualmachines",
	}
	tests := []struct {
		name   string
		source projectCRDSchemaSource
		wantOK bool
	}{
		{name: "HTTPS JSON schema", source: validHTTPS, wantOK: true},
		{name: "git JSON schema", source: validGit, wantOK: true},
		{name: "legacy CRD format", source: projectCRDSchemaSource{Source: "https://schemas.example.test/crd.yaml"}, wantOK: true},
		{name: "unsupported format", source: projectCRDSchemaSource{Source: validHTTPS.Source, Format: "openapi", Scope: "Namespaced", Plural: "virtualmachines"}},
		{name: "CRD scope is forbidden", source: projectCRDSchemaSource{Source: "https://schemas.example.test/crd.yaml", Scope: "Namespaced"}},
		{name: "CRD api_version is forbidden", source: projectCRDSchemaSource{Source: "https://schemas.example.test/crd.yaml", APIVersion: "kubevirt.io/v1"}},
		{name: "CRD kind is forbidden", source: projectCRDSchemaSource{Source: "https://schemas.example.test/crd.yaml", Kind: "VirtualMachine"}},
		{name: "JSON schema with fallback GVK", source: projectCRDSchemaSource{Source: validHTTPS.Source, Format: crdSchemaFormatJSONSchema, Scope: "Namespaced", Plural: "virtualmachines", APIVersion: "kubevirt.io/v1", Kind: "VirtualMachine"}, wantOK: true},
		{name: "JSON schema fallback api_version requires kind", source: projectCRDSchemaSource{Source: validHTTPS.Source, Format: crdSchemaFormatJSONSchema, Scope: "Namespaced", Plural: "virtualmachines", APIVersion: "kubevirt.io/v1"}},
		{name: "JSON schema fallback kind requires api_version", source: projectCRDSchemaSource{Source: validHTTPS.Source, Format: crdSchemaFormatJSONSchema, Scope: "Namespaced", Plural: "virtualmachines", Kind: "VirtualMachine"}},
		{name: "JSON schema fallback rejects ungrouped api_version", source: projectCRDSchemaSource{Source: validHTTPS.Source, Format: crdSchemaFormatJSONSchema, Scope: "Namespaced", Plural: "virtualmachines", APIVersion: "v1", Kind: "VirtualMachine"}},
		{name: "JSON schema scope required", source: projectCRDSchemaSource{Source: validHTTPS.Source, Format: crdSchemaFormatJSONSchema, Plural: "virtualmachines"}},
		{name: "JSON schema plural required", source: projectCRDSchemaSource{Source: validHTTPS.Source, Format: crdSchemaFormatJSONSchema, Scope: "Namespaced"}},
		{name: "invalid plural", source: projectCRDSchemaSource{Source: validHTTPS.Source, Format: crdSchemaFormatJSONSchema, Scope: "Namespaced", Plural: "VirtualMachines"}},
		{name: "OCI JSON schema is unsupported", source: projectCRDSchemaSource{Source: "oci://example.test/chart", Version: "1.0.0", Format: crdSchemaFormatJSONSchema, Scope: "Namespaced", Plural: "virtualmachines"}},
		{name: "git JSON schema requires one file", source: projectCRDSchemaSource{Source: validGit.Source, Revision: validGit.Revision, Format: crdSchemaFormatJSONSchema, Scope: "Namespaced", Plural: "virtualmachines"}},
		{name: "CRD JSON extension is forbidden", source: projectCRDSchemaSource{Source: validGit.Source, Revision: validGit.Revision, Files: []string{"vm.json"}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := validateCRDSchemaSource(test.source)
			if (err == nil) != test.wantOK {
				t.Fatalf("validateCRDSchemaSource() error = %v, wantOK %t", err, test.wantOK)
			}
		})
	}
}

func TestGroupCRDJSONSchemaSourcesKeepsDescriptorsSeparate(t *testing.T) {
	t.Parallel()
	source := "git+https://github.com/example/schemas.git"
	revision := "0123456789abcdef0123456789abcdef01234567"
	groups, err := groupCRDSchemaSources([]indexedCRDSchemaSource{
		{index: 1, source: projectCRDSchemaSource{Source: source, Revision: revision, Directory: "api", Files: []string{"a.json"}, Format: crdSchemaFormatJSONSchema, Scope: "Namespaced", Plural: "as"}},
		{index: 2, source: projectCRDSchemaSource{Source: source, Revision: revision, Directory: "api", Files: []string{"b.json"}, Format: crdSchemaFormatJSONSchema, Scope: "Namespaced", Plural: "bs"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 {
		t.Fatalf("groupCRDSchemaSources() returned %d groups, want 2", len(groups))
	}
}

func TestProjectConfigValidatesExternalCRDs(t *testing.T) {
	t.Parallel()
	valid := projectExternalCRD{
		APIVersion: "kubevirt.io/v1", Kind: "VirtualMachine", Scope: "Namespaced",
		Plural: "virtualmachines", Reason: "Generated dynamically by the operator",
	}
	tests := []struct {
		name  string
		crds  []projectExternalCRD
		valid bool
	}{
		{name: "valid", crds: []projectExternalCRD{valid}, valid: true},
		{name: "missing api version", crds: []projectExternalCRD{{Kind: valid.Kind, Scope: valid.Scope, Plural: valid.Plural, Reason: valid.Reason}}},
		{name: "missing kind", crds: []projectExternalCRD{{APIVersion: valid.APIVersion, Scope: valid.Scope, Plural: valid.Plural, Reason: valid.Reason}}},
		{name: "missing scope", crds: []projectExternalCRD{{APIVersion: valid.APIVersion, Kind: valid.Kind, Plural: valid.Plural, Reason: valid.Reason}}},
		{name: "missing plural", crds: []projectExternalCRD{{APIVersion: valid.APIVersion, Kind: valid.Kind, Scope: valid.Scope, Reason: valid.Reason}}},
		{name: "missing reason", crds: []projectExternalCRD{{APIVersion: valid.APIVersion, Kind: valid.Kind, Scope: valid.Scope, Plural: valid.Plural}}},
		{name: "core group", crds: []projectExternalCRD{{APIVersion: "v1", Kind: valid.Kind, Scope: valid.Scope, Plural: valid.Plural, Reason: valid.Reason}}},
		{name: "invalid scope", crds: []projectExternalCRD{{APIVersion: valid.APIVersion, Kind: valid.Kind, Scope: "Global", Plural: valid.Plural, Reason: valid.Reason}}},
		{name: "duplicate GVK", crds: []projectExternalCRD{valid, valid}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			err := (&projectConfig{Validation: projectValidation{ExternalCRDs: test.crds}}).validate()
			if (err == nil) != test.valid {
				t.Fatalf("projectConfig.validate() error = %v, want valid %t", err, test.valid)
			}
		})
	}
}

func projectCRD(group, kind, plural string) string {
	return fmt.Sprintf(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: %s.%s
spec:
  group: %s
  scope: Namespaced
  names:
    plural: %s
    singular: widget
    kind: %s
    listKind: %sList
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
`, plural, group, group, plural, kind, kind)
}

func projectCRDArchive(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	for name, data := range files {
		if err := writer.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	return archive.Bytes()
}

func projectHelmChartArchive(t *testing.T, name, version string, crds map[string][]byte) []byte {
	t.Helper()
	var archive bytes.Buffer
	compressed := gzip.NewWriter(&archive)
	writer := tar.NewWriter(compressed)
	files := map[string][]byte{
		name + "/Chart.yaml": []byte(fmt.Sprintf("apiVersion: v2\nname: %s\nversion: %s\n", name, version)),
	}
	for path, data := range crds {
		files[name+"/crds/"+path] = data
	}
	for path, data := range files {
		if err := writer.WriteHeader(&tar.Header{Name: path, Mode: 0o644, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}

	return archive.Bytes()
}
