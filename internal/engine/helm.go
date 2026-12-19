package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/manifest-configuration-language/mcl/internal/dependency"
	"github.com/manifest-configuration-language/mcl/internal/helmrender"
	"github.com/manifest-configuration-language/mcl/internal/k8sschema"
)

type helmRenderCacheValue struct {
	rendered         map[string]string
	fieldMappings    map[string][]helmrender.FieldMapping
	hasFieldMappings bool
}

var helmRenderedCache renderCache[helmRenderCacheValue]

func cloneHelmRenderedTemplates(rendered map[string]string) map[string]string {
	cloned := make(map[string]string, len(rendered))
	maps.Copy(cloned, rendered)

	return cloned
}

func cloneHelmFieldMappings(mappings map[string][]helmrender.FieldMapping) map[string][]helmrender.FieldMapping {
	cloned := make(map[string][]helmrender.FieldMapping, len(mappings))
	for path, values := range mappings {
		cloned[path] = make([]helmrender.FieldMapping, len(values))
		for index, value := range values {
			value.Source = slices.Clone(value.Source)
			value.Locations = slices.Clone(value.Locations)
			for locationIndex := range value.Locations {
				value.Locations[locationIndex].Path = slices.Clone(value.Locations[locationIndex].Path)
			}
			cloned[path][index] = value
		}
	}

	return cloned
}

func helmRenderCacheWeight(value helmRenderCacheValue) int {
	weight := 0
	for path, content := range value.rendered {
		weight += len(path) + len(content) + 512
	}
	for path, mappings := range value.fieldMappings {
		weight += len(path) + 512
		for _, mapping := range mappings {
			weight += len(mapping.Marker) + len(mapping.Source) + 256
			for _, location := range mapping.Locations {
				weight += len(location.Path)*8 + 32
			}
		}
	}

	return weight
}

func cloneHelmRenderValues(values map[string]any) map[string]any {
	cloned := make(map[string]any, len(values))
	for key, value := range values {
		cloned[key] = cloneHelmRenderValue(value)
	}

	return cloned
}

func cloneHelmRenderValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return cloneHelmRenderValues(typed)
	case []any:
		cloned := make([]any, len(typed))
		for index, item := range typed {
			cloned[index] = cloneHelmRenderValue(item)
		}

		return cloned
	case []string:
		return slices.Clone(typed)
	default:
		return value
	}
}

type helmLoadedChart = helmrender.Chart

type helmPreparedRender struct {
	chart                       helmrender.Chart
	values                      map[string]any
	mappingValues               map[string]any
	chartRoot                   string
	chartSourcePath             string
	chartSourceFiles            map[string][]byte
	cacheKey                    string
	cacheKeyAvailable           bool
	allowNondeterministicOutput bool
	disableSourceMapping        bool
}

type helmRenderedChart struct {
	prepared           helmPreparedRender
	templates          map[string]string
	fieldMappings      map[string][]helmrender.FieldMapping
	usedNondeterminism bool
}

