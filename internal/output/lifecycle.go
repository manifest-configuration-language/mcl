package output

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/kubernetes"
	"github.com/manifest-configuration-language/mcl/internal/value"
)

const (
	PhaseMain           = "main"
	PhaseBootstrap      = "bootstrap"
	PhaseBeforeCreate   = "before.create"
	PhaseAfterCreate    = "after.create"
	PhaseBeforeUpdate   = "before.update"
	PhaseAfterUpdate    = "after.update"
	PhaseBeforeDelete   = "before.delete"
	PhaseAfterDelete    = "after.delete"
	PhaseBeforeRollback = "before.rollback"
	PhaseAfterRollback  = "after.rollback"
	PhaseVerify         = "verify"

	OperationCreate   = "create"
	OperationUpdate   = "update"
	OperationDelete   = "delete"
	OperationRollback = "rollback"
	OperationVerify   = "verify"

	cleanupBeforeNextRun = "before-next-run"
	cleanupOnFailure     = "on-failure"
	cleanupOnSuccess     = "on-success"
)

type BundleOutputPlan struct {
	artifacts            []value.Artifact
	phases               []string
	phaseArtifacts       map[string][]indexedArtifact
	lifecycleErr         error
	scopes               kubernetes.ScopeIndex
	scopeErr             error
	destinationNamespace string
	redactSecrets        bool
	outputLimit          int64
	validated            map[string]bool
	validatedAll         bool
	renderedYAML         map[string][]byte
	renderedJSON         map[string][]byte
}

type indexedArtifact struct {
	index      int
	artifact   value.Artifact
	artifactID string
}

type RenderedFile struct {
	Name    string
	Content []byte
}

type RenderedArtifact struct {
	Resource  jsontext.Value
	Lifecycle value.Lifecycle
	// ArtifactID is the explicit logical key supplied by the caller, or empty when none was supplied.
	// Use the same key across operations for the same artifact and distinct keys for distinct generated-name hooks.
	ArtifactID string
	// BundleIndex is the artifact's position in this evaluated Bundle and is only stable within that Bundle.
	BundleIndex int
}

type lifecycleManifest struct {
	Operation string                    `json:"operation"`
	Artifacts []lifecycleArtifactRecord `json:"artifacts"`
}
type lifecycleArtifactRecord struct {
	Index     int                          `json:"index"`
	Events    []string                     `json:"events"`
	Priority  string                       `json:"priority"`
	Cleanup   []string                     `json:"cleanup"`
	Wait      bool                         `json:"wait"`
	Origin    string                       `json:"origin,omitempty"`
	Documents []lifecycleDocumentReference `json:"documents"`
}
type lifecycleDocumentReference struct {
	File     string `json:"file"`
	Document int    `json:"document"`
}

// NewBundleOutputPlan groups artifacts by lifecycle phase while retaining the scope snapshot used for validation.
func NewBundleOutputPlan(artifacts []value.Artifact, scopes kubernetes.ScopeIndex, scopeErr error) *BundleOutputPlan {
	plan := &BundleOutputPlan{
		artifacts:      artifacts,
		phaseArtifacts: make(map[string][]indexedArtifact),
		lifecycleErr:   ValidateLifecycleMetadata(artifacts),
		scopes:         scopes,
		scopeErr:       scopeErr,
		outputLimit:    DefaultMaxOutputBytes,
		validated:      make(map[string]bool),
		renderedYAML:   make(map[string][]byte),
		renderedJSON:   make(map[string][]byte),
	}
	for index, artifact := range artifacts {
		seenPhases := make(map[string]bool, len(artifact.Lifecycle.Events))
		for _, phase := range artifact.Lifecycle.Events {
			if seenPhases[phase] {
				continue
			}
			seenPhases[phase] = true
			if _, exists := plan.phaseArtifacts[phase]; !exists {
				plan.phases = append(plan.phases, phase)
				plan.phaseArtifacts[phase] = nil
			}
			plan.phaseArtifacts[phase] = append(plan.phaseArtifacts[phase], indexedArtifact{index: index, artifact: artifact, artifactID: artifact.Lifecycle.Identity})
		}
	}
	for _, artifacts := range plan.phaseArtifacts {
		slices.SortStableFunc(artifacts, func(left, right indexedArtifact) int {
			if left.artifact.Lifecycle.Priority < right.artifact.Lifecycle.Priority {
				return -1
			}
			if left.artifact.Lifecycle.Priority > right.artifact.Lifecycle.Priority {
				return 1
			}
			return 0
		})
	}
	return plan
}

