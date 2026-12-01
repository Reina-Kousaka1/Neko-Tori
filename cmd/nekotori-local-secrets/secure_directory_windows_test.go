//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestCredentialBundleWindowsACLIsRestrictedToCurrentUser(t *testing.T) {
	parent := t.TempDir()
	output := filepath.Join(parent, "private-bundle")
	if err := createBundle(output, time.Now().UTC()); err != nil {
		t.Fatal("create local bundle:", err)
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil {
		t.Fatalf("read current Windows user SID: %v", err)
	}
	userSID := user.User.Sid.String()
	for i, path := range []string{output, filepath.Join(output, "nekodb-master.key")} {
		descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil || descriptor == nil {
			t.Fatalf("read DACL for %s: %v", filepath.Base(path), err)
		}
		sddl := descriptor.String()
		if (i == 0 && !strings.Contains(sddl, "D:P")) || !strings.Contains(sddl, userSID) {
			t.Fatalf("ACL for %s is not restricted to the current user: %s", filepath.Base(path), sddl)
		}
		for _, broadSID := range []string{";;;WD)", ";;;BU)", ";;;AU)"} {
			if strings.Contains(sddl, broadSID) {
				t.Fatalf("ACL for %s grants broad access: %s", filepath.Base(path), sddl)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(output, "nekodb-master.key")); err != nil {
		t.Fatal("restricted key file is not readable by its creating user:", err)
	}
}
