package engine

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/content"
	"github.com/manifest-configuration-language/mcl/internal/dependency"
	"go.yaml.in/yaml/v3"
	"helm.sh/helm/v4/pkg/chart/loader"
	v2 "helm.sh/helm/v4/pkg/chart/v2"
)

type schemaCatalogMap = map[customResourceDefinitionKey]crdVersionSchema

type indexedProjectSchema struct {
	key    customResourceDefinitionKey
	schema crdVersionSchema
	data   []byte
	source dependency.ProjectSchema
}

func projectSchemaDefinitions(entry ProjectEntry, bundle *RuntimeBundle) ([]indexedProjectSchema, error) {
	var result []indexedProjectSchema
	for _, artifact := range bundle.Artifacts {
		value := runtimeNodeContents(artifact.Value)
		if kind, _ := runtimeStringField(value, "kind"); kind != kindCustomResourceDefinition {
			continue
		}
		catalog := schemaCatalogMap{}
		if err := registerCatalogCustomResourceDefinition(catalog, value); err != nil {
			return nil, fmt.Errorf("collect CRDs from %s: %w", entry.Path, err)
		}
		for key, schema := range catalog {
			if !schema.served {
				continue
			}
			data, err := encodeCRDOpenAPISchema(&schema)
			if err != nil {
				return nil, err
			}
			record := dependency.ProjectSchema{Group: entry.Group, Variant: entry.Variant, Provider: entry.Path, Parameters: entry.Parameters, APIVersion: key.group + "/" + key.version, Kind: key.kind, Scope: string(schema.descriptor.Scope), Plural: schema.descriptor.ResourceName, SHA256: content.SHA256(data)}
			if strings.HasPrefix(artifact.Lifecycle.Origin, "helm:") && strings.Contains(artifact.Lifecycle.Origin, "@sha256:") && slices.Contains(artifact.Lifecycle.Events, phaseBootstrap) {
				record.ChartDigest, _, _ = strings.Cut(strings.SplitN(artifact.Lifecycle.Origin, "@sha256:", 2)[1], "/")
			}
			result = append(result, indexedProjectSchema{key: key, schema: schema, data: data, source: record})
		}
	}
	return result, nil
}

func collectProjectSchemas(entries []ProjectEntry, items []*pendingEvaluation, base schemaCatalogMap, lock *dependency.Lock, variant string) (map[projectScope]schemaCatalogMap, error) {
	catalogs := map[projectScope]schemaCatalogMap{}
	type ownerKey struct {
		variant string
		key     customResourceDefinitionKey
	}
	seen := map[ownerKey]dependency.ProjectSchema{}
	recorded := map[projectScope]map[customResourceDefinitionKey]bool{}
	var index []dependency.ProjectSchema
	for i, e := range entries {
		scope := e.scope()
		if _, ok := catalogs[scope]; !ok {
			catalogs[scope] = maps.Clone(base)
			recorded[scope] = map[customResourceDefinitionKey]bool{}
		}
		definitions, err := projectSchemaDefinitions(e, items[i].runtime)
		if err != nil {
			return nil, err
		}
		for _, item := range definitions {
			record := item.source
			key := ownerKey{e.Variant, item.key}
			if prior, exists := seen[key]; exists && (prior.SHA256 != record.SHA256 || prior.Scope != record.Scope || prior.Plural != record.Plural) {
				return nil, fmt.Errorf("conflicting schemas for %s %s variant %q: %s (%s, %s, sha256:%s) vs %s (%s, %s, sha256:%s)", record.Kind, record.APIVersion, e.Variant, prior.Provider, prior.Scope, prior.Plural, prior.SHA256, e.Path, record.Scope, record.Plural, record.SHA256)
			}
			seen[key] = record
			if recorded[scope][item.key] {
				continue
			}
			if err := registerCRDVersionSchema(catalogs[scope], item.key, item.schema); err != nil {
				return nil, fmt.Errorf("%s (%s) vs configured schema: %w", e.Path, e.Variant, err)
			}
			recorded[scope][item.key] = true
			index = append(index, record)
			if err := lock.CacheProjectSchema(record.SHA256, item.data); err != nil {
				return nil, err
			}
		}
	}
	if lock.IsUpdate() {
		if err := lock.SetSchemaIndex(index, variant); err != nil {
			return nil, err
		}
	} else if lock.LockFileRead() {
		type schemaKey struct {
			scope projectScope
			gvk   string
		}
		want := map[schemaKey]dependency.ProjectSchema{}
		for _, s := range lock.SchemaIndex() {
			if variant == "" || s.Variant == variant {
				want[schemaKey{projectScope{s.Variant, s.Group}, s.APIVersion + "/" + s.Kind}] = s
			}
		}
		for _, s := range index {
			k := schemaKey{projectScope{s.Variant, s.Group}, s.APIVersion + "/" + s.Kind}
			locked, ok := want[k]
			if !ok || !sameProjectSchema(locked, s) {
				return nil, fmt.Errorf("project schema %s (%s) differs from lock for %q; run mcl update --all", k.gvk, s.Variant, s.Provider)
			}
			delete(want, k)
		}
		if len(want) > 0 {
			return nil, errors.New("project schema provider removed; run mcl update --all")
		}
	}
	return catalogs, nil
}

