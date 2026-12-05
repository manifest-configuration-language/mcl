package output

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/manifest-configuration-language/mcl/internal/source"
	values "github.com/manifest-configuration-language/mcl/internal/value"
	"go.yaml.in/yaml/v3"
)

// DefaultMaxOutputBytes bounds the encoded output size of a single rendered YAML or JSON payload.
const DefaultMaxOutputBytes int64 = 64 << 20

// ErrOutputLimitExceeded reports that encoded output exceeded the configured byte budget.
var ErrOutputLimitExceeded = errors.New("rendered output exceeds byte limit")

var jsonNumberPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

type outputBudget struct {
	limit   int64
	written int64
}

func newOutputBudget(limit int64) *outputBudget {
	if limit < 0 {
		limit = DefaultMaxOutputBytes
	}

	return &outputBudget{limit: limit}
}

func (budget *outputBudget) remaining() int64 {
	if budget == nil {
		return DefaultMaxOutputBytes
	}

	return max(budget.limit-budget.written, 0)
}

func (budget *outputBudget) checkAvailable(size int64) error {
	if budget == nil || size <= 0 {
		return nil
	}
	if size > budget.limit-budget.written {
		return fmt.Errorf("%w: exceeds the %d-byte limit", ErrOutputLimitExceeded, budget.limit)
	}

	return nil
}

func (budget *outputBudget) consume(size int64) error {
	if err := budget.checkAvailable(size); err != nil {
		return err
	}
	if budget != nil && size > 0 {
		budget.written += size
	}

	return nil
}

type limitedWriter struct {
	target   *bytes.Buffer
	budget   *outputBudget
	limitErr error
}

func (writer *limitedWriter) Write(data []byte) (int, error) {
	if err := writer.budget.consume(int64(len(data))); err != nil {
		writer.limitErr = err

		return 0, err
	}

	return writer.target.Write(data)
}

func (writer *limitedWriter) WriteByte(value byte) error {
	if err := writer.budget.consume(1); err != nil {
		writer.limitErr = err

		return err
	}

	return writer.target.WriteByte(value)
}

// stripTrailingNewlineWriter drops the single trailing newline emitted by jsontext.Encoder
// for compact single-value JSON output without buffering the whole payload.
type stripTrailingNewlineWriter struct {
	target         io.Writer
	pendingNewline bool
}

func (writer *stripTrailingNewlineWriter) Write(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if writer.pendingNewline {
		if _, err := writer.target.Write([]byte{'\n'}); err != nil {
			return 0, err
		}
		writer.pendingNewline = false
	}
	if data[len(data)-1] == '\n' {
		writer.pendingNewline = true
		if len(data) > 1 {
			if _, err := writer.target.Write(data[:len(data)-1]); err != nil {
				return 0, err
			}
		}

		return len(data), nil
	}

	return writer.target.Write(data)
}

// ValidateOutputValue verifies that value and its nested contents can be serialized to YAML or JSON.
func ValidateOutputValue(value values.Value) error {
	rawValue := value
	value = nodeContents(value)
	switch value.Kind {
	case values.Null, values.Bool, values.String:
		return nil
	case values.Integer, values.Decimal:
		if err := validateOutputNumber(value); err != nil {
			return outputSourceDiagnostic(rawValue, err)
		}

		return nil
	case values.List, values.AdapterBundle:
		for _, item := range value.List {
			if err := ValidateOutputValue(item); err != nil {
				return outputSourceDiagnostic(rawValue, err)
			}
		}

		return nil
	case values.Map:
		for _, entry := range value.Map {
			if err := ValidateOutputValue(entry.Value); err != nil {
				return outputSourceDiagnostic(rawValue, err)
			}
		}

		return nil
	default:
		return outputSourceDiagnostic(rawValue, unsupportedOutputValueError(value))
	}
}

func validateOutputNumber(value values.Value) error {
	if !jsonNumberPattern.MatchString(value.Text) {
		return fmt.Errorf("cannot render invalid number %q", value.Text)
	}
	if value.Kind == values.Integer && strings.ContainsAny(value.Text, ".eE") {
		return fmt.Errorf("cannot render invalid integer %q", value.Text)
	}

	return nil
}

func unsupportedOutputValueError(value values.Value) error {
	if value.Kind == values.Rule {
		return errors.New("rule values cannot be emitted")
	}

	return fmt.Errorf("cannot render unresolved reference %q", value.Text)
}