// WithDestinationNamespace sets the Namespace that namespaced resources without metadata.namespace
// are deployed to. An empty value selects the default Namespace. It discards earlier validation results.
func (plan *BundleOutputPlan) WithDestinationNamespace(namespace string) *BundleOutputPlan {
	plan.destinationNamespace = namespace
	plan.validated = make(map[string]bool)
	plan.validatedAll = false
	plan.renderedYAML = make(map[string][]byte)
	plan.renderedJSON = make(map[string][]byte)

	return plan
}

// WithOutputLimit sets the encoded byte budget for rendered payloads and operations.
// A negative value restores DefaultMaxOutputBytes. It discards earlier rendered caches.
func (plan *BundleOutputPlan) WithOutputLimit(limit int64) *BundleOutputPlan {
	if limit < 0 {
		limit = DefaultMaxOutputBytes
	}
	plan.outputLimit = limit
	plan.renderedYAML = make(map[string][]byte)
	plan.renderedJSON = make(map[string][]byte)

	return plan
}

func (plan *BundleOutputPlan) newOutputBudget() *outputBudget {
	return newOutputBudget(plan.outputLimit)
}

func (plan *BundleOutputPlan) Validate() error {
	if plan.lifecycleErr != nil {
		return plan.lifecycleErr
	}
	for _, phase := range plan.phases {
		if !ValidLifecycleEvent(phase) {
			return fmt.Errorf("phase %q: unknown output phase %q", phase, phase)
		}
		if err := plan.validatePhase(phase); err != nil {
			return fmt.Errorf("phase %q: %w", phase, err)
		}
	}
	plan.validatedAll = true
	return nil
}

func (plan *BundleOutputPlan) RenderPhase(phase string) ([]byte, error) {
	rendered, err := plan.renderPhaseYAML(phase)
	if err != nil {
		return nil, err
	}

	return append([]byte{}, rendered...), nil
}

func (plan *BundleOutputPlan) RenderPhaseJSON(phase string) ([]byte, error) {
	rendered, err := plan.renderPhaseJSON(phase)
	if err != nil {
		return nil, err
	}

	return append([]byte{}, rendered...), nil
}

func (plan *BundleOutputPlan) RenderPhaseWithSourceMap(phase string) ([]byte, ManifestSourceMap, error) {
	rendered, err := plan.renderPhaseYAML(phase)
	if err != nil {
		return nil, ManifestSourceMap{}, err
	}
	artifacts := artifactsForPhase(plan.phaseArtifacts[phase])
	sourceMap, err := ManifestSourceMapForArtifacts(rendered, artifacts)
	if err != nil {
		return nil, ManifestSourceMap{}, err
	}

	return append([]byte{}, rendered...), sourceMap, nil
}

func (plan *BundleOutputPlan) renderPhaseYAML(phase string) ([]byte, error) {
	if !ValidLifecycleEvent(phase) {
		return nil, fmt.Errorf("unknown output phase %q", phase)
	}
	if err := plan.validatePhase(phase); err != nil {
		return nil, err
	}
	if len(plan.phaseArtifacts[phase]) == 0 {
		return []byte{}, nil
	}
	if rendered, ok := plan.renderedYAML[phase]; ok {
		return rendered, nil
	}
	rendered, err := renderArtifactsWithBudget(artifactsForPhase(plan.phaseArtifacts[phase]), plan.newOutputBudget())
	if err != nil {
		return nil, err
	}
	plan.renderedYAML[phase] = rendered

	return rendered, nil
}

