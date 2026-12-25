//go:build linux

package watch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Tail follows regular files from the initial EOF. A newly created file and
// each rotated replacement are read from the beginning. The callback runs
// synchronously, with no correlator locks held.
func Tail(ctx context.Context, path string, c *Correlator, emit func(Signal)) error {
	if c == nil || emit == nil || path == "" {
		return errors.New("tail requires path, correlator and callback")
	}
	t := &follower{path: path, corr: c, emit: emit, initial: true}
	defer t.close()
	// Directory events cover appends, atomic replacements and rotation.
	updates, stop := logEvents(filepath.Dir(path))
	defer stop()
	period := 5 * time.Second
	if updates == nil {
		period = time.Second
	}
	timer := time.NewTicker(period)
	defer timer.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := t.poll(ctx); err != nil {
			return err
		}
		for _, signal := range c.Flush(time.Now()) {
			emit(signal)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-updates:
		case <-timer.C:
		}
	}
}

type follower struct {
	path    string
	corr    *Correlator
	emit    func(Signal)
	initial bool
	file    *os.File
	offset  int64
	part    []byte
	skip    bool
	last    []byte
	buffer  [32768]byte
}

func (t *follower) close() {
	if t.file != nil {
		t.file.Close()
		t.file = nil
	}
	t.reset()
}

func (t *follower) reset() {
	t.offset, t.skip = 0, false
	t.last, t.part = t.last[:0], t.part[:0]
}

func (t *follower) open() error {
	f, err := os.OpenFile(t.path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if os.IsNotExist(err) {
		t.initial = false
		return nil
	}
	if err != nil {
		return err
	}
	t.file = f
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("tail requires a regular file")
	}
	if t.initial && info.Size() != 0 {
		t.offset = info.Size()
		t.last = make([]byte, min(t.offset, 128))
		if _, err := f.ReadAt(t.last, t.offset-int64(len(t.last))); err != nil {
			if err != io.EOF {
				return err
			}
			t.reset()
		} else {
			t.skip = t.last[len(t.last)-1] != '\n'
		}
	}
	t.initial = false
	return nil
}

func (t *follower) consume(data []byte) {
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n')
		n := end
		if n < 0 {
			n = len(data)
		}
		if len(t.part)+n > maxLine {
			t.skip = true
		}
		if !t.skip {
			t.part = append(t.part, data[:n]...)
		}
		if end < 0 {
			return
		}
		if !t.skip {
			for _, signal := range t.corr.Feed(time.Now(), string(t.part)) {
				t.emit(signal)
			}
		}
		t.part, t.skip = t.part[:0], false
		data = data[n+1:]
	}
}

func (t *follower) poll(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if t.file == nil {
			if err := t.open(); err != nil || t.file == nil {
				return err
			}
		}
		// Also detect copy-truncate followed by a rapid refill past our offset.
		if n := len(t.last); n > 0 {
			_, err := t.file.ReadAt(t.buffer[:n], t.offset-int64(n))
			if err != nil && err != io.EOF {
				return err
			}
			if err == io.EOF || !bytes.Equal(t.buffer[:n], t.last) {
				t.reset()
			}
		}
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			n, err := t.file.ReadAt(t.buffer[:], t.offset)
			if n > 0 {
				data := t.buffer[:n]
				t.consume(data)
				t.offset += int64(n)
				t.last = append(t.last, data[max(0, n-128):]...)
				if len(t.last) > 128 {
					t.last = append(t.last[:0], t.last[len(t.last)-128:]...)
				}
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
		}
		info, err := t.file.Stat()
		if err != nil {
			return err
		}
		current, err := os.Lstat(t.path)
		if os.IsNotExist(err) {
			return nil // Keep draining the old file until replacement.
		}
		if err != nil {
			return err
		}
		if os.SameFile(info, current) {
			return nil
		}
		t.close()
	}
}

// A full inbox already implies a rescan. The timer covers lost events.
func logEvents(dir string) (<-chan struct{}, func()) {
	noop := func() {}
	fd, e := syscall.InotifyInit1(syscall.IN_NONBLOCK | syscall.IN_CLOEXEC)
	if e != nil {
		return nil, noop
	}
	if _, e = syscall.InotifyAddWatch(fd, dir, syscall.IN_MODIFY|syscall.IN_CREATE|syscall.IN_MOVED_TO|syscall.IN_MOVED_FROM|syscall.IN_DELETE); e != nil {
		syscall.Close(fd)
		return nil, noop
	}
	file := os.NewFile(uintptr(fd), "inotify")
	ch := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		buf := make([]byte, 4096)
		for {
			if _, e := file.Read(buf); e != nil {
				return
			}
			select {
			case ch <- struct{}{}:
			default:
			}
		}
	}()
	return ch, func() { file.Close(); <-done }
}
