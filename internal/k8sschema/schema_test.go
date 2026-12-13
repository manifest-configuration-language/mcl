package k8sschema

import "testing"

const (
	apiVersionField = "apiVersion"
	metadataField   = "metadata"
	objectName      = "sample"
	workloadKind    = "Workload"
)

func TestBuiltinOpenAPILimitsResourcesToSupportedKubernetesVersion(t *testing.T) {
	t.Parallel()

	if _, exists, err := BuiltinOpenAPI("admissionregistration.k8s.io/v1", "MutatingAdmissionPolicy"); err != nil {
		t.Fatalf("load current schema: %v", err)
	} else if !exists {
		t.Fatal("schema for admissionregistration.k8s.io/v1 MutatingAdmissionPolicy is not available")
	}
	if _, exists, err := BuiltinOpenAPI("extensions/v1beta1", "Ingress"); err != nil {
		t.Fatalf("load removed schema: %v", err)
	} else if exists {
		t.Fatal("removed extensions/v1beta1 Ingress schema is available")
	}
}

func TestBuiltinOpenAPISelectsTargetKubernetesVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		version    string
		apiVersion string
		kind       string
		want       bool
	}{
		{version: "v1.35.10", apiVersion: "v1", kind: "Service", want: true},
		{version: "v1.36.4", apiVersion: "scheduling.k8s.io/v1alpha2", kind: workloadKind, want: true},
		{version: "v1.36.4", apiVersion: "scheduling.k8s.io/v1beta1", kind: workloadKind, want: false},
		{version: "v1.37.1", apiVersion: "scheduling.k8s.io/v1alpha2", kind: workloadKind, want: false},
		{version: "v1.37.1", apiVersion: "scheduling.k8s.io/v1beta1", kind: workloadKind, want: true},
	}
	for _, test := range tests {
		t.Run(test.version+"/"+test.apiVersion, func(t *testing.T) {
			t.Parallel()
			_, exists, err := BuiltinOpenAPIForVersion(test.version, test.apiVersion, test.kind)
			if err != nil {
				t.Fatalf("load %s schema: %v", test.version, err)
			}
			if exists != test.want {
				t.Fatalf("schema availability = %t, want %t", exists, test.want)
			}
		})
	}
}

func TestNormalizeKubernetesVersion(t *testing.T) {
	t.Parallel()
	if got, err := NormalizeKubernetesVersion(""); err != nil || got != DefaultKubernetesVersion {
		t.Fatalf(`NormalizeKubernetesVersion("") = (%q, %v), want default %q`, got, err, DefaultKubernetesVersion)
	}
	if _, err := NormalizeKubernetesVersion("v1.35.0"); err == nil {
		t.Fatal("NormalizeKubernetesVersion accepted a version without an embedded schema")
	}
}

func TestHasBuiltinSchemaForVersionReturnsFalseForUnsupportedVersion(t *testing.T) {
	t.Parallel()
	if HasBuiltinSchemaForVersion("v1.35.0", "v1", "Pod") {
		t.Fatal("HasBuiltinSchemaForVersion returned true for a version without an embedded schema")
	}
}

func TestBuiltinOpenAPIPrefersCurrentDefinition(t *testing.T) {
	t.Parallel()

	resource, exists, err := BuiltinOpenAPI("v1", "Pod")
	if err != nil {
		t.Fatalf("load Pod schema: %v", err)
	}
	if !exists {
		t.Fatal("Pod schema is not available")
	}
	if field := resource.Lookup("spec", "os"); field == nil {
		t.Fatal("current Pod schema field spec.os is missing")
	}
}

func TestValidateBuiltinResolvesCurrentDefinitions(t *testing.T) {
	t.Parallel()

	value := map[string]any{
		apiVersionField: "v1",
		"kind":          "Pod",
		metadataField:   map[string]any{"name": objectName},
		"spec": map[string]any{
			"containers": []any{map[string]any{"name": "app", "image": "alpine"}},
		},
	}
	if errors := ValidateBuiltin("v1", "Pod", value); len(errors) > 0 {
		t.Fatalf("validate Pod against current definitions: %v", errors)
	}
}

func TestValidateBuiltinTreatsNullObjectFieldsAsOmitted(t *testing.T) {
	t.Parallel()

	configMap := map[string]any{
		apiVersionField: "v1",
		"kind":          "ConfigMap",
		metadataField:   map[string]any{"name": objectName, "annotations": nil},
	}
	if errors := ValidateBuiltin("v1", "ConfigMap", configMap); len(errors) > 0 {
		t.Fatalf("validate ConfigMap with a null optional field: %v", errors)
	}
	configMap["data"] = map[string]any{"key": nil}
	if errors := ValidateBuiltin("v1", "ConfigMap", configMap); len(errors) == 0 {
		t.Fatal("ConfigMap with a null additionalProperties value passed validation")
	}

	pod := map[string]any{
		apiVersionField: "v1",
		"kind":          "Pod",
		metadataField:   map[string]any{"name": objectName},
		"spec":          map[string]any{"containers": nil},
	}
	if errors := ValidateBuiltin("v1", "Pod", pod); len(errors) == 0 {
		t.Fatal("Pod with a null required field passed validation")
	}
}

func TestValidateBuiltinAllowsNullOptionalNestedProperties(t *testing.T) {
	t.Parallel()

	podSpec := map[string]any{
		"priorityClassName": nil,
		"initContainers":    nil,
		"containers": []any{
			map[string]any{"name": "app", "image": "alpine", "args": nil},
		},
	}
	pod := map[string]any{
		apiVersionField: "v1",
		"kind":          "Pod",
		metadataField:   map[string]any{"name": objectName},
		"spec":          podSpec,
	}
	if validationErrors := ValidateBuiltin("v1", "Pod", pod); len(validationErrors) > 0 {
		t.Fatalf("validate Pod with null optional properties: %v", validationErrors)
	}
	podSpec["containers"] = []any{nil}
	if validationErrors := ValidateBuiltin("v1", "Pod", pod); len(validationErrors) == 0 {
		t.Fatal("Pod with a null list item passed validation")
	}

	role := map[string]any{
		apiVersionField: "rbac.authorization.k8s.io/v1",
		"kind":          "Role",
		metadataField:   map[string]any{"name": objectName, "namespace": "default"},
		"rules":         nil,
	}
	if validationErrors := ValidateBuiltin("rbac.authorization.k8s.io/v1", "Role", role); len(validationErrors) > 0 {
		t.Fatalf("validate Role with null optional rules: %v", validationErrors)
	}
}
