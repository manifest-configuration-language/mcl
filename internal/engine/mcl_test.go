package engine

import (
	"encoding/json/jsontext"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	testKubeVersion       = "1.36.0"
	helmAPIVersionsOption = "apiVersions"
)

func TestParseEvaluateAndRenderBundle(t *testing.T) {
	t.Parallel()
	source := `let app = "sample"
let labels =
  app: app
  "app.kubernetes.io/name": app
let deployment =
  apiVersion: "apps/v1"
  kind: "Deployment"
  metadata:
    name: app
    labels: labels
  spec:
    replicas: 2
    selector:
      matchLabels: labels
    template:
      metadata:
        labels: labels
      spec:
        containers:
          - name: "api"
            image: "example.test/api:v1"
emit deployment
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateAST(module)
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	repeatedOutput, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if string(repeatedOutput) != string(output) {
		t.Fatalf("repeated Render() changed successful output:\nfirst:\n%s\nsecond:\n%s", output, repeatedOutput)
	}
	for _, expected := range []string{`apiVersion: "apps/v1"`, `name: "sample"`, `replicas: 2`, `image: "example.test/api:v1"`} {
		if !strings.Contains(string(output), expected) {
			t.Errorf("rendered output does not contain %q:\n%s", expected, output)
		}
	}
}

func BenchmarkParseAST(b *testing.B) {
	for _, input := range benchmarkAnalysisSources() {
		b.Run(input.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := ParseAST(input.source); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkEvaluateAST(b *testing.B) {
	for _, input := range benchmarkAnalysisSources() {
		b.Run(input.name, func(b *testing.B) {
			module, err := ParseAST(input.source)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				if _, err := EvaluateAST(module); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func benchmarkAnalysisSources() []struct{ name, source string } {
	var deepMapBuilder strings.Builder
	deepMapBuilder.WriteString("let value =\n")
	for depth := range 4 {
		deepMapBuilder.WriteString(strings.Repeat(" ", (depth+1)*2) + "level:\n")
	}
	deepMapBuilder.WriteString(strings.Repeat(" ", 10) + "leaf: 1\n")
	deepMap := deepMapBuilder.String()

	return []struct{ name, source string }{
		{name: "large-integer", source: "let value = " + strings.Repeat("9", 1024) + "\n"},
		{name: "deep-map", source: deepMap},
	}
}

func TestHelmRenderBuildsManifestHookAndCRDBundle(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	chartPath := filepath.Join(root, "chart")
	files := map[string]string{
		"Chart.yaml":                      "apiVersion: v2\nname: sample\nversion: 1.0.0\n",
		"templates/hook.yaml":             "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\n  annotations:\n    helm.sh/hook: pre-install\n    helm.sh/hook-weight: \"-2\"\n    helm.sh/hook-delete-policy: hook-succeeded\n",
		"templates/attached-comment.yaml": "---\n{{- /* Helm trim markers can attach a comment to the document separator. */ -}}\n# attached comment\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: attached-comment\n",
		"templates/NOTES.txt":             `{{ lookup "v1" "Secret" "default" "credentials" }}`,
		"crds/sample.yaml":                "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: samples.example.test\nspec:\n  group: example.test\n  scope: Namespaced\n  names:\n    plural: samples\n    singular: sample\n    kind: Sample\n    listKind: SampleList\n  versions:\n    - name: v1\n      served: true\n      storage: true\n      schema:\n        openAPIV3Schema:\n          type: object\n",
	}
	for name, content := range files {
		path := filepath.Join(chartPath, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	module := &ModuleContext{Context: t.Context(), ProjectRoot: root}
	bundle, err := helmRender([]RuntimeValue{
		{Value: runtimeValueData{Kind: String, Text: "chart"}},
		{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{
			{Key: "kubeVersion", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: testKubeVersion}}},
			{Key: helmAPIVersionsOption, Value: RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{{Value: runtimeValueData{Kind: String, Text: "apps/v1"}}}}},
		}},
	}, &EvaluationState{SourcePath: filepath.Join(root, "main.mcl"), Module: module})
	if err != nil {
		t.Fatal(err)
	}
	if bundle.Kind() != AdapterBundle || len(bundle.List) != 3 {
		t.Fatalf("helm.render returned %#v; want an AdapterBundle with the hook, comment-prefixed resource, and CRD", bundle)
	}

	var hookFound, attachedCommentFound, crdFound bool
	for _, document := range bundle.List {
		kind := ""
		name := ""
		for _, entry := range document.Map {
			switch entry.Key {
			case "kind":
				kind = entry.Value.TextValue()
			case metadataFieldName:
				for _, metadataEntry := range entry.Value.Map {
					if metadataEntry.Key == "name" {
						name = metadataEntry.Value.TextValue()
					}
				}
			}
		}
		switch kind {
		case "ConfigMap":
			if name == "attached-comment" {
				attachedCommentFound = true
			} else {
				hookFound = true
				lifecycle := document.Metadata().lifecycleMetadata()
				if lifecycle == nil || len(lifecycle.Events) != 1 || lifecycle.Events[0] != phaseBeforeCreate || lifecycle.Priority != -2 || len(lifecycle.Cleanup) != 1 || lifecycle.Cleanup[0] != "on-success" {
					t.Errorf("Helm hook lifecycle = %#v; want before-create event, weight -2, and on-success cleanup", lifecycle)
				}
			}
		case "CustomResourceDefinition":
			crdFound = true
			lifecycle := document.Metadata().lifecycleMetadata()
			if lifecycle == nil || len(lifecycle.Events) != 1 || lifecycle.Events[0] != phaseBootstrap || !lifecycle.Wait {
				t.Errorf("Helm CRD lifecycle = %#v; want bootstrap event with wait enabled", lifecycle)
			}
		}
	}
	if !hookFound || !attachedCommentFound || !crdFound {
		t.Errorf("Helm bundle kinds: hook=%t, attached-comment=%t, CRD=%t; want all three", hookFound, attachedCommentFound, crdFound)
	}
}

func TestParseNestedListsWithDashOnlyItems(t *testing.T) {
	t.Parallel()

	source := "let values =\n  -\n    - 1\n  -\n    - 2\nlet mapped =\n  nested:\n    -\n      - 3\nlet choice =\n  if true:\n    -\n      - 4\n  else:\n    -\n      - 5\n"
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	assertListOfInteger := func(expression Expr, want string) {
		t.Helper()
		list, isList := expression.(*ListExpr)
		if !isList || len(list.Items) != 1 {
			t.Fatalf("list expression = %#v, want a list containing %s", expression, want)
		}
		integer, isInteger := list.Items[0].(*IntegerExpr)
		if !isInteger || integer.Value != want {
			t.Fatalf("list expression = %#v, want a list containing %s", expression, want)
		}
		listSpan, itemSpan := list.ExprSpan(), integer.ExprSpan()
		if listSpan.Start < 0 || listSpan.End > len(source) || listSpan.Start >= listSpan.End || itemSpan.Start < listSpan.Start || itemSpan.End > listSpan.End || source[itemSpan.Start:itemSpan.End] != want {
			t.Fatalf("list and item spans are invalid for %s: list=%#v item=%#v", want, listSpan, itemSpan)
		}
	}
	declaration := func(index int) *LetDeclaration {
		t.Helper()
		value, ok := module.Nodes[index].(*LetDeclaration)
		if !ok || value.Expression == nil {
			t.Fatalf("node %d is not a let declaration with an expression", index)
		}

		return value
	}

	values, isList := declaration(0).Expression.(*ListExpr)
	if !isList || len(values.Items) != 2 {
		t.Fatalf("values expression = %#v, want a List with two nested Lists", values)
	}
	assertListOfInteger(values.Items[0], "1")
	assertListOfInteger(values.Items[1], "2")

	mapped, isMap := declaration(1).Expression.(*MapExpr)
	if !isMap || len(mapped.Entries) != 1 {
		t.Fatalf("mapped expression = %#v, want a Map with one entry", mapped)
	}
	assertNested := func(expression Expr, want string) {
		t.Helper()
		outer, isList := expression.(*ListExpr)
		if !isList || len(outer.Items) != 1 {
			t.Fatalf("nested expression = %#v, want an outer List", expression)
		}
		assertListOfInteger(outer.Items[0], want)
	}
	assertNested(mapped.Entries[0].Value, "3")

	choice, isConditional := declaration(2).Expression.(*ConditionalExpr)
	if !isConditional || choice.Then == nil || choice.Else == nil {
		t.Fatalf("choice expression = %#v, want a conditional with two branches", choice)
	}
	assertNested(choice.Then, "4")
	assertNested(choice.Else, "5")

	formatterSource := "let values =\n  -\n    - 1\n  -\n    - 2\nlet mapped =\n  nested:\n    -\n      - 3\n"
	formatted, err := FormatSource(formatterSource)
	if err != nil {
		t.Fatal(err)
	}
	formattedModule, err := ParseAST(formatted)
	if err != nil {
		t.Fatalf("formatted source did not parse: %v", err)
	}
	formattedValues, ok := formattedModule.Nodes[0].(*LetDeclaration)
	if !ok || formattedValues.Expression == nil {
		t.Fatalf("formatted values expression = %#v, want two nested List items", formattedValues)
	}
	formattedList, isList := formattedValues.Expression.(*ListExpr)
	if !isList || len(formattedList.Items) != 2 {
		t.Fatalf("formatted values expression = %#v, want two nested List items", formattedValues)
	}
	for index, want := range []string{"1", "2"} {
		item, isList := formattedList.Items[index].(*ListExpr)
		if !isList || len(item.Items) != 1 {
			t.Fatalf("formatted nested item = %#v, want a List containing %s", formattedList.Items[index], want)
		}
		integer, isInteger := item.Items[0].(*IntegerExpr)
		if !isInteger || integer.Value != want {
			t.Fatalf("formatted nested item = %#v, want a List containing %s", item, want)
		}
	}
}

func TestParseRejectsAmbiguousOrInvalidMaps(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"let value =\n  name: \"one\"\n  name: \"two\"\n",
		"let value =\n\tname: \"tab\"\n",
		"let value =\n  name: \"one\"\n    extra: \"bad indentation\"\n",
	} {
		if _, err := ParseAST(source); err == nil {
			t.Errorf("ParseAST(%q) succeeded; want an error", source)
		}
	}
	module, err := ParseAST("let value =\n  name: unquoted\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EvaluateAST(module); err == nil {
		t.Fatal("undefined unquoted value succeeded; want an error")
	}
}

func TestEvaluateRejectsMissingReferencesAndFields(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"let value = missing\nemit value\n",
		"let value =\n  name: \"sample\"\nemit value.missing\n",
	} {
		module, err := ParseAST(source)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := EvaluateAST(module); err == nil {
			t.Errorf("EvaluateAST(%q) succeeded; want an error", source)
		}
	}
}

func TestEvaluateReportsSelfAndMutualDefinitionCycles(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		"let value = value\nemit value\n",
		"let first = second\nlet second = first\nemit first\n",
	} {
		module, err := ParseAST(source)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := EvaluateAST(module); err == nil || !strings.Contains(err.Error(), "cyclic definitions") {
			t.Errorf("EvaluateAST() error = %v, want a cycle diagnostic", err)
		}
	}
}

func TestFormatSourceNormalizesIndentationAndPreservesComments(t *testing.T) {
	t.Parallel()
	source := "# resource\nlet value =\n    key: \"value\"   # inline\nemit value\n"
	formatted, err := FormatSource(source)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(formatted, "# resource") || !strings.Contains(formatted, "# inline") {
		t.Fatalf("formatter removed comments:\n%s", formatted)
	}
	if !strings.Contains(formatted, "  key: \"value\" # inline") {
		t.Fatalf("formatter did not normalize indentation:\n%s", formatted)
	}
	if _, err := ParseAST(formatted); err != nil {
		t.Fatalf("formatted source is invalid: %v", err)
	}

	nestedSource := "let value =\n    outer:\n# nested\n        key: \"value\"\nemit value\n"
	nestedFormatted, err := FormatSource(nestedSource)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(nestedFormatted, "    # nested\n    key: \"value\"") {
		t.Fatalf("formatter did not keep nested trivia with its block:\n%s", nestedFormatted)
	}

	callSource := "let value = length(\n# argument\n  \"sample\",\n)\nemit value\n"
	callFormatted, err := FormatSource(callSource)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(callFormatted, "length(\n  # argument\n  \"sample\"") {
		t.Fatalf("formatter did not keep call trivia with its declaration:\n%s", callFormatted)
	}
}

func TestNumberSyntaxRejectsLeadingZeroes(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"let value = 0123\n", "let value = 01.5\n", "let value = +1\n"} {
		if _, err := ParseAST(source); err == nil {
			t.Errorf("ParseAST(%q) succeeded; want an error", source)
		}
	}
	if _, err := ParseAST("let value = 123456789012345678901234567890\n"); err != nil {
		t.Fatalf("large exact integer was rejected: %v", err)
	}
}

func TestLintTracksValuesReachableFromEmittedBundle(t *testing.T) {
	t.Parallel()
	source := "let used = \"value\"\nlet transitivelyUsed = used\nlet unused = \"unused\"\nemit transitivelyUsed\n"
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := LintAST(module)
	if len(diagnostics) != 1 || diagnostics[0].Line != 3 {
		t.Fatalf("LintAST() = %#v, want only the unreachable definition at line 3", diagnostics)
	}
	actions := diagnostics[0].Actions
	if len(actions) != 1 || actions[0].Kind != "removeUnreachableDefinition" || len(actions[0].Edits) != 1 {
		t.Fatalf("LintAST() actions = %#v, want one remove-definition action", actions)
	}
	edit := actions[0].Edits[0]
	if got := source[edit.Span.Start:edit.Span.End]; got != `let unused = "unused"` || edit.NewText != "" {
		t.Fatalf("remove-definition edit = %#v (%q), want an empty replacement for the declaration", edit, got)
	}
}

func TestLintReportsUndefinedNamesAndRespectsFunctionScopes(t *testing.T) {
	t.Parallel()
	module, err := ParseAST("import \"std:list\" as lists\nlet values = [1, 2]\nlet mapped = lists.map(values, fn(value) => value)\nlet missing = manifest.load(\"./values.yaml\")\nemit mapped\nemit missing\n")
	if err != nil {
		t.Fatal(err)
	}
	diagnostics := LintAST(module)
	if len(diagnostics) != 1 || diagnostics[0].Code != "MCL-UNDEFINED" || diagnostics[0].Message != `undefined name "manifest"` {
		t.Fatalf("LintAST() = %#v, want only the missing manifest import diagnostic", diagnostics)
	}
}

func TestMappedFunctionCanReadFieldsFromTypedMapParameters(t *testing.T) {
	t.Parallel()
	source := "import \"std:list\" as lists\n" +
		"let inputs: List<Map<String, String>> =\n" +
		"  - name: \"first\"\n" +
		"  - name: \"second\"\n" +
		"fn resource(input: Map<String, String>) -> Map<String, Any>:\n  node:\n" +
		"    apiVersion: \"v1\"\n" +
		"    kind: \"ConfigMap\"\n" +
		"    metadata:\n" +
		"      name: input.name\n" +
		"let resources = lists.map(inputs, resource)\n" +
		"emit each resources\n"
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err != nil {
		t.Fatalf("Evaluate() error = %v, want mapped resource generation to succeed", err)
	}
}

func TestBuiltinKubernetesSchemaDiagnosticPointsToInvalidField(t *testing.T) {
	t.Parallel()
	source := "let pod = node:\n" +
		"  apiVersion: \"v1\"\n" +
		"  kind: \"Pod\"\n" +
		"  metadata:\n" +
		"    name: \"sample\"\n" +
		"  spec:\n" +
		"    containers:\n" +
		"      - name: \"app\"\n" +
		"        image: \"nginx\"\n" +
		"        ports:\n" +
		"          - containerPort: \"8080\"\n" +
		"emit pod\n"
	path := filepath.Join(t.TempDir(), "main.mcl")
	_, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: path, Source: new(source)}})
	if err == nil {
		t.Fatal("Evaluate() succeeded, want a built-in Kubernetes schema error")
	}
	diagnostic, ok := errors.AsType[SourceDiagnosticError](err)
	if !ok {
		t.Fatalf("Evaluate() error = %T %v, want a source diagnostic", err, err)
	}
	if diagnostic.Code != "MCL-K8S" || diagnostic.Path != path || source[diagnostic.Span.Start:diagnostic.Span.End] != "\"8080\"" {
		t.Fatalf("diagnostic = %#v, source span = %q; want MCL-K8S at the invalid containerPort", diagnostic, source[diagnostic.Span.Start:diagnostic.Span.End])
	}
}

func TestRenderSeparatesEmittedDocumentsOnce(t *testing.T) {
	t.Parallel()
	module, err := ParseAST("let first = \"one\"\nlet second = \"two\"\nemit first\nemit second\n")
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateAST(module)
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(output), "---") != 1 {
		t.Fatalf("rendered output contains an unexpected document separator:\n%s", output)
	}
}

func TestWithMergesMapsAndReplacesLists(t *testing.T) {
	t.Parallel()
	source := `let defaults =
  securityContext:
    allowPrivilegeEscalation: false
    capabilities:
      drop:
        - "ALL"
  ports:
    - 8080
let container = defaults with:
  name: "api"
  securityContext:
    capabilities:
      add:
        - "NET_BIND_SERVICE"
  ports:
    - 9090
emit defaults
emit container
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateAST(module)
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`allowPrivilegeEscalation: false`, `drop:`, `- "ALL"`, `add:`, `- "NET_BIND_SERVICE"`, `- 9090`, `name: "api"`} {
		if !strings.Contains(string(output), expected) {
			t.Errorf("rendered output does not contain %q:\n%s", expected, output)
		}
	}
	if strings.Count(string(output), "- 8080") != 1 || strings.Count(string(output), "- 9090") != 1 {
		t.Errorf("with changed the base list or failed to replace it in the merged value:\n%s", output)
	}
	if strings.Count(string(output), "add:") != 1 || strings.Count(string(output), `name: "api"`) != 1 {
		t.Errorf("with changed the base map while building the merged value:\n%s", output)
	}
}

