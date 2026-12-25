package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCurrentOnlyIsLocalAndSurvivesUpgrades(t *testing.T) {
	f := installation(t)
	if _, err := f.execute(f.upgrade("2.2.0")); err != nil {
		t.Fatal(err)
	}
	f.assertActive("2.2.0", "2.0.3")
	changes := f.changes
	if _, err := f.execute(options{"--check-current-only", f.dir, ""}); err != nil {
		t.Fatal(err)
	}
	f.assertActive("2.2.0", "2.0.3")
	if only, err := f.currentOnly(); only || err != nil {
		t.Fatal("preflight changed retention")
	}
	for range 2 {
		if _, err := f.execute(options{"--current-only", f.dir, ""}); err != nil {
			t.Fatal(err)
		}
		f.assertActive("2.2.0", "")
		if !onlyReleaseFiles(f.releases, []string{"2.2.0"}) || f.changes != changes {
			t.Fatal("expected only current and no restarts")
		}
	}
	if _, err := f.execute(options{"--rollback-upgrade", f.dir, ""}); err == nil {
		t.Fatal("rollback allowed")
	}
	next := f.upgrade("2.3.0")
	f.failStart = f.starts + 1
	if _, err := f.execute(next); err == nil {
		t.Fatal("ignored failed upgrade")
	}
	f.assertActive("2.2.0", "")
	if _, err := f.execute(next); err != nil {
		t.Fatal(err)
	}
	f.assertActive("2.3.0", "")
	if !onlyReleaseFiles(f.releases, []string{"2.3.0"}) {
		t.Fatal("kept superseded release")
	}
}

func TestCurrentOnlyProtectsUnknownFiles(t *testing.T) {
	f := installation(t)
	if _, err := f.execute(f.upgrade("2.2.0")); err != nil {
		t.Fatal(err)
	}
	f.run = func(args ...string) (string, error) {
		if args[0] == "sudo" && args[2] == "rm" {
			return "", os.ErrPermission
		}
		return f.command(args...)
	}
	if _, err := f.execute(options{"--current-only", f.dir, ""}); err == nil || !absent(filepath.Join(f.state, "current-only")) {
		t.Fatal("failed cleanup changed retention")
	}
	f.assertActive("2.2.0", "2.0.3")
	f.run = f.command
	extra := filepath.Join(f.releases, "2.0.3", "unknown")
	if err := os.WriteFile(extra, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.execute(options{"--current-only", f.dir, ""}); err == nil || absent(extra) {
		t.Fatal("accepted unverified files")
	}
	f.assertActive("2.2.0", "2.0.3")
	if err := os.Symlink(extra, filepath.Join(f.state, "current-only")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.execute(f.upgrade("2.3.0")); err == nil {
		t.Fatal("followed retention link")
	}
	f.assertActive("2.2.0", "2.0.3")
}
