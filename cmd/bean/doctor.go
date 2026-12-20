package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/16deng/bean-agent/internal/mux"
	"github.com/16deng/bean-agent/internal/profile"
)

func runDoctor(args []string, out io.Writer) error {
	if len(args) != 0 {
		return errors.New("usage: bean doctor")
	}
	path, err := profile.DefaultPath()
	if err != nil {
		return err
	}
	p, err := profile.Load(path)
	if err != nil {
		return err
	}
	report, err := profile.Doctor(p, path)
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(out, profile.RenderDoctor(report))
	return err
}

func runMux(args []string) error {
	return mux.CommandWithControl(args, os.Stdin, os.Stdout, os.Stderr, clientFromProfile)
}
