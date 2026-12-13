package engine

import (
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

const (
	falseLiteral    = "false"
	emptyListBranch = "    []"
	secretListItem  = "    - secret"
)

func TestTypedBuiltinCallUsesBuiltinIDOutsideSchemaPath(t *testing.T) {
	t.Parallel()
	module, err := ParseAST("let result = len(\"x\")\n")
	if err != nil {
		t.Fatal(err)
	}
	call, ok := module.Nodes[0].(*LetDeclaration).Expression.(*CallExpr)
	if !ok {
		t.Fatalf("expression = %T, want a CallExpr", module.Nodes[0].(*LetDeclaration).Expression)
	}
	inferred, known, err := inferStaticExprType(call, nil, nil)
	if err != nil || !known {
		t.Fatalf("inferStaticExprType() = (%#v, %t, %v), want a known type", inferred, known, err)
	}
	item, exists := builtinByName(fnLen)
	if !exists {
		t.Fatalf("builtin %q is missing from the registry", fnLen)
	}
	unit := &typedUnit{}
	typedNodeVal, ok := typeBuiltinCallExpression(unit, call, inferred, item, typedEvaluationContext{})
	if !ok {
		t.Fatal("typeBuiltinCallExpression() rejected a valid builtin call")
	}
	typedID := unit.addNode(typedNodeVal)
	typed := typedExpressionRef{Unit: unit, ID: typedID}
	if typedNodeVal.builtinID != builtinID(fnLen) {
		t.Fatalf("typed builtin ID = %q, want %q", typedNodeVal.builtinID, fnLen)
	}
	calleeNode, calleeOK := unit.node(typedNodeVal.callee.id)
	if !typedNodeVal.callee.present || !calleeOK || calleeNode.resolvedType.SchemaPath != "" {
		t.Fatalf("builtin callee type = %#v, want no schema path", calleeNode)
	}
	value, err := evaluateRuntimeExpression(typed, &EvaluationState{})
	if err != nil {
		t.Fatal(err)
	}
	if value.Kind() != Integer || value.TextValue() != "1" {
		t.Fatalf("builtin call result = %#v, want integer 1", value)
	}
}

func TestStringBuiltinsTrimUnicodeWhitespaceAndJoinInOrder(t *testing.T) {
	t.Parallel()
	const source = `import "std:string" as strings
let trimmed: String = strings.trim("  service ")
let joined: String = strings.join(["kurumi", "biscuit"], ",")
emit trimmed
emit joined
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateASTContext(t.Context(), module)
	if err != nil {
		t.Fatalf("EvaluateAST() error = %v", err)
	}
	if len(bundle.Artifacts) != 2 || bundle.Artifacts[0].Value.Kind != String || bundle.Artifacts[0].Value.Text != "service" || bundle.Artifacts[1].Value.Kind != String || bundle.Artifacts[1].Value.Text != "kurumi,biscuit" {
		t.Fatalf("string builtin results = %#v, want trimmed String and ordered joined String", bundle.Artifacts)
	}
	if function, exists := LookupStandardLibraryFunction("std:string", "join"); !exists || len(function.Parameters) != 2 {
		t.Fatalf("std:string.join metadata = %#v, %t", function, exists)
	}
}

func TestStringBuiltinsRejectKnownAndDynamicTypeMismatches(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"known trim value": `import "std:string" as strings
let result = strings.trim(42)
emit result
`,
		"known list item": `import "std:string" as strings
let result = strings.join(["valid", 42], ",")
emit result
`,
		"dynamic list item": `import "std:string" as strings
let values: List<Any> = ["valid", true]
let result = strings.join(values, ",")
emit result
`,
	}
	for name, source := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			module, err := ParseAST(source)
			if err != nil {
				t.Fatal(err)
			}
			_, err = EvaluateASTContext(t.Context(), module)
			if err == nil {
				t.Fatal("EvaluateAST() succeeded with invalid string function arguments")
			}
		})
	}
}

func TestTypedMapAnyPathCanUseReplaceAtWithRuntimeChecks(t *testing.T) {
	t.Parallel()

	const source = `import "std:list" as lists
fn containerWithEmptyArgs(container: Map<String, Any>) -> Map<String, Any>:
  container with:
    args: []
fn deploymentWithEmptyArgs(resource: Map<String, Any>) -> Map<String, Any>:
  resource with:
    spec:
      template:
        spec:
          containers: lists.replaceAt(
            resource.spec.template.spec.containers,
            0,
            containerWithEmptyArgs(resource.spec.template.spec.containers[0]),
          )
let deployments: List<Map<String, Any>> =
  - apiVersion: "apps/v1"
    kind: "Deployment"
    metadata:
      name: "opencost"
    spec:
      template:
        spec:
          containers:
            - name: "opencost"
              args: []
let normalized = lists.map(deployments, deploymentWithEmptyArgs)
emit normalized[0].spec.template.spec.containers[0].args
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateASTContext(t.Context(), module)
	if err != nil {
		t.Fatalf("EvaluateAST() error = %v", err)
	}
	if len(bundle.Artifacts) != 1 || bundle.Artifacts[0].Value.Kind != List || len(bundle.Artifacts[0].Value.List) != 0 {
		t.Fatalf("bundle artifacts = %#v; want one empty args List", bundle.Artifacts)
	}
}

func TestTypedOverlaySupportsOptionalRecordFieldCoalescing(t *testing.T) {
	t.Parallel()
	files := fstest.MapFS{
		"config.mcl": &fstest.MapFile{Data: []byte("export type Settings =\n  apiServer: String\n  ingressLoadBalancerIP?: String\n")},
	}
	const source = `import "./config.mcl" as config
let defaults =
  ingressController: {}
fn values(settings: config.Settings) -> Map<String, Any>:
  defaults with:
    ingressController:
      loadBalancerIP: settings.ingressLoadBalancerIP ?? ""
let settings: config.Settings =
  apiServer: "api.example.test"
emit values(settings)
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: ProjectInput{ProjectRoot: "/virtual-project", Entrypoint: "main.mcl", FS: files, Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v", err)
	}
	bundle := evaluated.Bundle
	if len(bundle.Artifacts) != 1 || bundle.Artifacts[0].Value.Kind != Map {
		t.Fatalf("bundle artifacts = %#v, want one Map", bundle.Artifacts)
	}
	var controller Value
	var foundController bool
	for _, entry := range bundle.Artifacts[0].Value.Map {
		if entry.Key == "ingressController" {
			controller, foundController = entry.Value, true
		}
	}
	if !foundController {
		t.Fatalf("result map = %#v, want ingressController", bundle.Artifacts[0].Value.Map)
	}
	var loadBalancerIP Value
	var foundLoadBalancerIP bool
	for _, entry := range controller.Map {
		if entry.Key == "loadBalancerIP" {
			loadBalancerIP, foundLoadBalancerIP = entry.Value, true
		}
	}
	if !foundLoadBalancerIP || loadBalancerIP.Kind != String || loadBalancerIP.Text != "" {
		t.Fatalf("loadBalancerIP = %#v, %t, want an empty String for the absent optional field", loadBalancerIP, foundLoadBalancerIP)
	}
}

func TestHigherOrderListBuiltinsAcceptAnyWithRuntimeListCheck(t *testing.T) {
	t.Parallel()
	const source = `import "std:list" as lists
fn namedMapper(resource: Map<String, Any>) -> Any:
  resource.name
let resource: Map<String, Any> =
  subjects:
    - name: "alice"
    - name: "bob"
let names: List<Any> = lists.map(resource.subjects, namedMapper)
emit names
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateASTContext(t.Context(), module)
	if err != nil {
		t.Fatalf("EvaluateASTContext() error = %v", err)
	}
	if len(bundle.Artifacts) != 1 || bundle.Artifacts[0].Value.Kind != List || len(bundle.Artifacts[0].Value.List) != 2 || bundle.Artifacts[0].Value.List[0].Text != "alice" || bundle.Artifacts[0].Value.List[1].Text != "bob" {
		t.Fatalf("map result = %#v, want ordered names [alice, bob]", bundle.Artifacts)
	}

	invalidSource := strings.Replace(source, "subjects:\n    - name: \"alice\"\n    - name: \"bob\"", "subjects: \"not a list\"", 1)
	module, err = ParseAST(invalidSource)
	if err != nil {
		t.Fatal(err)
	}
	_, err = EvaluateASTContext(t.Context(), module)
	if err == nil || !strings.Contains(err.Error(), "map expects a List") {
		t.Fatalf("EvaluateASTContext() error = %v, want runtime List guard for Any", err)
	}
}

func TestStringAdditionAcceptsAnyAndChecksAtRuntime(t *testing.T) {
	t.Parallel()
	const source = `let app: Map<String, Any> =
  name: "kube-oidc-proxy"
fn dnsNames(namespace: String) -> List<String>:
  - app.name
  - app.name + "." + namespace
let names = dnsNames("system")
emit names
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateASTContext(t.Context(), module)
	if err != nil {
		t.Fatalf("EvaluateASTContext() error = %v", err)
	}
	if len(bundle.Artifacts) != 1 || len(bundle.Artifacts[0].Value.List) != 2 || bundle.Artifacts[0].Value.List[1].Text != "kube-oidc-proxy.system" {
		t.Fatalf("DNS names = %#v, want name concatenated with namespace", bundle.Artifacts)
	}
	invalidSource := strings.Replace(source, `name: "kube-oidc-proxy"`, `name: true`, 1)
	module, err = ParseAST(invalidSource)
	if err != nil {
		t.Fatal(err)
	}
	_, err = EvaluateASTContext(t.Context(), module)
	if err == nil || !strings.Contains(err.Error(), "operator +") {
		t.Fatalf("EvaluateASTContext() error = %v, want runtime String operand check", err)
	}
}

func TestTypedNodeExpressionSupportsMapAnyFunctionReturn(t *testing.T) {
	t.Parallel()
	const source = `let appName = "service"
fn serviceAccount(namespace: String) -> Map<String, Any>:
  node:
    apiVersion: "v1"
    kind: "ServiceAccount"
    metadata:
      name: appName
      namespace: namespace
emit serviceAccount("system")
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EvaluateASTContext(t.Context(), module); err != nil {
		t.Fatalf("EvaluateASTContext() error = %v", err)
	}
}

func TestTypedListExpressionSupportsMapAnyFunctionReturn(t *testing.T) {
	t.Parallel()
	const source = `fn resources(namespace: String) -> List<Map<String, Any>>:
  -
    apiVersion: "v1"
    kind: "ServiceAccount"
    metadata:
      name: "service"
      namespace: namespace
  -
    apiVersion: "v1"
    kind: "ConfigMap"
    metadata:
      name: "settings"
      namespace: namespace
emit resources("system")
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateASTContext(t.Context(), module)
	if err != nil {
		t.Fatalf("EvaluateASTContext() error = %v", err)
	}
	if len(bundle.Artifacts) != 1 || bundle.Artifacts[0].Value.Kind != List || len(bundle.Artifacts[0].Value.List) != 2 {
		t.Fatalf("bundle artifacts = %#v, want one List with two Maps", bundle.Artifacts)
	}
}

func TestConditionalListUsesOptionalBooleanFallbackInMapAny(t *testing.T) {
	t.Parallel()
	const source = `type Settings =
  hddIsDefault?: Bool
fn classes(settings: Settings, enabled: Bool) -> List<Map<String, Any>>:
  if enabled:
    -
      name: "hdd"
      default: settings.hddIsDefault ?? false
  else:
    []
let settings: Settings = {}
emit classes(settings, false)
emit classes(settings, true)
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateASTContext(t.Context(), module)
	if err != nil {
		t.Fatalf("EvaluateASTContext() error = %v", err)
	}
	if len(bundle.Artifacts) != 2 || len(bundle.Artifacts[0].Value.List) != 0 || len(bundle.Artifacts[1].Value.List) != 1 {
		t.Fatalf("conditional results = %#v, want empty and one-item Lists", bundle.Artifacts)
	}
}

func TestNestedMapAnyOverlayAndListMap(t *testing.T) {
	t.Parallel()
	const source = `import "std:list" as lists
fn withSubjectNamespace(subject: Map<String, Any>) -> Map<String, Any>:
  subject with:
    namespace: "system"
fn serviceAccountSubject(subject: Map<String, Any>) -> Map<String, Any>:
  if subject.kind == "ServiceAccount":
    withSubjectNamespace(subject)
  else:
    subject
fn withSubjectNamespaces(resource: Map<String, Any>) -> Map<String, Any>:
  resource with:
    subjects: lists.map(resource.subjects, serviceAccountSubject)
let binding: Map<String, Any> =
  subjects:
    - kind: "ServiceAccount"
      name: "controller"
    - kind: "User"
      name: "controller@example.test"
let result = withSubjectNamespaces(binding)
emit result.subjects
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := EvaluateASTContext(t.Context(), module)
	if err != nil {
		t.Fatalf("EvaluateASTContext() error = %v", err)
	}
	if len(bundle.Artifacts) != 1 || len(bundle.Artifacts[0].Value.List) != 2 {
		t.Fatalf("subjects = %#v, want two transformed values", bundle.Artifacts)
	}
	first, second := bundle.Artifacts[0].Value.List[0], bundle.Artifacts[0].Value.List[1]
	if first.Map[2].Key != "namespace" || first.Map[2].Value.Text != "system" || second.Map[0].Key != "kind" {
		t.Fatalf("mapped subjects = %#v, want namespace added to ServiceAccount only", bundle.Artifacts[0].Value.List)
	}
}

func TestTypedReplaceAtPreservesKnownErrorsAndRuntimeGuardsAny(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]string{
		"known non-list": `import "std:list" as lists
let result = lists.replaceAt("not-a-list", 0, "value")
emit result
`,
		"dynamic non-list": `import "std:list" as lists
let value: Any = "not-a-list"
let result = lists.replaceAt(value, 0, "replacement")
emit result
`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			module, err := ParseAST(source)
			if err != nil {
				t.Fatal(err)
			}
			_, err = EvaluateASTContext(t.Context(), module)
			if err == nil || !strings.Contains(err.Error(), "replaceAt expects a List and an Integer index") {
				t.Fatalf("EvaluateAST() error = %v; want replaceAt list error", err)
			}
		})
	}
}

func TestTypedFunctionRejectsBareAnyForMapReturn(t *testing.T) {
	t.Parallel()
	const source = `fn invalid(value: Any) -> Map<String, Any>:
  value
let result = invalid(1)
emit result
`
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	_, err = EvaluateASTContext(t.Context(), module)
	if err == nil || !strings.Contains(err.Error(), "body return type cannot be checked against Map") {
		t.Fatalf("EvaluateAST() error = %v; want unchecked Any return error", err)
	}
}

func TestTypePrimitiveMapWithConstantDynamicKeys(t *testing.T) {
	t.Parallel()

	const source = "let value =\n  [\"a\" + \"pi\"]: \"first\"\n  [\"\" + \"worker\"]: \"second\"\n"
	module, err := ParseAST(source)
	if err != nil {
		t.Fatal(err)
	}
	declaration := module.Nodes[0].(*LetDeclaration)
	expression := declaration.Expression
	inferred, known, err := inferStaticExprType(expression, nil, nil)
	if err != nil || !known {
		t.Fatalf("inferStaticExprType() = (%v, %v), want a known type", inferred, err)
	}
	typed, ok := typeExpression(expression, inferred)
	if !ok {
		t.Fatal("typeExpression() did not lower a primitive map with constant dynamic keys")
	}
	gotRuntime, err := evaluateRuntimeExpression(typed, &EvaluationState{SourcePath: declaration.SourcePath})
	if err != nil {
		t.Fatal(err)
	}
	got, err := runtimeValueToValue(gotRuntime)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Map) != 2 || got.Map[0].Key != "api" || got.Map[1].Key != "worker" {
		t.Fatalf("typed map entries = %#v, want ordered resolved constant keys", got.Map)
	}
	if got.Map[0].Value.Kind != String || got.Map[0].Value.Text != "first" || got.Map[1].Value.Kind != String || got.Map[1].Value.Text != "second" {
		t.Fatalf("typed map values = %#v, want first and second", got.Map)
	}
	mapExpression, ok := expression.(*MapExpr)
	if !ok {
		t.Fatalf("expression = %#v, want a Map", expression)
	}
	for index, entry := range mapExpression.Entries {
		if got.Map[index].KeySpan != entry.KeySpan || got.Map[index].KeySourcePath != declaration.SourcePath {
			t.Fatalf("typed map entry %d provenance = (%v, %q), want (%v, %q)", index, got.Map[index].KeySpan, got.Map[index].KeySourcePath, entry.KeySpan, declaration.SourcePath)
		}
		if source[entry.KeySpan.Start:entry.KeySpan.End] == "" {
			t.Fatalf("entry %d has an empty key span", index)
		}
	}
}

func TestTypedEvaluatorSupportsImportedEmptyListInRecord(t *testing.T) {
	t.Parallel()

	files := fstest.MapFS{
		"chart.mcl": &fstest.MapFile{Data: []byte("export let apiVersions: List<String> = []\n")},
	}
	source := "import \"./chart.mcl\" as chart\nlet options =\n  apiVersions: chart.apiVersions\nemit options.apiVersions\n"
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: ProjectInput{ProjectRoot: "/virtual-project", Entrypoint: "main.mcl", FS: files, Source: new(source)}}); err != nil {
		t.Fatal(err)
	}
}

func TestTypedEvaluatorSupportsImportedEmptyMapInRecord(t *testing.T) {
	t.Parallel()

	files := fstest.MapFS{
		"chart.mcl": &fstest.MapFile{Data: []byte("export let selector: Map<String, Any> = {}\n")},
	}
	source := "import \"./chart.mcl\" as chart\nlet options =\n  selector: chart.selector\nemit options.selector\n"
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: ProjectInput{ProjectRoot: "/virtual-project", Entrypoint: "main.mcl", FS: files, Source: new(source)}}); err != nil {
		t.Fatal(err)
	}
}

func TestTypedEvaluatorPropagatesExpectedTypeToEmptyNodeConfigFields(t *testing.T) {
	t.Parallel()

	const source = `type NodeConfigBody =
  metadata: Map<String, Any>
  nodeSelector: Map<String, String>
  tolerations: List<Map<String, Any>>
type NodeConfig = Node<NodeConfigBody>
let config: NodeConfig = node:
  metadata:
    name: "default"
  nodeSelector: {}
  tolerations: []
fn newNodeConfig() -> NodeConfig:
  node:
    metadata:
      name: "default"
    nodeSelector: {}
    tolerations: []
emit config
emit newNodeConfig()
`
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: "main.mcl", Source: new(source)}}); err != nil {
		t.Fatalf("Evaluate() error = %v, want empty nodeConfig collections to inherit their declared field types", err)
	}
	invalidSource := strings.Replace(source, "nodeSelector: {}", "nodeSelector: {worker: 1}", 1)
	if _, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: "invalid.mcl", Source: new(invalidSource)}}); err == nil {
		t.Fatal("Evaluate() accepted a nonempty field with a value incompatible with its declared type")
	}
}

func TestTypedEvaluatorPropagatesExpectedTypeThroughNestedListAndNode(t *testing.T) {
	t.Parallel()
	stringType := ResolvedType{Name: typeString}
	mapType := ResolvedType{Name: typeMap, Element: &stringType}
	nodeType := ResolvedType{Name: typeNode, Arguments: []ResolvedType{mapType}}
	listType := ResolvedType{Name: typeList, Element: &nodeType}

	for _, test := range []struct {
		name    string
		source  string
		support bool
	}{
		{name: "unknown reference", source: "let values =\n  - value: unresolved\n", support: true},
		{name: "incompatible scalar", source: "let values =\n  - value: 1\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			module, err := ParseAST(test.source)
			if err != nil {
				t.Fatal(err)
			}
			expression := module.Nodes[0].(*LetDeclaration).Expression
			list, ok := expression.(*ListExpr)
			if !ok || len(list.Items) != 1 {
				t.Fatalf("expression = %#v, want one-item ListExpr", expression)
			}
			list.Items[0] = &NodeExpr{ExprBase: ExprBase{Span: list.Items[0].ExprSpan()}, Body: list.Items[0]}
			unit := &typedUnit{}
			_, supported := typeExpressionWithInferredExpected(unit, expression, listType, typedEvaluationContext{})
			if supported != test.support {
				t.Fatalf("typeExpressionWithInferredExpected() supported = %t, want %t", supported, test.support)
			}
		})
	}
}

func TestTypedEvaluatorUsesBuiltinKubernetesSchemaForNodeLiterals(t *testing.T) {
	t.Parallel()

	const pod = `let pod = node:
  apiVersion: "v1"
  kind: "Pod"
  metadata:
    name: "sample"
  spec:
    containers:
      - name: "app"
        image: "nginx"
        resources:
          requests:
            cpu: "100m"
            memory: "64Mi"
emit pod
`
	const nestedPod = `let pods =
  -
    node:
      apiVersion: "v1"
      kind: "Pod"
      metadata:
        name: "sample"
      spec:
        containers:
          - name: "app"
            image: "nginx"
            resources:
              requests:
                cpu: 100
emit pods
`
	const podWithDynamicallyTypedResources = `let resourceValues: Map<String, Any> =
  requests:
    cpu: "100m"
let pod = node:
  apiVersion: "v1"
  kind: "Pod"
  metadata:
    name: "sample"
  spec:
    containers:
      - name: "app"
        image: "nginx"
        resources: resourceValues
`
	const podWithSpreadContainer = `let pod = node:
  apiVersion: "v1"
  kind: "Pod"
  metadata:
    name: "sample"
  spec:
    containers: [...[
      {
        name: "app",
        image: "nginx",
        resources: {
          requests: {
            cpu: 100,
          },
        },
      },
    ]]
`
	tests := []struct {
		name       string
		source     string
		wantErr    bool
		wantDetail string
		wantSpan   string
	}{
		{name: "valid nested pod", source: pod},
		{name: "invalid emitted nested pod", source: nestedPod, wantErr: true, wantDetail: "kubernetes resource Pod", wantSpan: "100"},
		{name: "incompatible nested resource", source: strings.Replace(strings.Replace(pod, `cpu: "100m"`, `cpu: 100`, 1), "emit pod\n", "", 1), wantErr: true, wantDetail: "kubernetes resource Pod", wantSpan: "100"},
		{name: "unknown nested field", source: strings.Replace(strings.Replace(pod, "requests:", "unknownResourceField: \"value\"\n          requests:", 1), "emit pod\n", "", 1), wantErr: true, wantDetail: "unknown field", wantSpan: `"value"`},
		{name: "dynamically typed nested Map", source: podWithDynamicallyTypedResources},
		{name: "invalid spread container", source: podWithSpreadContainer, wantErr: true, wantDetail: "kubernetes resource Pod", wantSpan: "100"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: "main.mcl", Source: new(test.source)}})
			if !test.wantErr {
				if err != nil {
					t.Fatalf("Evaluate() error = %v, want valid Pod", err)
				}

				return
			}
			if err == nil {
				t.Fatal("Evaluate() succeeded, want a built-in Kubernetes schema diagnostic")
			}
			diagnostic, ok := errors.AsType[SourceDiagnosticError](err)
			if !ok {
				t.Fatalf("Evaluate() error = %T %v, want a source diagnostic", err, err)
			}
			if diagnostic.Code != "MCL-K8S" || !strings.Contains(diagnostic.Message, test.wantDetail) || test.source[diagnostic.Span.Start:diagnostic.Span.End] != test.wantSpan {
				t.Fatalf("diagnostic = %#v, source span = %q; want MCL-K8S message containing %q at %q", diagnostic, test.source[diagnostic.Span.Start:diagnostic.Span.End], test.wantDetail, test.wantSpan)
			}
		})
	}
}

func TestFunctionLocalBindingsAreAvailableDuringTypedLowering(t *testing.T) {
	t.Parallel()

	const source = `export fn doublePlusOne(x: Int) -> Int:
  let y = x + 1
  y * 2

emit doublePlusOne(3)
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: "main.mcl", Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want function-local bindings to be available while lowering expressions", err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(output); !strings.Contains(got, "8") {
		t.Fatalf("Render() = %s, want the function result 8", output)
	}
}