func TestWithExpressionInConditionalBranch(t *testing.T) {
	t.Parallel()
	source := `let defaults: Map<String, Any> =
  metrics:
    enabled: true
let values: Map<String, Any> =
  if true:
    defaults with:
      metrics:
        serviceMonitor:
          enabled: true
  else:
    defaults
emit values
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want a map overlay in an if branch to evaluate", err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatalf("Render() error = %v, want a conditional map overlay to render", err)
	}
	for _, expected := range []string{"metrics:", "enabled: true", "serviceMonitor:"} {
		if !strings.Contains(string(output), expected) {
			t.Errorf("rendered output does not contain %q:\n%s", expected, output)
		}
	}
}

func TestCloneAssignsDistinctNodeIdentity(t *testing.T) {
	t.Parallel()
	source := `let original = node:
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: "sample"
let cloned = clone(original)
emit original
emit cloned
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle
	if len(bundle.Artifacts) != 2 {
		t.Fatalf("Evaluate() emitted %d artifacts; want original and clone", len(bundle.Artifacts))
	}
	originalIdentity := bundle.Artifacts[0].Value.NodeID
	clonedIdentity := bundle.Artifacts[1].Value.NodeID
	if originalIdentity == nil || clonedIdentity == nil {
		t.Fatalf("Node identities = (%p, %p); want both identities", originalIdentity, clonedIdentity)
	}
	if originalIdentity == clonedIdentity {
		t.Fatal("clone(original) retained the original Node identity")
	}
}

