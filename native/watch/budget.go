//go:build linux

package watch

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

type budget struct {
	Version  int       `json:"version"`
	Attempts []float64 `json:"attempts"`
}

const maxBudgetBytes = 64 << 10

var errInvalidBudget = errors.New("invalid restart budget")

// Walk by directory descriptor. O_NOFOLLOW on the final filename alone would
// permit an intermediate symlink to redirect writes outside the state tree.
func openParent(path string) (*os.File, string, error) {
	if path == "" || path != filepath.Clean(path) || path == "." || path == "/" {
		return nil, "", errors.New("invalid state file path")
	}
	start := "."
	if filepath.IsAbs(path) {
		start = "/"
	}
	dir, err := os.Open(start)
	if err != nil {
		return nil, "", err
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		if part == ".." {
			dir.Close()
			return nil, "", errors.New("parent traversal in state file path")
		}
		if i == len(parts)-1 {
			return dir, part, nil
		}
		fd, err := syscall.Openat(int(dir.Fd()), part, syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_RDONLY, 0)
		dir.Close()
		if err != nil {
			return nil, "", err
		}
		dir = os.NewFile(uintptr(fd), part)
	}
	panic("unreachable")
}

// Decode tokens explicitly to reject duplicate keys, nulls, quoted numbers,
// unknown fields, unsupported versions and trailing data without coercion.
func decodeBudget(raw []byte, now float64) ([]float64, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	take := func(want any) bool {
		token, err := d.Token()
		return err == nil && token == want
	}
	if !take(json.Delim('{')) {
		return nil, errInvalidBudget
	}
	var attempts []float64
	var version bool
	for d.More() {
		name, err := d.Token()
		if err != nil {
			return nil, errInvalidBudget
		}
		switch name {
		case "version":
			if version || !take(json.Number("1")) {
				return nil, errInvalidBudget
			}
			version = true
		case "attempts":
			if attempts != nil || !take(json.Delim('[')) {
				return nil, errInvalidBudget
			}
			attempts = make([]float64, 0, 2)
			for d.More() {
				value, err := d.Token()
				n, ok := value.(json.Number)
				if err != nil || !ok || len(attempts) >= 100 {
					return nil, errInvalidBudget
				}
				seconds, err := n.Float64()
				if err != nil || seconds < 0 || seconds > now || math.IsInf(seconds, 0) || math.IsNaN(seconds) {
					return nil, errInvalidBudget
				}
				attempts = append(attempts, seconds)
			}
			if !take(json.Delim(']')) {
				return nil, errInvalidBudget
			}
		default:
			return nil, errInvalidBudget
		}
	}
	if !version || attempts == nil || !take(json.Delim('}')) {
		return nil, errInvalidBudget
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errInvalidBudget
	}
	return attempts, nil
}

func readBudget(dir *os.File, name string, now float64) ([]float64, error) {
	fd, err := syscall.Openat(int(dir.Fd()), name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err == syscall.ENOENT {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, errInvalidBudget
	}
	raw, err := io.ReadAll(io.LimitReader(file, maxBudgetBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxBudgetBytes {
		return nil, errInvalidBudget
	}
	return decodeBudget(raw, now)
}

func writeBudget(dir *os.File, name string, attempts []float64) error {
	dirFD := int(dir.Fd())
	temp := ".budget-" + rand.Text()
	fd, err := syscall.Openat(dirFD, temp, syscall.O_WRONLY|syscall.O_CLOEXEC|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), temp)
	defer syscall.Unlinkat(dirFD, temp)
	err = json.NewEncoder(file).Encode(budget{Version: 1, Attempts: attempts})
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := syscall.Renameat(dirFD, temp, dirFD, name); err != nil {
		return err
	}
	return dir.Sync()
}

func reserveAttempt(path string, t time.Time) (bool, error) {
	now := float64(t.Unix()) + float64(t.Nanosecond())/1e9
	if now < 0 {
		return false, errors.New("invalid clock for restart budget")
	}
	dir, name, err := openParent(path)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	// A directory lock survives atomic replacement of the budget file.
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false, err
	}
	attempts, err := readBudget(dir, name, now)
	if err != nil {
		return false, err
	}
	recent := attempts[:0]
	for _, previous := range attempts {
		if now-previous < 600 {
			return false, nil
		}
		if now-previous < 3600 {
			recent = append(recent, previous)
		}
	}
	if len(recent) >= 2 {
		return false, nil
	}
	if err := writeBudget(dir, name, append(recent, now)); err != nil {
		return false, err
	}
	return true, nil
}
