// Package release renders the four Linux launchers in the private build area.
// It does not install files or communicate with the service manager.
package release

import (
	"embed"
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

//go:embed *.service.in *.desktop.in
var templates embed.FS

var launchers = [...]string{"clash-native.service", "clash-native-guard.service", "ui.desktop", "tray.desktop"}
var accountName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
var releaseVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-rc[0-9]+)?$`)
var errIdentity = errors.New("构建账号、主组或主目录无效")

type Identity struct {
	User, Group, Home string
}

// Building and installing must bind to the same local account.
// Never derive account names from environment variables.
func bindAccount(uid, euid, gid, egid int, home string, account *user.User, group *user.Group) (Identity, error) {
	if uid <= 0 || gid <= 0 || uid != euid || gid != egid || account == nil || group == nil ||
		account.Uid != strconv.Itoa(uid) || account.Gid != strconv.Itoa(gid) || group.Gid != account.Gid ||
		!accountName.MatchString(account.Username) || !accountName.MatchString(group.Name) ||
		home != account.HomeDir || home != "/home/"+account.Username {
		return Identity{}, errIdentity
	}
	return Identity{account.Username, group.Name, home}, nil
}

func Caller() (Identity, error) {
	uid, gid := os.Getuid(), os.Getgid()
	account, err := user.LookupId(strconv.Itoa(uid))
	if err != nil {
		return Identity{}, errIdentity
	}
	group, err := user.LookupGroupId(strconv.Itoa(gid))
	if err != nil {
		return Identity{}, errIdentity
	}
	return bindAccount(uid, os.Geteuid(), gid, os.Getegid(), os.Getenv("HOME"), account, group)
}

func (id Identity) render(dir, bin string) error {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || !filepath.IsAbs(dir) || !filepath.IsAbs(bin) ||
		strings.ContainsAny(bin, " \t\r\n") {
		return errors.New("构建目录不安全")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, name := range launchers {
		out, err := id.Content(name, bin)
		if err != nil {
			return err
		}
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		_, err = f.Write(out)
		closeErr := f.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func Prepare(args []string) error {
	if len(args) != 3 || !releaseVersion.MatchString(args[2]) || filepath.Base(args[1]) != args[2] {
		return errors.New("构建目录名必须与候选版本号一致")
	}
	id, err := Caller()
	if err != nil {
		return err
	}
	if err = id.render(args[0], args[1]); err != nil {
		return err
	}
	return id.render(args[1], filepath.Join("/opt/clash-node-autoselect/releases", args[2]))
}

// Content is shared by the package builder and deployment verifier.
func (id Identity) Content(name, bin string) ([]byte, error) {
	src, err := templates.ReadFile(name + ".in")
	if err != nil {
		return nil, err
	}
	replace := strings.NewReplacer("@USER@", id.User, "@GROUP@", id.Group, "@HOME@", id.Home, "@BIN@", bin)
	return []byte(replace.Replace(string(src))), nil
}
