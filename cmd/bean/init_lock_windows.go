package main

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// An exclusive delete-on-close file releases the common-directory lock when
// the process exits, including after an interrupted registration.
func lockProjectInit(dir *os.File) (func(), error) {
	name, err := windows.UTF16PtrFromString(filepath.Join(dir.Name(), ".bean-project-init.lock"))
	if err != nil {
		return nil, err
	}
	h, err := windows.CreateFile(name, windows.GENERIC_WRITE|windows.DELETE, 0, nil, windows.CREATE_NEW,
		windows.FILE_ATTRIBUTE_TEMPORARY|windows.FILE_FLAG_DELETE_ON_CLOSE, 0)
	if err != nil {
		return nil, err
	}
	return func() { _ = windows.CloseHandle(h) }, nil
}

// Windows does not support FlushFileBuffers on a directory handle. Marker
// data is flushed before it is linked or renamed.
func syncProjectDir(*os.File) error { return nil }
