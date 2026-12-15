//go:build linux

package mux

import (
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

func requireWorkflowTerminal(input *os.File, output io.Writer) error {
	required := errors.New("--accept requires input and output on the same interactive terminal in canonical mode")
	out, ok := output.(*os.File)
	if input == nil || !ok || out == nil {
		return required
	}
	inInfo, inErr := input.Stat()
	outInfo, outErr := out.Stat()
	if inErr != nil || outErr != nil || !os.SameFile(inInfo, outInfo) {
		return required
	}
	fd := int(input.Fd())
	mode, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil || mode.Lflag&unix.ICANON == 0 {
		return required
	}
	// PTY masters share the ptmx inode and read program output, not user input.
	if _, err := unix.IoctlGetInt(fd, unix.TIOCGPTN); err == nil {
		return required
	}
	return nil
}

func confirmWorkflowAcceptance(input *os.File, output io.Writer) error {
	if err := requireWorkflowTerminal(input, output); err != nil {
		return err
	}
	// Discard input queued before the operator could see the evidence.
	if err := unix.IoctlSetInt(int(input.Fd()), unix.TCFLSH, unix.TCIFLUSH); err != nil {
		return fmt.Errorf("clear pending confirmation input: %w", err)
	}
	const prompt = "\nRecord acceptance for this delivery.\n" +
		"Changes go to an isolated branch.\n" +
		"Your working tree stays unchanged.\n" +
		"Type ACCEPT to confirm, Enter to cancel: "
	if _, err := io.WriteString(output, prompt); err != nil {
		return fmt.Errorf("show acceptance prompt: %w", err)
	}
	// A Linux canonical read returns at most one line (4096 bytes). Never
	// join a partial line terminated by Ctrl-D to a later keystroke.
	var line [4096]byte
	n, err := input.Read(line[:])
	if err != nil && !errors.Is(err, io.EOF) {
		return fmt.Errorf("read acceptance confirmation: %w", err)
	}
	if err != nil || string(line[:n]) != "ACCEPT\n" {
		return errors.New("acceptance cancelled")
	}
	return nil
}