func TestImportedFunctionLocalAnnotationUsesDefiningTypeScope(t *testing.T) {
	t.Parallel()

	files := fstest.MapFS{
		"lib.mcl": &fstest.MapFile{Data: []byte(`type Local = { value: String }
export fn read() -> String:
  let item: Local = { value: "ok" }
  item.value
`)},
	}
	const source = `import "./lib.mcl" as lib
emit lib.read()
`
	evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: ProjectInput{ProjectRoot: "/virtual-project", Entrypoint: "main.mcl", FS: files, Source: new(source)}})
	if err != nil {
		t.Fatalf("Evaluate() error = %v, want imported local annotations to use their defining type scope", err)
	}
	bundle := evaluated.Bundle
	output, err := Render(bundle)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(output), `"ok"`) {
		t.Fatalf("Render() = %s, want the imported function result", output)
	}
}

func TestTypePrimitiveMapWithDynamicKeysFallbackBoundaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		source string
	}{
		{name: "runtime key", source: "let value =\n  [name]: \"api\"\n"},
		{name: "heterogeneous values", source: "let value =\n  [\"na\" + \"me\"]: \"api\"\n  [\"po\" + \"rt\"]: 8080\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			module, err := ParseAST(test.source)
			if err != nil {
				t.Fatal(err)
			}
			expression := module.Nodes[0].(*LetDeclaration).Expression
			inferred, _, err := inferStaticExprType(expression, nil, nil)
			if err != nil {
				t.Fatalf("inferStaticExprType() error = %v", err)
			}
			if _, ok := typeExpression(expression, inferred); ok {
				t.Fatal("typeExpression() lowered a dynamic key outside the supported constant String boundary")
			}
		})
	}
}

