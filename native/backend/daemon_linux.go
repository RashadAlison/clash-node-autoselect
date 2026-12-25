//go:build linux && cgo && linuxservice

package backend

import (
	"clash-node-autoselect/native/control"
	"clash-node-autoselect/native/internal/localfile"
	"clash-node-autoselect/native/watch"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func linuxDefaults(home string) Config {
	c := baseDefaults()
	state := home + "/.local/state/clash-node-autoselect/"
	c.home = home
	c.State = state + "state.json"
	c.Lock = state + "run.lock"
	c.Selections = home + "/.local/state/clash-headless/selections.json"
	c.Trigger = "/run/clash-node-autoselect/trigger.json"
	c.Clash = home + "/.local/share/io.github.clash-verge-rev.clash-verge-rev/clash-verge.yaml"
	c.CPAKey = home + "/.config/clash-node-autoselect/cpa-api-key"
	c.AuthDir = home + "/.config/cli-proxy-api/auths"
	c.CPALog = home + "/.local/state/cli-proxy-api/main.log"
	c.marker = "/run/clash-node-autoselect/maintenance"
	c.gate = home + "/.local/state/clash-headless/lifecycle-pending"
	return c
}

func uplink() bool {
	b, e := os.ReadFile("/proc/net/route")
	if e != nil {
		return false
	}
	for _, l := range strings.Split(string(b), "\n") {
		v := strings.Fields(l)
		if len(v) <= 7 {
			continue
		}
		flags, e := strconv.ParseUint(v[3], 16, 32)
		if e == nil && flags&1 != 0 && v[1] == "00000000" && v[7] == "00000000" && exists("/sys/class/net/"+v[0]+"/device") {
			return true
		}
	}
	return false
}

func (a *Agent) watchLog(ctx context.Context, submit func(Request)) {
	for ctx.Err() == nil {
		err := watch.Tail(ctx, a.c.CPALog, watch.NewCorrelator(), func(s watch.Signal) {
			if (s.Kind == "gemini" || s.Kind == "location") && len(a.c.Exits) > 0 {
				submit(Request{Op: "repair", at: now()})
			}
			if s.Kind == "chatgpt" || s.Kind == "stream" {
				submit(Request{Op: s.Kind, count: s.Count, at: now()})
			}
		})
		if err != nil && ctx.Err() == nil {
			log.Print("日志暂不可用，30 秒后重试")
			wait(ctx, 30*time.Second)
		}
	}
}

func (a *Agent) daemon(ctx context.Context, m healthBackend, path string) error {
	l, err := listen(path)
	if err != nil {
		return err
	}
	return a.runService(ctx, m, func(ctx context.Context) error { return a.serve(ctx, l) }, a.watchLog)
}
func execute(ctx context.Context) error {
	home, e := os.UserHomeDir()
	if e != nil {
		return e
	}
	config := flag.String("config", home+"/.config/clash-node-autoselect/config.json", "选择器配置")
	sock := flag.String("socket", "", "本机控制接口")
	db := flag.String("db", "", "历史库路径")
	verbose := flag.Bool("verbose", false, "诊断模式")
	reassign := flag.Bool("allow-live-reassignment", false, "专用出口重分配")
	flags := map[string]*bool{}
	for _, s := range []string{"version", "guard", "preflight", "daemon", "shadow", "summary", "s", "status", "dry-run", "recover", "resume-auto", "check-primary", "assign-exits", "preview-exits", "check-exits"} {
		flags[s] = flag.Bool(s, false, s)
	}
	flag.Parse()
	mode := ""
	for n, p := range flags {
		if *p {
			if mode != "" {
				return errors.New("操作选项互斥")
			}
			mode = n
		}
	}
	if flag.NArg() != 0 || *reassign && mode != "assign-exits" {
		return errors.New("参数无效")
	}
	if mode == "version" {
		fmt.Println(Version)
		return nil
	}
	if mode == "guard" {
		return guard(ctx)
	}
	if os.Geteuid() == 0 {
		return errors.New("选点服务必须以普通用户启动")
	}
	c, e := readConfig(*config, linuxDefaults(home))
	if e != nil {
		return errors.New("配置检查失败")
	}
	if *verbose {
		log.Print("配置解析通过")
	}
	ro := mode == "preflight" || mode == "shadow" || mode == "status" || mode == "summary" || mode == "s" || mode == "dry-run"
	m := linuxMihomo(c, ro)
	defer m.close()
	a := Agent{line: &lineHealth{}, c: c, m: m, online: uplink, readOnly: ro, store: newMemoryHistory()}
	if mode == "preflight" {
		if !c.supported() {
			return unsupported
		}
		if c.blocked() || exists(a.journal()) || !a.online() {
			return errors.New("维护、回退或物理网络状态不允许交接")
		}
		if e = m.Rule(ctx, false); e != nil {
			return e
		}
		s, e := loadState(c.State)
		if e != nil {
			return e
		}
		i, e := m.Inventory(ctx)
		if e != nil {
			return e
		}
		if len(i.Names) == 0 || !slices.Contains(i.Names, i.Current) {
			return errors.New("找不到有效的当前线路")
		}
		if !maps.Equal(i.Choices, s.Observed) {
			return errors.New("手选尚未被原服务确认")
		}
		var selections map[string]string
		b, e := localfile.Read(c.Selections, 4<<20)
		if e != nil || json.Unmarshal(b, &selections) != nil {
			return errors.New("未取得完整恢复快照")
		}
		for g, v := range i.Choices {
			if selections[g] != v {
				return errors.New("当前组和持久快照不一致")
			}
		}
		for _, file := range []string{c.State, c.Clash, c.configPath, c.Selections} {
			fi, e := os.Lstat(file)
			if e != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 {
				return errors.New("配置或恢复文件权限不符合要求")
			}
		}
		fmt.Println("只读预检通过，候选数", len(i.Names), "受管组数", len(i.Choices))
		return nil
	}
	if mode == "check-primary" {
		if !c.supported() {
			return unsupported
		}
		if a.validated(ctx, "", false, false) != "success" {
			return inconclusive
		}
		return nil
	}
	if mode == "check-exits" || mode == "assign-exits" || mode == "preview-exits" {
		if mode == "assign-exits" {
			if e = authority(home); e != nil {
				return e
			}
		}
		return a.exits(ctx, mode, *reassign)
	}
	if ro && mode != "shadow" {
		out, e := a.status(ctx)
		if e != nil {
			return e
		}
		if mode == "dry-run" {
			return json.NewEncoder(os.Stdout).Encode(reply{"read_only": true, "source": "已保存的最近决策", "decision": out["decision"], "current": out["current"]})
		}
		if mode == "summary" || mode == "s" {
			choices := out["choices"].(map[string]string)
			fmt.Printf("当前节点 %s，候选 %d，策略组 %d\n", out["current"], len(out["nodes"].([]reply)), len(choices))
			for _, g := range slices.Sorted(maps.Keys(choices)) {
				fmt.Printf("%s  %s\n", g, choices[g])
			}
			count := 0
			for _, n := range out["nodes"].([]reply) {
				if n["standby"] == true {
					count++
				}
			}
			fmt.Printf("模式 %s，可用备用 %d，手选保护剩余 %d 秒\n", c.Mode, count, max(int64(0), out["until"].(int64)-time.Now().Unix()))
			if p, ok := out["probes"].(control.ProbeStatus); ok {
				fmt.Printf("今日常规探测 %d/%d 次（优选 %d，备用 %d），故障恢复 %d，手动操作 %d，暂缓 %d 个节点\n",
					p.Scheduled+p.Standby, p.Settings.DailyLimit, p.Scheduled, p.Standby, p.Recovery, p.Manual, p.Deferred)
			}
			return nil
		}
		return json.NewEncoder(os.Stdout).Encode(out)
	}
	if !ro {
		if !c.supported() {
			return unsupported
		}
		if e = authority(home); e != nil {
			return e
		}
	}
	if *db == "" {
		if ro {
			*db = ":memory:"
		} else {
			*db = filepath.Join(filepath.Dir(c.State), "native-history.db")
		}
	}
	{
		if ro && *db != ":memory:" && (filepath.Dir(filepath.Clean(*db)) == filepath.Dir(c.State) || filepath.Clean(*db) == filepath.Clean(c.Selections)) {
			return errors.New("影子实例需要独立历史库")
		}
		dbStore, e := openStore(*db)
		if e != nil {
			return e
		}
		defer dbStore.Close()
		a.store = dbStore
		if e = a.importHistory(ctx); e != nil {
			return e
		}
	}
	if mode == "daemon" || mode == "shadow" {
		if *sock == "" {
			runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
			if runtimeDir == "" {
				runtimeDir = fmt.Sprintf("/run/user/%d", os.Geteuid())
			}
			name := "control.sock"
			if ro {
				name = "shadow.sock"
			}
			*sock = filepath.Join(runtimeDir, "clash-node-autoselect", name)
			if !ro {
				*sock = "/run/clash-node-autoselect-native/control.sock"
			}
		}
		return a.daemon(ctx, m, *sock)
	}
	if mode == "recover" {
		return a.trigger(ctx)
	}
	if mode == "resume-auto" {
		i, e := m.Inventory(ctx)
		if e != nil {
			return e
		}
		s, e := loadState(c.State)
		if e != nil {
			return e
		}
		if e = a.run(ctx, Request{Op: "resume", Revision: revision(i, s, c)}); e != nil {
			return e
		}
	}
	return a.run(ctx, Request{Op: "full"})
}
func authority(home string) error {
	ownerHome, e := authorizedHome()
	if e != nil {
		return e
	}
	if ownerHome != home {
		return errors.New("当前用户未获接管权限")
	}
	return nil
}

func authorizedHome() (string, error) {
	// A candidate build must never acquire production write authority by accident.
	exe, e := os.Executable()
	if e != nil {
		return "", e
	}
	path := "/etc/clash-node-autoselect/native-owner"
	f, e := os.Lstat(path)
	if e != nil || f.Sys().(*syscall.Stat_t).Uid != 0 || !f.Mode().IsRegular() || f.Mode().Perm()&0022 != 0 {
		return "", errors.New("尚未完成后端接管")
	}
	b, e := localfile.Read(path, 4096)
	if e != nil {
		return "", e
	}
	return parseOwner(string(b), exe)
}

func parseOwner(marker, exe string) (string, error) {
	lines := strings.Split(marker, "\n")
	if len(lines) != 3 || lines[0] != exe || !filepath.IsAbs(lines[1]) || lines[2] != "" {
		return "", errors.New("当前版本未获接管权限")
	}
	return lines[1], nil
}
func defaultMemoryLimit() {
	// The Go runtime already applied the service-specific GOMEMLIMIT.
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(23 << 20)
	}
}