func helmRender(arguments []RuntimeValue, state *EvaluationState) (RuntimeValue, error) {
	var parentContext context.Context
	var files *projectFilesystem
	projectRoot, sourcePath, dependencies := adapterModuleInputs(state, arguments...)
	operationOverride := ""
	if state != nil && state.Module != nil {
		parentContext = state.Module.Context
		files = state.Module.filesystem
		operationOverride = state.Module.HelmOperation
	}
	if files == nil && projectRoot != "" {
		files = newOSProjectFilesystem(projectRoot)
	}
	if parentContext == nil {
		parentContext = context.Background()
	}
	if err := parentContext.Err(); err != nil {
		return RuntimeValue{}, err
	}
	if len(arguments) != 2 || (arguments[0].Kind() != String && arguments[0].Kind() != Map) || arguments[1].Kind() != Map {
		return RuntimeValue{}, errors.New("helm.render expects a source String or repository Map and an options Map")
	}
	if projectRoot == "" || sourcePath == "" {
		return RuntimeValue{}, errors.New("helm.render requires file-based evaluation")
	}
	source := arguments[0].TextValue()
	options, err := helmOptions(arguments[1])
	if err != nil {
		return RuntimeValue{}, err
	}
	chartName := ""
	if arguments[0].Kind() == Map {
		if _, duplicate := arguments[1].MapLookup("version"); duplicate {
			return RuntimeValue{}, errors.New("helm.render repository version belongs in source, not options")
		}
		src, err := helmMapSource(arguments[0])
		if err != nil {
			return RuntimeValue{}, err
		}
		chartName, options.version = src.Chart, src.Version
		// Structured sources use the target project's Kubernetes catalog. Keep
		// the existing explicit-capabilities contract for string sources.
		if options.kubeVersion == "" {
			options.kubeVersion = k8sschema.DefaultKubernetesVersion
			if state != nil && state.Module != nil && state.Module.KubernetesVersion != "" {
				options.kubeVersion = state.Module.KubernetesVersion
			}
		}
		if options.apiVersions == nil {
			options.apiVersions = []string{}
		}
		source, err = src.resolve(dependencies)
		if err != nil {
			return RuntimeValue{}, err
		}
	}
	if state != nil && state.Module != nil && state.Module.operationDependent != nil {
		*state.Module.operationDependent = true
	}
	options.allowNondeterministicOutput = state != nil && state.Module != nil && state.Module.AllowNondeterministicOutput
	if operationOverride != "" {
		options.operation = operationOverride
	}
	loaded, err := loadHelmChart(source, options, projectRoot, sourcePath, dependencies, files)
	if err != nil {
		return RuntimeValue{}, err
	}
	if chartName != "" && !loaded.MatchesName(chartName) {
		return RuntimeValue{}, fmt.Errorf("helm repository archive does not contain chart %q", chartName)
	}
	prepared, err := prepareHelmRender(loaded, options, projectRoot)
	if err != nil {
		return RuntimeValue{}, err
	}
	if state != nil && state.Module != nil && state.Module.DisableHelmSourceMapping {
		prepared.disableSourceMapping = true
		prepared.mappingValues = nil
	}
	ctx, cancel := context.WithTimeout(parentContext, 30*time.Second)
	defer cancel()
	if options.now != nil {
		ctx = helmrender.WithNow(ctx, *options.now)
	}
	if options.lookupResourcesSet {
		ctx = helmrender.WithLookupResources(ctx, options.lookupResources, options.lookupResourceDescriptors...)
	}
	allocations := runtimeAllocationBudgetOf(state)
	rendered, err := renderHelmTemplates(ctx, prepared, allocations, files)
	if err != nil {
		return RuntimeValue{}, err
	}

	return buildHelmBundle(rendered, allocations, files)
}

func loadHelmChart(source string, options helmRenderOptions, projectRoot, sourcePath string, dependencies *dependency.Lock, files *projectFilesystem) (helmLoadedChart, error) {
	return helmrender.Load(helmrender.LoadRequest{
		Source: source, Version: options.version, ProjectRoot: projectRoot, SourcePath: sourcePath, Lock: dependencies, SourceFS: files.files,
	})
}

func prepareHelmRender(loaded helmLoadedChart, options helmRenderOptions, projectRoot string) (helmPreparedRender, error) {
	prepared, err := helmrender.Prepare(loaded, helmrender.RenderOptions{
		Values: options.values, ReleaseName: options.releaseName, Namespace: options.namespace,
		Operation: options.operation, Revision: options.revision, KubeVersion: options.kubeVersion,
		APIVersions: options.apiVersions, Now: options.now, LookupResources: options.lookupResources,
		AllowNondeterministicOutput: options.allowNondeterministicOutput,
	}, projectRoot)
	if err != nil {
		if helmrender.IsValuesError(err) {
			valuesPath, valuesSpan := options.valuesSource.Source()

			return helmPreparedRender{}, sourceDiagnostic(valuesPath, valuesSpan, err)
		}

		return helmPreparedRender{}, err
	}

	return helmPreparedRender{
		chart: prepared.Chart, values: prepared.Values, mappingValues: cloneHelmRenderValues(prepared.Values),
		chartRoot: prepared.ChartRoot, chartSourcePath: prepared.ChartSourcePath,
		chartSourceFiles: prepared.ChartSourceFiles,
		cacheKey:         prepared.CacheKey, cacheKeyAvailable: prepared.CacheKeyAvailable,
		allowNondeterministicOutput: options.allowNondeterministicOutput,
	}, nil
}

