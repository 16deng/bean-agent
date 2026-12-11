package codex

import (
	"fmt"
	"os"
	"syscall"
)

func launchFileStamp(info os.FileInfo) string {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	// ctime detects in-place modifications even when a writer restores mtime.
	// Ignore atime because the trusted CLI normally reads its login file.
	return fmt.Sprintf("%d:%d:%d:%d:%d:%d:%d", stat.Dev, stat.Ino, info.Mode(), info.Size(),
		info.ModTime().UnixNano(), stat.Ctim.Sec, stat.Ctim.Nsec)
}
