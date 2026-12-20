package main

import (
	"fmt"
	"io"
	"runtime/debug"
)

func printVersion(out io.Writer, info *debug.BuildInfo) error {
	version, revision, tree := "unavailable", "unavailable", "unavailable"
	if info != nil {
		if info.Main.Version != "" {
			version = info.Main.Version
		}
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				if setting.Value != "" {
					revision = setting.Value
				}
			case "vcs.modified":
				switch setting.Value {
				case "false":
					tree = "clean"
				case "true":
					tree = "dirty"
				}
			}
		}
	}
	_, err := fmt.Fprintf(out, "bean module version: %s\nVCS revision: %s\nVCS working tree: %s\n", version, revision, tree)
	return err
}
