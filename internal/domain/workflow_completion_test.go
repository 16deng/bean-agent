package domain

import (
	"strings"
	"testing"
)

func TestWorkflowWritePathsUsesWholeComponents(t *testing.T) {
	scope := []string{"docs", "src/main.go"}
	deepPath := strings.Repeat("dir/", 8192) + "file"
	for _, test := range []struct {
		file string
		want error
	}{
		{"docs", nil},
		{"docs/" + deepPath, nil},
		{"src/main.go", nil},
		{"docs-old/" + deepPath, Denied},
		{"src", Denied},
		{"src/main.go.bak", Denied},
		{"docs/.GiT/config", BadArtifact},
	} {
		if err := CheckWorkflowWritePaths(scope, []string{test.file}); err != test.want {
			t.Errorf("path beginning %.18q: got %v, want %v", test.file, err, test.want)
		}
	}
}
