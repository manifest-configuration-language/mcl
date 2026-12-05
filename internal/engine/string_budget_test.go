package engine

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestGeneratedStringsAreBounded(t *testing.T) {
	t.Parallel()
	doubling := "import \"std:string\" as strings\nlet s0 = \"" + strings.Repeat("x", 1024) + "\"\n"
	for index := 1; index <= 20; index++ {
		doubling += "let s" + strconv.Itoa(index) + " = s" + strconv.Itoa(index-1) + " + s" + strconv.Itoa(index-1) + "\n"
	}
	cases := map[string]string{
		"concat doubling": doubling + "emit len(s20)\n",
		"join": "import \"std:string\" as strings\nlet s = \"" + strings.Repeat("x", 1<<20) + "\"\n" +
			"emit len(strings.join([s, s, s, s, s, s, s, s, s, s, s, s, s, s, s, s, s], \",\"))\n",
	}
	for name, source := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := EvaluateSource(filepath.Join(t.TempDir(), "main.mcl"), source)
			if err == nil || !strings.Contains(err.Error(), "String") {
				t.Fatalf("EvaluateSource() error = %v, want String size limit", err)
			}
		})
	}
}
