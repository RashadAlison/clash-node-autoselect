package localfile

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	advapi32          = syscall.NewLazyDLL("advapi32.dll")
	getSecurityInfo   = advapi32.NewProc("GetSecurityInfo")
	getAclInformation = advapi32.NewProc("GetAclInformation")
	getAce            = advapi32.NewProc("GetAce")
	isValidAcl        = advapi32.NewProc("IsValidAcl")
	isValidSid        = advapi32.NewProc("IsValidSid")
)

func currentUserSID() (string, error) {
	token, err := syscall.OpenCurrentProcessToken()
	if err != nil {
		return "", err
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return "", err
	}
	return user.User.Sid.String()
}

func privateFile(f *os.File, _ os.FileInfo) bool {
	return privateHandle(f, false)
}

// Inspect the same handle that supplies the bytes. FileMode is not an ACL on
// Windows. A missing or unrestricted DACL must never pass this check.
func privateHandle(f *os.File, dir bool) bool {
	defer runtime.KeepAlive(f)
	current, err := currentUserSID()
	if err != nil {
		return false
	}
	const fileObject, ownerInfo, daclInfo = 1, 1, 4
	var owner *syscall.SID
	var dacl, descriptor uintptr
	status, _, _ := getSecurityInfo.Call(f.Fd(), fileObject, ownerInfo|daclInfo,
		uintptr(unsafe.Pointer(&owner)), 0, uintptr(unsafe.Pointer(&dacl)), 0, uintptr(unsafe.Pointer(&descriptor)))
	if status != 0 || descriptor == 0 {
		return false
	}
	defer syscall.LocalFree(syscall.Handle(descriptor))
	if owner == nil || dacl == 0 {
		return false
	}
	id, err := owner.String()
	return err == nil && id == current && privateACL(dacl, current, dir)
}

func privateACL(dacl uintptr, current string, dir bool) bool {
	const aclSizeInformation = 2
	var size struct{ Count, Used, Free uint32 }
	if ok, _, _ := isValidAcl.Call(dacl); ok == 0 {
		return false
	}
	ok, _, _ := getAclInformation.Call(dacl, uintptr(unsafe.Pointer(&size)), unsafe.Sizeof(size), aclSizeInformation)
	if ok == 0 || size.Count == 0 {
		return false
	}
	// Only simple ACCESS_ALLOWED_ACE records are accepted. This rejects
	// callbacks, object-specific entries and any unsupported access semantics.
	const allow, system, admins = 0, "S-1-5-18", "S-1-5-32-544"
	const objectInherit = 0x1
	inheritsOwner := false
	for i := uint32(0); i < size.Count; i++ {
		var ace *struct {
			Type, Flags uint8
			Size        uint16
			Mask        uint32
			SIDStart    uint32
		}
		ok, _, _ := getAce.Call(dacl, uintptr(i), uintptr(unsafe.Pointer(&ace)))
		if ok == 0 || ace == nil || ace.Type != allow || ace.Size < 16 {
			return false
		}
		sid := (*syscall.SID)(unsafe.Pointer(&ace.SIDStart))
		if valid, _, _ := isValidSid.Call(uintptr(unsafe.Pointer(sid))); valid == 0 || sid.Len()+8 != int(ace.Size) {
			return false
		}
		id, err := sid.String()
		if err != nil || (id != current && id != system && id != admins) {
			return false
		}
		if id == current && ace.Flags&objectInherit != 0 {
			inheritsOwner = true
		}
	}
	// Without any inheritable ACE, a child could receive a looser default DACL.
	return !dir || inheritsOwner
}
