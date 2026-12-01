//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package privatefile

import "os"

func restrict(path string, file *os.File) error {
	return file.Chmod(0o600)
}
