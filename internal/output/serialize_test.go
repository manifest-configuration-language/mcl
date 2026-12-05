package output

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/manifest-configuration-language/mcl/internal/source"
	"github.com/manifest-configuration-language/mcl/internal/value"
)

func TestValidateOutputValue(t *testing.T) {
	t.Parallel()

	ruleValue := value.Value{Kind: value.Rule, Text: "must_be_valid", SourcePath: "main.mcl", Span: source.Span{Start: 1, End: 5}}
	unresolved := value.Value{Kind: value.Replacement, Text: "ref(missing)", SourcePath: "main.mcl", Span: source.Span{Start: 6, End: 18}}
	emptyNode := value.Value{Kind: value.Node, Text: "node"}

	valid := []struct {
		name  string
		value value.Value
	}{
		{name: "null", value: value.Value{Kind: value.Null}},
		{name: "bool", value: value.Value{Kind: value.Bool, Bool: true}},
		{name: "integer", value: value.Value{Kind: value.Integer, Text: "-123456789012345678901234567890"}},
		{name: "decimal", value: value.Value{Kind: value.Decimal, Text: "0.100000000000000001"}},
		{name: "decimal exponent", value: value.Value{Kind: value.Decimal, Text: "1.5e-10"}},
		{name: "string", value: value.Value{Kind: value.String, Text: "hello"}},
		{name: "nested containers", value: value.Value{
			Kind: value.Map,
			Map: []value.Entry{
				{Key: "list", Value: value.Value{Kind: value.List, List: []value.Value{{Kind: value.Node, Base: &value.Value{Kind: value.Integer, Text: "42"}}}}},
				{Key: "bundle", Value: value.Value{Kind: value.AdapterBundle, List: []value.Value{{Kind: value.Null}}}},
			},
		}},
	}
	for _, tc := range valid {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			t.Parallel()
			if err := ValidateOutputValue(tc.value); err != nil {
				t.Fatalf("ValidateOutputValue() error = %v", err)
			}
		})
	}

	invalid := []struct {
		name      string
		value     value.Value
		wantError string
		wantSpan  source.Span
	}{
		{name: "rule", value: ruleValue, wantError: "rule values cannot be emitted", wantSpan: ruleValue.Span},
		{name: "nested rule", value: value.Value{
			Kind:       value.Map,
			SourcePath: "main.mcl",
			Span:       source.Span{Start: 10, End: 20},
			Map:        []value.Entry{{Key: "r", Value: ruleValue}},
		}, wantError: "rule values cannot be emitted", wantSpan: ruleValue.Span},
		{name: "unresolved replacement", value: unresolved, wantError: "cannot render unresolved reference", wantSpan: unresolved.Span},
		{name: "function", value: value.Value{Kind: value.Function, Text: "fn"}, wantError: "cannot render unresolved reference"},
		{name: "lambda", value: value.Value{Kind: value.Lambda, Text: "lambda"}, wantError: "cannot render unresolved reference"},
		{name: "empty node", value: emptyNode, wantError: "cannot render unresolved reference"},
		{name: "invalid integer alpha", value: value.Value{Kind: value.Integer, Text: "abc"}, wantError: "invalid number"},
		{name: "invalid integer leading zero", value: value.Value{Kind: value.Integer, Text: "01"}, wantError: "invalid number"},
		{name: "invalid integer plus", value: value.Value{Kind: value.Integer, Text: "+1"}, wantError: "invalid number"},
		{name: "invalid integer decimal text", value: value.Value{Kind: value.Integer, Text: "1.5"}, wantError: "invalid integer"},
		{name: "invalid decimal NaN", value: value.Value{Kind: value.Decimal, Text: "NaN"}, wantError: "invalid number"},
		{name: "invalid decimal trailing dot", value: value.Value{Kind: value.Decimal, Text: "1."}, wantError: "invalid number"},
		{name: "invalid decimal leading dot", value: value.Value{Kind: value.Decimal, Text: ".5"}, wantError: "invalid number"},
	}
	for _, tc := range invalid {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateOutputValue(tc.value)
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("ValidateOutputValue() error = %v, want %q", err, tc.wantError)
			}
			if tc.wantSpan.End > tc.wantSpan.Start {
				diagnostic, ok := source.FromError(err)
				if !ok || diagnostic.Span != tc.wantSpan {
					t.Fatalf("diagnostic = %+v (ok=%v), want span %+v", diagnostic, ok, tc.wantSpan)
				}
			}
		})
	}
}

