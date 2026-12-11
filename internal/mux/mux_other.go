//go:build !linux

package mux

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/16deng/bean-agent/internal/client"
)

func Command(args []string, _ *os.File, output, _ io.Writer) error {
	if len(args) > 0 && args[0] == "skill" {
		if output != nil {
			_, err := fmt.Fprint(output, SkillPrompt())
			return err
		}
		return nil
	}
	return errors.New("bean mux currently requires Linux")
}

func CommandWithControl(args []string, input *os.File, output, diagnostics io.Writer, _ func() (client.Client, error)) error {
	return Command(args, input, output, diagnostics)
}