func TestTypePrimitiveMapWithConstantDynamicKeyPreservesDuplicateDiagnostic(t *testing.T) {
	t.Parallel()

	_, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: "main.mcl", Source: new("let value =\n  [\"na\" + \"me\"]: \"api\"\n  name: \"worker\"\nemit value\n")}})
	if err == nil || !strings.Contains(err.Error(), `duplicate key "name" after dynamic key evaluation`) {
		t.Fatalf("Evaluate() error = %v, want duplicate dynamic key diagnostic", err)
	}
}

func TestTypePrimitiveConditionalMapExpression(t *testing.T) {
	t.Parallel()

	module, err := ParseAST("let value =\n  if true:\n    name: \"api\"\n  else:\n    name: \"worker\"\n")
	if err != nil {
		t.Fatal(err)
	}
	declaration, ok := module.Nodes[0].(*LetDeclaration)
	if !ok || declaration.Expression == nil {
		t.Fatal("ParseAST() did not produce a let expression")
	}
	inferred, known, err := inferStaticExprType(declaration.Expression, nil, nil)
	if err != nil || !known {
		t.Fatalf("inferStaticExprType() = (%v, %v), want a known type", inferred, err)
	}

	typed, ok := typeExpression(declaration.Expression, inferred)
	if !ok {
		t.Fatal("typeExpression() did not lower a primitive map conditional")
	}
	valueRuntime, err := evaluateRuntimeExpression(typed, &EvaluationState{})
	if err != nil {
		t.Fatal(err)
	}
	value, err := runtimeValueToValue(valueRuntime)
	if err != nil {
		t.Fatal(err)
	}
	if value.Kind != Map || len(value.Map) != 1 || value.Map[0].Key != "name" || value.Map[0].Value.Kind != String || value.Map[0].Value.Text != "api" {
		t.Fatalf("typed expression value = %#v, want a map containing name = api", value)
	}
}