func TestRenderArtifactsAndJSONPreservePrecisionAndFormatting(t *testing.T) {
	t.Parallel()

	artifacts := []value.Artifact{
		{
			Value: value.Value{
				Kind: value.Map,
				Map: []value.Entry{
					{Key: "bigInt", Value: value.Value{Kind: value.Integer, Text: "123456789012345678901234567890"}},
					{Key: "precise", Value: value.Value{Kind: value.Decimal, Text: "0.100000000000000001"}},
					{Key: "exp", Value: value.Value{Kind: value.Decimal, Text: "1e-5"}},
					{Key: "html", Value: value.Value{Kind: value.String, Text: "<a&b>"}},
				},
			},
			Lifecycle: value.Lifecycle{Events: []string{PhaseMain}},
		},
	}

	yamlOut, err := RenderArtifacts(artifacts)
	if err != nil {
		t.Fatalf("RenderArtifacts() error = %v", err)
	}
	for _, want := range []string{"123456789012345678901234567890", "0.100000000000000001", "1e-5", `"<a&b>"`} {
		if !strings.Contains(string(yamlOut), want) {
			t.Fatalf("RenderArtifacts() missing %q in:\n%s", want, yamlOut)
		}
	}

	jsonOut, err := RenderArtifactsJSON(artifacts)
	if err != nil {
		t.Fatalf("RenderArtifactsJSON() error = %v", err)
	}
	wantJSON := "[\n  {\n    \"bigInt\": 123456789012345678901234567890,\n    \"precise\": 0.100000000000000001,\n    \"exp\": 1e-5,\n    \"html\": \"<a&b>\"\n  }\n]\n"
	if string(jsonOut) != wantJSON {
		t.Fatalf("RenderArtifactsJSON() =\n%q\nwant:\n%q", string(jsonOut), wantJSON)
	}

	var compact bytes.Buffer
	compact.WriteString("prefix:")
	if err := AppendJSONValue(&compact, artifacts[0].Value); err != nil {
		t.Fatalf("AppendJSONValue() error = %v", err)
	}
	wantCompact := `prefix:{"bigInt":123456789012345678901234567890,"precise":0.100000000000000001,"exp":1e-5,"html":"<a&b>"}`
	if compact.String() != wantCompact {
		t.Fatalf("AppendJSONValue() = %q, want %q", compact.String(), wantCompact)
	}

	emptyJSON, err := RenderArtifactsJSON(nil)
	if err != nil {
		t.Fatalf("RenderArtifactsJSON(nil) error = %v", err)
	}
	if string(emptyJSON) != "[]\n" {
		t.Fatalf("RenderArtifactsJSON(nil) = %q, want %q", string(emptyJSON), "[]\n")
	}
}