func sameProjectSchema(a, b dependency.ProjectSchema) bool {
	left, err := json.Marshal(a, json.Deterministic(true))
	if err != nil {
		return false
	}
	right, err := json.Marshal(b, json.Deterministic(true))
	return err == nil && string(left) == string(right)
}

func runtimeProjectGVKs(bundle *RuntimeBundle) map[customResourceDefinitionKey]bool {
	found := map[customResourceDefinitionKey]bool{}
	add := func(api, kind string) {
		if group, version, ok := strings.Cut(api, "/"); ok && kind != "" {
			found[customResourceDefinitionKey{group: group, version: version, kind: kind}] = true
		}
	}
	var inspect func(RuntimeValue, int)
	inspect = func(raw RuntimeValue, depth int) {
		if depth > 128 {
			return
		}
		value := runtimeNodeContents(raw)
		if provenance := runtimeSchemaProvenance(value); provenance != nil {
			if pos := strings.LastIndexByte(provenance.ResourceType, '/'); pos > 0 {
				add(provenance.ResourceType[:pos], provenance.ResourceType[pos+1:])
			}
		}
		api, _ := runtimeStringField(value, "apiVersion")
		kind, _ := runtimeStringField(value, "kind")
		add(api, kind)
		if raw.Deferred != nil && raw.Deferred.Overlay != nil {
			inspect(raw.Deferred.Overlay.Base, depth+1)
			inspect(raw.Deferred.Overlay.Patch, depth+1)
		}
	}
	for _, a := range bundle.Artifacts {
		inspect(a.Value, 0)
	}
	return found
}

func (c *projectConfig) entrySchemas(ctx context.Context, entry ProjectEntry, p *pendingEvaluation, catalog schemaCatalogMap) (schemaCatalogMap, error) {
	lock := p.loader.dependencies
	if len(lock.SchemaIndex()) == 0 {
		return catalog, nil
	}
	schemas := maps.Clone(catalog)
	if schemas == nil {
		schemas = schemaCatalogMap{}
	}
	needed := runtimeProjectGVKs(p.runtime)
	// When an emit each expression is still deferred (for example, helm.render
	// whose values reference another resource via ref()), its produced GVKs are
	// not known yet. Load all schemas indexed for this variant/group so delayed
	// artifacts still validate against locked CRD schemas after expansion.
	loadAll := slices.ContainsFunc(p.runtime.Artifacts, func(artifact RuntimeArtifact) bool {
		return artifact.expandEach
	})
	providers := map[string][]indexedProjectSchema{}
	for _, record := range lock.SchemaIndex() {
		if record.Variant != entry.Variant || record.Group != entry.Group {
			continue
		}
		group, version, _ := strings.Cut(record.APIVersion, "/")
		key := customResourceDefinitionKey{group: group, version: version, kind: record.Kind}
		if !loadAll && !needed[key] {
			continue
		}
		data, err := lock.ReadProjectSchema(record.SHA256)
		if err != nil {
			if !errors.Is(err, dependency.ErrRemoteDependencyUnavailable) {
				return nil, err
			}
			defs, ok := providers[record.Provider+"#"+record.ChartDigest]
			if !ok {
				defs, err = c.coldSchemas(ctx, p, record)
				if err != nil {
					return nil, err
				}
				providers[record.Provider+"#"+record.ChartDigest] = defs
			}
			for _, def := range defs {
				if def.key == key && def.source.SHA256 == record.SHA256 && def.source.Plural == record.Plural && def.source.Scope == record.Scope {
					data = def.data
					break
				}
			}
			if len(data) == 0 {
				return nil, fmt.Errorf("schema from %s does not match the locked digest for %s %s", record.Provider, record.Kind, record.APIVersion)
			}
			if err := lock.CacheProjectSchema(record.SHA256, data); err != nil {
				return nil, err
			}
		}
		var document yaml.Node
		if err := yaml.Unmarshal(data, &document); err != nil {
			return nil, fmt.Errorf("decode project schema: %w", err)
		}
		if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
			return nil, errors.New("invalid cached OpenAPI schema")
		}
		descriptor := KubernetesResourceDescriptor{APIGroup: group, Kind: key.kind, ResourceName: record.Plural, Scope: KubernetesResourceScope(record.Scope)}
		schema := crdVersionSchema{descriptor: descriptor, served: true, openAPISchemaNode: document.Content[0], location: SourceDiagnosticLocation{Path: filepath.Join(p.loader.root, record.Provider), Message: "Project CRD provider"}}
		if err := registerCRDVersionSchema(schemas, key, schema); err != nil {
			return nil, err
		}
	}
	return schemas, nil
}

