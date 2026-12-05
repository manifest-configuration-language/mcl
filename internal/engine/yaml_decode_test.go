package engine

import (
	"bytes"
	"strings"
	"testing"
)

func TestDecodeRuntimeYAMLDocumentsPreservesSourceSpans(t *testing.T) {
	t.Parallel()

	source := strings.Join([]string{
		"plain: value",
		`"😀": 'x''y'`,
		`escaped: "a\"b"`,
		"multi: |",
		"  line1",
		"  line2",
		"---",
		"- second-doc",
		"",
	}, "\r\n")

	bundle, err := decodeRuntimeYAMLDocuments([]byte(source), "values.yaml")
	if err != nil {
		t.Fatalf("decodeRuntimeYAMLDocuments() error = %v", err)
	}
	if len(bundle.List) != 2 {
		t.Fatalf("got %d documents, want 2", len(bundle.List))
	}

	doc0 := bundle.List[0]
	if got := source[doc0.Map[0].KeySpan.Start:doc0.Map[0].KeySpan.End]; got != "plain" {
		t.Errorf("plain key span text = %q, want %q", got, "plain")
	}
	if got := source[doc0.Map[0].Value.Value.Span.Start:doc0.Map[0].Value.Value.Span.End]; got != "value" {
		t.Errorf("plain value span text = %q, want %q", got, "value")
	}
	if got := source[doc0.Map[1].KeySpan.Start:doc0.Map[1].KeySpan.End]; got != `"😀"` {
		t.Errorf("unicode key span text = %q, want %q", got, `"😀"`)
	}
	if got := source[doc0.Map[1].Value.Value.Span.Start:doc0.Map[1].Value.Value.Span.End]; got != `'x''y'` {
		t.Errorf("single-quoted value span text = %q, want %q", got, `'x''y'`)
	}
	if got := source[doc0.Map[2].Value.Value.Span.Start:doc0.Map[2].Value.Value.Span.End]; got != `"a\"b"` {
		t.Errorf("double-quoted escaped value span text = %q, want %q", got, `"a\"b"`)
	}
	if got := source[doc0.Map[3].Value.Value.Span.Start:doc0.Map[3].Value.Value.Span.End]; got != "multi: |" {
		t.Errorf("multiline scalar span text = %q, want %q", got, "multi: |")
	}

	doc1 := bundle.List[1]
	if len(doc1.List) != 1 {
		t.Fatalf("doc1 got %d items, want 1", len(doc1.List))
	}
	if got := source[doc1.List[0].Value.Span.Start:doc1.List[0].Value.Span.End]; got != "second-doc" {
		t.Errorf("second-doc item span text = %q, want %q", got, "second-doc")
	}
}

func TestSourceLineSpanHandlesEdgeCases(t *testing.T) {
	t.Parallel()

	source := []byte("first\r\n\r\nthird\n")
	if _, ok := sourceLineSpan(source, 0); ok {
		t.Error("sourceLineSpan(0) succeeded, want false")
	}
	if span, ok := sourceLineSpan(source, 1); !ok || string(source[span.Start:span.End]) != "first" {
		t.Errorf("sourceLineSpan(1) = (%+v, %v), want %q", span, ok, "first")
	}
	if _, ok := sourceLineSpan(source, 2); ok {
		t.Error("sourceLineSpan(2) on empty CRLF line succeeded, want false")
	}
	if span, ok := sourceLineSpan(source, 3); !ok || string(source[span.Start:span.End]) != "third" {
		t.Errorf("sourceLineSpan(3) = (%+v, %v), want %q", span, ok, "third")
	}
	if _, ok := sourceLineSpan(source, 4); ok {
		t.Error("sourceLineSpan(4) on trailing newline succeeded, want false")
	}
	if _, ok := sourceLineSpan(source, 5); ok {
		t.Error("sourceLineSpan(5) out of range succeeded, want false")
	}
}

func benchmarkYAMLSequence(lines int) []byte {
	var builder bytes.Buffer
	builder.Grow(lines * len("- item\n"))
	for range lines {
		builder.WriteString("- item\n")
	}

	return builder.Bytes()
}

func BenchmarkDecodeRuntimeYAMLDocuments10kLines(b *testing.B) {
	source := benchmarkYAMLSequence(10_000)
	for b.Loop() {
		result, err := decodeRuntimeYAMLDocuments(source, "large.yaml")
		if err != nil {
			b.Fatal(err)
		}
		if len(result.List) != 1 || len(result.List[0].List) != 10_000 {
			b.Fatalf("unexpected decoded length: %d", len(result.List))
		}
	}
}

func BenchmarkDecodeRuntimeYAMLDocuments20kLines(b *testing.B) {
	source := benchmarkYAMLSequence(20_000)
	for b.Loop() {
		result, err := decodeRuntimeYAMLDocuments(source, "large.yaml")
		if err != nil {
			b.Fatal(err)
		}
		if len(result.List) != 1 || len(result.List[0].List) != 20_000 {
			b.Fatalf("unexpected decoded length: %d", len(result.List))
		}
	}
}
