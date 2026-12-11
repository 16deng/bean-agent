//go:build !linux

package codex

import "os"

func launchFileStamp(os.FileInfo) string { return "" }
