package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sourcepkg "github.com/manifest-configuration-language/mcl/internal/source"
)

func writeTestInput(t *testing.T, dir, name, data string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestFormatRejectsCheckAndWriteBeforeTouchingFile(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"let value =\n    key: 1\nemit value\n", "emit 1\n"} {
		path := writeTestInput(t, t.TempDir(), "main.mcl", input)
		before, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, flags := range [][]string{{"-w", "--check"}, {"--check", "--write"}} {
			if err := run(t.Context(), []string{"fmt", flags[0], path, flags[1]}); err == nil || !strings.Contains(err.Error(), "flags") {
				t.Fatalf("expected flags error, got %v", err)
			}
			after, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil || string(data) != input || !os.SameFile(before, after) || before.Mode() != after.Mode() {
				t.Fatalf("rejected command changed file, err=%v", err)
			}
		}
	}
}

func TestExplainHidesParameterSourceLines(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := writeTestInput(t, root, "main.mcl", `param env: String
param unrelated: String
param owner: String
let config =
  apiVersion: "v1"
  kind: "ConfigMap"
  metadata:
    name: owner
  data:
    name: env
emit config
`)
	input := writeTestInput(t, root, "parameters", `{"env":"dev","unrelated":"DO_NOT_DISPLAY"}`)
	other := writeTestInput(t, root, "owner", `{"owner":"demo"}`)
	for _, file := range []string{input, relativeInput(t, input)} {
		command := newRootCommand([]string{"explain", path, "--parameter-file", file, "--parameter-file", other, "--api-version", "v1", "--kind", "ConfigMap", "--name", "demo", "--path", "/data/name"})
		var out bytes.Buffer
		command.SetOut(&out)
		if err := command.ExecuteContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		if text := out.String(); !strings.Contains(text, "dev") || !strings.Contains(text, "parameters:1:") || strings.Contains(text, "DO_NOT_DISPLAY") || !strings.Contains(text, "name: env") {
			t.Fatalf("unexpected explain output: %s", text)
		}
	}
}

func relativeInput(t *testing.T, path string) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	result, err := filepath.Rel(dir, path)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestParameterRuleDiagnosticsAreSafeAndComplete(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := writeTestInput(t, root, "main.mcl", `param token: String
param unrelated: String
rule valid(value: String):
  require value == "expected"
  require "second" == value message "check the supplied token"
emit "result"
validate value token using valid
`)
	good := writeTestInput(t, root, "valid.mcl", "param token: String\nparam unrelated: String\nemit \"unchanged\"\n")
	file := writeTestInput(t, root, "input", `{"token":"DEMO_TOKEN","unrelated":"UNRELATED_SECRET"}`)
	for _, args := range [][]string{
		{"check", path, "--parameter-file", file},
		{"render", path, "--parameter-file", file},
		{"diff", path, good, "--parameter-file", file},
		{"diff", good, path, "--parameter-file", file},
		{"check", path, "--parameter", `token="DEMO_TOKEN"`, "--parameter", `unrelated="UNRELATED_SECRET"`},
	} {
		err := run(t.Context(), args)
		got := sourcepkg.CollectDiagnostics(err)
		if len(got) != 2 {
			t.Fatalf("want two diagnostics, got %v", err)
		}
		for _, d := range got {
			var out bytes.Buffer
			writeSourceDiagnostic(&out, d, map[string]indexedSource{})
			if d.Code != "E501" || !d.OmitSourceSnippet || !strings.Contains(d.Message, "<redacted>") || len(d.Related) != 1 {
				t.Fatalf("unexpected diagnostic: %+v", d)
			}
			text := out.String() + d.Cause.Error() + err.Error()
			if strings.Contains(text, "DEMO_TOKEN") || strings.Contains(text, "UNRELATED_SECRET") {
				t.Fatal("diagnostic exposed parameter values")
			}
		}
	}
}

func TestNestedRuleProtectsParametersAndKeepsPublicActual(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source := `param inputs: Map<String, String>
rule child(token: String):
  require token == "ok" message "invalid token"
rule parent(values: Map<String, String>):
  require child(values.token)
emit 1
validate value inputs using parent
`
	bad := writeTestInput(t, root, "bad.mcl", source)
	good := writeTestInput(t, root, "valid.mcl", "param inputs: Map<String, String>\nemit inputs.token\n")
	file := writeTestInput(t, root, "params", `{"inputs":{"token":"private-value","other":"unrelated-private-value"}}`)
	for _, args := range [][]string{{"render", bad}, {"diff", good, bad}, {"diff", bad, good}} {
		err := run(t.Context(), append(args, "--parameter-file", file))
		ds := sourcepkg.CollectDiagnostics(err)
		if len(ds) != 1 || ds[0].Code != "E501" || !ds[0].OmitSourceSnippet || !strings.Contains(ds[0].DisplayMessage(), "invalid token") || !strings.Contains(ds[0].Message, "<redacted>") || strings.Contains(err.Error()+ds[0].Cause.Error(), "private-value") {
			t.Fatalf("nested failure: %v, %+v", err, ds)
		}
	}
	public := writeTestInput(t, root, "public.mcl", strings.Replace(source, "param inputs: Map<String, String>", "let inputs: Map<String, String> =\n  token: \"public-value\"", 1))
	err := run(t.Context(), []string{"check", public})
	if err == nil || !strings.Contains(err.Error(), "public-value") {
		t.Fatalf("public actual: %v", err)
	}
}

func TestLintUsesPreludeAndExplicitModules(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := writeTestInput(t, root, "main.mcl", "emit len(clone([\"abc\"]))\n")
	if err := run(t.Context(), []string{"lint", "--deny-warnings", path}); err != nil {
		t.Fatal(err)
	}
}