func TestTypePrimitiveConditionalExpressionWithDifferentScalarBranches(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		condition string
		wantKind  Kind
		wantText  string
	}{
		{name: "then integer", condition: "true", wantKind: Integer, wantText: "42"},
		{name: "else string", condition: falseLiteral, wantKind: String, wantText: "worker"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			source := "let value =\n  if " + test.condition + ":\n    42\n  else:\n    \"worker\"\n"
			module, err := ParseAST(source)
			if err != nil {
				t.Fatal(err)
			}
			declaration := module.Nodes[0].(*LetDeclaration)
			expression := declaration.Expression
			inferred, known, err := inferStaticExprType(expression, nil, nil)
			if err != nil || !known {
				t.Fatalf("inferStaticExprType() = (%v, %v), want a known union type", inferred, err)
			}
			typed, ok := typeExpression(expression, inferred)
			if !ok {
				t.Fatal("typeExpression() did not lower a conditional with different primitive scalar branches")
			}
			typedNode, ok := typed.node()
			if !ok {
				t.Fatal("typeExpression() returned an invalid node reference")
			}
			thenNode, thenOK := typed.Unit.node(typedNode.thenBranch.id)
			elseNode, elseOK := typed.Unit.node(typedNode.elseBranch.id)
			if typedNode.kind != typedExpressionConditional || !typedNode.thenBranch.present || !thenOK || thenNode.kind != typedExpressionInteger || thenNode.text != "42" || !typedNode.elseBranch.present || !elseOK || elseNode.kind != typedExpressionString || elseNode.text != "worker" {
				t.Fatalf("typed branches = (%#v, %#v), want integer 42 and string worker", thenNode, elseNode)
			}
			conditional := expression.(*ConditionalExpr)
			if typedNode.span != expression.ExprSpan() || thenNode.span != conditional.Then.ExprSpan() || elseNode.span != conditional.Else.ExprSpan() {
				t.Fatalf("typed spans = (%v, %v, %v), want source expression and branch spans", typedNode.span, thenNode.span, elseNode.span)
			}

			gotRuntime, err := evaluateRuntimeExpression(typed, &EvaluationState{SourcePath: declaration.SourcePath})
			if err != nil {
				t.Fatal(err)
			}
			got, err := runtimeValueToValue(gotRuntime)
			if err != nil {
				t.Fatal(err)
			}
			if got.Kind != test.wantKind || got.Text != test.wantText {
				t.Fatalf("typed conditional result = (%v, %q), want (%v, %q)", got.Kind, got.Text, test.wantKind, test.wantText)
			}
		})
	}
}

