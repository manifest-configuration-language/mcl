package engine

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
)

// ProjectChange contains no before or after values. Even nested Secret map
// keys are collapsed into the enclosing field for untrusted CI logs.
type ProjectChange struct {
	Variant           string   `json:"variant"`
	Group             string   `json:"group"`
	Identity          string   `json:"identity"`
	OldOwner          string   `json:"oldOwner"`
	NewOwner          string   `json:"newOwner"`
	Change            string   `json:"change"`
	Fields            []string `json:"fields"`
	ProtectedDeletion bool     `json:"protectedDeletion"`
}

// DiffProjects evaluates both roots independently and compares by Kubernetes
// identity rather than file path, API version or resource order.
func DiffProjects(ctx context.Context, from, to string, req ProjectRequest) ([]ProjectChange, error) {
	req.Directory = from
	old, err := EvaluateProject(ctx, req, false)
	if err != nil {
		return nil, fmt.Errorf("base project: %w", err)
	}
	req.Directory = to
	current, err := EvaluateProject(ctx, req, false)
	if err != nil {
		return nil, fmt.Errorf("head project: %w", err)
	}
	return diffProjectResults(old, current)
}

func diffProjectResults(old, current []ProjectResult) ([]ProjectChange, error) {
	before, err := indexProjectResources(old)
	if err != nil {
		return nil, err
	}
	after, err := indexProjectResources(current)
	if err != nil {
		return nil, err
	}
	changes := []ProjectChange{}
	// User CRD list topology is local to each independently evaluated bundle.
	// Only embedded Kubernetes topology can be shared across same-version targets.
	builtin := map[string]*bundleDiffSchema{}
	schemaFor := func(results []ProjectResult, resource projectResource) (*bundleDiffSchema, error) {
		key := diffSchemaResourceKey(resource.artifact.Value)
		if s := results[resource.index].Bundle.diffSchemas[key]; s != nil {
			return s, nil
		}
		cacheKey := resource.entry.KubernetesVersion + "\x00" + key
		if s, ok := builtin[cacheKey]; ok {
			return s, nil
		}
		schemas, err := bundleDiffSchemas(Bundle{Artifacts: []Artifact{resource.artifact}}, resource.entry.KubernetesVersion)
		if err != nil {
			return nil, err
		}
		builtin[cacheKey] = schemas[key]
		return schemas[key], nil
	}
	for scope, items := range before {
		for key, a := range items {
			change := ProjectChange{Variant: scope.variant, Group: scope.group, Identity: key.String(), OldOwner: a.entry.Path, Fields: []string{}}
			b, found := after[scope][key]
			if !found {
				change.Change = "removed"
				change.ProtectedDeletion = protectedProjectResource(a)
				changes = append(changes, change)
				continue
			}
			change.NewOwner = b.entry.Path
			if a.entry.Path != b.entry.Path {
				change.Change = "owner"
				changes = append(changes, change)
			}
			oldSchema, err := schemaFor(old, a)
			if err != nil {
				return nil, err
			}
			newSchema, err := schemaFor(current, b)
			if err != nil {
				return nil, err
			}
			for _, diff := range diffBundleValues(key.String(), a.artifact.Value, b.artifact.Value, oldSchema, newSchema) {
				field := diff.Path
				if key.kind == "Secret" {
					for _, prefix := range []string{"/data", "/stringData"} {
						if strings.HasPrefix(field, prefix+"/") {
							field = prefix
						}
					}
				}
				if strings.ContainsAny(field, "[\n\r") {
					field, _, _ = strings.Cut(field, "[")
					if strings.ContainsAny(field, "\n\r") {
						field = "/"
					}
				}
				change.Fields = append(change.Fields, field)
			}
			oldLife, newLife := a.artifact.Lifecycle, b.artifact.Lifecycle
			oldLife.Origin, newLife.Origin = "", ""
			if !sameLifecycle(oldLife, newLife) {
				change.Fields = append(change.Fields, "/lifecycle")
			}
			if len(change.Fields) > 0 {
				change.Change = "changed"
				slices.Sort(change.Fields)
				change.Fields = slices.Compact(change.Fields)
				changes = append(changes, change)
			}
		}
	}
	for scope, items := range after {
		for key, b := range items {
			if _, found := before[scope][key]; !found {
				changes = append(changes, ProjectChange{Variant: scope.variant, Group: scope.group, Identity: key.String(), NewOwner: b.entry.Path, Change: "added", Fields: []string{}})
			}
		}
	}
	slices.SortFunc(changes, func(a, b ProjectChange) int {
		return cmp.Or(strings.Compare(a.Variant, b.Variant), strings.Compare(a.Group, b.Group), strings.Compare(a.Identity, b.Identity), strings.Compare(a.Change, b.Change))
	})
	return changes, nil
}

func protectedProjectResource(r projectResource) bool {
	switch r.key.kind {
	case namespaceKind, kindCustomResourceDefinition, "PersistentVolume", "PersistentVolumeClaim", "StorageClass", "StatefulSet", "Cluster", "ScyllaCluster", "Seaweed", "SeaweedFS", "TidbCluster", "RabbitmqCluster", "Valkey", "Qdrant":
		return true
	}
	annotation := fieldAt(r.artifact.Value, "metadata", "annotations", "argocd.argoproj.io/sync-options").Text
	return strings.Contains(annotation, "Delete=confirm") || strings.Contains(annotation, "Prune=confirm")
}
