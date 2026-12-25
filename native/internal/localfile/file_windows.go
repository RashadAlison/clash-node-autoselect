package localfile

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

const shareAll = syscall.FILE_SHARE_READ | syscall.FILE_SHARE_WRITE | syscall.FILE_SHARE_DELETE

// PrivateDir verifies an existing directory and its file inheritance policy.
func PrivateDir(path string) bool {
	path = strings.TrimRight(filepath.FromSlash(path), "/\\")
	if filepath.Clean(path) != path {
		return false
	}
	f, err := openDisk(path, syscall.GENERIC_READ, shareAll, syscall.OPEN_EXISTING, true)
	if err != nil {
		return false
	}
	defer f.Close()
	return privateHandle(f, true)
}

func openRead(path string) (*os.File, error) {
	// Readers must permit another process to replace the file atomically.
	return openDisk(path, syscall.GENERIC_READ, shareAll, syscall.OPEN_EXISTING, false)
}

func acquire(path string) (*os.File, error) {
	// Zero sharing blocks readers, writers and deletion across processes. The
	// kernel releases the reservation when the handle closes, including on exit.
	const sharingViolation = syscall.Errno(32)
	f, err := openDisk(path, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, syscall.OPEN_ALWAYS, false)
	if e, ok := err.(*os.PathError); ok && e.Err == sharingViolation {
		return nil, ErrBusy
	}
	return f, err
}

func openDisk(path string, access, share, disposition uint32, dir bool) (*os.File, error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	flags := uint32(syscall.FILE_ATTRIBUTE_NORMAL | syscall.FILE_FLAG_OPEN_REPARSE_POINT)
	if dir {
		flags |= syscall.FILE_FLAG_BACKUP_SEMANTICS
	}
	h, err := syscall.CreateFile(name, access, share, nil, disposition, flags, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	var info syscall.ByHandleFileInformation
	kind, err := syscall.GetFileType(h)
	if err != nil || kind != syscall.FILE_TYPE_DISK || syscall.GetFileInformationByHandle(h, &info) != nil ||
		info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 ||
		(info.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0) != dir {
		syscall.CloseHandle(h)
		return nil, os.ErrInvalid
	}
	return os.NewFile(uintptr(h), path), nil
}

var moveFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("MoveFileExW")

func replace(src, dst string, durable bool) error {
	from, err := syscall.UTF16PtrFromString(src)
	if err != nil {
		return err
	}
	to, err := syscall.UTF16PtrFromString(dst)
	if err != nil {
		return err
	}
	const replaceExisting, writeThrough = 0x1, 0x8
	flags := uintptr(replaceExisting)
	if durable {
		flags |= writeThrough
	}
	ok, _, err := moveFileEx.Call(uintptr(unsafe.Pointer(from)), uintptr(unsafe.Pointer(to)), flags)
	if ok == 0 {
		return &os.LinkError{Op: "rename", Old: src, New: dst, Err: err}
	}
	return nil
}
