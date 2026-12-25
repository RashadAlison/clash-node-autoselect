package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"

	"clash-node-autoselect/native/internal/localfile"
)

func (h *host) stopServices() error {
	for i := len(units) - 1; i >= 0; i-- {
		_, err := h.run("sudo", "-n", "systemctl", "stop", units[i])
		if e := h.gate(); e != nil || err != nil {
			return errors.Join(e, err)
		}
		if err = h.requireState(units[i], "inactive"); err != nil {
			return err
		}
	}
	return h.idle()
}

func (h *host) verifyRelease(r release) (string, error) {
	if _, err := h.installed(r.Version, r.Hashes); err != nil {
		return "", err
	}
	return h.revision(r.Version, r.Desktop)
}

func (h *host) activate(r release, before selection) error {
	gui, err := h.verifyRelease(r)
	if err != nil {
		return err
	}
	for _, name := range units {
		data, err := localfile.Read(filepath.Join(h.releases, r.Version, name), 64<<10)
		if err != nil || sumHex(data) != r.Hashes[name] {
			return errors.New("服务文件与发布清单不符")
		}
		if err = h.write(filepath.Join(h.system, name), data, 0644); err != nil {
			return err
		}
	}
	if err = h.launchers(r.Version, gui, true); err != nil {
		return err
	}
	if err = h.write(h.owner, h.ownerContent(r.Version), 0644); err != nil {
		return err
	}
	if _, err = h.run("sudo", "-n", "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if err = h.gate(); err != nil {
		return err
	}
	for _, name := range units {
		if _, err = h.run("sudo", "-n", "systemctl", "start", name); err != nil {
			return err
		}
	}
	if r.Tray {
		if err = h.launch(gui); err != nil {
			return err
		}
	}
	active, err := h.running(record{Current: r.Version, Hashes: r.Hashes}, before, false)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(active, r) {
		return errors.New("启动后桌面或托盘状态不符")
	}
	return nil
}

func (h *host) commitRelease(target release, next record, before selection) error {
	if err := h.stopServices(); err != nil {
		return err
	}
	if err := h.activate(target, before); err != nil {
		return err
	}
	if h.interrupted() {
		return errors.New("版本切换已中断")
	}
	if err := h.save(next); err != nil {
		return err
	}
	return h.changeGate(false)
}

// Never open the maintenance gate until both the services and their record
// agree again. Recovery runs to completion even if shutdown was requested.
func (h *host) restore(targetGUI string, source release, original record, before selection) error {
	if err := h.gate(); err != nil {
		return err
	}
	if err := h.closeTray(targetGUI); err != nil {
		return err
	}
	if err := h.stopServices(); err != nil {
		return err
	}
	if err := h.activate(source, before); err != nil {
		return err
	}
	if err := h.save(original); err != nil {
		return err
	}
	return h.changeGate(false)
}

// An empty folder consumes the only previous release. No recovery chain is built.
func (h *host) exchange(dir, folder string, check bool) error {
	original, err := h.load(dir)
	if err != nil {
		return err
	}
	if _, err = h.installed(original.Current, original.Hashes); err != nil {
		return err
	}
	current := filepath.Join(h.releases, original.Current)
	before, err := h.route(current)
	if err != nil {
		return err
	}
	source, err := h.running(original, before, true)
	if err != nil {
		return err
	}
	var next record
	var target release
	retired := []*release{original.Previous}
	if folder != "" {
		name := filepath.Base(folder)
		if !newer(name, original.Current) {
			return errors.New("升级需要更高的版本号")
		}
		hashes, err := h.candidate(folder)
		if err != nil {
			return err
		}
		if err = h.checkStage(folder, hashes); err != nil {
			return err
		}
		target = release{Version: name, Hashes: hashes, Desktop: name, Tray: source.Tray}
		only, err := h.currentOnly()
		if err != nil {
			return err
		}
		if only {
			retired = append(retired, &source)
		} else {
			next.Previous = &source
		}
	} else {
		if original.Previous == nil {
			return errors.New("没有可用的上一原生版本")
		}
		target = *original.Previous
		if _, err = h.verifyRelease(target); err != nil {
			return err
		}
		retired = []*release{&source}
	}
	next.Current, next.Hashes = target.Version, target.Hashes
	dest := filepath.Join(h.releases, target.Version)
	candidate := dest
	if folder != "" {
		candidate = folder
	}
	for _, path := range []string{current, candidate} {
		if err = h.preflight(path, before); err != nil {
			return err
		}
	}
	if check {
		return nil
	}
	if folder != "" {
		if err = h.stage(folder, target.Hashes); err != nil {
			return err
		}
		if err = h.preflight(dest, before); err != nil {
			return err
		}
	}
	targetGUI, err := h.verifyRelease(target)
	if err != nil {
		return err
	}
	gui, err := h.revision(source.Version, source.Desktop)
	if err != nil {
		return err
	}
	saved, err := h.load(dir)
	if err != nil || !reflect.DeepEqual(saved, original) {
		return errManifest
	}
	active, err := h.running(original, before, true)
	if err != nil || !reflect.DeepEqual(active, source) {
		return errors.New("暂存期间运行版本或托盘已变化")
	}
	if err = h.unlocked(); err != nil {
		return err
	}
	if h.interrupted() {
		return errors.New("已取消切换")
	}
	if err = h.gate(); err != nil {
		return err
	}
	if err = h.closeTray(gui); err != nil {
		// Nothing has touched the services yet. If the old supervisor was
		// stopped just before a timeout, restore only the original tray.
		if source.Tray && !h.trayReady(gui) {
			_ = h.launch(gui)
		}
		active, verifyErr := h.running(original, before, true)
		if verifyErr == nil && reflect.DeepEqual(active, source) {
			if e := h.changeGate(false); e == nil {
				return err
			}
		}
		return errors.Join(err, errors.New("原服务未切换，请检查托盘和维护标记"))
	}
	if err = h.commitRelease(target, next, before); err != nil {
		if recovery := h.restore(targetGUI, source, original, before); recovery != nil {
			return errors.Join(err, errors.New("恢复未完成，请检查维护标记和服务状态"), recovery)
		}
		return errors.Join(err, errors.New("已恢复原生版本与清单"))
	}
	for _, old := range retired {
		if old != nil && h.retire(*old, next) != nil {
			fmt.Fprintln(os.Stderr, "切换成功，旧版本仍在使用或文件已变化，请核对旧版本目录。")
		}
	}
	return nil
}

func (h *host) migrate(path string, check bool) error {
	r, err := h.migrateRecord(path)
	if err != nil {
		return err
	}
	dir := filepath.Join(h.releases, r.Current)
	before, err := h.route(dir)
	if err != nil {
		return err
	}
	if _, err = h.running(r, before, true); err != nil {
		return err
	}
	if err = h.preflight(dir, before); err != nil {
		return err
	}
	if r.Previous != nil {
		if _, err = h.revision(r.Previous.Version, r.Previous.Desktop); err != nil {
			return err
		}
		if err = h.preflight(filepath.Join(h.releases, r.Previous.Version), before); err != nil {
			return err
		}
	}
	if check {
		return nil
	}
	if h.interrupted() || !absent(filepath.Join(h.state, "native-releases/manifest.json")) {
		return errManifest
	}
	return h.save(r)
}
