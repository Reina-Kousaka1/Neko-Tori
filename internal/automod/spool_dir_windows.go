//go:build windows

package automod

import "os"

// Windows ACLs are not represented by os.FileMode. Operators must restrict the
// spool directory ACL to the Neko-Tori service identity.
func validateSpoolDirectory(os.FileInfo) error { return nil }

// The record contents are flushed before publication. Go does not expose a
// portable directory-handle flush on Windows; this cannot claim power-loss
// durability for the directory entry itself.
func syncSpoolDirectory(string) error { return nil }
