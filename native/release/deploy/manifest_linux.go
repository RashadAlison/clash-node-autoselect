package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"

	"clash-node-autoselect/native/internal/localfile"
)

var (
	versionPattern = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)(?:-rc([0-9]+))?$`)
	legacyDir      = regexp.MustCompile(`^backup-native-[A-Za-z0-9_-]+$`)
	hashPattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
	desktopSuffix  = regexp.MustCompile(`^-[0-9a-f]{16}$`)
	errManifest    = errors.New("原生版本清单无效或已变化")
)

func validVersion(version string) bool { return versionPattern.MatchString(version) }

func newer(a, b string) bool {
	x, y := versionPattern.FindStringSubmatch(a), versionPattern.FindStringSubmatch(b)
	if x == nil || y == nil {
		return false
	}
	for i := 1; i <= 4; i++ {
		if i == 4 && (x[i] == "" || y[i] == "") {
			return x[i] == "" && y[i] != "" // Final follows every release candidate.
		}
		left, right := strings.TrimLeft(x[i], "0"), strings.TrimLeft(y[i], "0")
		if len(left) != len(right) {
			return len(left) > len(right)
		}
		if left != right {
			return left > right
		}
	}
	return false
}

func sumHex(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func validHashes(hashes map[string]string) bool {
	if len(hashes) != len(releaseFiles) {
		return false
	}
	for _, name := range releaseFiles {
		if !hashPattern.MatchString(hashes[name]) {
			return false
		}
	}
	return true
}

func validRecord(r record) bool {
	if !validVersion(r.Current) || !validHashes(r.Hashes) {
		return false
	}
	p := r.Previous
	return p == nil || (newer(r.Current, p.Version) && validHashes(p.Hashes) &&
		(p.Desktop == p.Version || strings.HasPrefix(p.Desktop, p.Version) &&
			desktopSuffix.MatchString(strings.TrimPrefix(p.Desktop, p.Version))))
}

// Use maps so encoding/json sorts every key, as in the original v2 checksum.
func canonicalRecord(r record) []byte {
	var previous any
	if p := r.Previous; p != nil {
		previous = map[string]any{"version": p.Version, "hashes": p.Hashes, "desktop": p.Desktop, "tray": p.Tray}
	}
	b, _ := json.Marshal(map[string]any{"current": r.Current, "hashes": r.Hashes, "previous": previous})
	return b
}

type manifestEnvelope struct {
	Version int             `json:"version"`
	Release json.RawMessage `json:"release"`
	SHA256  string          `json:"sha256"`
}

func (h *host) privateRecordFile(dir, name string) ([]byte, error) {
	path := filepath.Join(dir, name)
	if !safeReleasePath(dir, h.uid, true, 0077) || !safeReleasePath(path, h.uid, false, 0077) {
		return nil, errors.New("版本记录路径或权限异常")
	}
	return localfile.Read(path, 4<<20)
}

func (h *host) load(dir string) (record, error) {
	if dir != filepath.Join(h.state, "native-releases") {
		return record{}, errManifest
	}
	raw, err := h.privateRecordFile(dir, "manifest.json")
	if err != nil {
		return record{}, err
	}
	var envelope manifestEnvelope
	var r record
	var fields map[string]any
	if json.Unmarshal(raw, &envelope) != nil || envelope.Version != 2 ||
		json.Unmarshal(envelope.Release, &r) != nil || !validRecord(r) ||
		json.Unmarshal(envelope.Release, &fields) != nil {
		return record{}, errManifest
	}
	// Reject extra or missing fields, including a missing false-valued tray flag.
	normalized, _ := json.Marshal(fields)
	if !bytes.Equal(normalized, canonicalRecord(r)) || sumHex(normalized) != envelope.SHA256 {
		return record{}, errManifest
	}
	return r, nil
}

// The caller holds the shared lock. Persist syncs both the file and its directory.
func (h *host) save(r record) error {
	if !validRecord(r) || !safeReleasePath(h.state, h.uid, true, 0022) {
		return errManifest
	}
	dir := filepath.Join(h.state, "native-releases")
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	if !safeReleasePath(dir, h.uid, true, 0077) {
		return errManifest
	}
	data := canonicalRecord(r)
	if err := localfile.Persist(filepath.Join(dir, "manifest.json"), manifestEnvelope{2, data, sumHex(data)}, true); err != nil {
		return err
	}
	state, err := os.Open(h.state)
	if err != nil {
		return err
	}
	defer state.Close()
	if err = state.Sync(); err != nil {
		return err
	}
	if got, err := h.load(dir); err != nil || !reflect.DeepEqual(got, r) {
		return errors.New("原生版本记录读回失败")
	}
	return nil
}

type legacyRecord struct {
	Version int
	Units   struct{ Candidate string }
	Upgrade json.RawMessage
}

// The v1 payload contains retired files. Only the metadata and its checksum are read.
func (h *host) readV1(dir string) (legacyRecord, string, error) {
	var v legacyRecord
	if filepath.Dir(dir) != h.state || !legacyDir.MatchString(filepath.Base(dir)) {
		return v, "", errManifest
	}
	raw, err := h.privateRecordFile(dir, "manifest.json")
	if err != nil {
		return v, "", err
	}
	checksum, err := h.privateRecordFile(dir, "sha256")
	digest := sumHex(raw)
	if err != nil || strings.TrimSpace(string(checksum)) != digest || json.Unmarshal(raw, &v) != nil ||
		v.Version != 1 || !validVersion(v.Units.Candidate) || (v.Upgrade != nil && v.Upgrade[0] != '{') {
		return v, "", errManifest
	}
	return v, digest, nil
}

func (h *host) migrateRecord(dir string) (record, error) {
	if _, err := os.Lstat(filepath.Join(h.state, "native-releases", "manifest.json")); !os.IsNotExist(err) {
		return record{}, errors.New("已有原生版本清单，拒绝覆盖")
	}
	v, _, err := h.readV1(dir)
	if err != nil {
		return record{}, err
	}
	r := record{Current: v.Units.Candidate}
	if v.Upgrade != nil {
		var u struct {
			Previous, Manifest, Desktop string
			Tray                        *bool
			Old                         map[string]string `json:"old_hashes"`
			New                         map[string]string `json:"new_hashes"`
		}
		if json.Unmarshal(v.Upgrade, &u) != nil || u.Tray == nil || !legacyDir.MatchString(u.Previous) {
			return record{}, errManifest
		}
		old, digest, err := h.readV1(filepath.Join(h.state, u.Previous))
		if err != nil || digest != u.Manifest {
			return record{}, errManifest
		}
		r.Hashes = u.New
		r.Previous = &release{Version: old.Units.Candidate, Hashes: u.Old, Desktop: u.Desktop, Tray: *u.Tray}
		if !validRecord(r) {
			return record{}, errManifest
		}
		if _, err := h.installed(r.Previous.Version, u.Old); err != nil {
			return record{}, err
		}
	}
	r.Hashes, err = h.installed(r.Current, r.Hashes)
	return r, err
}
