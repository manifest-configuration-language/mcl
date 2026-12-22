package output

import "github.com/manifest-configuration-language/mcl/internal/value"

// WithSecretRedaction removes Secret payloads from every render output so that
// rendered manifests can be published where readers cannot evaluate MCL.
// Top-level Secret documents are dropped entirely, and Secret maps nested in
// other resources keep the object but lose their data and stringData fields.
// It discards earlier validation results and rendered caches because document
// numbering changes when a Secret is dropped.
func (plan *BundleOutputPlan) WithSecretRedaction() *BundleOutputPlan {
	if plan.redactSecrets {
		return plan
	}
	plan.redactSecrets = true

	kept := make([]value.Artifact, 0, len(plan.artifacts))
	indexes := make(map[int]int, len(plan.artifacts))
	for index, artifact := range plan.artifacts {
		redacted, keep := redactDocument(artifact.Value)
		if !keep {
			continue
		}
		indexes[index] = len(kept)
		artifact.Value = redacted
		kept = append(kept, artifact)
	}
	plan.artifacts = kept
	for phase, artifacts := range plan.phaseArtifacts {
		filtered := make([]indexedArtifact, 0, len(artifacts))
		for _, artifact := range artifacts {
			index, ok := indexes[artifact.index]
			if !ok {
				continue
			}
			artifact.index = index
			artifact.artifact = kept[index]
			filtered = append(filtered, artifact)
		}
		plan.phaseArtifacts[phase] = filtered
	}
	plan.lifecycleErr = ValidateLifecycleMetadata(plan.artifacts)
	plan.validated = make(map[string]bool)
	plan.validatedAll = false
	plan.renderedYAML = make(map[string][]byte)
	plan.renderedJSON = make(map[string][]byte)

	return plan
}

// redactDocument reports whether a top-level document is kept and returns the
// value with nested Secret payloads removed.
func redactDocument(root value.Value) (value.Value, bool) {
	if mapKind(nodeContents(root)) == "Secret" {
		return value.Value{}, false
	}

	return redactNested(root), true
}

func redactNested(node value.Value) value.Value {
	if node.Kind == value.Node && node.Base != nil {
		base := redactNested(*node.Base)
		node.Base = &base
		return node
	}
	if node.Kind == value.Map {
		secret := mapKind(node) == "Secret"
		entries := make([]value.Entry, 0, len(node.Map))
		for _, entry := range node.Map {
			if secret && (entry.Key == "data" || entry.Key == "stringData") {
				continue
			}
			entry.Value = redactNested(entry.Value)
			entries = append(entries, entry)
		}
		node.Map = entries
	} else if node.Kind == value.List {
		for index := range node.List {
			node.List[index] = redactNested(node.List[index])
		}
	}

	return node
}

func mapKind(node value.Value) string {
	if node.Kind != value.Map {
		return ""
	}
	for _, entry := range node.Map {
		if entry.Key == "kind" && entry.Value.Kind == value.String {
			return entry.Value.Text
		}
	}

	return ""
}