func TestEvaluateConditionalListWithEmptyBranch(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name        string
		enabled     string
		thenBranch  string
		elseBranch  string
		wantEmitted int
	}{
		{name: "then-resource", enabled: "true", thenBranch: secretListItem, elseBranch: emptyListBranch, wantEmitted: 1},
		{name: "else-empty", enabled: falseLiteral, thenBranch: secretListItem, elseBranch: emptyListBranch},
		{name: "then-empty", enabled: "true", thenBranch: emptyListBranch, elseBranch: secretListItem},
		{name: "else-resource", enabled: falseLiteral, thenBranch: emptyListBranch, elseBranch: secretListItem, wantEmitted: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			source := "let profile =\n  cloudflareOriginCert: " + test.enabled + "\n" +
				"let secret = node:\n  apiVersion: \"v1\"\n  kind: \"Secret\"\n  metadata:\n    name: \"cloudflare-origin-cert\"\n" +
				"let extraResources =\n  if profile.cloudflareOriginCert:\n" + test.thenBranch + "\n  else:\n" + test.elseBranch + "\n" +
				"emit each extraResources\n"
			evaluated, err := Evaluate(t.Context(), EvaluationRequest{Input: FileInput{Path: "main.mcl", Source: new(source)}})
			if err != nil {
				t.Fatal(err)
			}
			bundle := evaluated.Bundle
			if got := len(bundle.Artifacts); got != test.wantEmitted {
				t.Fatalf("conditional resource count = %d, want %d", got, test.wantEmitted)
			}
			if test.wantEmitted == 1 {
				kind := ""
				resource := nodeContents(bundle.Artifacts[0].Value)
				for _, entry := range resource.Map {
					if entry.Key == "kind" {
						kind = entry.Value.Text
					}
				}
				if kind != "Secret" {
					t.Fatalf("conditional resource kind = %q, want Secret", kind)
				}
			}
		})
	}
}