func renderHelmTemplates(ctx context.Context, prepared helmPreparedRender, allocations *runtimeAllocationBudget, filesystems ...*projectFilesystem) (helmRenderedChart, error) {
	result := helmRenderedChart{prepared: prepared}
	if prepared.cacheKeyAvailable {
		if cached, ok := helmRenderedCache.get(prepared.cacheKey); ok && (prepared.disableSourceMapping || cached.hasFieldMappings) {
			result.templates = cloneHelmRenderedTemplates(cached.rendered)
			if !prepared.disableSourceMapping {
				result.fieldMappings = cloneHelmFieldMappings(cached.fieldMappings)
			}
		}
	}
	if result.templates == nil {
		rendered, err := helmrender.RenderVerified(ctx, prepared.chart, prepared.values, prepared.allowNondeterministicOutput)
		if err != nil {
			renderError := fmt.Errorf("render Helm chart: %w", err)
			if diagnostic, ok := helmTemplateSourceDiagnostic(err, prepared.chartSourcePath, prepared.chartRoot, prepared.chartSourceFiles, filesystems...); ok {
				return helmRenderedChart{}, diagnostic
			}

			return helmRenderedChart{}, renderError
		}
		result.templates = rendered.Templates
		result.usedNondeterminism = rendered.UsedNondeterminism
		if !prepared.disableSourceMapping && (!prepared.allowNondeterministicOutput || !rendered.UsedNondeterminism) {
			result.fieldMappings, err = helmRenderedFieldMappings(ctx, prepared.chart, prepared.mappingValues, rendered.Templates, allocations)
			if err != nil {
				return helmRenderedChart{}, err
			}
		}
		if prepared.cacheKeyAvailable && (!prepared.allowNondeterministicOutput || !rendered.UsedNondeterminism) {
			cached := helmRenderCacheValue{
				rendered:         cloneHelmRenderedTemplates(result.templates),
				fieldMappings:    cloneHelmFieldMappings(result.fieldMappings),
				hasFieldMappings: !prepared.disableSourceMapping,
			}
			helmRenderedCache.set(prepared.cacheKey, cached, helmRenderCacheWeight(cached))
		}
	}

	return result, nil
}

