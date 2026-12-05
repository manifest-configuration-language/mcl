package engine

import (
	"strconv"
	"strings"
	"testing"
)

func TestYAMLPlainNumbersDoNotDependOn64BitConversion(t *testing.T) {
	t.Parallel()
	source := strings.Join([]string{
		"largeInteger: 18446744073709551616",
		"negativeInteger: -9223372036854775809",
		"largeDecimal: 1e400",
		"smallDecimal: 0.5e-400",
		"quoted: \"18446744073709551616\"",
		"tagged: !!str 12",
		"maximum: 9223372036854775807",
		"",
	}, "\n")
	value, err := decodeRuntimeYAMLDocuments([]byte(source), "numbers.yaml")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]Kind{
		"largeInteger": Integer, "negativeInteger": Integer, "largeDecimal": Decimal,
		"smallDecimal": Decimal, "quoted": String, "tagged": String, "maximum": Integer,
	}
	for _, entry := range value.List[0].Map {
		if kind, ok := want[entry.Key]; !ok || entry.Value.Kind() != kind {
			t.Errorf("%s kind = %v, want %v", entry.Key, entry.Value.Kind(), kind)
		}
	}
}

func TestYAMLPlainNumbersRejectOutOfRangeValues(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]string{
		"integer digits": "value: " + strings.Repeat("9", 5000) + "\n",
		"exponent":       "value: 1e" + strconv.Itoa(maxAbsoluteDecimalExponent+1) + "\n",
	} {
		if _, err := decodeRuntimeYAMLDocuments([]byte(source), "numbers.yaml"); err == nil {
			t.Errorf("%s: decode succeeded, want a numeric limit error", name)
		}
	}
}