// LinuxMain starts the installed Linux CLI, selector service or privileged guard.
func LinuxMain() {
	syscall.Umask(0077)
	defaultMemoryLimit()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	e := execute(ctx)
	cancel()
	if e != nil {
		log.Print(e)
		os.Exit(1)
	}
}

func (a *Agent) trigger(ctx context.Context) error {
	r := Request{Op: "manual", count: 1}
	b, e := localfile.Read(a.c.Trigger, 65536)
	if e != nil && !os.IsNotExist(e) {
		return e
	}
	if e == nil {
		var v struct {
			Category  string
			Count     int
			Timestamp float64
		}
		if json.Unmarshal(b, &v) != nil || v.Timestamp < 0 || v.Timestamp > now()+5 || v.Timestamp > 0 && now()-v.Timestamp > 300 {
			return inconclusive
		}
		r.count = max(1, v.Count)
		r.at = v.Timestamp
		switch v.Category {
		case "primary", "slow", "manual", "standby", "stream", "chatgpt":
			r.Op = v.Category
		case "gemini", "location", "upstream", "transport":
			r.Op = "repair"
		default:
			return inconclusive
		}
	}
	if e = a.run(ctx, r); e != nil {
		return e
	}
	if len(b) > 0 {
		if after, err := localfile.Read(a.c.Trigger, 65536); err == nil && string(b) == string(after) {
			return os.Remove(a.c.Trigger)
		}
	}
	return nil
}