func (plan *BundleOutputPlan) renderPhaseJSON(phase string) ([]byte, error) {
	if !ValidLifecycleEvent(phase) {
		return nil, fmt.Errorf("unknown output phase %q", phase)
	}
	if err := plan.validatePhase(phase); err != nil {
		return nil, err
	}
	if rendered, ok := plan.renderedJSON[phase]; ok {
		return rendered, nil
	}
	rendered, err := renderArtifactsJSONWithBudget(artifactsForPhase(plan.phaseArtifacts[phase]), plan.newOutputBudget())
	if err != nil {
		return nil, err
	}
	plan.renderedJSON[phase] = rendered

	return rendered, nil
}

func (plan *BundleOutputPlan) validatePhase(phase string) error {
	if plan.lifecycleErr != nil {
		return plan.lifecycleErr
	}
	if plan.scopeErr != nil {
		return plan.scopeErr
	}
	if plan.validatedAll || plan.validated[phase] {
		return nil
	}
	artifacts := plan.phaseArtifacts[phase]
	if err := validatePhaseArtifacts(artifacts, plan.scopes, plan.destinationNamespace); err != nil {
		return err
	}
	plan.validated[phase] = true
	return nil
}

func validatePhaseArtifacts(artifacts []indexedArtifact, scopes kubernetes.ScopeIndex, destinationNamespace string) error {
	values := make([]value.Artifact, len(artifacts))
	for index, artifact := range artifacts {
		if nodeContents(artifact.artifact.Value).Kind == value.List {
			return fmt.Errorf("artifact %d is a List; Kubernetes output requires separate resources, use `emit each`", artifact.index+1)
		}
		if err := ValidateOutputValue(artifact.artifact.Value); err != nil {
			return fmt.Errorf("artifact %d: %w", artifact.index+1, err)
		}
		values[index] = artifact.artifact
	}
	return kubernetes.ValidateResourceArtifactsInNamespace(values, scopes, destinationNamespace)
}

func artifactsForPhase(artifacts []indexedArtifact) []value.Artifact {
	values := make([]value.Artifact, len(artifacts))
	for index, artifact := range artifacts {
		values[index] = artifact.artifact
	}
	return values
}

func (plan *BundleOutputPlan) RenderPhaseArtifacts(phase string) ([]RenderedArtifact, error) {
	if !ValidLifecycleEvent(phase) {
		return nil, fmt.Errorf("unknown output phase %q", phase)
	}
	if err := plan.validatePhase(phase); err != nil {
		return nil, err
	}
	indexed := plan.phaseArtifacts[phase]
	result := make([]RenderedArtifact, 0, len(indexed))
	budget := plan.newOutputBudget()
	for _, artifact := range indexed {
		var resource bytes.Buffer
		if err := appendJSONValueWithBudget(&resource, artifact.artifact.Value, budget); err != nil {
			if errors.Is(err, ErrOutputLimitExceeded) {
				return nil, outputSourceDiagnostic(artifact.artifact.Value, err)
			}

			return nil, fmt.Errorf("render artifact %d as JSON: %w", artifact.index+1, err)
		}
		lifecycle := artifact.artifact.Lifecycle
		lifecycle.Events = slices.Clone(lifecycle.Events)
		lifecycle.Cleanup = slices.Clone(lifecycle.Cleanup)
		result = append(result, RenderedArtifact{
			Resource:    jsontext.Value(resource.Bytes()),
			Lifecycle:   lifecycle,
			ArtifactID:  artifact.artifactID,
			BundleIndex: artifact.index,
		})
	}
	return result, nil
}

func (plan *BundleOutputPlan) RenderOperation(operation string) ([]RenderedFile, error) {
	return plan.renderOperation(operation, "yaml")
}

func (plan *BundleOutputPlan) RenderOperationWithFormat(operation, format string) ([]RenderedFile, error) {
	if format != "yaml" && format != "json" {
		return nil, fmt.Errorf("unknown output format %q", format)
	}
	return plan.renderOperation(operation, format)
}

