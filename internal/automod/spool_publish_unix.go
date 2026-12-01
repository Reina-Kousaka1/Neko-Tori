//go:build aix || darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package automod

import "os"

// publishSpoolRecord atomically publishes without replacing an existing record.
func publishSpoolRecord(tempPath, destination string) error {
	return os.Link(tempPath, destination)
}
