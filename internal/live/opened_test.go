package live

import (
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
)

func TestSigningUsesExactMostRecentOpenFromThisRun(t *testing.T) {
	var opened openedFile
	if _, err := opened.resolve(1, ""); err != domain.BadArtifact {
		t.Fatal("signing without opening succeeded")
	}
	firstHash, secondHash := domain.Hash([]byte("first")), domain.Hash([]byte("second"))
	first := opened.bind(1, firstHash)
	if got, err := opened.resolve(1, first); got != firstHash || err != nil {
		t.Fatal("first receipt did not resolve to original version", got, err)
	}
	if _, err := opened.resolve(2, first); err != domain.BadArtifact {
		t.Fatal("another run accepted the receipt")
	}
	second := opened.bind(1, secondHash)
	if _, err := opened.resolve(1, first); err != domain.BadArtifact {
		t.Fatal("superseded read was accepted")
	}
	if got, err := opened.resolve(1, second); got != secondHash || err != nil {
		t.Fatal("incorrect selected version", got, err)
	}
	opened.clear()
	if _, err := opened.resolve(1, second); err != domain.BadArtifact {
		t.Fatal("unsuccessful reopen kept an old receipt")
	}
}