func TestWithRejectsMismatchedValueTypes(t *testing.T) {
	t.Parallel()
	module, err := ParseAST("let base =\n  value: {}\nlet merged = base with:\n  value: \"replacement\"\nemit merged\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EvaluateAST(module); err == nil {
		t.Fatal("with replaced a map with a string; want an error")
	}
}

func TestWithoutRemovesFieldPathsWithoutChangingTheBase(t *testing.T) {
	t.Parallel()
	source := `let base =
  securityContext:
    allowPrivilegeEscalation: false
    capabilities:
      drop:
        - "ALL"
  name: "api"
let modified = base without:
  - .securityContext.capabilities.drop
emit base
emit modified
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateAST(module)
	if err != nil {
		t.Fatal(err)
	}
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(output), "drop:") != 1 {
		t.Fatalf("without changed the original value or retained the removed path:\n%s", output)
	}
}

func TestWithoutRejectsMissingFieldPaths(t *testing.T) {
	t.Parallel()
	module, err := ParseAST("let base =\n  name: \"api\"\nlet modified = base without:\n  - .missing\nemit modified\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EvaluateAST(module); err == nil {
		t.Fatal("without removed a missing path; want an error")
	}
}

func TestEvaluateFileImportsOnlyExplicitExports(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	modules := filepath.Join(root, "modules")
	if err := os.MkdirAll(modules, 0o755); err != nil {
		t.Fatal(err)
	}
	module := "let privateValue = \"hidden\"\nexport let defaults =\n  securityContext:\n    allowPrivilegeEscalation: false\n"
	if err := os.WriteFile(filepath.Join(modules, "defaults.mcl"), []byte(module), 0o600); err != nil {
		t.Fatal(err)
	}
	source := "import \"./modules/defaults.mcl\" as shared\nlet container = shared.defaults with:\n  name: \"api\"\nemit container\n"
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), `name: "api"`) || !strings.Contains(string(output), "allowPrivilegeEscalation: false") {
		t.Fatalf("imported exports were not available:\n%s", output)
	}

	privateSource := "import \"./modules/defaults.mcl\" as shared\nemit shared.privateValue\n"
	parsedModule, err := ParseAST(privateSource)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "private.mcl"), Source: new(privateSource)}}); err == nil {
		t.Fatal("private module value was accessible; want an error")
	}
	if _, err := EvaluateAST(parsedModule); err == nil {
		t.Fatal("Evaluate unexpectedly accepted an import without a module path")
	}
}

func TestEvaluateFileTextImportPreservesContent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	configs := filepath.Join(root, "_configs")
	if err := os.MkdirAll(configs, 0o755); err != nil {
		t.Fatal(err)
	}
	want := "first line\r\nsecond line\n"
	if err := os.WriteFile(filepath.Join(configs, "settings.yaml"), []byte(want), 0o600); err != nil {
		t.Fatal(err)
	}
	source := "import text \"./_configs/settings.yaml\" as settings\nemit settings\n"
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle
	if len(bundle.Artifacts) != 1 {
		t.Fatalf("Evaluate() returned %d artifacts, want one", len(bundle.Artifacts))
	}
	got := bundle.Artifacts[0].Value
	if got.Kind != String {
		t.Fatalf("import text artifact kind = %s, want String", kindName(got.Kind))
	}
	if got.Text != want {
		t.Fatalf("imported text = %q, want %q", got.Text, want)
	}
}

func TestEvaluateFileRejectsImportCyclesAndPathEscapes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.mcl"), []byte("import \"./b.mcl\" as b\nexport let value = \"a\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.mcl"), []byte("import \"./a.mcl\" as a\nexport let value = \"b\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "a.mcl")}}); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("Evaluate() error = %v, want an import cycle diagnostic", err)
	}
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl"), Source: new("import \"../outside.mcl\" as outside\n")}}); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("Evaluate() error = %v, want a path escape diagnostic", err)
	}
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl"), Source: new("import text \"../outside.txt\" as outside\n")}}); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("Evaluate() error = %v, want a text import path escape diagnostic", err)
	}
}

func TestImportedModuleSkipsEmitAndValidate(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	library := `export let value = "shared"
rule valid(v: String):
  require v == "valid"
emit "hidden output"
validate value "invalid" using valid
`
	if err := os.WriteFile(filepath.Join(root, "library.mcl"), []byte(library), 0o600); err != nil {
		t.Fatal(err)
	}
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "consumer.mcl"), Source: new("import \"./library.mcl\" as library\nemit library.value\n")}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v", err)
	}
	if len(evaluated.Bundle.Artifacts) != 1 || evaluated.Bundle.Artifacts[0].Value.Text != "shared" {
		t.Fatalf("artifacts = %#v, want single artifact \"shared\"", evaluated.Bundle.Artifacts)
	}
}

func TestDirectoryEvaluationSharesImportsParamsAndNodeRefs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	files := map[string]string{
		"params.mcl": `export param cluster: String
export fn label(name: String) -> String:
  cluster + "-" + name
`,
		"service.mcl": `import "./params.mcl" as params
export let serviceName = params.label("web")
export let svc = node:
  apiVersion: "v1"
  kind: "Service"
  metadata:
    name: serviceName
  spec:
    ports:
      - port: 80
emit svc
`,
		"deployment.mcl": `import "./service.mcl" as service
emit resource "apps/v1/Deployment":
  metadata:
    name: ref(service.svc).metadata.name
  spec:
    selector:
      matchLabels:
        app: service.serviceName
    template:
      metadata:
        labels:
          app: service.serviceName
      spec:
        containers:
          - name: "web"
            image: "nginx:1.27"
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{
		Input:      FileInput{Path: root},
		Parameters: map[string]jsontext.Value{"cluster": jsontext.Value(`"prod"`)},
	})
	if err != nil {
		t.Fatalf("Evaluate(dir) error = %v", err)
	}
	if len(evaluated.Bundle.Artifacts) != 2 {
		t.Fatalf("artifact count = %d, want 2 (deployment + service, params emits nothing)", len(evaluated.Bundle.Artifacts))
	}
	rendered, err := Render(evaluated.Bundle)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	for _, want := range []string{`kind: "Deployment"`, `kind: "Service"`, `name: "prod-web"`, `app: "prod-web"`} {
		if !strings.Contains(string(rendered), want) {
			t.Fatalf("rendered YAML missing %q:\n%s", want, rendered)
		}
	}
	if _, err := Evaluate(t.Context(), EvaluationRequest{
		Input:      FileInput{Path: root},
		Parameters: map[string]jsontext.Value{"cluster": jsontext.Value(`"prod"`), "extra": jsontext.Value(`1`)},
	}); err == nil || !strings.Contains(err.Error(), "unknown parameter") {
		t.Fatalf("Evaluate(dir) with unknown parameter error = %v, want unknown parameter", err)
	}
}

func TestEmitEachExpandsListsAndKubernetesValidationRejectsListArtifacts(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	listSource := "let values =\n  - \"one\"\n  - \"two\"\nemit each values\n"
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "each.mcl"), Source: new(listSource)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle
	if len(bundle.Artifacts) != 2 {
		t.Fatalf("Evaluate() artifacts = %d, want 2", len(bundle.Artifacts))
	}
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(output), "---") != 1 {
		t.Fatalf("Render() emitted %d YAML documents, want 2:\n%s", strings.Count(string(output), "---")+1, output)
	}

	ordinaryListResult, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "list.mcl"), Source: new("let values =\n  - \"one\"\n  - \"two\"\nemit values\n")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateBundleOutput(ordinaryListResult.Bundle); err == nil || !strings.Contains(err.Error(), "emit each") {
		t.Fatalf("ValidateBundleOutput() error = %v, want emit each guidance", err)
	}
}