func buildHelmBundle(rendered helmRenderedChart, allocations *runtimeAllocationBudget, filesystems ...*projectFilesystem) (RuntimeValue, error) {
	chartSource := rendered.prepared.chart
	chartRoot := rendered.prepared.chartRoot
	chartSourcePath := rendered.prepared.chartSourcePath
	paths := slices.Sorted(maps.Keys(rendered.templates))
	var artifacts []RuntimeArtifact
	for _, path := range paths {
		if filepath.Base(path) == "NOTES.txt" {
			continue
		}
		content := rendered.templates[path]
		if strings.TrimSpace(content) == "" {
			continue
		}
		// Helm appends a line break when it assembles rendered templates into manifests.
		if !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		templateSourcePath, hasTemplateSourcePath := helmStaticTemplateSourcePath([]byte(content), path, chartRoot, chartSourcePath, rendered.prepared.chartSourceFiles, filesystems...)
		yamlSource := normalizeHelmDocumentStartComments([]byte(content))
		documents, err := decodeRuntimeYAMLDocuments(yamlSource, templateSourcePathIfKnown(templateSourcePath, hasTemplateSourcePath), allocations)
		if err != nil {
			if hasTemplateSourcePath {
				if line, ok := yamlDecodeErrorLine(err); ok {
					if span, ok := sourceLineSpan([]byte(content), line); ok {
						return RuntimeValue{}, SourceDiagnosticError{
							Path: templateSourcePath, Code: "MCL-YAML", Message: err.Error(), Span: span, Cause: err,
						}
					}
				}
			}

			return RuntimeValue{}, fmt.Errorf("parse Helm template %q: %w", path, err)
		}
		for documentIndex, document := range documents.ListItems() {
			if document.Kind() == Null {
				continue
			}
			mappedTemplateFields := false
			if mappings := rendered.fieldMappings[path]; len(mappings) > 0 {
				if templateSourcePath, source, ok := helmTemplateSource(chartSourcePath, chartRoot, path, rendered.prepared.chartSourceFiles, filesystems...); ok && bytes.Equal(source, mappings[0].Source) {
					helmApplyFieldMappings(&document, documentIndex, mappings, templateSourcePath)
					mappedTemplateFields = true
					if mappings[0].Fallback {
						location := SourceDiagnosticLocation{Path: templateSourcePath, Span: SourceSpan{End: len(source)}, Message: helmRenderedTemplateSourceLabel, Origin: SourceOriginHelmFallback, Multiplicity: SourceOriginAmbiguous}
						document.Value.SourceLocations = appendSourceLocations(document.Value.SourceLocations, []SourceDiagnosticLocation{location}, "", SourceSpan{}, "")
					}
				}
			}
			if hasTemplateSourcePath {
				setRuntimeSourcePath(&document, templateSourcePath)
			} else if !mappedTemplateFields {
				if templateSourcePath, source, ok := helmTemplateSource(chartSourcePath, chartRoot, path, rendered.prepared.chartSourceFiles, filesystems...); ok {
					location := SourceDiagnosticLocation{
						Path: templateSourcePath, Span: SourceSpan{End: len(source)}, Message: helmRenderedTemplateSourceLabel,
					}
					helmApplyMappedSourceLocation(&document, location)
				}
			}
			lifecycleOrigin := helmLifecycleOrigin(rendered.prepared.chart.Origin, chartRoot, path)
			lifecycle, err := helmLifecycle(lifecycleOrigin, document)
			if err != nil {
				if chartSourcePath != "" && chartRoot != "" {
					relativeTemplatePath, found := strings.CutPrefix(path, chartRoot+"/")
					if found {
						templatePath := filepath.Join(chartSourcePath, filepath.FromSlash(relativeTemplatePath))
						if pathWithin(chartSourcePath, templatePath) {
							if source, readErr := readHelmChartSourceFile(templatePath, chartSourcePath, rendered.prepared.chartSourceFiles, filesystems...); readErr == nil && len(source) > 0 {
								message := fmt.Sprintf("Helm output from root template %q failed lifecycle validation: %v", path, err)

								return RuntimeValue{}, SourceDiagnosticError{
									Path:    templatePath,
									Code:    "MCL-HELM",
									Message: message,
									Span:    SourceSpan{End: len(source)},
									Cause:   err,
								}
							}
						}
					}
				}

				return RuntimeValue{}, fmt.Errorf("helm template %q: %w", path, err)
			}
			artifacts = append(artifacts, RuntimeArtifact{Value: document, Lifecycle: lifecycle})
		}
	}
	crds, err := helmrender.CRDObjects(chartSource)
	if err != nil {
		return RuntimeValue{}, err
	}
	for _, crd := range crds {
		sourcePath, hasSourcePath := helmLocalChartSourcePath(crd.Filename, chartRoot, chartSourcePath, rendered.prepared.chartSourceFiles)
		if !hasSourcePath {
			sourcePath = ""
		}
		documents, err := decodeRuntimeYAMLDocuments(crd.Data, sourcePath, allocations)
		if err != nil {
			return RuntimeValue{}, fmt.Errorf("parse Helm CRD %q: %w", crd.Filename, err)
		}
		for _, document := range documents.ListItems() {
			if document.Kind() == Null {
				continue
			}
			lifecycle := Lifecycle{
				Events: []string{phaseBootstrap}, Wait: true,
				Origin: helmLifecycleOrigin(rendered.prepared.chart.Origin, chartRoot, crd.Filename),
			}
			artifacts = append(artifacts, RuntimeArtifact{Value: document, Lifecycle: lifecycle})
		}
	}

	return runtimeBundleValueWithBudget(artifacts, "", allocations)
}

func normalizeHelmDocumentStartComments(source []byte) []byte {
	lines := bytes.Split(source, []byte("\n"))
	for index, line := range lines {
		if bytes.HasPrefix(line, []byte("---#")) {
			lines[index] = append([]byte("--- "), line[3:]...)
		}
	}

	return bytes.Join(lines, []byte("\n"))
}