func outputSourceDiagnostic(value values.Value, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := source.FromError(err); ok {
		return err
	}
	path, span := valueSourceLocation(value)
	if path == "" || span.End <= span.Start {
		return err
	}

	return source.DiagnosticError{
		Path:    path,
		Code:    "MCL-OUTPUT",
		Message: err.Error(),
		Span:    span,
		Related: slices.Clone(value.SourceLocations),
		Cause:   err,
	}
}

func outputKeySourceDiagnostic(entry values.Entry, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := source.FromError(err); ok {
		return err
	}
	if entry.KeySourcePath != "" && entry.KeySpan.End > entry.KeySpan.Start {
		return source.DiagnosticError{
			Path:    entry.KeySourcePath,
			Code:    "MCL-OUTPUT",
			Message: err.Error(),
			Span:    entry.KeySpan,
			Related: slices.Clone(entry.KeySourceLocations),
			Cause:   err,
		}
	}
	for _, location := range entry.KeySourceLocations {
		if location.Path != "" && location.Span.End > location.Span.Start {
			return source.DiagnosticError{
				Path:    location.Path,
				Code:    "MCL-OUTPUT",
				Message: err.Error(),
				Span:    location.Span,
				Related: slices.Clone(entry.KeySourceLocations),
				Cause:   err,
			}
		}
	}

	return err
}

func valueSourceLocation(value values.Value) (string, source.Span) {
	if value.SourcePath != "" && value.Span.End > value.Span.Start {
		return value.SourcePath, value.Span
	}
	for _, location := range value.SourceLocations {
		if location.Path != "" && location.Span.End > location.Span.Start {
			return location.Path, location.Span
		}
	}

	return "", source.Span{}
}

// RenderArtifacts encodes finalized artifacts as separate YAML documents.
func RenderArtifacts(artifacts []values.Artifact) ([]byte, error) {
	return renderArtifactsWithBudget(artifacts, newOutputBudget(DefaultMaxOutputBytes))
}

func renderArtifactsWithBudget(artifacts []values.Artifact, budget *outputBudget) ([]byte, error) {
	if len(artifacts) == 0 {
		return []byte{}, nil
	}
	var output bytes.Buffer
	writer := &limitedWriter{target: &output, budget: budget}
	encoder := yaml.NewEncoder(writer)
	encoder.SetIndent(2)
	for _, artifact := range artifacts {
		remaining := budget.remaining()
		node, err := yamlNodeWithLowerBound(artifact.Value, budget.limit, &remaining)
		if err != nil {
			return nil, outputSourceDiagnostic(artifact.Value, err)
		}
		if err := encoder.Encode(node); err != nil {
			if writer.limitErr != nil {
				err = writer.limitErr
			}

			return nil, outputSourceDiagnostic(artifact.Value, err)
		}
	}
	if err := encoder.Close(); err != nil {
		if writer.limitErr != nil {
			return nil, outputSourceDiagnostic(artifacts[len(artifacts)-1].Value, writer.limitErr)
		}

		return nil, fmt.Errorf("encode YAML: %w", err)
	}

	return output.Bytes(), nil
}

// RenderArtifactsJSON encodes finalized artifacts as a formatted JSON array.
func RenderArtifactsJSON(artifacts []values.Artifact) ([]byte, error) {
	return renderArtifactsJSONWithBudget(artifacts, newOutputBudget(DefaultMaxOutputBytes))
}

func renderArtifactsJSONWithBudget(artifacts []values.Artifact, budget *outputBudget) ([]byte, error) {
	if len(artifacts) == 0 {
		if err := budget.consume(3); err != nil {
			return nil, err
		}

		return []byte("[]\n"), nil
	}
	var output bytes.Buffer
	writer := &limitedWriter{target: &output, budget: budget}
	encoder := jsontext.NewEncoder(writer, jsontext.WithIndent("  "))
	startWritten := budget.written
	if err := encoder.WriteToken(jsontext.BeginArray); err != nil {
		return nil, fmt.Errorf("encode JSON output: %w", err)
	}
	for _, artifact := range artifacts {
		if err := encodeJSONValue(encoder, artifact.Value, budget, startWritten); err != nil {
			return nil, outputSourceDiagnostic(artifact.Value, err)
		}
	}
	if err := encoder.WriteToken(jsontext.EndArray); err != nil {
		return nil, outputSourceDiagnostic(artifacts[len(artifacts)-1].Value, fmt.Errorf("encode JSON output: %w", err))
	}
	if output.Len() == 0 || output.Bytes()[output.Len()-1] != '\n' {
		if err := writer.WriteByte('\n'); err != nil {
			return nil, outputSourceDiagnostic(artifacts[len(artifacts)-1].Value, err)
		}
	}

	return output.Bytes(), nil
}

