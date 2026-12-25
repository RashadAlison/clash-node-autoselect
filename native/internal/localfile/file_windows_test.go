package localfile

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"
)

func fixtureACL(t *testing.T, sddl string) *syscall.SecurityAttributes {
	t.Helper()
	convert := advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
	input, err := syscall.UTF16PtrFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	var sa syscall.SecurityAttributes
	sa.Length = uint32(unsafe.Sizeof(sa))
	ok, _, err := convert.Call(uintptr(unsafe.Pointer(input)), 1, uintptr(unsafe.Pointer(&sa.SecurityDescriptor)), 0)
	if ok == 0 {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.LocalFree(syscall.Handle(sa.SecurityDescriptor)) })
	return &sa
}

func TestWindowsPrivateDir(t *testing.T) {
	current, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		flags, extra string
		want         bool
	}{
		{"OICI", "(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)", true},
		{"", "", false},
		{"OICI", "(A;OICI;GR;;;WD)", false},
	} {
		path := filepath.Join(t.TempDir(), "state")
		sa := fixtureACL(t, "O:"+current+"D:P(A;"+tc.flags+";FA;;;"+current+")"+tc.extra)
		name, err := syscall.UTF16PtrFromString(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := syscall.CreateDirectory(name, sa); err != nil {
			t.Fatal(err)
		}
		if PrivateDir(path) != tc.want {
			t.Fatal("unexpected directory ACL result")
		}
		if tc.want {
			child := filepath.Join(path, "child")
			if err := os.WriteFile(child, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := PrivateKey(child); err != nil {
				t.Fatal("child did not inherit a private ACL")
			}
		}
	}
}

func TestWindowsPrivateACL(t *testing.T) {
	current, err := currentUserSID()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		extra string
		want  bool
	}{
		{"", true},
		{"(A;;FA;;;SY)(A;;FA;;;BA)", true},
		{"(A;;GR;;;WD)", false}, // Everyone
		{"(A;;GW;;;BU)", false}, // Built-in Users
	} {
		path := filepath.Join(t.TempDir(), "fixture")
		sa := fixtureACL(t, "O:"+current+"D:P(A;;FA;;;"+current+")"+tc.extra)
		name, err := syscall.UTF16PtrFromString(path)
		if err != nil {
			t.Fatal(err)
		}
		h, err := syscall.CreateFile(name, syscall.GENERIC_WRITE, 0, sa, syscall.CREATE_NEW, syscall.FILE_ATTRIBUTE_NORMAL, 0)
		if err != nil {
			t.Fatal(err)
		}
		f := os.NewFile(uintptr(h), path)
		_, err = f.WriteString("fixture\r\n")
		if closeErr := f.Close(); err != nil || closeErr != nil {
			t.Fatal("could not write ACL fixture")
		}
		value, err := PrivateKey(path)
		if (err == nil) != tc.want || tc.want && value != "fixture" || !tc.want && value != "" {
			t.Fatal("unexpected ACL result")
		}
	}
}