func (plan *BundleOutputPlan) renderOperation(operation, format string) ([]RenderedFile, error) {
	if !ValidOperation(operation) {
		return nil, fmt.Errorf("unknown operation %q", operation)
	}
	if plan.lifecycleErr != nil {
		return nil, plan.lifecycleErr
	}
	var phases []string
	switch operation {
	case OperationCreate:
		phases = []string{PhaseBootstrap, PhaseBeforeCreate, PhaseMain, PhaseAfterCreate}
	case OperationUpdate:
		phases = []string{PhaseBeforeUpdate, PhaseMain, PhaseAfterUpdate}
	case OperationDelete:
		phases = []string{PhaseBeforeDelete, PhaseMain, PhaseAfterDelete}
	case OperationRollback:
		phases = []string{PhaseBeforeRollback, PhaseMain, PhaseAfterRollback}
	case OperationVerify:
		phases = []string{PhaseVerify}
	default:
		return nil, fmt.Errorf("unknown operation %q", operation)
	}
	extension := ".yaml"
	if format == "json" {
		extension = ".json"
	}
	bootstrapFile, beforeFile, mainFile := "bootstrap"+extension, "before"+extension, "main"+extension
	afterFile, verifyFile := "after"+extension, "verify"+extension
	phaseGroups := map[string][]string{bootstrapFile: {PhaseBootstrap}, beforeFile: {}, mainFile: {PhaseMain}, afterFile: {}, verifyFile: {PhaseVerify}}
	for _, phase := range phases {
		switch {
		case phase == PhaseBootstrap, phase == PhaseMain, phase == PhaseVerify:
		case strings.HasPrefix(phase, "before."):
			phaseGroups[beforeFile] = append(phaseGroups[beforeFile], phase)
		case strings.HasPrefix(phase, "after."):
			phaseGroups[afterFile] = append(phaseGroups[afterFile], phase)
		}
	}
	files := make([]RenderedFile, 0, len(phaseGroups)+1)
	documents := make(map[int][]lifecycleDocumentReference, len(plan.artifacts))
	budget := plan.newOutputBudget()
	for _, name := range []string{bootstrapFile, beforeFile, mainFile, afterFile, verifyFile} {
		var chunks [][]byte
		var operationArtifacts []indexedArtifact
		document := 0
		for _, phase := range phaseGroups[name] {
			if err := plan.validatePhase(phase); err != nil {
				return nil, err
			}
			artifacts := plan.phaseArtifacts[phase]
			if len(artifacts) == 0 {
				continue
			}
			if format == "yaml" {
				chunk, err := plan.renderPhaseYAML(phase)
				if err != nil {
					return nil, err
				}
				if len(chunk) != 0 {
					chunks = append(chunks, chunk)
				}
			}
			operationArtifacts = append(operationArtifacts, artifacts...)
			for _, artifact := range artifacts {
				document++
				documents[artifact.index] = append(documents[artifact.index], lifecycleDocumentReference{File: name, Document: document})
			}
		}
		var content []byte
		if format == "json" {
			var err error
			content, err = renderArtifactsJSONWithBudget(artifactsForPhase(operationArtifacts), budget)
			if err != nil {
				return nil, err
			}
		} else {
			var err error
			content, err = combineYAMLDocumentsWithBudget(chunks, budget)
			if err != nil {
				if len(operationArtifacts) > 0 {
					return nil, outputSourceDiagnostic(operationArtifacts[len(operationArtifacts)-1].artifact.Value, err)
				}

				return nil, err
			}
		}
		files = append(files, RenderedFile{Name: name, Content: content})
	}
	selected := make(map[string]bool, len(phases))
	for _, phase := range phases {
		selected[phase] = true
	}
	metadata := lifecycleManifest{Operation: operation, Artifacts: make([]lifecycleArtifactRecord, 0)}
	for index, artifact := range plan.artifacts {
		included := false
		for _, event := range artifact.Lifecycle.Events {
			included = included || selected[event]
		}
		if !included {
			continue
		}
		cleanup := append([]string{}, artifact.Lifecycle.Cleanup...)
		metadata.Artifacts = append(metadata.Artifacts, lifecycleArtifactRecord{Index: index, Events: slices.Clone(artifact.Lifecycle.Events), Priority: strconv.FormatInt(artifact.Lifecycle.Priority, 10), Cleanup: cleanup, Wait: artifact.Lifecycle.Wait, Origin: artifact.Lifecycle.Origin, Documents: documents[index]})
	}
	var lifecycleContent bytes.Buffer
	lifecycleWriter := &limitedWriter{target: &lifecycleContent, budget: budget}
	if err := json.MarshalWrite(lifecycleWriter, metadata, jsontext.WithIndent("  ")); err != nil {
		if errors.Is(err, ErrOutputLimitExceeded) {
			return nil, err
		}

		return nil, fmt.Errorf("encode lifecycle metadata: %w", err)
	}
	if err := lifecycleWriter.WriteByte('\n'); err != nil {
		return nil, err
	}
	files = append(files, RenderedFile{Name: "lifecycle.json", Content: lifecycleContent.Bytes()})
	return files, nil
}

