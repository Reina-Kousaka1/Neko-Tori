//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unsafe"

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
	for i, path := range []string{output, filepath.Join(output, "nekodb-master.key")} {
		descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil || descriptor == nil {
			t.Fatalf("read DACL for %s: %v", filepath.Base(path), err)
		}
		sddl := descriptor.String()
		if i == 0 && !strings.Contains(sddl, "D:P") {
			t.Fatalf("credential directory DACL is not protected: %s", sddl)
		}
		dacl, _, err := descriptor.DACL()
		if err != nil || dacl == nil || dacl.AceCount != 1 {
			t.Fatalf("ACL for %s must contain only one explicit user grant: %s (error: %v)", filepath.Base(path), sddl, err)
		}
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, 0, &ace); err != nil || ace == nil {
			t.Fatalf("read credential ACE for %s: %v", filepath.Base(path), err)
		}
		wantFlags := uint8(windows.OBJECT_INHERIT_ACE | windows.CONTAINER_INHERIT_ACE)
		if i == 1 {
			wantFlags = windows.INHERITED_ACE
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE || ace.Header.AceFlags&wantFlags != wantFlags {
			t.Fatalf("credential ACE for %s has unexpected type or inheritance: %s", filepath.Base(path), sddl)
		}
		aceSID := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		if !windows.EqualSid(aceSID, user.User.Sid) {
			t.Fatalf("ACL for %s grants access to a different identity: %s", filepath.Base(path), sddl)
		}
	}
	if _, err := os.Stat(filepath.Join(output, "nekodb-master.key")); err != nil {
		t.Fatal("restricted key file is not readable by its creating user:", err)
	}
}
