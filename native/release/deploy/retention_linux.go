package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
)

// This opt-in belongs to one installation. A missing predecessor alone
// does not change the policy (e.g. after a normal rollback).
func (h *host) currentOnly() (bool, error) {
	path := filepath.Join(h.state, "current-only")
	if absent(path) {
		return false, nil
	}
	st, err := os.Lstat(path)
	if err != nil || !safeReleasePath(path, h.uid, false, 0077) || st.Size() != 0 {
		return false, errors.New("本机版本保留设置异常")
	}
	return true, nil
}

func (h *host) keepCurrent(dir string, check bool) error {
	enabled, err := h.currentOnly()
	if err != nil {
		return err
	}
	r, err := h.load(dir)
	if err != nil {
		return err
	}
	if _, err = h.installed(r.Current, r.Hashes); err != nil {
		return err
	}
	route, err := h.route(filepath.Join(h.releases, r.Current))
	if err != nil {
		return err
	}
	if _, err = h.running(r, route, false); err != nil {
		return err
	}
	old := r.Previous
	if old != nil {
		if _, err = h.removable(*old); err != nil {
			return err
		}
	}
	if check {
		return nil
	}
	if saved, e := h.load(dir); e != nil || !reflect.DeepEqual(saved, r) || h.interrupted() {
		return errManifest
	}
	if err = h.unlocked(); err != nil {
		return err
	}
	if old != nil {
		if err = h.dropPrevious(dir, r); err != nil {
			return err
		}
	}
	// Failed cleanup must never opt this host into future deletions.
	if enabled {
		return nil
	}
	f, err := os.OpenFile(filepath.Join(h.state, "current-only"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	return f.Close()
}

func (h *host) dropPrevious(dir string, r record) error {
	current := record{Current: r.Current, Hashes: r.Hashes}
	if err := h.save(current); err != nil {
		return err
	}
	if err := h.retire(*r.Previous, current); err != nil {
		// Restore the reference only if deletion never started and the
		// complete, verified pair is still present.
		if saved, e := h.load(dir); e == nil && reflect.DeepEqual(saved, current) {
			if _, e = h.verifyRelease(*r.Previous); e == nil {
				return errors.Join(err, h.save(r))
			}
		}
		return err
	}
	return nil
}