func TestRuleComparisonResolvesDeferredReferencesBeforeApplyingOperator(t *testing.T) {
	t.Parallel()
	source := `let config = node:
  metadata:
    name: "api"
rule matches(value: String):
  require value == ref(config).metadata.name
emit config
validate value "api" using matches
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err != nil {
		t.Fatalf("Evaluate() error = %v, want deferred reference comparison to pass", err)
	}
}

func TestRuleFailedComparisonReportsNonLiteralActualValue(t *testing.T) {
	t.Parallel()
	for _, source := range []string{
		`rule matches(value: String):
  require value == "expected"
emit "entry"
validate value "actual" using matches
`,
		`rule matches(value: String):
  require "expected" == value
emit "entry"
validate value "actual" using matches
`,
	} {
		module, err := ParseAST(source)
		if err != nil {
			t.Fatal(err)
		}
		bundle, state, err := evaluateASTRuntime(module)
		if err != nil {
			t.Fatal(err)
		}
		if len(bundle.PendingValidations) != 1 {
			t.Fatalf("pending validations = %d, want 1", len(bundle.PendingValidations))
		}
		validation := bundle.PendingValidations[0]
		value := RuntimeValue{Value: runtimeValueData{Kind: String, Text: "actual"}}
		state.ActiveRules = make(map[*runtimeRuleIdentity]bool)
		failures, err := invokeRuntimeRule(validation.Rule, value, state, func(*RuntimeValue) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		if len(failures) != 1 || failures[0].Actual != `"actual"` {
			t.Fatalf("rule failures = %#v, want one failure with actual value %q", failures, `"actual"`)
		}
		if failures[0].Expression != validation.Rule.Requirements[0].Source ||
			failures[0].Line != validation.Rule.Requirements[0].Line ||
			failures[0].Span != validation.Rule.Requirements[0].Span {
			t.Fatalf("rule failure provenance = %#v, want requirement source, line, and span", failures[0])
		}
	}
}

func TestDeferredReferencesResolveBeforeExpressionOperators(t *testing.T) {
	t.Parallel()
	source := `import "std:list" as lists
let config = node:
  enabled: true
  count: 2
  optional: null
  items:
    - "a"
    - "b"
let values =
  - 1
  - 2
  - 3
let increment = fn(value) => value + 1
let arithmetic = ref(config).count + 1
let comparison = ref(config).count == 2
let conjunction = ref(config).enabled and true
let fallback = ref(config).optional ?? "fallback"
let selected =
  if ref(config).enabled:
    "enabled"
  else:
    "disabled"
let mapped = lists.map(values, fn(value) => value + ref(config).count)
let mappedNamed = lists.map(values, increment)
let mappedValue = mappedNamed[0] + 1
let filtered = lists.filter(values, fn(value) => value == ref(config).count)
let single = lists.exactlyOne(values, fn(value) => value == ref(config).count)
let itemCount = len(ref(config).items)
let called = increment(ref(config).count)
emit config
emit arithmetic
emit comparison
emit conjunction
emit fallback
emit selected
emit len(mapped)
emit mappedValue
emit len(filtered)
emit single
emit itemCount
emit called
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want deferred expressions to resolve: %v", err, err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"3", "true", `"fallback"`, `"enabled"`, "1", "2"} {
		if !strings.Contains(string(output), expected) {
			t.Errorf("rendered output does not contain %q:\n%s", expected, output)
		}
	}
}

func TestDeferredReferencesPropagateThroughCompositeExpressions(t *testing.T) {
	t.Parallel()
	source := `let config = node:
  enabled: true
  values:
    - "first"
    - "second"
  details:
    keep: "kept"
    remove: "removed"
let negated = not ref(config).enabled
let indexed = ref(config).values[1]
let copied =
  for item in ref(config).values:
    item
let merged = ref(config).details with:
  added: "added"
let removed = ref(config).details without:
  - .remove
emit config
emit negated
emit indexed
emit len(copied)
emit merged
emit removed
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want deferred references in composite expressions to resolve", err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{falseLiteral, `"second"`, "2", `added: "added"`, `keep: "kept"`} {
		if !strings.Contains(string(output), expected) {
			t.Errorf("rendered output does not contain %q:\n%s", expected, output)
		}
	}
	if got := strings.Count(string(output), `remove: "removed"`); got != 2 {
		t.Errorf("without removed field count = %d, want it only in config and merged outputs:\n%s", got, output)
	}
}

func TestDynamicMapKeyResolvesAgainstCapturedScope(t *testing.T) {
	t.Parallel()
	source := `let target = node:
  metadata:
    name: "chosen"
let labels =
  [ref(target).metadata.name]: "value"
emit target
emit labels
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want deferred key to resolve: %v", err, err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), `chosen: "value"`) {
		t.Fatalf("rendered output does not contain the resolved dynamic key:\n%s", output)
	}
	duplicateSource := `let target = node:
  metadata:
    name: "chosen"
let labels =
  [ref(target).metadata.name]: "value"
  chosen: "other"
emit target
emit labels
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(duplicateSource)}}); err == nil || !strings.Contains(err.Error(), "duplicate key") {
		t.Fatalf("Evaluate() error = %v, want duplicate key diagnostic", err)
	}
}

func TestDeferredExpressionsCaptureLexicalRuntimeFrames(t *testing.T) {
	t.Parallel()
	source := `let config = node:
  enabled: true
  items:
    - "x"
  label: "v"
  key: "picked"
fn expand(prefix: String) -> List<String>:
  for item in ref(config).items:
    prefix + item
let deferredFor = expand("p")
fn chooseNested(condition: Bool, value: String) -> String:
  if condition:
    value
  else:
    "wrong"
fn expandWithNestedDeferredExpressions(prefix: String) -> List<String>:
  for item in ref(config).items:
    chooseNested(ref(config).enabled, ref(config).label + prefix + item)
let deferredForWithNestedExpressions = expandWithNestedDeferredExpressions("p")
fn choose(prefix: String) -> String:
  if ref(config).enabled:
    prefix
  else:
    "wrong"
let deferredConditional = choose("c")
fn enabled(prefix: String) -> Bool:
  ref(config).enabled and prefix == "b"
let deferredBinary = enabled("b")
fn keyed(prefix: String) -> Map<String, String>:
  [ref(config).key]: prefix
let deferredKey = keyed("k")
emit config
emit deferredFor[0]
emit deferredForWithNestedExpressions[0]
emit deferredConditional
emit deferredBinary
emit deferredKey
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want deferred lexical scopes to resolve: %v", err, err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	for _, expected := range []string{"px", "vpx", `"c"`, "true", `picked: "k"`} {
		if !strings.Contains(string(output), expected) {
			t.Errorf("rendered output does not contain %q:\n%s", expected, output)
		}
	}
}

func TestForFrameIsCapturedByLambdas(t *testing.T) {
	t.Parallel()
	base := map[string]RuntimeValue{"outer": runtimeFrameTestValue("outer-value")}
	rootFrame := newRuntimeRootFrame(base)
	state := &EvaluationState{
		EvaluationSession: &EvaluationSession{Budget: &functionBudget{}, Allocations: &runtimeAllocationBudget{}},
		Environment:       base,
		Types:             make(map[string]ResolvedType),
		Stack:             make(map[string]bool),
	}
	for _, item := range []string{"first", "second"} {
		context := typedEvaluationContext{
			runtimeEnv: base, frame: rootFrame.childBinding("item", runtimeFrameTestValue(item)),
			budget: state.Budget, allocations: state.Allocations,
		}
		unit := &typedUnit{}
		itemID := unit.addNode(typedNode{kind: typedExpressionReference, text: "item"})
		lambdaID := unit.addNode(typedNode{
			kind: typedExpressionLambda, operand: childRef(itemID),
			lambdaTyping: &LambdaTyping{},
		})
		lambda, err := unit.evaluate(lambdaID, context)
		if err != nil {
			t.Fatal(err)
		}
		result, err := callRuntimeLambda(lambda, nil, nil, state)
		if err != nil {
			t.Fatal(err)
		}
		if got := result.TextValue(); got != item {
			t.Errorf("Lambda captured %q, want %q", got, item)
		}
	}
}

func TestKnownKubernetesKindWithUnknownVersionRequiresSchema(t *testing.T) {
	t.Parallel()
	source := `let resource =
  apiVersion: "apps/v99"
  kind: "Deployment"
  metadata:
    name: "sample"
emit resource
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err == nil || !strings.Contains(err.Error(), "no schema is registered") {
		t.Fatalf("Evaluate() error = %v, want unsupported GVK schema diagnostic", err)
	}
}

func TestUnknownKubernetesResourceWithoutSchemaFailsValidation(t *testing.T) {
	t.Parallel()
	source := `let resource =
  apiVersion: "example.test/v1"
  kind: "Widget"
  metadata:
    name: "sample"
emit resource
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err == nil || !strings.Contains(err.Error(), "no schema is registered") {
		t.Fatalf("Evaluate() error = %v, want unknown GVK schema diagnostic", err)
	}
}