func helmLifecycleOrigin(origin, chartRoot, filename string) string {
	if origin == "" {
		return filename
	}
	if chartRoot == "" || filename == "" {
		return origin
	}
	relative, err := filepath.Rel(filepath.FromSlash(chartRoot), filepath.FromSlash(filename))
	if err != nil || relative == "." || filepath.IsAbs(relative) || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return origin
	}

	return origin + "/" + filepath.ToSlash(relative)
}

func templateSourcePathIfKnown(path string, known bool) string {
	if known {
		return path
	}

	return ""
}

func setRuntimeSourcePath(value *RuntimeValue, path string) {
	if value == nil {
		return
	}
	value.Value.SourcePath = path
	for index := range value.List {
		setRuntimeSourcePath(&value.List[index], path)
	}
	for index := range value.Map {
		value.Map[index].KeySourcePath = path
		setRuntimeSourcePath(&value.Map[index].Value, path)
	}
}

func helmLifecycle(origin string, document RuntimeValue) (Lifecycle, error) {
	lifecycle := Lifecycle{Events: []string{phaseMain}, Origin: origin}
	document = runtimeNodeContents(document)
	if document.Kind() != Map {
		return lifecycle, nil
	}
	metadataIndex := -1
	for index := range document.Map {
		if document.Map[index].Key == "metadata" {
			metadataIndex = index

			break
		}
	}
	if metadataIndex < 0 || document.Map[metadataIndex].Value.Kind() != Map {
		return lifecycle, nil
	}
	metadata := &document.Map[metadataIndex].Value
	annotationsIndex := -1
	for index := range metadata.Map {
		if metadata.Map[index].Key == "annotations" {
			annotationsIndex = index

			break
		}
	}
	if annotationsIndex < 0 || metadata.Map[annotationsIndex].Value.Kind() != Map {
		return lifecycle, nil
	}
	annotations := &metadata.Map[annotationsIndex].Value
	annotationValues := make(map[string]string)
	for _, entry := range annotations.Map {
		if isHelmHookAnnotation(entry.Key) {
			if entry.Value.Kind() != String {
				return lifecycle, fmt.Errorf("annotation %q must be a String", entry.Key)
			}
			annotationValues[entry.Key] = entry.Value.TextValue()
		}
	}
	hookValue, hasHook := annotationValues["helm.sh/hook"]
	if !hasHook {
		if len(annotationValues) != 0 {
			return lifecycle, errors.New("helm hook metadata requires helm.sh/hook")
		}

		return lifecycle, nil
	}
	events := make([]string, 0)
	for hook := range strings.SplitSeq(hookValue, ",") {
		event, exists := helmHookEvent(strings.TrimSpace(hook))
		if !exists {
			return lifecycle, fmt.Errorf("unsupported Helm hook event %q", strings.TrimSpace(hook))
		}
		if !slices.Contains(events, event) {
			events = append(events, event)
		}
	}
	if len(events) == 0 {
		return lifecycle, errors.New("helm.sh/hook must contain at least one event")
	}
	lifecycle.Events = events
	lifecycle.Wait = true
	if weight, exists := annotationValues["helm.sh/hook-weight"]; exists {
		parsed, err := strconv.ParseInt(weight, 10, 64)
		if err != nil {
			return lifecycle, fmt.Errorf("invalid helm.sh/hook-weight %q", weight)
		}
		lifecycle.Priority = parsed
	}
	if policy, exists := annotationValues["helm.sh/hook-delete-policy"]; exists {
		for raw := range strings.SplitSeq(policy, ",") {
			cleanup, exists := helmCleanupPolicy(strings.TrimSpace(raw))
			if !exists {
				return lifecycle, fmt.Errorf("unsupported Helm hook delete policy %q", strings.TrimSpace(raw))
			}
			if !slices.Contains(lifecycle.Cleanup, cleanup) {
				lifecycle.Cleanup = append(lifecycle.Cleanup, cleanup)
			}
		}
	} else {
		lifecycle.Cleanup = []string{"before-next-run"}
	}
	filtered := annotations.Map[:0]
	for _, entry := range annotations.Map {
		if !isHelmHookAnnotation(entry.Key) {
			filtered = append(filtered, entry)
		}
	}
	annotations.Map = filtered
	if len(annotations.Map) == 0 {
		metadata.Map = append(metadata.Map[:annotationsIndex], metadata.Map[annotationsIndex+1:]...)
	}

	return lifecycle, nil
}

