//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/rand"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/client"
	"github.com/16deng/bean-agent/internal/domain"
)

func TestOpenPinnedNotePostgres(t *testing.T) {
	f := setup(t)
	f.stop()
	f.worker = rand.Text() + rand.Text()
	f.start()

	check := func(token, rev, digest string, want []byte, wantErr error) {
		t.Helper()
		var out bytes.Buffer
		c := client.Client{Addr: f.addr, Token: token}
		err := openPinnedNote(t.Context(), c, []string{rev, digest}, &out)
		if err != wantErr {
			t.Fatalf("revision %s: got error %v, want %v", rev, err, wantErr)
		}
		if !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("revision %s: got bytes %q, want %q", rev, out.Bytes(), want)
		}
	}

	first := []byte("\ufeff# 三月规则\r\n月初计入当月。\r\n")
	one := draftNote(t, f, first)
	check(f.main, "1", one.Spec.KnowledgeHash, nil, domain.Unapproved)
	f.call(f.owner, "", "approve", "1", one.Digest)
	check(f.main, "1", one.Spec.KnowledgeHash, first, nil)
	check(f.owner, "1", one.Spec.KnowledgeHash, first, nil)
	check(f.main, "1", strings.Repeat("0", 64), nil, domain.Stale)
	check(f.main, "1", one.Digest, nil, domain.Stale)
	check(f.worker, "1", one.Spec.KnowledgeHash, nil, domain.Denied)

	second := []byte("# 四月规则\n另一条说明。")
	two := draftNote(t, f, second)
	check(f.owner, "2", two.Spec.KnowledgeHash, nil, domain.Unapproved)
	check(f.main, "1", one.Spec.KnowledgeHash, first, nil)
	f.call(f.owner, "", "approve", "2", two.Digest)
	f.stop()
	f.start()
	check(f.main, "2", two.Spec.KnowledgeHash, second, nil)
	check(f.owner, "1", one.Spec.KnowledgeHash, first, nil)
	check(f.main, "1", two.Spec.KnowledgeHash, nil, domain.Stale)
}