func TestCustomResourceWithInBundleSchemaPassesValidation(t *testing.T) {
	t.Parallel()
	source := `let crd =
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
            type: "object"
            properties:
              apiVersion:
                type: "string"
              kind:
                type: "string"
              metadata:
                type: "object"
              spec:
                type: "object"
                properties:
                  size:
                    type: "integer"
let resource =
  apiVersion: "example.test/v1"
  kind: "Widget"
  metadata:
    name: "sample"
  spec:
    size: 2
emit crd
emit resource
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err != nil {
		t.Fatalf("Evaluate() error = %v, want the in-bundle CRD schema to validate its resource", err)
	}
}

func TestListTransformationsReturnOrdinaryListsForAdapterBundles(t *testing.T) {
	t.Parallel()
	bundle := RuntimeValue{
		Value: runtimeValueData{Kind: AdapterBundle},
		List:  []RuntimeValue{{Value: runtimeValueData{Kind: String, Text: "one"}}},
	}
	lambdaUnit := &typedUnit{}
	paramID := lambdaUnit.addNode(typedNode{kind: typedExpressionReference, text: paramValue})
	lambda := RuntimeValue{
		Value:  runtimeValueData{Kind: Lambda},
		Lambda: &typedLambda{Parameters: []string{paramValue}, Scope: map[string]RuntimeValue{}, Body: typedExpressionRef{Unit: lambdaUnit, ID: paramID}},
	}
	state := &EvaluationState{EvaluationSession: &EvaluationSession{Budget: &functionBudget{}, Allocations: &runtimeAllocationBudget{}}}
	mapped, err := callRuntimeStandard(fnMap, []RuntimeValue{bundle, lambda}, nil, state)
	if err != nil {
		t.Fatal(err)
	}
	if mapped.Kind() != List {
		t.Fatalf("map(AdapterBundle, fn) Kind() = %s, want List", kindName(mapped.Kind()))
	}
	forUnit := &typedUnit{}
	itemsID := forUnit.addNode(typedNode{kind: typedExpressionReference, text: "items"})
	bodyID := forUnit.addNode(typedNode{kind: typedExpressionReference, text: paramValue})
	forID := forUnit.addNode(typedNode{
		kind:       typedExpressionFor,
		loopName:   paramValue,
		left:       childRef(itemsID),
		thenBranch: childRef(bodyID),
	})
	state.Environment = map[string]RuntimeValue{"items": bundle}
	iterated, err := evaluateRuntimeExpression(typedExpressionRef{Unit: forUnit, ID: forID}, state)
	if err != nil {
		t.Fatal(err)
	}
	if iterated.Kind() != List {
		t.Fatalf("for over AdapterBundle Kind() = %s, want List", kindName(iterated.Kind()))
	}
	concatenated, err := callRuntimeStandard(fnConcat, []RuntimeValue{bundle, {Value: runtimeValueData{Kind: List}}}, nil, state)
	if err != nil {
		t.Fatal(err)
	}
	if concatenated.Kind() != List {
		t.Fatalf("concat(AdapterBundle, List) Kind() = %s, want List", kindName(concatenated.Kind()))
	}
	replaced, err := callRuntimeStandard(fnReplaceAt, []RuntimeValue{
		bundle, {Value: runtimeValueData{Kind: Integer, Text: "0"}}, {Value: runtimeValueData{Kind: String, Text: "two"}},
	}, nil, state)
	if err != nil {
		t.Fatal(err)
	}
	if replaced.Kind() != List {
		t.Fatalf("replaceAt(AdapterBundle, ...) Kind() = %s, want List", kindName(replaced.Kind()))
	}
}

func TestStandardFunctionsOperateOnGenericValues(t *testing.T) {
	t.Parallel()
	source := `import "std:crypto" as crypto
import "std:hash" as hash
import "std:map" as maps
import "std:list" as lists
let config =
  data:
    APP_MODE: "production"
let names =
  - "api"
  - "worker"
let extraNames =
  - "proxy"
let identity =
  name: "api"
  replicas: 2
let reorderedIdentity =
  replicas: 2
  name: "api"
let orderedHash = crypto.sha256(identity, 12)
let reorderedHash = crypto.sha256(reorderedIdentity, 12)
let orderedFNVHash = hash.fnv1a64(identity)
let reorderedFNVHash = hash.fnv1a64(reorderedIdentity)
let result =
  key: maps.keyOf(config.data, "APP_MODE")
  hasWorker: "worker" in names
  count: len(names)
  unique: lists.union(names, extraNames)
  digest: crypto.sha256("hello", 12)
  digest64: crypto.sha256(identity, 64)
  digest1: crypto.sha256("hello", 1)
  fastDigest: hash.fnv1a64("hello")
  fnvMapDigest: orderedFNVHash
  mapKeysAreDeterministic: orderedHash == reorderedHash
  fnvMapKeysAreDeterministic: orderedFNVHash == reorderedFNVHash
emit result
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`key: "APP_MODE"`, "hasWorker: true", "count: 2", `- "proxy"`, `digest: "5aa762ae383f"`, `digest64: "5056774b028a193daeed54cbc98d728f2385133deced2d7ceba21ada6f0f2733"`, `digest1: "5"`, `fastDigest: "dcdd4ba1ec7623eb"`, `fnvMapDigest: "f409225e17ac823b"`, "mapKeysAreDeterministic: true", "fnvMapKeysAreDeterministic: true"} {
		if !strings.Contains(string(output), expected) {
			t.Errorf("standard library output does not contain %q:\n%s", expected, output)
		}
	}
}

func TestCryptoSHA256RejectsInvalidHexLength(t *testing.T) {
	t.Parallel()
	for _, hexLength := range []string{"0", "65", `"12"`} {
		t.Run(hexLength, func(t *testing.T) {
			t.Parallel()
			source := `import "std:crypto" as crypto
emit crypto.sha256("value", ` + hexLength + `)
`
			if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err == nil || !strings.Contains(err.Error(), "crypto.sha256 hexLength") {
				t.Fatalf("Evaluate() error = %v, want invalid hexLength diagnostic", err)
			}
		})
	}
}

func TestJSONEncodeIsDeterministic(t *testing.T) {
	t.Parallel()
	source := `import "std:json" as json
let first =
  b: 2
  a: "hello"
let second =
  a: "hello"
  b: 2
let firstEncoded = json.encode(first)
let secondEncoded = json.encode(second)
emit firstEncoded == secondEncoded
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle
	if len(bundle.Artifacts) != 1 || bundle.Artifacts[0].Value.Kind != Bool || !bundle.Artifacts[0].Value.Bool {
		t.Fatalf("json.encode result = %#v, want true", bundle.Artifacts)
	}
}

func TestFunctionTypesAcceptMultipleArguments(t *testing.T) {
	t.Parallel()
	source := `import "std:list" as lists
type Formatter = Function<Int, String, Bool, String>
fn format(count: Int, name: String, enabled: Bool) -> String:
  name
let callback: Formatter = format
fn add(accumulator: Int, item: Int) -> Int:
  accumulator + item
let combine: Function<Int, Int, Int> = add
let values =
  - 1
  - 2
let total = lists.fold(values, 0, combine)
emit callback(2, "api", true)
emit total
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	types, err := typeDefinitionsAST(module)
	if err != nil {
		t.Fatal(err)
	}
	resolved, known := resolveStaticAlias(ResolvedType{Name: "Formatter"}, types, make(map[string]bool))
	if !known || len(resolved.Parameters) != 3 {
		t.Fatalf("resolved function type = %#v, want three parameters", resolved)
	}
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want a three-argument function type: %v", err, err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), `"api"`) || !strings.Contains(string(output), "3") {
		t.Fatalf("Render() = %s, want function result", output)
	}

	wrongArity := strings.Replace(source, `callback(2, "api", true)`, `callback(2, "api")`, 1)
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "wrong-arity.mcl"), Source: new(wrongArity)}}); err == nil {
		t.Fatal("Evaluate() succeeded for a call with too few function arguments")
	}
}

func TestValidateEachRequiresMatchesUnlessZeroIsExplicit(t *testing.T) {
	t.Parallel()
	rule := "type IntMap = Map<String, Int>\nrule selected(value: Map<String, Int>):\n  require true\n"
	noMatches := rule + "emit \"ready\"\nvalidate descendants by type IntMap using selected\n"
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "no-matches.mcl"), Source: new(noMatches)}}); err == nil || !strings.Contains(err.Error(), "fewer than the required 1") {
		t.Fatalf("Evaluate() error = %v, want zero matches to fail by default", err)
	}
	allowEmpty := rule + "emit \"ready\"\nvalidate descendants by type IntMap minMatches 0 using selected\n"
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "allow-empty.mcl"), Source: new(allowEmpty)}}); err != nil {
		t.Fatalf("Evaluate() error = %v, want explicit minMatches = 0 to allow an empty selection", err)
	}
	oneMatch := rule + "let resource =\n  count: 1\nemit resource\nvalidate descendants by type IntMap using selected\n"
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "one-match.mcl"), Source: new(oneMatch)}}); err != nil {
		t.Fatalf("Evaluate() error = %v, want one match to pass", err)
	}
}