func isHelmHookAnnotation(key string) bool {
	switch key {
	case "helm.sh/hook", "helm.sh/hook-weight", "helm.sh/hook-delete-policy":
		return true
	default:
		return false
	}
}

func helmHookEvent(hook string) (string, bool) {
	switch hook {
	case "pre-install", "crd-install":
		if hook == "crd-install" {
			return phaseBootstrap, true
		}

		return phaseBeforeCreate, true
	case "post-install":
		return phaseAfterCreate, true
	case "pre-upgrade":
		return phaseBeforeUpdate, true
	case "post-upgrade":
		return phaseAfterUpdate, true
	case "pre-delete":
		return phaseBeforeDelete, true
	case "post-delete":
		return phaseAfterDelete, true
	case "pre-rollback":
		return phaseBeforeRollback, true
	case "post-rollback":
		return phaseAfterRollback, true
	case "test", "test-success", "test-failure":
		return phaseVerify, true
	default:
		return "", false
	}
}

func helmCleanupPolicy(policy string) (string, bool) {
	switch policy {
	case "before-hook-creation":
		return "before-next-run", true
	case "hook-succeeded":
		return "on-success", true
	case "hook-failed":
		return "on-failure", true
	default:
		return "", false
	}
}

type helmRenderOptions struct {
	values                      map[string]any
	lookupResources             []map[string]any
	lookupResourceDescriptors   []helmrender.LookupResourceDescriptor
	lookupResourcesSet          bool
	valuesSource                RuntimeValue
	now                         *time.Time
	releaseName                 string
	namespace                   string
	operation                   string
	revision                    int
	kubeVersion                 string
	apiVersions                 []string
	version                     string
	allowNondeterministicOutput bool
}

var helmRenderOperations = []string{operationCreate, operationUpdate, operationDelete, operationRollback, phaseVerify}

func helmRenderOptionType(name string) (ResolvedType, bool) {
	stringType := ResolvedType{Name: typeString}
	anyType := ResolvedType{Name: typeAny}
	mapType := ResolvedType{Name: typeMap, Element: &anyType}
	stringList := ResolvedType{Name: typeList, Element: &stringType}
	resourceList := ResolvedType{Name: typeList, Element: &mapType}
	switch name {
	case paramValues, "lookupResources":
		if name == paramValues {
			return mapType, true
		}

		return resourceList, true
	case paramRevision:
		return ResolvedType{Name: typeInt}, true
	case helmOptionReleaseName, helmOptionNamespace, helmOptionKubeVersion, helmOptionVersion, "now":
		return stringType, true
	case helmOptionOperation:
		operations := make([]ResolvedType, 0, len(helmRenderOperations))
		for _, operation := range helmRenderOperations {
			operations = append(operations, ResolvedType{Name: typeString, StringLiteral: operation, StringLiteralKnown: true})
		}

		return ResolvedType{Options: operations}, true
	case "apiVersions":
		return stringList, true
	default:
		return ResolvedType{}, false
	}
}

// HelmRenderOptionFieldsは静的検査と補完で使うoption名と型を返します。
func HelmRenderOptionFields() []TypeField {
	names := []string{paramValues, paramRevision, helmOptionReleaseName, helmOptionNamespace, helmOptionOperation, helmOptionKubeVersion, helmOptionVersion, "now", "apiVersions", "lookupResources"}
	fields := make([]TypeField, 0, len(names))
	for _, name := range names {
		fieldType, _ := helmRenderOptionType(name)
		fields = append(fields, TypeField{Name: name, Type: fieldType, Optional: true})
	}

	return fields
}

