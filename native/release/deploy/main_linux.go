package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	builder "clash-node-autoselect/native/release"
)

const usage = `用法  ./deploy.sh --native 操作 路径 [--previous 清单目录]
  --check                     验证候选发布包
  --check-migrate, --migrate   预检或迁移旧原生事务目录
  --check-upgrade, --upgrade   预检或安装候选发布包，需 --previous
  --check-current-only         仅核验当前安装和待清理版本
  --current-only               删除上一个版本，后续升级只保留当前版本
  --check-rollback-upgrade     预检清单中的上一个 Go 版本
  --rollback-upgrade           回退到上一个 Go 版本
  --reconnect-tray             依据当前清单重连托盘
  --desktop-release            更新桌面目录，需 --previous`

type options struct{ op, path, previous string }

// Exact names only. For example, --rollback must never select --rollback-upgrade.
func parse(args []string) (options, error) {
	var o options
	invalid := errors.New("操作与目录参数不匹配")
	for len(args) > 0 {
		name, val, inline := strings.Cut(args[0], "=")
		args = args[1:]
		if !inline {
			if len(args) == 0 {
				return o, invalid
			}
			val, args = args[0], args[1:]
		}
		if val == "" || strings.HasPrefix(val, "-") {
			return o, invalid
		}
		path, err := filepath.Abs(val)
		if err != nil {
			return o, invalid
		}
		switch name {
		case "--previous":
			if o.previous != "" {
				return o, invalid
			}
			o.previous = path
		case "--check", "--check-current-only", "--current-only", "--check-migrate", "--migrate", "--check-upgrade", "--upgrade", "--check-rollback-upgrade", "--rollback-upgrade", "--desktop-release", "--reconnect-tray":
			if o.op != "" {
				return o, invalid
			}
			o.op, o.path = name, path
		default:
			return o, invalid
		}
	}
	paired := o.op == "--upgrade" || o.op == "--check-upgrade" || o.op == "--desktop-release"
	if o.op == "" || paired != (o.previous != "") {
		return o, invalid
	}
	return o, nil
}

func (h *host) execute(o options) (string, error) {
	if o.op == "--check" {
		if _, err := h.candidate(o.path); err != nil {
			return "", err
		}
		_, err := h.run(filepath.Join(o.path, "node-agent"), "--preflight")
		return "候选包校验通过，未启停服务", err
	}
	if o.op == "--upgrade" || o.op == "--desktop-release" {
		src := os.Getenv("NODE_DEPLOY_SOURCE")
		if !filepath.IsAbs(src) {
			return "", errors.New("请使用仓库部署入口执行升级")
		}
		if _, err := h.run("go", "-C", src, "test", "-count=1", "-timeout=90s", "./native/release/deploy"); err != nil {
			return "", errors.New("部署隔离测试失败")
		}
		if o.op == "--upgrade" {
			if _, err := h.run("node", "--test", filepath.Join(src, "test_provider_profile.js")); err != nil {
				return "", errors.New("配置增强脚本测试失败")
			}
		}
	}
	check := strings.HasPrefix(o.op, "--check-")
	output := filepath.Join(h.state, "native-releases")
	if check {
		output = "原生版本与清单校验通过，未启停服务"
	}
	err := h.exclusive(func() error {
		switch o.op {
		case "--current-only", "--check-current-only":
			if check {
				output = "当前安装与清理条件已核验，未更改文件"
			} else {
				output = "本机仅保留当前版本"
			}
			return h.keepCurrent(o.path, check)
		case "--migrate", "--check-migrate":
			if check {
				output = "原生版本迁移预检通过，未写入清单"
			}
			return h.migrate(o.path, check)
		case "--upgrade", "--check-upgrade":
			return h.exchange(o.previous, o.path, check)
		case "--rollback-upgrade", "--check-rollback-upgrade":
			return h.exchange(o.path, "", check)
		case "--desktop-release", "--reconnect-tray":
			dir := o.previous
			if o.op == "--reconnect-tray" {
				dir = o.path
			}
			current, err := h.load(dir)
			if err != nil {
				return err
			}
			gui, err := h.binding(current)
			if err != nil {
				return err
			}
			if err = h.requireState(units[0], "active"); err != nil {
				return err
			}
			if o.op == "--desktop-release" {
				dest, backup, err := h.updateDesktop(current.Current, o.path)
				output = dest
				if backup != "" {
					output += "\n" + backup
				}
				return err
			}
			output = "XFCE 已注册节点优选托盘"
			if h.trayReady(gui) {
				return nil
			}
			if err = h.closeTray(gui); err != nil {
				return err
			}
			return h.launch(gui)
		default:
			return os.ErrInvalid
		}
	})
	return output, err
}

func live(ctx context.Context, o options) (string, error) {
	id, err := builder.Caller()
	if err != nil {
		return "", err
	}
	path := "/usr/local/libexec/clash-mihomo-autostart"
	if st, e := os.Stat(path); e != nil || !st.Mode().IsRegular() || syscall.Access(path, 1) != nil {
		return "", errors.New("现有无桌面恢复助手不可用")
	}
	h := layout("/", id)
	h.run = command
	h.write = h.install
	h.terminate = terminateTray
	h.status = h.readStatus
	h.wait = waitReady
	h.interrupted = func() bool { return ctx.Err() != nil }
	h.changeGate = func(create bool) error {
		exe, err := os.Executable()
		if err != nil {
			return err
		}
		action := "remove"
		if create {
			action = "create"
		}
		_, err = h.run("sudo", "-n", exe, "--internal-gate", action, h.token)
		return err
	}
	return h.execute(o)
}

func main() {
	syscall.Umask(0077)
	args := os.Args[1:]
	if len(args) == 3 && args[0] == "--internal-gate" {
		if gateCommand(args[1], args[2]) != nil {
			os.Exit(1)
		}
		return
	}
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Println(usage)
		return
	}
	opts, err := parse(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	output, err := live(ctx, opts)
	if err != nil {
		fmt.Fprintln(os.Stderr, "原生版本操作未完成。", diagnostic(err))
		os.Exit(1)
	}
	fmt.Println(output)
}

// Hide private paths without losing the recovery outcome of a joined error.
func diagnostic(err error) string {
	if multi, ok := err.(interface{ Unwrap() []error }); ok {
		var messages []string
		for _, cause := range multi.Unwrap() {
			messages = append(messages, diagnostic(cause))
		}
		return strings.Join(messages, "。")
	}
	var path *os.PathError
	var link *os.LinkError
	if errors.As(err, &path) || errors.As(err, &link) {
		return "请核对受保护目录、文件和部署权限"
	}
	return err.Error()
}