func TestTypePrimitiveConditionalExpressionRejectsMismatchedScalarUnion(t *testing.T) {
	t.Parallel()

	module, err := ParseAST("let value =\n  if true:\n    42\n  else:\n    \"worker\"\n")
	if err != nil {
		t.Fatal(err)
	}
	expression := module.Nodes[0].(*LetDeclaration).Expression
	wrongInferred := ResolvedType{Options: []ResolvedType{{Name: typeInt}, {Name: typeBool}}}
	if _, ok := typeExpression(expression, wrongInferred); ok {
		t.Fatal("typeExpression() lowered scalar branches against an unrelated inferred union")
	}
}

func TestTypeNestedPrimitiveMapAndListIndexAccess(t *testing.T) {
	t.Parallel()

	module, err := ParseAST("let value =\n  metadata:\n    ports:\n      - 8080\n")
	if err != nil {
		t.Fatal(err)
	}
	declaration, ok := module.Nodes[0].(*LetDeclaration)
	if !ok || declaration.Expression == nil {
		t.Fatal("ParseAST() did not produce a map expression")
	}

	mapExpression := declaration.Expression
	metadataKey := &StringExpr{Value: metadataFieldName}
	metadataAccess := &IndexExpr{Base: mapExpression, Key: metadataKey}
	portsKey := &StringExpr{Value: "ports"}
	portsAccess := &IndexExpr{Base: metadataAccess, Key: portsKey}
	index := &IntegerExpr{Value: "0"}
	listAccess := &IndexExpr{Base: portsAccess, Key: index}

	inferred, known, err := inferStaticExprType(listAccess, nil, nil)
	if err != nil || !known {
		t.Fatalf("inferStaticExprType() = (%v, %v), want a known type", inferred, err)
	}
	typed, ok := typeExpression(listAccess, inferred)
	if !ok {
		t.Fatal("typeExpression() did not lower nested Map and List index access")
	}
	valueRuntime, err := evaluateRuntimeExpression(typed, &EvaluationState{})
	if err != nil {
		t.Fatal(err)
	}
	value, err := runtimeValueToValue(valueRuntime)
	if err != nil {
		t.Fatal(err)
	}
	if value.Kind != Integer || value.Text != "8080" {
		t.Fatalf("typed expression value = %#v, want integer 8080", value)
	}
}

