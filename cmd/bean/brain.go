package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/16deng/bean-agent/internal/brain"
	"github.com/16deng/bean-agent/internal/profile"
	"github.com/16deng/bean-agent/internal/project"
)

const brainUsage = `bean brain - central memory helpers

Usage:
  bean brain sync [--dir REPO]`

func runBrain(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		_, err := fmt.Fprintln(out, brainUsage)
		return err
	}
	if args[0] != "sync" {
		return fmt.Errorf("unknown brain command %q\n%s", args[0], brainUsage)
	}
	dir := "."
	rest := args[1:]
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case "-h", "--help":
			_, err := fmt.Fprintln(out, brainUsage)
			return err
		case "--dir":
			if i+1 >= len(rest) || rest[i+1] == "" {
				return errors.New("--dir requires a directory")
			}
			i++
			dir = rest[i]
		default:
			return fmt.Errorf("unknown brain sync argument %q", rest[i])
		}
	}
	p, err := profile.Load("")
	if err != nil {
		return err
	}
	storeDir, err := brain.StoreDir(p.QBase.VaultDir, dir)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, binding, err := project.ReadRepositoryBinding(ctx, dir)
	if err != nil {
		return err
	}
	control, err := clientFromProfile()
	if err != nil {
		return err
	}
	result, err := brain.NewStore(storeDir).Sync(ctx, binding.ProjectID, control, time.Now())
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
