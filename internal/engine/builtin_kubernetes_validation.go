package engine

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/k8sschema"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func validateBuiltinKubernetesResource(value RuntimeValue, lifecycle Lifecycle, customSchemas map[customResourceDefinitionKey]crdVersionSchema, kubernetesVersion string) error {
	value = runtimeMapContents(value)
	if value.Kind() != Map {
		return nil
	}
	_, hasAPIVersion := runtimeMapValue(value, "apiVersion")
	_, hasKind := runtimeMapValue(value, "kind")
	if !hasAPIVersion && !hasKind {
		return nil
	}
	converted, err := runtimeValueToValue(value)
	if err != nil {
		return fmt.Errorf("convert Kubernetes resource: %w", err)
	}
	identity, isResource, err := validatedKubernetesResourceIdentityOfWithGeneratedName(converted, lifecycleAllowsGeneratedName(lifecycle))
	if err != nil {
		return fmt.Errorf("invalid Kubernetes resource identity: %w", err)
	}
	if !isResource {
		return nil
	}
	apiVersion, _ := valueStringField(converted, "apiVersion")
	_, hasBuiltinSchema, err := k8sschema.BuiltinOpenAPIForVersion(kubernetesVersion, apiVersion, identity.kind)
	if err != nil {
		return fmt.Errorf("load Kubernetes resource schema for %s (%s): %w", identity.kind, apiVersion, err)
	}
	if !hasBuiltinSchema {
		group, version, hasGroup := strings.Cut(apiVersion, "/")
		if !hasGroup {
			version = group
			group = ""
		}
		if _, registered := customSchemas[customResourceDefinitionKey{group: group, version: version, kind: identity.kind}]; registered {
			return nil
		}

		return fmt.Errorf("no schema is registered for Kubernetes resource %s (%s)", identity.kind, apiVersion)
	}
	instance, err := runtimeValueAsKubernetesJSON(value)
	if err != nil {
		return fmt.Errorf("convert Kubernetes resource %s: %w", identity.kind, err)
	}
	validationErrors := k8sschema.ValidateBuiltinForVersion(kubernetesVersion, apiVersion, identity.kind, instance)
	if len(validationErrors) == 0 {
		return nil
	}

	return builtinKubernetesValidationDiagnostic(value, identity.kind, apiVersion, validationErrors)
}

const redactedValidationValue = "<redacted>"

func builtinKubernetesValidationDiagnostic(value RuntimeValue, kind, apiVersion string, validationErrors []error) error {
	messages := make([]string, 0, len(validationErrors))
	sanitizedErrors := make([]error, 0, len(validationErrors))
	var primary RuntimeValue
	primaryFound := false
	var related []SourceDiagnosticLocation
	anyRedacted := false
	for _, validationError := range validationErrors {
		var path []string
		if fieldError, ok := errors.AsType[*field.Error](validationError); ok {
			path = customResourceFieldPath(strings.TrimPrefix(fieldError.Field, "resource"))
		} else if schemaError, ok := errors.AsType[*jsonschema.ValidationError](validationError); ok {
			path = builtinJSONSchemaInstancePath(schemaError)
		} else if before, _, ok := strings.Cut(validationError.Error(), ": unknown field"); ok {
			path = customResourceFieldPath(strings.TrimPrefix(before, "resource"))
		}
		sanitized, redacted := sanitizeValidationError(value, kind, path, validationError)
		anyRedacted = anyRedacted || redacted
		sanitizedErrors = append(sanitizedErrors, sanitized)
		messages = append(messages, sanitized.Error())
		if len(path) == 0 {
			continue
		}
		current, locations := customResourceRuntimeFieldValueAtPath(value, path)
		related = appendSourceLocations(related, locations, "", SourceSpan{}, "")
		metadata := current.Metadata()
		if !primaryFound && metadata.SourcePath != "" && metadata.Span.End > metadata.Span.Start {
			primary = current
			primaryFound = true
		}
	}
	message := fmt.Sprintf("kubernetes resource %s (%s): %s", kind, apiVersion, strings.Join(messages, "; "))
	cause := errors.Join(sanitizedErrors...)
	if primaryFound {
		metadata := primary.Metadata()
		related = withoutSourceLocation(related, metadata.SourcePath, metadata.Span)

		return SourceDiagnosticError{Path: metadata.SourcePath, Code: "MCL-K8S", Message: message, Span: metadata.Span, Related: related, OmitSourceSnippet: metadata.OmitSourceSnippet || anyRedacted, Cause: cause}
	}

	return fmt.Errorf("%s: %w", message, cause)
}

