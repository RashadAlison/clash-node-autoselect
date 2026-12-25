// Package localfile handles small runtime files in a host-provided private directory.
package localfile

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// ErrBusy means another holder owns the lock. No callback was run.
var ErrBusy = errors.New("选点锁繁忙")

var errPrivate = errors.New("私有凭据文件不可用")

// Read returns the contents of a regular file without following a final symlink.
func Read(path string, limit int64) ([]byte, error) {
	return read(path, limit, false)
}

func read(path string, limit int64, private bool) ([]byte, error) {
	if limit < 0 {
		return nil, os.ErrInvalid
	}
	f, err := openRead(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, errors.New("文件类型或大小异常")
	}
	if private && !privateFile(f, info) {
		return nil, errPrivate
	}
	// Check both the initial size and the actual bytes in case of growth.
	n := limit
	if n < math.MaxInt64 {
		n++
	}
	b, err := io.ReadAll(io.LimitReader(f, n))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New("文件超出上限")
	}
	return b, nil
}

// PrivateKey reads one nonempty line only after checking ownership and access
// on the open file. Do not expose the path or credential through an error.
func PrivateKey(path string) (string, error) {
	b, err := read(path, 16<<10, true)
	if err != nil {
		return "", errPrivate
	}
	key := strings.TrimSpace(string(b))
	if key == "" || strings.ContainsAny(key, "\r\n") {
		return "", errPrivate
	}
	return key, nil
}

// Persist replaces the destination using a temporary file in the same directory.
// A durable write syncs the data before the rename and requests durable metadata.
func Persist(path string, obj any, durable bool) error {
	b, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() {
			return os.ErrInvalid
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".node-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil && durable {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return replace(f.Name(), path, durable)
}

// WithLock obtains an exclusive nonblocking OS lock, held until fn returns or
// panics. Keep the lock file in place so contenders use the same filesystem object.
func WithLock(path string, fn func() error) error {
	f, err := acquire(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return fn()
}