func TestOutputEncodersEnforceByteBudgetsAndBoundaries(t *testing.T) {
	t.Parallel()

	item := value.Value{
		Kind:       value.String,
		Text:       strings.Repeat("a", 20),
		SourcePath: "main.mcl",
		Span:       source.Span{Start: 5, End: 27},
	}
	escaped := value.Value{
		Kind:       value.String,
		Text:       strings.Repeat("\"\n", 12),
		SourcePath: "main.mcl",
		Span:       source.Span{Start: 30, End: 56},
	}

	repeatedArtifacts := []value.Artifact{{
		Value: value.Value{
			Kind:       value.Map,
			SourcePath: "main.mcl",
			Span:       source.Span{Start: 1, End: 29},
			Map: []value.Entry{
				{Key: "items", Value: value.Value{Kind: value.List, List: []value.Value{item, item, item, item}}},
			},
		},
	}}

	exactYAML, err := RenderArtifacts(repeatedArtifacts)
	if err != nil {
		t.Fatalf("RenderArtifacts() error = %v", err)
	}
	gotYAML, err := renderArtifactsWithBudget(repeatedArtifacts, newOutputBudget(int64(len(exactYAML))))
	if err != nil || !bytes.Equal(gotYAML, exactYAML) {
		t.Fatalf("renderArtifactsWithBudget(exact) = (%q, %v), want exact match", gotYAML, err)
	}
	_, err = renderArtifactsWithBudget(repeatedArtifacts, newOutputBudget(int64(len(exactYAML)-1)))
	if !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("renderArtifactsWithBudget(exact-1) error = %v, want ErrOutputLimitExceeded", err)
	}
	if diagnostic, ok := source.FromError(err); !ok || diagnostic.Path != "main.mcl" {
		t.Fatalf("renderArtifactsWithBudget(exact-1) diagnostic = (%+v, %v), want source location", diagnostic, ok)
	}

	exactJSON, err := RenderArtifactsJSON(repeatedArtifacts)
	if err != nil {
		t.Fatalf("RenderArtifactsJSON() error = %v", err)
	}
	gotJSON, err := renderArtifactsJSONWithBudget(repeatedArtifacts, newOutputBudget(int64(len(exactJSON))))
	if err != nil || !bytes.Equal(gotJSON, exactJSON) {
		t.Fatalf("renderArtifactsJSONWithBudget(exact) = (%q, %v), want exact match", gotJSON, err)
	}
	_, err = renderArtifactsJSONWithBudget(repeatedArtifacts, newOutputBudget(int64(len(exactJSON)-1)))
	if !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("renderArtifactsJSONWithBudget(exact-1) error = %v, want ErrOutputLimitExceeded", err)
	}
	if diagnostic, ok := source.FromError(err); !ok || diagnostic.Path != "main.mcl" || diagnostic.Span.End <= diagnostic.Span.Start {
		t.Fatalf("renderArtifactsJSONWithBudget(exact-1) diagnostic = (%+v, %v), want source location", diagnostic, ok)
	}
	_, err = renderArtifactsJSONWithBudget(repeatedArtifacts, newOutputBudget(100))
	if !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("renderArtifactsJSONWithBudget(100) error = %v, want ErrOutputLimitExceeded", err)
	}
	if diagnostic, ok := source.FromError(err); !ok || diagnostic.Span != item.Span {
		t.Fatalf("renderArtifactsJSONWithBudget(100) diagnostic = (%+v, %v), want item span %+v", diagnostic, ok, item.Span)
	}

	var compactBuf bytes.Buffer
	if err := AppendJSONValue(&compactBuf, repeatedArtifacts[0].Value); err != nil {
		t.Fatal(err)
	}
	var boundedBuf bytes.Buffer
	if err := appendJSONValueWithBudget(&boundedBuf, repeatedArtifacts[0].Value, newOutputBudget(int64(compactBuf.Len()))); err != nil || !bytes.Equal(boundedBuf.Bytes(), compactBuf.Bytes()) {
		t.Fatalf("appendJSONValueWithBudget(exact) = (%q, %v), want %q", boundedBuf.String(), err, compactBuf.String())
	}
	boundedBuf.Reset()
	err = appendJSONValueWithBudget(&boundedBuf, repeatedArtifacts[0].Value, newOutputBudget(int64(compactBuf.Len()-1)))
	if !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("appendJSONValueWithBudget(exact-1) error = %v, want ErrOutputLimitExceeded", err)
	}

	// Escaped string whose raw length (24) fits well inside budget (40),
	// but escaped YAML/JSON representation exceeds 40 bytes.
	escapedArtifact := []value.Artifact{{Value: escaped}}
	if _, err := renderArtifactsWithBudget(escapedArtifact, newOutputBudget(40)); !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("escaped YAML error = %v, want ErrOutputLimitExceeded", err)
	}
	if _, err := renderArtifactsJSONWithBudget(escapedArtifact, newOutputBudget(40)); !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("escaped JSON error = %v, want ErrOutputLimitExceeded", err)
	}
}

func TestOutputEncodersRejectOversizedSingleStringWithoutHugeAllocation(t *testing.T) {
	t.Parallel()

	oversized := value.Value{
		Kind:       value.String,
		Text:       strings.Repeat("x", 100<<20),
		SourcePath: "main.mcl",
		Span:       source.Span{Start: 1, End: 10},
	}
	if _, err := RenderArtifacts([]value.Artifact{{Value: oversized}}); !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("RenderArtifacts() error = %v, want ErrOutputLimitExceeded", err)
	}
	if _, err := RenderArtifactsJSON([]value.Artifact{{Value: oversized}}); !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("RenderArtifactsJSON() error = %v, want ErrOutputLimitExceeded", err)
	}
	var buffer bytes.Buffer
	if err := AppendJSONValue(&buffer, oversized); !errors.Is(err, ErrOutputLimitExceeded) {
		t.Fatalf("AppendJSONValue() error = %v, want ErrOutputLimitExceeded", err)
	}
	if buffer.Len() != 0 {
		t.Fatalf("AppendJSONValue() wrote %d bytes before failing, want 0", buffer.Len())
	}
}

func TestJSONEncoderRejectsInvalidUTF8(t *testing.T) {
	t.Parallel()

	invalid := value.Value{Kind: value.String, Text: string([]byte{0xff, 0xfe})}
	if _, err := RenderArtifactsJSON([]value.Artifact{{Value: invalid}}); err == nil {
		t.Fatal("RenderArtifactsJSON() succeeded on invalid UTF-8, want error")
	}
	var buffer bytes.Buffer
	if err := AppendJSONValue(&buffer, invalid); err == nil {
		t.Fatal("AppendJSONValue() succeeded on invalid UTF-8, want error")
	}
}