// AppendJSONValue appends the JSON encoding of one finalized value to output.
func AppendJSONValue(output *bytes.Buffer, value values.Value) error {
	return appendJSONValueWithBudget(output, value, newOutputBudget(DefaultMaxOutputBytes))
}

func appendJSONValueWithBudget(output *bytes.Buffer, value values.Value, budget *outputBudget) error {
	limited := &limitedWriter{target: output, budget: budget}
	stripper := &stripTrailingNewlineWriter{target: limited}
	encoder := jsontext.NewEncoder(stripper)
	startWritten := budget.written

	return encodeJSONValue(encoder, value, budget, startWritten)
}

func checkJSONEncoderLowerBound(budget *outputBudget, startWritten, encodedOffset, minBytes int64) error {
	if budget == nil || minBytes <= 0 {
		return nil
	}
	used := startWritten + encodedOffset
	if minBytes > budget.limit-used {
		return fmt.Errorf("%w: exceeds the %d-byte limit", ErrOutputLimitExceeded, budget.limit)
	}

	return nil
}

func encodeJSONValue(encoder *jsontext.Encoder, value values.Value, budget *outputBudget, startWritten int64) error {
	rawValue := value
	value = nodeContents(value)
	var err error
	switch value.Kind {
	case values.Null:
		if err = checkJSONEncoderLowerBound(budget, startWritten, encoder.OutputOffset(), 4); err == nil {
			err = encoder.WriteToken(jsontext.Null)
		}
	case values.Bool:
		minBytes := int64(4)
		if !value.Bool {
			minBytes = 5
		}
		if err = checkJSONEncoderLowerBound(budget, startWritten, encoder.OutputOffset(), minBytes); err == nil {
			err = encoder.WriteToken(jsontext.Bool(value.Bool))
		}
	case values.Integer, values.Decimal:
		if err = validateOutputNumber(value); err == nil {
			if err = checkJSONEncoderLowerBound(budget, startWritten, encoder.OutputOffset(), int64(len(value.Text))); err == nil {
				err = encoder.WriteValue(jsontext.Value(value.Text))
			}
		}
	case values.String:
		if err = checkJSONEncoderLowerBound(budget, startWritten, encoder.OutputOffset(), int64(len(value.Text))+2); err == nil {
			if err = encoder.WriteToken(jsontext.String(value.Text)); err != nil && !errors.Is(err, ErrOutputLimitExceeded) {
				err = fmt.Errorf("encode JSON string: %w", err)
			}
		}
	case values.List, values.AdapterBundle:
		if err = checkJSONEncoderLowerBound(budget, startWritten, encoder.OutputOffset(), 2); err == nil {
			if err = encoder.WriteToken(jsontext.BeginArray); err == nil {
				for _, item := range value.List {
					if err = encodeJSONValue(encoder, item, budget, startWritten); err != nil {
						break
					}
				}
				if err == nil {
					err = encoder.WriteToken(jsontext.EndArray)
				}
			}
		}
	case values.Map:
		if err = checkJSONEncoderLowerBound(budget, startWritten, encoder.OutputOffset(), 2); err == nil {
			if err = encoder.WriteToken(jsontext.BeginObject); err == nil {
				for _, entry := range value.Map {
					if err = checkJSONEncoderLowerBound(budget, startWritten, encoder.OutputOffset(), int64(len(entry.Key))+2); err != nil {
						err = outputKeySourceDiagnostic(entry, err)

						break
					}
					if err = encoder.WriteToken(jsontext.String(entry.Key)); err != nil {
						if !errors.Is(err, ErrOutputLimitExceeded) {
							err = fmt.Errorf("encode JSON object key: %w", err)
						}
						err = outputKeySourceDiagnostic(entry, err)

						break
					}
					if err = encodeJSONValue(encoder, entry.Value, budget, startWritten); err != nil {
						break
					}
				}
				if err == nil {
					err = encoder.WriteToken(jsontext.EndObject)
				}
			}
		}
	default:
		err = unsupportedOutputValueError(value)
	}
	if err != nil {
		return outputSourceDiagnostic(rawValue, err)
	}

	return nil
}

