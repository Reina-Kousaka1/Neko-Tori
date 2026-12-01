//go:build !windows

package automod

import (
	"errors"
	"os"
)

func validateSpoolDirectory(info os.FileInfo) error {
	if info.Mode().Perm()&0o077 != 0 {
		return errors.New("directory permissions are too broad")
	}
	return nil
}

func syncSpoolDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}
