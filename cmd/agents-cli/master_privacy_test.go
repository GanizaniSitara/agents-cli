//go:build windows

package main

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func privateMasterTestDirectory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	sd, err := windows.SecurityDescriptorFromString("D:P(A;OICI;FA;;;" + user.User.Sid.String() + ")(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)")
	if err != nil {
		t.Fatal(err)
	}
	acl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, acl, nil); err != nil {
		t.Fatal(err)
	}
	if err := validateMasterSocket(filepath.Join(dir, "test.sock")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestMasterSocketRequiresPrivateACL(t *testing.T) {
	user := "S-1-5-21-1-2-3-1001"
	for _, tc := range []struct {
		sddl    string
		private bool
	}{
		{"O:" + user + "D:(A;;FA;;;" + user + ")(A;;FA;;;SY)(A;;FA;;;BA)", true},
		{"O:" + user + "D:(A;;FA;;;WD)", false},
		{"O:" + user + "D:(A;;FR;;;BU)", false},
		{"O:SYD:NO_ACCESS_CONTROL", false},
		{"O:S-1-5-21-1-2-3-1002D:(A;;FA;;;SY)", false},
	} {
		sd, err := windows.SecurityDescriptorFromString(tc.sddl)
		if err != nil {
			t.Fatal(err)
		}
		if err := masterPrivateDescriptor(sd, user); (err == nil) != tc.private {
			t.Fatalf("%s: %v", tc.sddl, err)
		}
	}
	for _, path := range []string{"master.sock", `\\server\share\master.sock`} {
		if validateMasterSocket(path) == nil {
			t.Fatalf("accepted %s", path)
		}
	}
}

func TestConsoleAttachRejectsReusedPID(t *testing.T) {
	now := time.Now().UTC()
	expected := now.Format(time.RFC3339Nano)
	for _, changeDuring := range []bool{false, true} {
		connected := false
		read := func(uint32) time.Time {
			if connected || !changeDuring {
				return now.Add(time.Second)
			}
			return now
		}
		err := attachVerified(42, expected, read, func() error { connected = true; return nil })
		if err == nil || connected != changeDuring {
			t.Fatalf("identity check: during=%v connected=%v err=%v", changeDuring, connected, err)
		}
	}
	if err := attachVerified(42, expected, func(uint32) time.Time { return now }, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := attachVerified(42, expected, func(uint32) time.Time { return now }, func() error { return errors.New("denied") }); err == nil {
		t.Fatal("attach failure lost")
	}
}
