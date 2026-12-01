//go:build windows

package automod

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// publishSpoolRecord atomically moves the flushed temporary file without
// replacing an existing record. WRITE_THROUGH requests metadata write-through.
func publishSpoolRecord(tempPath, destination string) error {
	from, err := windows.UTF16PtrFromString(tempPath)
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(destination)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH); err != nil {
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) {
			return os.ErrExist
		}
		return err
	}
	return nil
}