func ValidateLifecycleMetadata(artifacts []value.Artifact) error {
	identities := make(map[string]bool, len(artifacts))
	for index, artifact := range artifacts {
		lifecycle := artifact.Lifecycle
		if lifecycle.Identity != "" {
			if identities[lifecycle.Identity] {
				return fmt.Errorf("artifact %d repeats lifecycle identity %q", index+1, lifecycle.Identity)
			}
			identities[lifecycle.Identity] = true
		}
		if len(lifecycle.Events) == 0 {
			return fmt.Errorf("artifact %d has no lifecycle events", index+1)
		}
		seenEvents := make(map[string]struct{}, len(lifecycle.Events))
		for _, event := range lifecycle.Events {
			if !ValidLifecycleEvent(event) {
				return fmt.Errorf("artifact %d has unknown lifecycle event %q", index+1, event)
			}
			if _, exists := seenEvents[event]; exists {
				return fmt.Errorf("artifact %d repeats lifecycle event %q", index+1, event)
			}
			seenEvents[event] = struct{}{}
		}
		if len(lifecycle.Events) > 1 {
			if _, hasMain := seenEvents[PhaseMain]; hasMain {
				return fmt.Errorf("artifact %d cannot combine lifecycle event %q with other events", index+1, PhaseMain)
			}
		}
		seenCleanup := make(map[string]struct{}, len(lifecycle.Cleanup))
		for _, cleanup := range lifecycle.Cleanup {
			switch cleanup {
			case cleanupBeforeNextRun, cleanupOnSuccess, cleanupOnFailure:
			default:
				return fmt.Errorf("artifact %d has unsupported lifecycle cleanup policy %q", index+1, cleanup)
			}
			if _, exists := seenCleanup[cleanup]; exists {
				return fmt.Errorf("artifact %d repeats lifecycle cleanup policy %q", index+1, cleanup)
			}
			seenCleanup[cleanup] = struct{}{}
		}
	}
	return nil
}

func ValidLifecycleEvent(event string) bool {
	switch event {
	case PhaseMain, PhaseBootstrap, PhaseBeforeCreate, PhaseAfterCreate, PhaseBeforeUpdate, PhaseAfterUpdate, PhaseBeforeDelete, PhaseAfterDelete, PhaseBeforeRollback, PhaseAfterRollback, PhaseVerify:
		return true
	default:
		return false
	}
}

func ValidOperation(operation string) bool {
	switch operation {
	case OperationCreate, OperationUpdate, OperationDelete, OperationRollback, OperationVerify:
		return true
	default:
		return false
	}
}

func combineYAMLDocumentsWithBudget(chunks [][]byte, budget *outputBudget) ([]byte, error) {
	var output bytes.Buffer
	writer := &limitedWriter{target: &output, budget: budget}
	for _, chunk := range chunks {
		trimmed := bytes.TrimSpace(chunk)
		if len(trimmed) == 0 {
			continue
		}
		if output.Len() > 0 {
			if _, err := writer.Write([]byte("\n---\n")); err != nil {
				return nil, err
			}
		}
		if _, err := writer.Write(trimmed); err != nil {
			return nil, err
		}
		if err := writer.WriteByte('\n'); err != nil {
			return nil, err
		}
	}

	return output.Bytes(), nil
}
