//go:build linux || darwin

package workerengine

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/16deng/bean-agent/internal/domain"
	"golang.org/x/sys/unix"
)

func TestLoadSession(t *testing.T) {
	want := domain.DeviceSession{
		Ticket:     domain.Hash([]byte("synthetic ticket")),
		Thread:     domain.Thread,
		Device:     "test-device",
		Generation: domain.Hash([]byte("synthetic generation")),
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal("could not encode fixture")
	}
	parent := t.TempDir()
	state := filepath.Join(parent, "worker")
	if os.Mkdir(state, 0700) != nil {
		t.Fatal("could not create state fixture")
	}
	file := filepath.Join(state, SessionFile)
	write := func(contents []byte) {
		t.Helper()
		if os.WriteFile(file, contents, 0600) != nil {
			t.Fatal("could not write state fixture")
		}
	}
	chmod := func(path string, mode os.FileMode) {
		t.Helper()
		if os.Chmod(path, mode) != nil {
			t.Fatal("could not set fixture permissions")
		}
	}
	check := func(path string, valid bool) {
		t.Helper()
		got, err := LoadSession(path)
		if valid {
			if err != nil || got != want {
				t.Fatal("private state did not preserve the issued identity")
			}
		} else if !errors.Is(err, errWorkerSession) || got != (domain.DeviceSession{}) {
			t.Fatal("invalid state was not rejected with a generic error")
		}
	}
	check(state, false)
	check("", false)
	published := append(bytes.Clone(raw), '\n')
	write(published)
	check(state, true)
	chmod(file, 0400)
	chmod(state, 0500)
	check(state, true)
	if entries, err := os.ReadDir(state); err != nil || len(entries) != 1 || entries[0].Name() != SessionFile {
		t.Fatal("loading changed directory entries")
	}
	if contents, err := os.ReadFile(file); err != nil || !bytes.Equal(contents, published) {
		t.Fatal("loading changed session contents")
	}
	chmod(file, 0640)
	check(state, false)
	chmod(file, 0600)
	chmod(state, 0720)
	check(state, false)
	chmod(state, 0700)
	link := filepath.Join(parent, "linked-worker")
	if os.Symlink(state, link) != nil {
		t.Fatal("could not link fixture directory")
	}
	check(link, false)
	check(link+"/", false)
	check(link+"/.", false)
	check(state+"/../linked-worker//././", false)
	check(parent+"/missing/../worker", false)
	for _, contents := range [][]byte{
		append(bytes.Clone(raw[:len(raw)-1]), `,"ticket":"duplicate"}`...),
		append(bytes.Clone(raw), " {}"...),
		append(bytes.Clone(raw), 0xff),
		bytes.Replace(raw, []byte(`"thread_id":"`+want.Thread+`"`), []byte(`"thread_id":"another-thread"`), 1),
		append(bytes.Clone(raw), bytes.Repeat([]byte(" "), maxSessionBytes)...),
	} {
		write(contents)
		check(state, false)
	}
	write(raw)
	target := filepath.Join(parent, "other-name")
	if os.Rename(file, target) != nil || os.Symlink(target, file) != nil {
		t.Fatal("could not link fixture file")
	}
	check(state, false)
	if os.Remove(file) != nil || os.Link(target, file) != nil {
		t.Fatal("could not double-link fixture file")
	}
	check(state, false)
	if os.Remove(file) != nil || unix.Mkfifo(file, 0600) != nil {
		t.Fatal("could not create FIFO fixture")
	}
	check(state, false)
}
