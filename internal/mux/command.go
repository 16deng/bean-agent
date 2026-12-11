// Package mux hosts interactive CLI processes side by side with project navigation.
package mux

import (
	"errors"
	"fmt"
	"os"
)

const Usage = "bean mux [-- PROGRAM [ARG ...]]"

func Command(args []string, input, output *os.File) error {
	switch {
	case len(args) == 1 && (args[0] == "-h" || args[0] == "--help"):
		_, err := fmt.Fprintln(output, "Usage: "+Usage)
		return err
	case len(args) == 0:
		return run(input, output, nil)
	case len(args) >= 2 && args[0] == "--" && args[1] != "":
		return run(input, output, args[1:])
	default:
		return errors.New("usage: " + Usage)
	}
}