func helmOptions(value RuntimeValue) (helmRenderOptions, error) {
	options := helmRenderOptions{releaseName: "mcl", namespace: "default", operation: operationCreate, revision: 1, values: make(map[string]any)}
	for _, entry := range value.Entries() {
		switch entry.Key {
		case "values":
			if entry.Value.Kind() != Map {
				return options, errors.New("helm.render option values must be a Map")
			}
			options.valuesSource = entry.Value
			converted, err := helmValue(entry.Value)
			if err != nil {
				return options, fmt.Errorf("convert Helm values: %w", err)
			}
			values, ok := converted.(map[string]any)
			if !ok {
				return options, errors.New("helm.render option values must be a Map")
			}
			options.values = values
		case "revision":
			if entry.Value.Kind() != Integer {
				return options, errors.New("helm.render option revision must be an Int")
			}
			revision, err := strconv.Atoi(entry.Value.TextValue())
			if err != nil || revision < 1 {
				return options, errors.New("helm.render option revision must be a positive Int")
			}
			options.revision = revision
		case helmOptionReleaseName, helmOptionNamespace, helmOptionOperation, helmOptionKubeVersion, helmOptionVersion, "now":
			if entry.Value.Kind() != String {
				return options, fmt.Errorf("helm.render option %s must be a String", entry.Key)
			}
			switch entry.Key {
			case "releaseName":
				options.releaseName = entry.Value.TextValue()
			case helmOptionNamespace:
				options.namespace = entry.Value.TextValue()
			case "operation":
				switch entry.Value.TextValue() {
				case operationCreate, operationUpdate, operationDelete, operationRollback, phaseVerify:
				default:
					return options, errors.New("helm.render option operation must be create, update, delete, rollback, or verify")
				}
				options.operation = entry.Value.TextValue()
			case "kubeVersion":
				options.kubeVersion = entry.Value.TextValue()
			case "version":
				options.version = entry.Value.TextValue()
			case "now":
				now, err := time.Parse(time.RFC3339, entry.Value.TextValue())
				if err != nil {
					return options, fmt.Errorf("helm.render option now must be an RFC3339 timestamp: %w", err)
				}
				options.now = new(now.UTC())
			}
		case "apiVersions":
			if entry.Value.Kind() != List && entry.Value.Kind() != AdapterBundle {
				return options, errors.New("helm.render option apiVersions must be a List")
			}
			options.apiVersions = make([]string, len(entry.Value.ListItems()))
			for index, version := range entry.Value.ListItems() {
				if version.Kind() != String {
					return options, errors.New("helm.render option apiVersions must contain only Strings")
				}
				options.apiVersions[index] = version.TextValue()
			}
		case "lookupResources":
			if entry.Value.Kind() != List && entry.Value.Kind() != AdapterBundle {
				return options, errors.New("helm.render option lookupResources must be a List of resource Maps")
			}
			options.lookupResources = make([]map[string]any, len(entry.Value.ListItems()))
			artifacts := make([]Artifact, len(entry.Value.ListItems()))
			for index, resource := range entry.Value.ListItems() {
				if resource.Kind() != Map {
					return options, errors.New("helm.render option lookupResources must contain only Maps")
				}
				converted, err := helmValue(resource)
				if err != nil {
					return options, fmt.Errorf("convert Helm lookup resource: %w", err)
				}
				object, ok := converted.(map[string]any)
				if !ok {
					return options, errors.New("helm.render lookupResources entries must be Maps")
				}
				options.lookupResources[index] = object
				value, err := runtimeValueToValue(resource)
				if err != nil {
					return options, fmt.Errorf("convert Helm lookup resource identity: %w", err)
				}
				artifacts[index] = Artifact{Value: value}
			}
			descriptors, err := helmLookupResourceDescriptors(artifacts)
			if err != nil {
				return options, err
			}
			options.lookupResourceDescriptors = descriptors
			options.lookupResourcesSet = true
		default:
			return options, fmt.Errorf("helm.render has no option named %q", entry.Key)
		}
	}

	return options, nil
}

