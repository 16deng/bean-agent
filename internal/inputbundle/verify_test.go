package inputbundle_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
	"github.com/16deng/bean-agent/internal/inputbundle"
)

const emptySHA = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func TestVerifyExactBytes(t *testing.T) {
	src := []byte{0xff, 0, '\r', '\n'}
	const name = "资料/ledger.bin"
	selected := []inputbundle.SelectedFile{{Path: name, SHA256: domain.Hash(src)}, {Path: "empty", SHA256: emptySHA}}
	received := []inputbundle.File{{Path: "empty", Data: []byte{}}, {Path: name, Data: src}}
	got, err := inputbundle.Verify(selected, received)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !bytes.Equal(got[name], src) || got["empty"] == nil || len(got["empty"]) != 0 {
		t.Fatalf("incorrect returned files: %#v", got)
	}
	src[0] = 0x11
	if got[name][0] != 0xff {
		t.Fatal("reusing the receive buffer changed the verified bytes")
	}
	got[name][1] = 0x22
	if src[1] != 0 {
		t.Fatal("returned data aliases the receive buffer")
	}
}

func TestVerifyRefusesIncompleteOrUnapprovedBundles(t *testing.T) {
	sel := func(path string) inputbundle.SelectedFile {
		return inputbundle.SelectedFile{Path: path, SHA256: emptySHA}
	}
	file := func(path string) inputbundle.File { return inputbundle.File{Path: path, Data: []byte{}} }
	selected := []inputbundle.SelectedFile{sel("ok/a"), sel("ok/b")}
	for _, tc := range []struct {
		name     string
		selected []inputbundle.SelectedFile
		received []inputbundle.File
		want     error
	}{
		{"empty selection", nil, nil, domain.Invalid},
		{"empty selection with data", nil, []inputbundle.File{file("ok/a")}, domain.Invalid},
		{"duplicate selection", []inputbundle.SelectedFile{sel("ok/a"), sel("ok/a")}, nil, domain.Invalid},
		{"file as directory", []inputbundle.SelectedFile{sel("x/y/z"), sel("x")}, nil, domain.Invalid},
		{"uppercase digest", []inputbundle.SelectedFile{{Path: "a", SHA256: strings.ToUpper(emptySHA)}}, nil, domain.Invalid},
		{"nonhex digest", []inputbundle.SelectedFile{{Path: "a", SHA256: strings.Repeat("z", 64)}}, nil, domain.Invalid},
		{"short digest", []inputbundle.SelectedFile{{Path: "a", SHA256: "123"}}, nil, domain.Invalid},
		{"no files", selected, nil, domain.Missing},
		{"missing one", selected, []inputbundle.File{file("ok/a")}, domain.Missing},
		{"absent data despite empty digest", selected, []inputbundle.File{file("ok/a"), {Path: "ok/b"}}, domain.Missing},
		{"extra", selected, []inputbundle.File{file("ok/a"), file("ok/b"), file("private")}, domain.Denied},
		{"substituted path", selected, []inputbundle.File{file("ok/a"), file("private")}, domain.Denied},
		{"duplicate receipt", selected, []inputbundle.File{file("ok/a"), file("ok/a")}, domain.Invalid},
		{"received path alias", selected, []inputbundle.File{file("ok/a"), file("ok/./b")}, domain.Denied},
		{"different case", selected, []inputbundle.File{file("ok/a"), file("OK/b")}, domain.Denied},
		{"modified bytes", selected, []inputbundle.File{file("ok/a"), {Path: "ok/b", Data: []byte{1}}}, domain.BadArtifact},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := inputbundle.Verify(tc.selected, tc.received)
			if got != nil || !errors.Is(err, tc.want) {
				t.Fatalf("got %v, %v; want nil, %v", got, err, tc.want)
			}
		})
	}
}

func TestVerifyRejectsInvalidFileNames(t *testing.T) {
	for _, name := range []string{
		"", ".", "..", "./a", "a/./b", "../a", "a/../b", "/a", "a//b", "a/", "a/.", "a/..",
		"a\\b", "\\\\srv\\share", "C:/a", "d:a", "a\x00b", string([]byte{0xff}),
	} {
		t.Run(name, func(t *testing.T) {
			got, err := inputbundle.Verify([]inputbundle.SelectedFile{{Path: name, SHA256: emptySHA}},
				[]inputbundle.File{{Path: name, Data: []byte{}}})
			if got != nil || !errors.Is(err, domain.Invalid) {
				t.Fatalf("path %q: got %v, %v; want nil, invalid request", name, got, err)
			}
		})
	}
}