func TestTypeNestedConditionalMapExpression(t *testing.T) {
	t.Parallel()

	module, err := ParseAST("let value =\n  if true:\n    metadata:\n      name: \"api\"\n  else:\n    metadata:\n      name: \"worker\"\n")
	if err != nil {
		t.Fatal(err)
	}
	declaration, ok := module.Nodes[0].(*LetDeclaration)
	if !ok || declaration.Expression == nil {
		t.Fatal("ParseAST() did not produce a let expression")
	}
	inferred, known, err := inferStaticExprType(declaration.Expression, nil, nil)
	if err != nil || !known {
		t.Fatalf("inferStaticExprType() = (%v, %v), want a known type", inferred, err)
	}

	typed, ok := typeExpression(declaration.Expression, inferred)
	if !ok {
		t.Fatal("typeExpression() did not lower a nested map conditional")
	}
	valueRuntime, err := evaluateRuntimeExpression(typed, &EvaluationState{})
	if err != nil {
		t.Fatal(err)
	}
	value, err := runtimeValueToValue(valueRuntime)
	if err != nil {
		t.Fatal(err)
	}
	if value.Kind != Map || len(value.Map) != 1 || value.Map[0].Key != "metadata" || value.Map[0].Value.Kind != Map || len(value.Map[0].Value.Map) != 1 || value.Map[0].Value.Map[0].Key != "name" || value.Map[0].Value.Map[0].Value.Kind != String || value.Map[0].Value.Map[0].Value.Text != "api" {
		t.Fatalf("typed expression value = %#v, want metadata.name = api", value)
	}
}

