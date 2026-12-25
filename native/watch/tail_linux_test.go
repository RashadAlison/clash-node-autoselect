package watch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "synthetic.log")
	write := func(data string, flag int) {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|flag, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.WriteString(data); err != nil {
			t.Fatal(err)
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	entry := func(id string) string { return event(id, socket) + "\n" + gin(id, 400) + "\n" }
	write(entry("old"), os.O_TRUNC)
	var seen []string
	f := &follower{path: path, corr: NewCorrelator(), initial: true, emit: func(s Signal) { seen = append(seen, s.RequestID) }}
	defer f.close()
	poll := func() {
		if err := f.poll(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	poll()
	write(strings.Repeat("a", maxLine+50)+"\n"+entry("appended")[:5], os.O_APPEND)
	poll()
	write(entry("appended")[5:], os.O_APPEND)
	poll()
	f.corr = NewCorrelator()
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	poll()
	write(entry("rotated"), os.O_TRUNC)
	poll()
	f.corr = NewCorrelator()
	write(entry("refilled")+"padding\n", os.O_TRUNC)
	poll()
	if strings.Join(seen, ",") != "appended,rotated,refilled" {
		t.Fatal(seen)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if !errors.Is(Tail(ctx, path, f.corr, f.emit), context.Canceled) {
		t.Fatal("cancel")
	}
}
