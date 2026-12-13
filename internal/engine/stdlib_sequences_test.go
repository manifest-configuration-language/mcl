package engine

import (
	"strings"
	"testing"
)

func TestSortedMapKeysAndSplit(t *testing.T) {
	t.Parallel()
	const imports = "import \"std:map\" as maps\nimport \"std:string\" as text\n"
	out := evaluateFeature(t, imports+`let inventory =
  zulu: 1
  alpha: 2
  beta: 3

let keys: List<String> = maps.keys(inventory)
let parts: List<String> = text.split("v1.37.1", ".")
emit text.join(keys, ",")
emit parts[0] + "." + parts[1]
emit text.join(text.split("a::b:", ":"), "+")
`, "")
	if len(out) != 3 || out[0].Value.Text != "alpha,beta,zulu" || out[1].Value.Text != "v1.37" || out[2].Value.Text != "a++b+" {
		t.Fatalf("unexpected sorted keys or split output: %v", out)
	}
	evaluateFeature(t, imports+"emit maps.keys([1])\n", "expects a Map")
	evaluateFeature(t, imports+"emit text.split(42, \".\")\n", "expects String")
	evaluateFeature(t, imports+"emit text.split(\"x\", \"\")\n", "separator cannot be empty")
	evaluateFeature(t, imports+"emit text.split(\""+strings.Repeat(".", maxIterations)+"\", \".\")\n", "output exceeds")
}