func TestTypeConditionalMapWithPrimitiveListField(t *testing.T) {
	t.Parallel()

	module, err := ParseAST("let value =\n  if true:\n    metadata:\n      ports:\n        - 8080\n  else:\n    metadata:\n      ports:\n        - 9090\n")
	if err != nil {
		t.Fatal(err)
	}
	declaration, ok := module.Nodes[0].(*LetDeclaration)
	if !ok || declaration.Expression == nil {
		t.Fatal("ParseAST() did not produce a let expression")
	}
	inferred, known, err := inferStaticExprType(declaration.Expression, nil, nil)
	if err != nil || !known {
		t.Fatalf("inferStaticExprType() = (%v, %v), want a known type", inferred, err)
	}

	typed, ok := typeExpression(declaration.Expression, inferred)
	if !ok {
		t.Fatal("typeExpression() did not lower a conditional Map with a primitive List field")
	}
	valueRuntime, err := evaluateRuntimeExpression(typed, &EvaluationState{})
	if err != nil {
		t.Fatal(err)
	}
	value, err := runtimeValueToValue(valueRuntime)
	if err != nil {
		t.Fatal(err)
	}
	if value.Kind != Map || len(value.Map) != 1 || value.Map[0].Key != "metadata" || value.Map[0].Value.Kind != Map || len(value.Map[0].Value.Map) != 1 || value.Map[0].Value.Map[0].Key != "ports" || value.Map[0].Value.Map[0].Value.Kind != List || len(value.Map[0].Value.Map[0].Value.List) != 1 || value.Map[0].Value.Map[0].Value.List[0].Kind != Integer || value.Map[0].Value.Map[0].Value.List[0].Text != "8080" {
		t.Fatalf("typed expression value = %#v, want metadata.ports = [8080]", value)
	}
}

func TestTypeConditionalMapWithNestedPrimitiveListField(t *testing.T) {
	t.Parallel()

	module, err := ParseAST("let value =\n  if true:\n    ports:\n      -\n        - 8080\n      -\n        - 8081\n  else:\n    ports:\n      -\n        - 9090\n      -\n        - 9091\n")
	if err != nil {
		t.Fatal(err)
	}
	declaration, ok := module.Nodes[0].(*LetDeclaration)
	if !ok || declaration.Expression == nil {
		t.Fatal("ParseAST() did not produce a let expression")
	}
	inferred, known, err := inferStaticExprType(declaration.Expression, nil, nil)
	if err != nil || !known {
		t.Fatalf("inferStaticExprType() = (%v, %v), want a known type", inferred, err)
	}

	typed, ok := typeExpression(declaration.Expression, inferred)
	if !ok {
		t.Fatal("typeExpression() did not lower a conditional Map with a nested primitive List field")
	}
	valueRuntime, err := evaluateRuntimeExpression(typed, &EvaluationState{})
	if err != nil {
		t.Fatal(err)
	}
	value, err := runtimeValueToValue(valueRuntime)
	if err != nil {
		t.Fatal(err)
	}
	if value.Kind != Map || len(value.Map) != 1 || value.Map[0].Key != "ports" || value.Map[0].Value.Kind != List || len(value.Map[0].Value.List) != 2 || value.Map[0].Value.List[0].Kind != List || len(value.Map[0].Value.List[0].List) != 1 || value.Map[0].Value.List[0].List[0].Kind != Integer || value.Map[0].Value.List[0].List[0].Text != "8080" {
		t.Fatalf("typed expression value = %#v, want ports = [[8080], [8081]]", value)
	}
}

func TestTypeConditionalMapWithMismatchedNestedListShapeFallsBack(t *testing.T) {
	t.Parallel()

	module, err := ParseAST("let value =\n  if true:\n    ports:\n      -\n        - 8080\n  else:\n    ports:\n      - 9090\n")
	if err != nil {
		t.Fatal(err)
	}
	declaration, ok := module.Nodes[0].(*LetDeclaration)
	if !ok || declaration.Expression == nil {
		t.Fatal("ParseAST() did not produce a let expression")
	}
	inferred, known, err := inferStaticExprType(declaration.Expression, nil, nil)
	if err != nil || !known {
		t.Fatalf("inferStaticExprType() = (%v, %v), want a known type", inferred, err)
	}

	if _, ok := typeExpression(declaration.Expression, inferred); ok {
		t.Fatal("typeExpression() lowered conditional Maps with mismatched nested List shapes")
	}
}