func TestValidateEachTypeQueryReportsRuleTypeMismatchForAnnotatedCandidate(t *testing.T) {
	t.Parallel()
	queryType := ResolvedType{Name: typeMap, Element: &ResolvedType{Name: typeInt}}
	candidate := RuntimeValue{
		Value: runtimeValueData{Kind: Map, Typing: &ValueTyping{TypeProvenance: []TypeProvenance{{Type: queryType}}}},
		Map:   []RuntimeEntry{{Key: "name", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: "api"}}}},
	}
	rule := RuntimeRule{
		Name:                 "selected",
		ParameterDefinitions: []RuleParameter{{Name: "value", Type: queryType}},
	}
	bundle := RuntimeBundle{Artifacts: []RuntimeArtifact{{Value: candidate}}, PendingValidations: []RuntimeValidation{{
		Rule: rule, Line: 1, Each: true, QueryType: &queryType, MinMatches: 0, MinMatchesSet: true,
	}}}
	state := &EvaluationState{EvaluationSession: &EvaluationSession{Budget: &functionBudget{}, Allocations: &runtimeAllocationBudget{}}}
	if err := resolveRuntimeBundle(&bundle, state); err == nil || !strings.Contains(err.Error(), "does not match its type") {
		t.Fatalf("resolveRuntimeBundle() error = %v, want a Rule argument type diagnostic", err)
	}
}

func TestMergeByKeyUpdatesMatches(t *testing.T) {
	t.Parallel()
	source := `import "std:list" as lists
let base =
  - name: "api"
    image: "example.test/api:v1"
  - name: "worker"
    image: "example.test/worker:v1"
let overrides =
  - name: "api"
    image: "example.test/api:v2"
let result = lists.mergeByKey(base, overrides, "name")
emit each result
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(output), "name:") != 2 || !strings.Contains(string(output), `image: "example.test/api:v2"`) || !strings.Contains(string(output), `name: "worker"`) {
		t.Fatalf("mergeByKey returned unexpected items:\n%s", output)
	}
}

func TestMergeByKeyAcceptsNodeWrappedMaps(t *testing.T) {
	t.Parallel()
	createNode := func(name, image string) RuntimeValue {
		contents := RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{
			{Key: "name", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: name}}},
			{Key: "image", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: image}}},
		}}

		return RuntimeValue{Value: runtimeValueData{Kind: Node, NodeID: &NodeIdentity{}}, Base: &contents}
	}
	base := RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{createNode("api", "v1")}}
	overrides := RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{createNode("api", "v2")}}
	result, err := mergeByKey(base, overrides, RuntimeValue{Value: runtimeValueData{Kind: String, Text: "name"}})
	if err != nil {
		t.Fatalf("mergeByKey() error = %v, want Node-wrapped Maps to merge", err)
	}
	merged, exists := runtimeMapValue(result.List[0], "image")
	if !exists || merged.TextValue() != "v2" {
		t.Fatalf("mergeByKey() image = %#v, want v2", merged)
	}
}

func TestWithMergeUsesKubernetesListMapTopology(t *testing.T) {
	stringValue := func(value string) RuntimeValue {
		return RuntimeValue{Value: runtimeValueData{Kind: String, Text: value}}
	}
	container := func(name, image string, ports ...string) RuntimeValue {
		entries := []RuntimeEntry{{Key: "name", Value: stringValue(name)}, {Key: "image", Value: stringValue(image)}}
		if len(ports) > 0 {
			portValues := make([]RuntimeValue, len(ports))
			for index, port := range ports {
				portValues[index] = stringValue(port)
			}
			entries = append(entries, RuntimeEntry{Key: "ports", Value: RuntimeValue{Value: runtimeValueData{Kind: List}, List: portValues}})
		}
		return RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: entries}
	}
	itemSchema := ResolvedType{Name: typeMap, Fields: []TypeField{
		{Name: "name", Type: ResolvedType{Name: typeString}},
		{Name: "image", Type: ResolvedType{Name: typeString}},
		{Name: "ports", Type: ResolvedType{Name: typeList, Element: &ResolvedType{Name: typeString, ListType: "atomic"}}, Optional: true},
	}}
	listSchema := ResolvedType{Name: typeList, ListType: "map", ListMapKeys: []string{"name"}, Element: &itemSchema}
	base := RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{
		container("api", "api:v1", "8080"), container("sidecar", "sidecar:v1"),
	}}
	base.EnsureTyping().SchemaProvenance = &SchemaProvenance{Type: &listSchema}
	patch := RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{container("api", "api:v2")}}

	merged, err := mergeRuntimeValues(base, patch)
	if err != nil {
		t.Fatalf("mergeRuntimeValues() error = %v", err)
	}
	if len(merged.List) != 2 {
		t.Fatalf("merged list length = %d, want 2", len(merged.List))
	}
	image, exists := runtimeMapValue(merged.List[0], "image")
	if !exists || image.TextValue() != "api:v2" {
		t.Fatalf("merged api image = %#v, want api:v2", image)
	}
	if _, exists := runtimeMapValue(merged.List[0], "ports"); !exists {
		t.Fatal("merged api lost its ports")
	}
	name, exists := runtimeMapValue(merged.List[1], "name")
	if !exists || name.TextValue() != "sidecar" {
		t.Fatalf("second container name = %#v, want sidecar", name)
	}
}

func TestBuiltinDeploymentSchemaCarriesContainerMergeTopology(t *testing.T) {
	t.Parallel()
	schema, exists := builtinKubernetesSchemaTypeForVersion("v1.37.1", "apps/v1", "Deployment")
	if !exists {
		t.Fatal("Deployment schema is not registered")
	}
	for _, field := range []string{"spec", "template", "spec", "containers"} {
		child, found := schemaFieldType(schema, field)
		if !found {
			t.Fatalf("schema field %q is missing", field)
		}
		schema = *child
	}
	if schema.ListType != "map" || len(schema.ListMapKeys) != 1 || schema.ListMapKeys[0] != "name" {
		t.Fatalf("Deployment containers topology = (%q, %v), want map keyed by name", schema.ListType, schema.ListMapKeys)
	}
}

func TestBuiltinDeploymentSchemaMergesNestedContainerValues(t *testing.T) {
	baseSource := []byte(`apiVersion: apps/v1
kind: Deployment
metadata:
  name: sample
spec:
  selector:
    matchLabels: {app: sample}
  template:
    metadata:
      labels: {app: sample}
    spec:
      containers:
        - name: api
          image: api:v1
          ports:
            - containerPort: 8080
        - name: sidecar
          image: sidecar:v1
`)
	baseBundle, err := decodeRuntimeYAMLDocuments(baseSource, "base.yaml")
	if err != nil {
		t.Fatal(err)
	}
	base := baseBundle.List[0]
	annotateRuntimeKubernetesSchema(&base, &ModuleContext{KubernetesVersion: "v1.37.1"})
	spec, _ := runtimeMapValue(base, "spec")
	template, _ := runtimeMapValue(spec, "template")
	podSpec, _ := runtimeMapValue(template, "spec")
	containers, _ := runtimeMapValue(podSpec, "containers")
	patchBundle, err := decodeRuntimeYAMLDocuments([]byte("- name: api\n  image: api:v2\n"), "patch.yaml")
	if err != nil {
		t.Fatal(err)
	}
	patch := patchBundle.List[0]
	merged, err := mergeRuntimeValues(containers, patch)
	if err != nil {
		t.Fatalf("mergeRuntimeValues() error = %v", err)
	}
	if len(merged.List) != 2 {
		t.Fatalf("merged containers length = %d, want 2", len(merged.List))
	}
	image, _ := runtimeMapValue(merged.List[0], "image")
	if image.TextValue() != "api:v2" {
		t.Fatalf("api image = %q, want api:v2", image.TextValue())
	}
	if _, exists := runtimeMapValue(merged.List[0], "ports"); !exists {
		t.Fatal("api container lost its ports")
	}
	name, _ := runtimeMapValue(merged.List[1], "name")
	if name.TextValue() != "sidecar" {
		t.Fatalf("second container name = %q, want sidecar", name.TextValue())
	}
}

func TestCRDSchemaMergesCompositeListKeys(t *testing.T) {
	crdBundle, err := decodeRuntimeYAMLDocuments([]byte(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata: {name: widgets.example.test}
spec:
  group: example.test
  scope: Namespaced
  names: {plural: widgets, singular: widget, kind: Widget, listKind: WidgetList}
  versions:
    - name: v1
      served: true
      storage: true
      schema:
        openAPIV3Schema:
          type: object
          properties:
            apiVersion: {type: string}
            kind: {type: string}
            metadata: {type: object}
            spec:
              type: object
              properties:
                ports:
                  type: array
                  x-kubernetes-list-type: map
                  x-kubernetes-list-map-keys: [port, protocol]
                  items:
                    type: object
                    required: [port, protocol]
                    properties:
                      port: {type: integer}
                      protocol: {type: string, default: TCP}
                      name: {type: string}
`), "crd.yaml")
	if err != nil {
		t.Fatal(err)
	}
	crdRuntimeBundle := &RuntimeBundle{Artifacts: []RuntimeArtifact{{Value: crdBundle.List[0]}}}
	registeredSchemas, err := registerRuntimeBundleCRDSchemas(t.Context(), crdRuntimeBundle, nil)
	if err != nil {
		t.Fatalf("registerRuntimeBundleCRDSchemas() error = %v", err)
	}
	module := &ModuleContext{}
	baseBundle, err := decodeRuntimeYAMLDocuments([]byte(`apiVersion: example.test/v1
kind: Widget
spec:
  ports:
    - {port: 80, protocol: TCP, name: http}
    - {port: 80, protocol: UDP, name: dns}
`), "base.yaml")
	if err != nil {
		t.Fatal(err)
	}
	base := baseBundle.List[0]
	annotateRuntimeKubernetesSchema(&base, module)
	deferredResource := RuntimeValue{Value: runtimeValueData{Kind: Null}, Deferred: &typedContinuation{Overlay: &typedOverlayContinuation{Base: base}}}
	if !runtimeBundleRequiresCRDSchemaCatalog(&RuntimeBundle{Artifacts: []RuntimeArtifact{{Value: deferredResource}}}, "v1.37.1") {
		t.Fatal("deferred custom resource did not request loading its configured CRD Catalog")
	}
	genericBaseBundle, err := decodeRuntimeYAMLDocuments([]byte("name: generic\n"), "generic.yaml")
	if err != nil {
		t.Fatal(err)
	}
	customPatchBundle, err := decodeRuntimeYAMLDocuments([]byte("apiVersion: example.test/v1\nkind: Widget\n"), "patch.yaml")
	if err != nil {
		t.Fatal(err)
	}
	deferredCustomPatch := RuntimeValue{Value: runtimeValueData{Kind: Null}, Deferred: &typedContinuation{Overlay: &typedOverlayContinuation{
		Base: genericBaseBundle.List[0], Patch: customPatchBundle.List[0],
	}}}
	if !runtimeBundleRequiresCRDSchemaCatalog(&RuntimeBundle{Artifacts: []RuntimeArtifact{{Value: deferredCustomPatch}}}, "v1.37.1") {
		t.Fatal("deferred custom resource patch did not request loading its configured CRD Catalog")
	}
	spec, _ := runtimeMapValue(base, "spec")
	portsValue, _ := runtimeMapValue(spec, "ports")
	patchBundle, err := decodeRuntimeYAMLDocuments([]byte("spec:\n  ports:\n    - {port: 80, name: web}\n"), "patch.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !shouldDeferKubernetesSchemaMerge(portsValue, module) {
		t.Fatal("nested custom resource list merge was not deferred while its CRD schema was unavailable")
	}
	module.CRDSchemas = registeredSchemas
	if shouldDeferKubernetesSchemaMerge(portsValue, module) {
		t.Fatal("nested custom resource list merge remained deferred after its CRD schema was registered")
	}
	state := &EvaluationState{EvaluationSession: &EvaluationSession{Allocations: &runtimeAllocationBudget{}}, Module: module}
	mergedResource, err := resolveTypedOverlayContinuation(&typedOverlayContinuation{Kubernetes: true, Base: base, Patch: patchBundle.List[0]}, state, func(*RuntimeValue) error { return nil })
	if err != nil {
		t.Fatalf("mergeRuntimeValues() error = %v", err)
	}
	mergedSpec, _ := runtimeMapValue(mergedResource, "spec")
	merged, _ := runtimeMapValue(mergedSpec, "ports")
	if len(merged.List) != 2 {
		t.Fatalf("merged ports length = %d, want 2", len(merged.List))
	}
	name, _ := runtimeMapValue(merged.List[0], "name")
	if name.TextValue() != "web" {
		t.Fatalf("TCP port name = %q, want web", name.TextValue())
	}
	name, _ = runtimeMapValue(merged.List[1], "name")
	if name.TextValue() != "dns" {
		t.Fatalf("UDP port name = %q, want dns", name.TextValue())
	}
}

