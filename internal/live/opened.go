package live

import (
	"fmt"

	"github.com/16deng/bean-agent/internal/domain"
)

// This receipt lives in one coordinator session. A later inspection invalidates
// its predecessor. The server still reopens the actual file on acceptance.
type openedFile struct {
	sequence int
	run      int
	ref      string
	hash     string
}

func (o *openedFile) clear() { o.run, o.ref, o.hash = 0, "", "" }

func (o *openedFile) bind(run int, hash string) string {
	o.sequence++
	o.run, o.hash = run, hash
	o.ref = fmt.Sprintf("run-%d-read-%d", run, o.sequence)
	return o.ref
}

func (o *openedFile) resolve(run int, ref string) (string, error) {
	if o.hash == "" || ref == "" || ref != o.ref || run != o.run {
		return "", domain.BadArtifact
	}
	return o.hash, nil
}
