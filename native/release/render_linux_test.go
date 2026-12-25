package release

import (
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

func TestReleaseAccount(t *testing.T) {
	for _, tc := range []string{"valid", "root", "root group", "effective user", "effective group", "uid", "gid", "primary", "home", "record", "name", "group"} {
		t.Run(tc, func(t *testing.T) {
			uid, euid, gid, egid := 1234, 1234, 4321, 4321
			home := "/home/demo"
			u := user.User{Username: "demo", Uid: "1234", Gid: "4321", HomeDir: home}
			g := user.Group{Name: "demo-group", Gid: "4321"}
			switch tc {
			case "root":
				uid, euid, u.Uid = 0, 0, "0"
			case "root group":
				gid, egid, u.Gid, g.Gid = 0, 0, "0", "0"
			case "effective user":
				euid++
			case "effective group":
				egid++
			case "uid":
				u.Uid = "1235"
			case "gid":
				g.Gid = "1234"
			case "primary":
				u.Gid = "1234"
			case "home":
				home = "/home/other"
			case "record":
				u.HomeDir = "/home/other"
			case "name":
				u.Username = "-demo"
				home = "/home/" + u.Username
				u.HomeDir = home
			case "group":
				g.Name = "bad group"
			}
			id, err := bindAccount(uid, euid, gid, egid, home, &u, &g)
			if (err == nil) != (tc == "valid") {
				t.Fatal("unexpected account validation result")
			}
			if err == nil && (id.User != "demo" || id.Group != "demo-group" || id.Home != home) {
				t.Fatal("wrong template values")
			}
		})
	}
}

func TestReleaseTemplates(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	id := Identity{"demo", "demo-group", "/home/demo"}
	const bin = "/opt/clash-node-autoselect/releases/2.2.0"
	if err := id.render(dir, bin); err != nil {
		t.Fatal(err)
	}
	for _, name := range launchers {
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if !strings.Contains(text, bin+"/node-") || strings.Contains(text, "@") {
			t.Fatal("invalid launcher", name)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("unsafe launcher", name)
		}
		if strings.HasSuffix(name, ".service") {
			for _, rule := range []string{"Group=demo-group\n", "ConditionPathExists=/etc/clash-node-autoselect/native-owner\n", "NoNewPrivileges=true\n", "Restart=always\n"} {
				if !strings.Contains(text, rule) {
					t.Fatal("missing service constraint", name, rule)
				}
			}
			if strings.Contains(name, "guard") {
				if !strings.Contains(text, "User=root\n") || !strings.Contains(text, "/node-agent --guard\n") {
					t.Fatal("guard identity")
				}
			} else if !strings.Contains(text, "User=demo\n") || !strings.Contains(text, "Environment=HOME=/home/demo\n") {
				t.Fatal("selector identity")
			}
		}
	}
	if err := id.render(dir, bin); err == nil {
		t.Fatal("overwrote existing files")
	}
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := id.render(dir, bin); err == nil {
		t.Fatal("unsafe build directory")
	}
	if err := Prepare([]string{dir, bin, "2.0.1"}); err == nil {
		t.Fatal("accepted a mismatched version")
	}
}