func helmLookupResourceDescriptors(artifacts []Artifact) ([]helmrender.LookupResourceDescriptor, error) {
	scopes, err := newKubernetesResourceScopeIndex(artifacts)
	if err != nil {
		return nil, fmt.Errorf("resolve Helm lookup resource scopes: %w", err)
	}
	if err := rejectDuplicateKubernetesResources(artifacts, scopes); err != nil {
		return nil, fmt.Errorf("helm.render lookupResources: %w", err)
	}
	descriptors := make(map[kubernetesResourceKey]helmrender.LookupResourceDescriptor, len(artifacts))
	for index, artifact := range artifacts {
		identity, isResource, err := validatedKubernetesResourceIdentityOf(artifact.Value)
		if err != nil {
			return nil, fmt.Errorf("helm.render lookupResources entry %d: invalid Kubernetes resource identity: %w", index+1, err)
		}
		if !isResource {
			return nil, fmt.Errorf("helm.render lookupResources entry %d must be a Kubernetes resource", index+1)
		}
		key := kubernetesResourceKey{Group: identity.group, Kind: identity.kind}
		descriptor, known := scopes[key]
		if !known {
			descriptor.Scope = kubernetesResourceUnknown
		}
		if descriptor.Scope == kubernetesResourceCluster && identity.rawNamespace != "" {
			return nil, fmt.Errorf("helm.render lookupResources entry %d is cluster-scoped and must not set metadata.namespace", index+1)
		}
		if descriptor.Scope == kubernetesResourceUnknown && identity.rawNamespace == "" {
			return nil, fmt.Errorf("helm.render lookupResources entry %d has unknown namespace scope and must set metadata.namespace", index+1)
		}
		publicScope := helmrender.LookupResourceScopeUnknown
		switch descriptor.Scope {
		case kubernetesResourceNamespaced:
			publicScope = helmrender.LookupResourceScopeNamespaced
		case kubernetesResourceCluster:
			publicScope = helmrender.LookupResourceScopeCluster
		case kubernetesResourceUnknown:
			// The namespace provided by the resource is used for unknown scopes.
		}
		descriptors[key] = helmrender.LookupResourceDescriptor{APIGroup: identity.group, Kind: identity.kind, Scope: publicScope}
	}

	result := make([]helmrender.LookupResourceDescriptor, 0, len(descriptors))
	for _, descriptor := range descriptors {
		result = append(result, descriptor)
	}

	return result, nil
}

func helmValue(value RuntimeValue) (any, error) {
	switch value.Kind() {
	case Null:
		return nil, nil
	case Bool:
		return value.BoolValue(), nil
	case Integer:
		if _, err := parseRuntimeInteger(value.TextValue()); err != nil {
			return nil, fmt.Errorf("integer %q exceeds the %d-digit limit", value.TextValue(), maxNumericCoefficientDigits)
		}
		integer, err := strconv.ParseInt(value.TextValue(), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("integer %q is outside Helm's supported range", value.TextValue())
		}

		return integer, nil
	case Decimal:
		parsed, err := parseRuntimeDecimal(value.TextValue())
		if err != nil {
			return nil, fmt.Errorf("invalid decimal %q", value.TextValue())
		}
		if err := validateRuntimeDecimal(parsed); err != nil {
			return nil, err
		}
		number, _ := parsed.Float64()
		if math.IsInf(number, 0) || math.IsNaN(number) {
			return nil, fmt.Errorf("decimal %q cannot be represented without precision loss as a Helm value", value.TextValue())
		}
		roundTrip, err := parseRuntimeDecimal(strconv.FormatFloat(number, 'g', -1, 64))
		if err != nil || roundTrip.Cmp(parsed) != 0 {
			return nil, fmt.Errorf("decimal %q cannot be represented without precision loss as a Helm value", value.TextValue())
		}

		return number, nil
	case String:
		return value.TextValue(), nil
	case List, AdapterBundle:
		result := make([]any, len(value.ListItems()))
		for index, item := range value.ListItems() {
			converted, err := helmValue(item)
			if err != nil {
				return nil, err
			}
			result[index] = converted
		}

		return result, nil
	case Map:
		result := make(map[string]any, len(value.Entries()))
		for _, entry := range value.Entries() {
			converted, err := helmValue(entry.Value)
			if err != nil {
				return nil, err
			}
			result[entry.Key] = converted
		}

		return result, nil
	default:
		return nil, fmt.Errorf("helm values cannot contain %s", kindName(value.Kind()))
	}
}