func shouldRedactValidationPath(root RuntimeValue, resourceKind string, path []string) bool {
	if root.Metadata().OmitSourceSnippet {
		return true
	}
	if resourceKind == "Secret" && len(path) > 0 && (path[0] == "data" || path[0] == "stringData") {
		return true
	}
	current := runtimeNodeContents(root)
	if current.Metadata().OmitSourceSnippet {
		return true
	}
	for _, segment := range path {
		current = runtimeNodeContents(current)
		if current.Metadata().OmitSourceSnippet {
			return true
		}
		var next RuntimeValue
		var exists bool
		//nolint:exhaustive // 部分的なKind判定であり、その他の値は後続の共通処理で扱います。
		switch current.Kind() {
		case Map:
			next, exists = runtimeMapValue(current, segment)
		case List, AdapterBundle:
			index, err := strconv.Atoi(segment)
			if err == nil && index >= 0 && index < len(current.List) {
				next, exists = current.List[index], true
			}
		}
		if !exists {
			break
		}
		current = next
		if current.Metadata().OmitSourceSnippet {
			return true
		}
	}

	return false
}

func sanitizeValidationFieldError(err *field.Error) *field.Error {
	if err == nil {
		return nil
	}
	sanitized := *err
	if sanitized.BadValue != nil {
		sanitized.BadValue = redactedValidationValue
	}

	return &sanitized
}

func sanitizeValidationError(root RuntimeValue, resourceKind string, path []string, validationError error) (error, bool) {
	if fieldError, ok := errors.AsType[*field.Error](validationError); ok {
		if shouldRedactValidationPath(root, resourceKind, path) {
			return sanitizeValidationFieldError(fieldError), true
		}

		return validationError, false
	}
	if schemaError, ok := errors.AsType[*jsonschema.ValidationError](validationError); ok {
		return sanitizeJSONSchemaValidationError(root, resourceKind, schemaError)
	}

	return validationError, shouldRedactValidationPath(root, resourceKind, path)
}

func sanitizeJSONSchemaValidationError(root RuntimeValue, resourceKind string, validationError *jsonschema.ValidationError) (*jsonschema.ValidationError, bool) {
	if validationError == nil {
		return nil, false
	}
	cloned := *validationError
	redacted := false
	if len(validationError.Causes) > 0 {
		cloned.Causes = make([]*jsonschema.ValidationError, len(validationError.Causes))
		for index, cause := range validationError.Causes {
			sanitizedCause, childRedacted := sanitizeJSONSchemaValidationError(root, resourceKind, cause)
			cloned.Causes[index] = sanitizedCause
			redacted = redacted || childRedacted
		}
	}
	if shouldRedactValidationPath(root, resourceKind, validationError.InstanceLocation) {
		cloned.ErrorKind = sanitizeJSONSchemaErrorKind(validationError.ErrorKind)
		redacted = true
	}

	return &cloned, redacted
}

func sanitizeJSONSchemaErrorKind(errorKind jsonschema.ErrorKind) jsonschema.ErrorKind {
	switch typed := errorKind.(type) {
	case *kind.Format:
		copyKind := *typed
		copyKind.Got = redactedValidationValue
		copyKind.Err = errors.New("invalid format")

		return &copyKind
	case *kind.Pattern:
		copyKind := *typed
		copyKind.Got = redactedValidationValue

		return &copyKind
	case *kind.Enum:
		copyKind := *typed
		copyKind.Got = redactedValidationValue

		return &copyKind
	case *kind.Const:
		copyKind := *typed
		copyKind.Got = redactedValidationValue

		return &copyKind
	case *kind.ContentMediaType:
		copyKind := *typed
		copyKind.Got = nil
		copyKind.Err = errors.New("invalid media type")

		return &copyKind
	case *kind.Minimum, *kind.Maximum, *kind.ExclusiveMinimum, *kind.ExclusiveMaximum, *kind.MultipleOf:
		return &kind.Reference{Keyword: typed.KeywordPath()[0]}
	default:
		return errorKind
	}
}

func builtinJSONSchemaInstancePath(validationError *jsonschema.ValidationError) []string {
	path := validationError.InstanceLocation
	for _, cause := range validationError.Causes {
		if causePath := builtinJSONSchemaInstancePath(cause); len(causePath) > len(path) {
			path = causePath
		}
	}

	return path
}
