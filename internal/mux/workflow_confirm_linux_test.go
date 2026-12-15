//go:build linux

package mux

import (
	"bufio"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"golang.org/x/term"
)

func TestWorkflowAcceptArguments(t *testing.T) {
	const accept = "--plan-revision 1 --delivery-id delivery-1 --accept"
	for _, tc := range []struct{ args, want string }{
		{"--accept", "requires --plan-revision and --delivery-id"},
		{"--plan-revision 1 --accept", "requires --plan-revision and --delivery-id"},
		{"--delivery-id delivery-1 --accept", "requires --plan-revision and --delivery-id"},
		{"--plan-revision 1 --delivery-id --accept", "valid delivery ID"},
		{accept + " --accept", "only once"},
		{accept + " --dir a --dir b", "one directory"},
		{accept + " --plan-revision 2", "one positive revision"},
		{accept + " --delivery-id delivery-2", "one valid delivery ID"},
		{accept + " --main sh", "cannot be combined"},
		{accept + " --worker w:sh", "cannot be combined"},
		{accept, "same interactive terminal"},
	} {
		err := Command(strings.Fields(tc.args), nil, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.args, err, tc.want)
		}
	}
}

func TestWorkflowAcceptRequiresSameTerminal(t *testing.T) {
	master, slave, err := openPTY(24, 80)
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	otherMaster, otherSlave, err := openPTY(24, 80)
	if err != nil {
		t.Fatal(err)
	}
	defer otherMaster.Close()
	defer otherSlave.Close()
	file, err := os.CreateTemp(t.TempDir(), "redirect")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, tc := range []struct {
		in  *os.File
		out io.Writer
	}{
		{nil, slave}, {slave, io.Discard}, {file, file}, {file, slave}, {slave, file},
		{slave, otherSlave}, {master, master}, {master, otherMaster},
	} {
		if err := requireWorkflowTerminal(tc.in, tc.out); err == nil {
			t.Errorf("accepted input %v, output %v", tc.in, tc.out)
		}
	}
	if _, err := term.MakeRaw(int(slave.Fd())); err != nil {
		t.Fatal(err)
	}
	if err := requireWorkflowTerminal(slave, slave); err == nil {
		t.Fatal("accepted a terminal without line editing")
	}
}

func TestWorkflowAcceptNeedsFreshCompleteLine(t *testing.T) {
	for _, tc := range []struct {
		name, line string
		accept     bool
	}{
		{"exact", "ACCEPT\r", true},
		{"empty", "\n", false},
		{"lower case", "accept\n", false},
		{"space", "ACCEPT \n", false},
		{"long", "ACCEPT" + strings.Repeat("x", 4096) + "\n", false},
		{"EOF", "\x04", false},
		{"partial before EOF", "ACCEPT\x04\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			master, slave, err := openPTY(20, 40)
			if err != nil {
				t.Fatal(err)
			}
			defer slave.Close()
			defer master.Close()
			if err := master.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(master)
			// An answer already echoed before the prompt cannot confirm.
			if _, err := master.WriteString("ACCEPT\n"); err != nil {
				t.Fatal(err)
			}
			if _, err := reader.ReadString('\n'); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- confirmWorkflowAcceptance(slave, slave) }()
			prompt, err := reader.ReadString(':')
			if err != nil || !strings.Contains(prompt, "isolated branch") || !strings.Contains(prompt, "Type ACCEPT") {
				t.Fatalf("confirmation prompt %q: %v", prompt, err)
			}
			if _, err := master.WriteString(tc.line); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if (err == nil) != tc.accept || err != nil && !strings.Contains(err.Error(), "acceptance cancelled") {
					t.Fatalf("accept = %v, got %v", tc.accept, err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("confirmation did not finish")
			}
		})
	}
}