func TestWithMergeUsesAtomicAndSetListTopology(t *testing.T) {
	intValue := func(value string) RuntimeValue {
		return RuntimeValue{Value: runtimeValueData{Kind: Integer, Text: value}}
	}
	for _, test := range []struct {
		name     string
		topology string
		want     []string
	}{
		{name: "atomic", topology: "atomic", want: []string{"2", "3"}},
		{name: "set", topology: "set", want: []string{"1", "2", "3"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{intValue("1"), intValue("2")}}
			element := ResolvedType{Name: typeInt}
			schema := ResolvedType{Name: typeList, ListType: test.topology, Element: &element}
			base.EnsureTyping().SchemaProvenance = &SchemaProvenance{Type: &schema}
			patch := RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{intValue("2"), intValue("3")}}
			merged, err := mergeRuntimeValues(base, patch)
			if err != nil {
				t.Fatalf("mergeRuntimeValues() error = %v", err)
			}
			if len(merged.List) != len(test.want) {
				t.Fatalf("merged length = %d, want %d", len(merged.List), len(test.want))
			}
			for index, expected := range test.want {
				if got := merged.List[index].TextValue(); got != expected {
					t.Fatalf("merged[%d] = %q, want %q", index, got, expected)
				}
			}
		})
	}
}

func TestWithMergeUsesAtomicMapTopology(t *testing.T) {
	mapValue := func(entries ...RuntimeEntry) RuntimeValue {
		return RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: entries}
	}
	intValue := func(value string) RuntimeValue {
		return RuntimeValue{Value: runtimeValueData{Kind: Integer, Text: value}}
	}
	atomicMap := ResolvedType{Name: typeMap, MapType: "atomic", Fields: []TypeField{{Name: "a", Type: ResolvedType{Name: typeInt}, Optional: true}, {Name: "b", Type: ResolvedType{Name: typeInt}, Optional: true}}}
	rootSchema := ResolvedType{Name: typeMap, Fields: []TypeField{{Name: "settings", Type: atomicMap, Optional: true}}}
	base := mapValue(RuntimeEntry{Key: "settings", Value: mapValue(RuntimeEntry{Key: "a", Value: intValue("1")}, RuntimeEntry{Key: "b", Value: intValue("2")})})
	annotateRuntimeSchemaProvenance(&base, "test/v1/Thing", "", &rootSchema)
	patch := mapValue(RuntimeEntry{Key: "settings", Value: mapValue(RuntimeEntry{Key: "a", Value: intValue("9")})})
	merged, err := mergeRuntimeValues(base, patch)
	if err != nil {
		t.Fatalf("mergeRuntimeValues() error = %v", err)
	}
	settings, _ := runtimeMapValue(merged, "settings")
	if _, exists := runtimeMapValue(settings, "b"); exists {
		t.Fatal("atomic settings preserved omitted field b")
	}
}

func TestWithMergeUsesLegacyPatchMergeKey(t *testing.T) {
	entry := func(name, value string) RuntimeValue {
		return RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{
			{Key: "name", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: name}}},
			{Key: "value", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: value}}},
		}}
	}
	itemSchema := ResolvedType{Fields: []TypeField{{Name: "name", Type: ResolvedType{Name: typeString}}, {Name: "value", Type: ResolvedType{Name: typeString}}}}
	listSchema := ResolvedType{Name: typeList, PatchStrategy: []string{"merge"}, PatchMergeKey: "name", Element: &itemSchema}
	base := RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{entry("api", "v1"), entry("sidecar", "v1")}}
	base.EnsureTyping().SchemaProvenance = &SchemaProvenance{Type: &listSchema}
	patch := RuntimeValue{Value: runtimeValueData{Kind: List}, List: []RuntimeValue{entry("api", "v2")}}
	merged, err := mergeRuntimeValues(base, patch)
	if err != nil {
		t.Fatalf("mergeRuntimeValues() error = %v", err)
	}
	if len(merged.List) != 2 {
		t.Fatalf("merged length = %d, want 2", len(merged.List))
	}
	value, _ := runtimeMapValue(merged.List[0], "value")
	if value.TextValue() != "v2" {
		t.Fatalf("merged value = %q, want v2", value.TextValue())
	}
}

