package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestNativeManifest(t *testing.T) {
	if !newer("2.10.0", "2.9.9") || !newer("2.1.0", "2.1.0-rc10") ||
		!newer("2.1.0-rc10", "2.1.0-rc9") || newer("2.1.0-rc1", "2.1.0") || newer("2.1.0", "2.1.0") {
		t.Fatal("incorrect version ordering")
	}
	h := testHost(t)
	hashes := make(map[string]string)
	for _, name := range releaseFiles {
		hashes[name] = sumHex([]byte(name))
	}
	r := record{"2.2.0", hashes, &release{"2.1.0", hashes, "2.1.0-a0b1c2d3e4f56789", false}}
	// Digest from the original v2 writer, using the same synthetic file names.
	if sumHex(canonicalRecord(r)) != "2870b2c75a2eb2dd38c3bc9aba3fafa243731a1e5b9d471dcbb803d127a48ecb" {
		t.Fatal("incompatible v2 checksum")
	}
	if err := h.save(r); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(h.state, "native-releases")
	path := filepath.Join(dir, "manifest.json")
	if got, err := h.load(dir); err != nil || !reflect.DeepEqual(got, r) {
		t.Fatal("roundtrip failed", err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.load(dir); err == nil {
		t.Fatal("public manifest accepted")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	r.Previous.Desktop = "../2.1.0"
	if h.save(r) == nil {
		t.Fatal("unsafe desktop path accepted")
	}
	r.Previous = nil
	if err := h.save(r); err != nil {
		t.Fatal(err)
	}
	if !onlyReleaseFiles(dir, []string{"manifest.json"}) {
		t.Fatal("kept obsolete records")
	}
	if err := os.WriteFile(path, []byte(`{"version":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.load(dir); err == nil {
		t.Fatal("broken manifest accepted")
	}
}

func TestImportVersionMetadata(t *testing.T) {
	h := testHost(t)
	h.run = func(args ...string) (string, error) {
		if len(args) != 2 || args[1] != "--version" {
			t.Fatal("unexpected command")
		}
		return filepath.Base(filepath.Dir(args[0])), nil
	}
	old, latest := "2.1.0", "2.2.0"
	oldHashes := testPackage(t, h, filepath.Join(h.releases, old))
	newHashes := testPackage(t, h, filepath.Join(h.releases, latest))
	writeV1 := func(version string, receipt map[string]any) (string, string) {
		t.Helper()
		dir, err := os.MkdirTemp(h.state, "backup-native-")
		if err != nil {
			t.Fatal(err)
		}
		manifest := map[string]any{"version": 1, "units": map[string]string{"candidate": version}, "files": []string{"missing-payload"}}
		if receipt != nil {
			manifest["upgrade"] = receipt
		}
		data, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string][]byte{"manifest.json": data, "sha256": []byte(sumHex(data))} {
			if err := os.WriteFile(filepath.Join(dir, name), value, 0600); err != nil {
				t.Fatal(err)
			}
		}
		return dir, sumHex(data)
	}
	previous, digest := writeV1(old, nil)
	latestDir, _ := writeV1(latest, map[string]any{"previous": filepath.Base(previous), "manifest": digest,
		"old_hashes": oldHashes, "new_hashes": newHashes, "desktop": old, "tray": true})
	got, err := h.migrateRecord(latestDir)
	want := record{latest, newHashes, &release{old, oldHashes, old, true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("invalid v1 metadata import", err)
	}
	if _, err := os.Lstat(filepath.Join(h.state, "native-releases")); !os.IsNotExist(err) {
		t.Fatal("preflight wrote a manifest")
	}
	if err := os.WriteFile(filepath.Join(previous, "sha256"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.migrateRecord(latestDir); err == nil {
		t.Fatal("imported a tampered predecessor")
	}
}