// YAMLNode converts one finalized value into the YAML node used by the encoder.
func YAMLNode(value values.Value) (*yaml.Node, error) {
	remaining := DefaultMaxOutputBytes

	return yamlNodeWithLowerBound(value, DefaultMaxOutputBytes, &remaining)
}

func consumeYAMLLowerBound(limit int64, remaining *int64, minBytes int64) error {
	if remaining == nil || minBytes <= 0 {
		return nil
	}
	if minBytes > *remaining {
		return fmt.Errorf("%w: exceeds the %d-byte limit", ErrOutputLimitExceeded, limit)
	}
	*remaining -= minBytes

	return nil
}

func yamlNodeWithLowerBound(value values.Value, limit int64, remaining *int64) (*yaml.Node, error) {
	rawValue := value
	value = nodeContents(value)
	switch value.Kind {
	case values.Null:
		if err := consumeYAMLLowerBound(limit, remaining, 4); err != nil {
			return nil, outputSourceDiagnostic(rawValue, err)
		}

		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	case values.Bool:
		minBytes := int64(4)
		if !value.Bool {
			minBytes = 5
		}
		if err := consumeYAMLLowerBound(limit, remaining, minBytes); err != nil {
			return nil, outputSourceDiagnostic(rawValue, err)
		}

		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: strconv.FormatBool(value.Bool)}, nil
	case values.Integer:
		if err := validateOutputNumber(value); err != nil {
			return nil, outputSourceDiagnostic(rawValue, err)
		}
		if err := consumeYAMLLowerBound(limit, remaining, int64(len(value.Text))); err != nil {
			return nil, outputSourceDiagnostic(rawValue, err)
		}

		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: value.Text}, nil
	case values.Decimal:
		if err := validateOutputNumber(value); err != nil {
			return nil, outputSourceDiagnostic(rawValue, err)
		}
		if err := consumeYAMLLowerBound(limit, remaining, int64(len(value.Text))); err != nil {
			return nil, outputSourceDiagnostic(rawValue, err)
		}

		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: value.Text}, nil
	case values.String:
		if err := consumeYAMLLowerBound(limit, remaining, int64(len(value.Text))+2); err != nil {
			return nil, outputSourceDiagnostic(rawValue, err)
		}

		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value.Text, Style: yaml.DoubleQuotedStyle}, nil
	case values.List, values.AdapterBundle:
		if len(value.List) == 0 {
			if err := consumeYAMLLowerBound(limit, remaining, 2); err != nil {
				return nil, outputSourceDiagnostic(rawValue, err)
			}
		}
		node := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: make([]*yaml.Node, 0, len(value.List))}
		for _, item := range value.List {
			if err := consumeYAMLLowerBound(limit, remaining, 1); err != nil {
				return nil, outputSourceDiagnostic(rawValue, err)
			}
			child, err := yamlNodeWithLowerBound(item, limit, remaining)
			if err != nil {
				return nil, outputSourceDiagnostic(rawValue, err)
			}
			node.Content = append(node.Content, child)
		}

		return node, nil
	case values.Map:
		if len(value.Map) == 0 {
			if err := consumeYAMLLowerBound(limit, remaining, 2); err != nil {
				return nil, outputSourceDiagnostic(rawValue, err)
			}
		}
		node := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: make([]*yaml.Node, 0, len(value.Map)*2)}
		for _, entry := range value.Map {
			if err := consumeYAMLLowerBound(limit, remaining, int64(len(entry.Key))+1); err != nil {
				return nil, outputSourceDiagnostic(rawValue, outputKeySourceDiagnostic(entry, err))
			}
			key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: entry.Key}
			child, err := yamlNodeWithLowerBound(entry.Value, limit, remaining)
			if err != nil {
				return nil, outputSourceDiagnostic(rawValue, err)
			}
			node.Content = append(node.Content, key, child)
		}

		return node, nil
	default:
		return nil, outputSourceDiagnostic(rawValue, unsupportedOutputValueError(value))
	}
}