func TestWithMergeRejectsDifferentResourceGVKs(t *testing.T) {
	resource := func(apiVersion, kind string) RuntimeValue {
		return RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{
			{Key: "apiVersion", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: apiVersion}}},
			{Key: "kind", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: kind}}},
		}}
	}
	for _, patch := range []RuntimeValue{resource("v1", "Deployment"), resource("apps/v1", "Pod")} {
		base := resource("apps/v1", "Deployment")
		annotateRuntimeKubernetesSchema(&base, &ModuleContext{KubernetesVersion: "v1.37.1"})
		_, err := mergeRuntimeValues(base, patch)
		if err == nil || !strings.Contains(err.Error(), "different GVKs") {
			t.Fatalf("mergeRuntimeValues() error = %v, want different GVK diagnostic", err)
		}
	}
	base := resource("apps/v1", "Deployment")
	annotations := RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{
		{Key: "apiVersion", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: "old"}}},
		{Key: "kind", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: "old"}}},
	}}
	metadata := RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{{Key: "annotations", Value: annotations}}}
	base.Map = append(base.Map, RuntimeEntry{Key: "metadata", Value: metadata})
	annotateRuntimeKubernetesSchema(&base, &ModuleContext{KubernetesVersion: "v1.37.1"})
	patchMetadata := RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{{Key: "annotations", Value: RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{
		{Key: "apiVersion", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: "new"}}},
		{Key: "kind", Value: RuntimeValue{Value: runtimeValueData{Kind: String, Text: "new"}}},
	}}}}}
	patch := RuntimeValue{Value: runtimeValueData{Kind: Map}, Map: []RuntimeEntry{{Key: "metadata", Value: patchMetadata}}}
	if _, err := mergeRuntimeValues(base, patch); err != nil {
		t.Fatalf("mergeRuntimeValues() nested annotations error = %v", err)
	}
}

func TestRuntimeBundleCRDSchemaCatalogUsesSelectedKubernetesVersion(t *testing.T) {
	resource, err := decodeRuntimeYAMLDocuments([]byte("apiVersion: certificates.k8s.io/v1\nkind: PodCertificateRequest\n"), "resource.yaml")
	if err != nil {
		t.Fatal(err)
	}
	bundle := &RuntimeBundle{Artifacts: []RuntimeArtifact{{Value: resource.List[0]}}}
	if !runtimeBundleRequiresCRDSchemaCatalog(bundle, "v1.36.4") {
		t.Fatal("resource missing from selected Kubernetes schema did not request CRD catalog loading")
	}
	if runtimeBundleRequiresCRDSchemaCatalog(bundle, "v1.37.1") {
		t.Fatal("built-in resource unexpectedly requested CRD catalog loading")
	}
}

func TestKeyOfReportsMissingKeys(t *testing.T) {
	t.Parallel()
	source := `import "std:map" as maps
let config =
  data:
    MODE: "production"
let key = maps.keyOf(config.data, "MISSING")
emit key
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err == nil || !strings.Contains(err.Error(), "available keys: MODE") {
		t.Fatalf("Evaluate() error = %v, want available-key diagnostics", err)
	}
}

func TestUnionRemovesDuplicatesFromBothLists(t *testing.T) {
	t.Parallel()
	source := `import "std:list" as lists
let repeated =
  - "api"
  - "api"
let result = lists.union(repeated, repeated)
emit each result
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatal(err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(output), `"api"`) != 1 {
		t.Fatalf("union did not remove duplicates from its inputs:\n%s", output)
	}
}

func TestMergeByKeyRejectsDuplicateKeys(t *testing.T) {
	t.Parallel()
	source := `import "std:list" as lists
let base =
  - name: "api"
  - name: "api"
let result = lists.mergeByKey(base, [], "name")
emit result
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err == nil || !strings.Contains(err.Error(), "duplicate value") {
		t.Fatalf("Evaluate() error = %v, want duplicate merge key diagnostic", err)
	}
}

func TestLocalAliasInAnnotatedListLiteral(t *testing.T) {
	t.Parallel()
	source := `type Service =
  name: String
  port: Int
  command: List<String>

let services: List<Service> =
  - name: "api"
    port: 8080
    command:
      - "serve"
emit services
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(t.TempDir(), "main.mcl"), Source: new(source)}}); err != nil {
		t.Fatalf("Evaluate() error = %v, want a local record alias in a list literal to resolve", err)
	}
}

func TestImportedNestedTypeScopesInFunctionsAndNodeExpressions(t *testing.T) {
	t.Parallel()
	source := `import "std:list" as lists
import "./config.mcl" as config

fn ingressEnabled(input: config.Configuration) -> Bool:
  if "ingress" in input.features:
    input.settings.enabled ?? false
  else:
    false

fn schedule(settings: config.Settings) -> Map<String, Any>:
  node:
    schedule: settings.tileRefresh.schedule

emit true
`
	root := t.TempDir()
	configSource := `export type Feature = "ingress" | "metrics"
export type TileRefreshSettings =
  schedule: String
export type Settings =
  enabled?: Bool
  tileRefresh: TileRefreshSettings
export type Configuration =
  features: List<Feature>
  settings: Settings
`

	if err := os.WriteFile(filepath.Join(root, "config.mcl"), []byte(configSource), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl"), Source: new(source)}}); err != nil {
		t.Fatalf("Evaluate() error = %v, want nested imported aliases in function bodies", err)
	}
}

func TestImportedLambdaCallbackRetainsPrivateTypeScope(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	library := `import "std:list" as lists
type Item =
  name: String
export let records: List<Item> =
  - name: "private"
fn resource(item: Item) -> Map<String, String>:
  name: item.name
export fn names() -> List<Map<String, String>>:
  lists.map(records, fn(config) => resource(config))
`
	if err := os.WriteFile(filepath.Join(root, "library.mcl"), []byte(library), 0o600); err != nil {
		t.Fatal(err)
	}
	source := `import "./library.mcl" as library
type Item =
  name: Int
emit library.names()
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want the callback to use its defining module's private Item", err)
	}
	bundle := evaluated.Bundle
	if len(bundle.Artifacts) != 1 || bundle.Artifacts[0].Value.Kind != List || len(bundle.Artifacts[0].Value.List) != 1 {
		t.Fatalf("Evaluate() artifacts = %#v, want one returned record", bundle.Artifacts)
	}
}

func TestRepeatedImportedModuleRetainsNestedTypeScope(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	files := map[string]string{
		"config.mcl": `export type Feature = "ingress" | "metrics"
type TileRefreshSettings =
  schedule: String
export type Settings =
  enabled?: Bool
  tileRefresh: TileRefreshSettings
export type Configuration =
  features: List<Feature>
  settings: Settings
`,
		"left.mcl": `import "std:list" as lists
import "./config.mcl" as config
export fn ingressEnabled(input: config.Configuration) -> Bool:
  if "ingress" in input.features:
    input.settings.enabled ?? false
  else:
    false
`,
		"right.mcl": `import "./config.mcl" as config
export fn schedule(settings: config.Settings) -> Map<String, Any>:
  node:
    schedule: settings.tileRefresh.schedule
`,
	}
	for path, content := range files {
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	source := `import "./left.mcl" as left
import "./right.mcl" as right
emit true
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl"), Source: new(source)}}); err != nil {
		t.Fatalf("Evaluate() error = %v, want shared dependency scopes to survive the module cache", err)
	}
}

func TestRepeatedImportDoesNotReplacePrivateTypeScopeWithExports(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	files := map[string]string{
		"shared.mcl": `import "std:list" as lists
type Item =
  name: String
let records: List<Item> =
  - name: "private"
fn resource(item: Item) -> Map<String, String>:
  name: item.name
export fn names() -> List<Map<String, String>>:
  lists.map(records, fn(config) => resource(config))
`,
		"left.mcl": `import "./shared.mcl" as shared
export fn names() -> List<Map<String, String>>:
  shared.names()
`,
		"right.mcl": `import "./shared.mcl" as shared
export let loaded = true
`,
	}
	for path, content := range files {
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	source := `import "./left.mcl" as left
import "./right.mcl" as right
emit left.names()
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want the cached import to preserve its private alias scope", err)
	}
	bundle := evaluated.Bundle
	if len(bundle.Artifacts) != 1 || bundle.Artifacts[0].Value.Kind != List || len(bundle.Artifacts[0].Value.List) != 1 {
		t.Fatalf("Evaluate() artifacts = %#v, want one private-alias record", bundle.Artifacts)
	}
}

func TestOptionalListOfMapsCoalescesWithEmptyListInMapBody(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "config.mcl"), []byte(`export type Database =
  extensions?: List<Map<String, String>>
`), 0o600); err != nil {
		t.Fatal(err)
	}
	source := `import "./config.mcl" as config
fn databaseResource(database: config.Database) -> Map<String, Any>:
  extensions: database.extensions ?? []
let empty: config.Database = {}
let populated: config.Database =
  extensions:
    - name: "pgcrypto"
      version: "1.0"
emit databaseResource(empty)
emit databaseResource(populated)
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: filepath.Join(root, "main.mcl"), Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want an optional List<Map<String, String>> to coalesce with an empty list in a map body", err)
	}
	bundle := evaluated.Bundle
	if len(bundle.Artifacts) != 2 {
		t.Fatalf("Evaluate() artifacts = %#v, want empty-fallback and present-list Maps", bundle.Artifacts)
	}
	for index, expectedLength := range []int{0, 1} {
		value := bundle.Artifacts[index].Value
		if value.Kind != Map {
			t.Fatalf("artifact %d kind = %s, want Map", index, kindName(value.Kind))
		}
		var extensions Value
		found := false
		for _, entry := range value.Map {
			if entry.Key == "extensions" {
				extensions = entry.Value
				found = true
			}
		}
		if !found || extensions.Kind != List || len(extensions.List) != expectedLength {
			t.Fatalf("artifact %d extensions = %#v, want List with %d items", index, extensions, expectedLength)
		}
	}
}