func (c *projectConfig) coldSchemas(ctx context.Context, p *pendingEvaluation, r dependency.ProjectSchema) ([]indexedProjectSchema, error) {
	loader := p.loader
	// A static archive has an independently verified pin. It need not
	// ship its provider entry or inventory in a narrow render checkout.
	if r.ChartDigest != "" {
		schemas, err := staticProjectChartCRDs(loader.dependencies, r.ChartDigest)
		if err != nil {
			return nil, err
		}
		b := &RuntimeBundle{}
		for _, data := range schemas {
			docs, err := decodeRuntimeYAMLDocuments(data, r.Provider, nil)
			if err != nil {
				return nil, err
			}
			for _, d := range docs.ListItems() {
				b.Artifacts = append(b.Artifacts, RuntimeArtifact{Value: d})
			}
		}
		return projectSchemaDefinitions(ProjectEntry{Path: r.Provider, Group: r.Group, Variant: r.Variant, Parameters: r.Parameters}, b)
	}
	// Never execute an arbitrary path from a lock file. A provider must still be
	// declared with the same variant, group and parameters in this checkout.
	providerPath := loader.root
	if r.Provider != "." {
		providerPath = filepath.Join(loader.root, filepath.FromSlash(r.Provider))
	}
	isDir, err := loader.files.isDir(providerPath)
	if err != nil {
		return nil, fmt.Errorf("resolve schema provider %q: %w", r.Provider, err)
	}
	target := preparedEvaluationTarget{root: loader.root, entry: providerPath, isDir: isDir, files: loader.files, overlays: loader.overlays, options: EvaluationOptions{KubernetesVersion: loader.kubernetesVersion}}
	if isDir {
		entryFiles, err := loader.files.listMCLFiles(providerPath, loader.overlays)
		if err != nil {
			return nil, fmt.Errorf("resolve schema provider %q: %w", r.Provider, err)
		}
		if len(entryFiles) == 0 {
			return nil, fmt.Errorf("schema provider %q contains no .mcl files", r.Provider)
		}
		target.entryFiles = entryFiles
	} else {
		target.entryFiles = []string{providerPath}
	}
	e, err := c.target(target, r.Parameters)
	if err != nil {
		return nil, err
	}
	if e.Variant != r.Variant || e.Group != r.Group || !slices.ContainsFunc(c.Project.Entries, func(d projectDeclaration) bool { return d.matcher.Match(r.Provider) }) {
		return nil, fmt.Errorf("undeclared schema provider %q", r.Provider)
	}
	if target.entry == loader.entry {
		return projectSchemaDefinitions(e, p.runtime)
	}
	provider, err := startProjectEvaluation(ctx, target, OperationCreate, e.Parameters, loader.dependencies)
	if err != nil {
		return nil, fmt.Errorf("resolve schema provider %q: %w", r.Provider, err)
	}
	return projectSchemaDefinitions(e, provider.runtime)
}
func staticProjectChartCRDs(lock *dependency.Lock, digest string) ([][]byte, error) {
	archive, err := lock.ProjectChartArchive(digest)
	if err != nil {
		return nil, err
	}
	chart, err := loader.LoadArchive(bytes.NewReader(archive))
	if err != nil {
		return nil, err
	}
	v, ok := chart.(*v2.Chart)
	if !ok {
		return nil, errors.New("unsupported Helm chart API")
	}
	definitions := v.CRDObjects()
	result := make([][]byte, 0, len(definitions))
	for _, crd := range definitions {
		if crd.File != nil {
			result = append(result, crd.File.Data)
		}
	}
	return result, nil
}
