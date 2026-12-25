# 原生节点优选

本手册由项目维护者维护，介绍 Linux、systemd 和 XFCE 环境中的原生后台、桌面组件和升级流程。2026-12-25 核对探测说明与桌面选型。功能范围及验证入口见[功能验收清单](FEATURES_CN.md)。

[共享 Go 后端](backend)运行在不同平台的宿主进程内。开发其他桌面客户端、试用模拟节点或配置 Windows 和 macOS 时，请阅读[桌面接入指南](DESKTOP_CN.md)。本页只介绍已有完整 Linux 原生安装的维护。支持升级、回到上一个 Go 版本、独立更新桌面和重连托盘。不提供首次安装入口。

## 进程与权限

- [node-agent](backend/daemon_linux.go) 以普通用户身份常驻。它持有唯一的自动选点队列，监控主线路、读取 CPA 自有日志、更新候选和备用池。systemd 的 `clash-native.service` 在开机时启动。用户退出桌面不会影响它。
- 同一可执行文件的 [--guard](backend/guard_linux.go) 由 `clash-native-guard.service` 作为 root 独立运行。它只承担控制器和 CPA 存活恢复，不接受桌面指令，不参与选点。沿用现有 owner helper、容器身份检查和重启预算。
- [node-tray](desktop/tray.vala) 和 [node-ui](desktop/ui.vala) 均用 Vala 编写。托盘使用 GIO、StatusNotifierItem 和 D-Bus 菜单，由 XFCE 登录项启动，每条桌面会话总线对应一个用户级 systemd 临时服务。从托盘、桌面或应用菜单打开管理窗口时，窗口进程才加载 GTK 3、Cairo 和 JSON-GLib。关窗后窗口进程退出，托盘和后台继续运行。
- 桌面仅通过 [本机套接字](backend/socket_linux.go) 访问 `/run/clash-node-autoselect-native/control.sock`。目录 0700、套接字 0600，双方校验用户身份。每次请求一行 UTF-8 JSON，[协议版本 1](DESKTOP_CN.md#版本-1-消息) 只允许 `status`、`switch`、`resume`、`set_pool` 和 `set_probes`。所有写操作都要求读状态获得的 `revision`。桌面不读取控制器凭据，不新增 TCP 监听。
- 继续使用 `~/.config/clash-node-autoselect/config.json`、`~/.local/state/clash-node-autoselect/state.json`、同目录 run.lock 和 `~/.local/state/clash-headless/selections.json`。配置在启动时解析，候选每轮从控制器动态发现。控制器认证材料随文件身份、大小或变更时间变化重新读取。配置或认证异常时不使用旧密钥执行处置。
- [历史存储](backend/storage_linux.go) 位于状态目录的 `native-history.db`。SQLite 使用 WAL，事件保留 7 天且最多 2000 条，接口最多返回 500 条，窗口显示最近 200 条。统计保留 14 天且最多 672 轮。服务启动时去重导入可读的旧日志和手选成功记录。Go 读写运行状态时保留已有 JSON 中的未知字段，继续使用现有选择快照。不要在服务运行时只复制数据库主文件作为备份。

## 后台自动恢复

[选点服务](release/clash-native.service.in)与[守护服务](release/clash-native-guard.service.in)由系统级 systemd 分别管理。两者均使用 `Restart=always`。程序崩溃、被强制终止或处理 SIGTERM、SIGINT 后以 0 退出，均会触发恢复。首次延迟 2 秒，连续退出时分 4 步增至 60 秒。每 60 秒最多允许 8 次启动，保留快速重复启动保护。管理员执行 `systemctl stop`、关机、部署交接或单元互斥导致的停止不会触发这项自动重启。核对本机网络联动脚本，确保联网时只启动原生服务。

两个单元均要求原生接管标记存在。选点配置缺失或损坏时由程序拒绝启动，systemd 退避重试，修复后可自动恢复。守护服务重启期间保留运行目录，避免丢失维护标记。Go 运行时沿用各自的软内存目标，选点服务 23 MiB，守护服务 14 MiB。实际进程常驻内存可能超过软目标。

排查时先核对服务状态、最近退出结果和重启次数，再查看日志。若发生启动限流，先解决配置、权限或磁盘错误，并确认接管标记、维护门禁和旧版服务状态。不要反复强制启动或直接删除标记。已退出的进程可由 systemd 恢复，进程仍存活但内部阻塞需要另行诊断。

```bash
systemctl show clash-native.service clash-native-guard.service \
  -p Id -p ActiveState -p SubState -p UnitFileState -p Result -p MainPID \
  -p Restart -p RestartUSec -p RestartSteps -p RestartMaxDelayUSec -p NRestarts
journalctl -b -u clash-native.service -u clash-native-guard.service -n 40 --no-pager
```

## 日常使用

在应用菜单或桌面打开“节点优选”。Ctrl+F 搜索，点击列标题可按名称、检测时间、地区、状态、成功率或延迟升降序排列。切换前确认目标，手选保护按配置计时。点击“恢复自动”解除保护，等待下一轮优选。F5 只刷新现有数据。可见时约每 15 秒读一次，最小化或隐藏时停止定时刷新。Esc 先清空搜索，再关闭窗口。Ctrl+W 关闭窗口，托盘菜单可直接打开切换记录或退出托盘。界面无手动或批量测速。

**调整候选范围**　主窗口的搜索和地区筛选只影响显示。要改变自动选点，点击标题栏“候选范围”，选择只选或排除，按节点、地区、来源或关键词设置条件。可以批量勾选搜索结果、反选、设置例外，再核对预览并确认保存。选“全部”并保存可清空限制。切换规则保存在本机，默认不限制地区，保存不会立刻换线。详见[候选范围及升级注意事项](../README_CN.md#候选范围)。

**查看用量和调整探测**　点击“探测设置”查看今日定时优选、备用维护、故障恢复和手动操作的探测次数，以及上次全池检查时间和当前暂缓节点数。可调整每日常规预算和三项间隔，按“确认保存”后自动生效。选择“恢复默认”后仍需确认保存。保存和刷新均不触发测速。详见[探测设置与计数范围](../README_CN.md#探测设置)。

**如何看线路状态**　顶部和“使用中”行展示[后台出口检查结果](backend/line_health.go)，旁边标明检查时间。延迟取最近一次有效样本，并保留它自己的时间。探测成功率与趋势图仍计入失败样本，红叉表示那一次节点探测没有成功。

| 显示 | 含义 |
| --- | --- |
| 线路正常、线路轻微波动 | 实际出口检查通过。若本次读到的节点历史中近 10 分钟出现过失败，显示轻微波动。 |
| 网络异常，复核中、线路不可用 | 出口检查遇到网络错误时先等待复核。最近的网络失败经恢复流程再次确认后，才显示不可用。 |
| 线路暂未确认、线路待检测 | 认证、限流或上游异常无法判断线路是否故障。刚切换或缺少可归属的结果时，等待当前线路的下一次检查。 |
| 出口数据过期、物理网络离线、监测已暂停 | 出口结果超过 45 秒、物理路由消失或服务进入维护时，停止展示之前的健康结论。 |

健康结果只在服务内存保存，绑定当前节点和受管组选择。切换、回退或外部改选会使旧结果失效。窗口复用原有状态查询，不新增探测或改变选点策略。候选节点的探测时间超过一小时会标“较早”。单独执行 `node-agent --status` 读取快照和控制器，实时出口状态请看管理窗口。

```bash
bin=/opt/clash-node-autoselect/releases/2.4.0
"$bin/node-agent" -s
"$bin/node-agent" --status
"$bin/node-agent" --dry-run
systemctl status clash-native.service clash-native-guard.service --no-pager
journalctl -u clash-native.service -u clash-native-guard.service --since=-30min
```

`--dry-run` 读取已保存的决策。需要本机实际主代理检查时才使用 `--check-primary`，它会发出轻量 HTTP 请求并遵循生成核验配置。是否启用专线和生成核验由运行配置决定。无参数、`--recover` 和 `--resume-auto` 有写入权限，应急处置前先核实当前状态。CLI 的 `--resume-auto` 会接着执行正常选点。专用出口的 `--preview-exits`、`--check-exits`、`--assign-exits` 和 `--allow-live-reassignment` 只用于已配置的专线维护。监控由原生服务负责，禁止另起第二个监控器。

## 选择与故障恢复

[调度器](queue/queue.go) 合并同一任务，最多排队 32 项。当前出口监控独立运行。确认故障优先于手选、备用维护和定时优选，可取消在途探测。进入写事务后先完成或回退，再让出执行权。出口健康检查间隔约 10 秒，首次失败后约 2 秒复检，无物理 IPv4 默认路由时约 5 秒检查一次路由。

[共享后台](backend/service.go)按[探测设置](../README_CN.md#探测设置)维护备用线路、轮换抽样和检查全池。请求用时、手选保护和高优先级任务都会影响实际调度。

[每日常规预算](backend/probes.go)由定时优选和备用维护共用。额度不足时缩小批次，设为 0 或用完后暂停常规探测。出口健康检查、故障恢复、手选和专用出口仍可运行。探测设置和轮换进度随 `state.json` 保存，用量单独保存在同目录的 `state.json.probes`。按任务开始时的本地日期统计。常规任务先预留本轮上限，结束时按实际延迟调用次数结算。进程异常终止后可能保留预留量，重启不会重置当日预算。

[决策](policy/choose.go) 保留多目标成功、P95、Peak EWMA、历史质量、降级选择、迟滞、冷却和重复确认。检测到明确网络故障后先分批复测候选，优先使用近期健康证据。快速批次无解时分段扫描，达到门槛的候选可提前完成第二阶段。写入前再核实原线路是否仍故障，最多提前复测一份短名单，完整扫描跳过已复测项。部分结果不会当作全局故障统计。认证、限流、服务异常和证据不确定时不将该次结果作为网络隔离依据。

[切换](backend/transaction.go) 复核组关系，保留跟随，写前持久化过渡记录，逐组检查并核验实际出口。失败时仅回退本事务仍持有的组。异常退出后在下次持锁任务前修复未完成事务。检测到 `state.json.transition` 或维护标志时先查服务日志，禁止直接清除或强行解锁。选点、恢复和版本维护共用运行锁。只启用一套后台。

## 离线验证和发布构建

发布包按构建账号生成。请使用目标普通用户构建，确保其主目录与系统账号记录一致。升级前核对 [配置示例](../config.example.json)，特别是控制器、策略组和网关日志路径。不要分发已渲染的单元、版本清单、事务备份或安装目录。

在仓库根目录运行 `go test ./...` 即可验证共享后端。默认的 Linux 构建只提供演示和通信桥接。完整服务需使用 `CGO_ENABLED=1 go build -tags linuxservice -o node-agent ./native`，下方发布脚本会自动选择服务构建标签。

发布构建需要 Go 1.25 以上、C 工具链、SQLite 和 libyaml 开发库、Vala、GTK 3、GIO、JSON-GLib、systemd 和 desktop-file-utils。[部署工具](release/deploy)及其测试使用 Go 1.25 或更高版本的标准库。配置增强测试需要 Node.js。[GTK 自动化](desktop/bench)通过 cgo 使用 X11 和 GIO，另需对应开发库、Xvfb、xdotool、dbus-run-session 和 gdbus。

```bash
# 从仓库根目录开始，以目标普通用户运行
work=$(mktemp -d)
release="$work/2.4.0"
bash native/release/build.sh "$release"

# 以下操作分别验证服务恢复、部署事务和配置增强脚本
go run ./native/tests/systemd-shadow "$release/node-agent"
go test -count=1 ./native/release/deploy
node --test test_provider_profile.js
```

[自动恢复测试](tests/systemd-shadow)从包内两个单元提取重启参数，在临时用户服务中运行只读影子进程、回环模拟控制器和无特权守护替身。覆盖强制终止、正常退出、配置暂时缺失、重复失败、维护标记保留和显式停机。需使用支持分步重启延迟的 systemd 和本机用户管理器。不会运行有真实写权限的守护实例。

构建脚本在新目录执行 vet、竞态测试、400 组模拟决策回放、服务及桌面文件验证和 SHA-256 校验。运行扩展测试时使用独立目录，避免在源码树保存二进制、截屏或私有数据。

```bash
cp -r native/desktop "$work/desktop"
cp "$release"/{node-ui,node-tray,node-autoselect.svg} "$work/desktop/"
go test -tags linuxservice -c -o "$work/desktop/fixture" ./native/backend
TMPDIR=/dev/shm NODE_DAILY_VOLUME=1 NODE_SOAK=1 "$work/desktop/fixture" -test.v -test.run='^Test(DailyVolume|ServiceSoak)$'
bash "$work/desktop/bench.sh" --full
```

[桌面测试入口](desktop/bench.sh)在临时目录按需编译 Go 测试程序，为每个场景分配独立的 HOME、Xvfb 和会话总线。上面的完整命令使用测试夹具，覆盖窗口、健康与延迟、键盘、筛选、排序、托盘、生命周期、通信失败、操作与超时、Go 套接字及 SQLite。单独检查探测设置可用 `bash "$work/desktop/bench.sh" probes`。在支持用户级 systemd 的本机另跑 `bash "$work/desktop/bench.sh" supervised`。此项另建一次性桌面总线和测试服务，在核对临时程序、会话总线和进程组后，只对测试进程模拟强制终止，并检查面板注册重试、窗口保留、主动退出与注销清理。Go 的[状态兼容](backend/legacy_test.go)、[决策回放](backend/replay_test.go)、[探测次数](backend/probe_budget_test.go)、[资源占用](backend/soak_linux_test.go)和[出口健康](backend/line_health_test.go)按场景分组。日常测试无需启动临时服务或运行长时间负载。

## 维护已有的原生安装

在仓库根目录运行 `./deploy.sh --native --help` 查看可用操作。在目标主机上，可用 `./deploy.sh --native --check "$release"` 单独核对候选包和运行前提。正式升级还要执行下方的升级预检。

核对两项原生服务已启用且运行，确认控制器、外部恢复助手和接管标记有效。旧选点服务、监控器及定时器必须已停止且未启用。检查 NetworkManager 的联动脚本等外部启动入口，防止联网时再次启动旧程序。只禁用单元无法阻止脚本显式启动它。

维护前为配置、状态、选择快照和历史库保存受保护的副本。保留清单引用的原生版本目录和独立桌面包。关闭管理窗口，等待正在进行的切换结束。各项预检都会核对实际安装，可能读取服务和控制器状态，不属于离线测试。每组命令先执行第一行，确认通过且获准维护后才执行第二行。

### 迁移版本记录

仅当现有原生安装仍使用 `backup-native-*` 事务目录时执行一次。将 `previous` 设为与当前安装匹配的旧事务目录的完整路径。

```bash
./deploy.sh --native --check-migrate "$previous"
./deploy.sh --native --migrate "$previous"
```

迁移成功后，记录命令输出的清单目录。迁移只转换版本记录，不会自动卸载旧文件。确认安装和清单无误后再单独处理旧制品，不能据此直接删除私有备份。

### 原生版本升级与回退

版本记录保存在 `~/.local/state/clash-node-autoselect/native-releases/manifest.json`。工具原子更新这份私有清单，记录当前 Go 版本的文件摘要。有上一版时，同时记录其文件摘要、桌面版本和托盘状态。清单只包含版本元数据。命令参数传入清单所在目录。迁移、升级和回退成功后都会输出该目录。

将 `previous` 设为当前清单目录，`release` 设为已通过离线验证的更高版本发布包目录。同一版本只可复用内容完全一致的受保护目录，新版本须使用新版本号。

```bash
./deploy.sh --native --check-upgrade "$release" --previous "$previous"
./deploy.sh --native --upgrade "$release" --previous "$previous"
```

执行 `--upgrade` 时，部署入口先运行 `go test -count=1 ./native/release/deploy` 和 `node --test test_provider_profile.js`。两项都通过后，[升级工具](release/deploy/upgrade_linux.go)才会在共享锁和维护门禁内切换两项原生服务，保留托盘运行状态，并核对组选择、启动入口和 systemd 实际加载的重启策略。操作失败时自动尝试恢复原版本。若恢复也失败，保留门禁并检查日志。

切换成功且清单写入后，工具只清理已退出清单且通过归属和内容校验的版本。旧目录有未知文件、程序仍在运行或清理失败时，工具会告警并保留需要核查的文件，已完成的切换仍然有效。

如需回到清单中的上一个 Go 版本，将 `backup` 设为升级输出的清单目录，依次执行以下命令。

```bash
./deploy.sh --native --check-rollback-upgrade "$backup"
./deploy.sh --native --rollback-upgrade "$backup"
```

成功回退后，清单只保留恢复后的当前版本，不能连续回退。继续使用最新运行状态和选择快照，避免覆盖用户手选。状态损坏时，应另行核实受保护副本再恢复。

#### 只保留当前版

默认保留上一个 Go 版本。若本机无需直接回退，可先执行只读预检，再执行第二条部署命令。第二条命令会删除清单中的上一版程序，并为这台主机启用自动清理。配置、选择快照和历史数据不受影响。

```bash
previous="$HOME/.local/state/clash-node-autoselect/native-releases"
./deploy.sh --native --check-current-only "$previous"
./deploy.sh --native --current-only "$previous"
```

后续升级仍会保留原版，直到新服务通过检查且清单写入成功。升级失败时工具会尝试恢复原版。清理后无法用 `--rollback-upgrade` 回退，如需旧版须重新构建。移除本机的空标记文件 `~/.local/state/clash-node-autoselect/current-only` 后，下次升级恢复默认保留策略。

## 单独维护桌面

登录自启项指向当前桌面包。托盘把 XFCE 实际使用的会话总线和显示器传入独立的用户级服务，避免 XRDP 桌面和用户管理器使用不同总线时找不到图标。服务名中的短摘要随会话变化。用户级 systemd 负责异常退出后的恢复，首次等待 3 秒，连续失败时逐步延长到最多 60 秒。面板重新出现时重新注册，注册失败时按 1 至 30 秒退避重试，成功后停止重试。管理窗口独立运行，托盘重启不关闭打开的窗口。

右键“退出托盘”或注销会结束本次托盘服务。自动选点照常运行。图标缺失时先核对登录项和面板，查看服务与日志，再按需重连。重连会校验当前显示器对应的 XFCE 面板会话总线、实际进程及 StatusNotifierWatcher 注册信息。已注册时重复执行不会重复启动。在当前 XFCE 桌面内执行以下命令即可检查服务、查看日志或重新启动托盘。

```bash
# 在使用托盘的桌面会话中运行
DBUS_SESSION_BUS_ADDRESS="unix:path=$XDG_RUNTIME_DIR/bus" systemctl --user list-units 'clash-node-tray-*.service'
journalctl --user -b -u 'clash-node-tray-*.service' -n 40 --no-pager
gio launch "$HOME/.config/autostart/local.clash.NodeConsole.desktop"
```

要验证托盘注册状态，可运行 `./deploy.sh --native --reconnect-tray "$backup"`。这里和下文的 `backup` 都是当前原生版本的清单目录。请勿传入旧事务目录或桌面启动项备份。

可以在不重启守护进程的情况下单独更新界面。先在临时目录完成桌面测试，再生成校验清单。执行 `--desktop-release` 时，部署入口先运行 `go test -count=1 ./native/release/deploy`，通过后才会更新界面。更新工具在共享锁内备份三个启动入口，失败时恢复旧入口和托盘。程序按内容摘要安装到 `~/.local/lib/clash-node-console-native/` 的版本子目录，后端原始目录保持不变。启用“只保留当前版”后，启动入口只在更新期间临时保存在内存中，成功后清理已停用且通过校验的旧桌面包。

```bash
(cd "$work/desktop" && sha256sum node-ui node-tray node-autoselect.svg > SHA256SUMS)
./deploy.sh --native --desktop-release "$work/desktop" --previous "$backup"
# 只回退到本版本初始桌面
./deploy.sh --native --desktop-release /opt/clash-node-autoselect/releases/2.4.0 --previous "$backup"
```

## 跨平台边界

### Linux 桌面选型

Linux 版使用 **Go + Vala + GTK 3**。自动选点和故障恢复在未登录桌面时也能运行，关闭管理窗口后仅保留独立的 GIO 托盘。正式安装包不包含 Fyne 或 Wails 原型。

评估资源占用时，请使用模拟数据，分别测量打开窗口时和关窗后的后台进程。测试记录留在本机，不随发布包分发。

### 共享后端与平台适配

Linux、Windows 和 macOS 都使用[同一个调度循环](backend/service.go)、[选点引擎](backend/engine.go)、[切换事务](backend/transaction.go)和[版本 1 控制协议](control/control.go)。Linux 保留 Unix 域套接字、受保护的服务交接和 SQLite。其他 Linux 桌面可通过 `--stdio` 复用已启动的后台，无须再运行一套定时任务。

Windows 和 macOS 使用[普通用户进程](backend/host_desktop.go)、专用管道和[本地文件锁](internal/localfile)。配置路径、实例互斥、离线行为、历史保留和暂未移植的 Linux 扩展见[桌面接入指南](DESKTOP_CN.md)。新前端可自由选择系统原生控件或其他框架，保持后台独立于窗口。验收时应在目标系统另测关闭窗口、托盘退出、睡眠唤醒、断网恢复和异常退出后的事务修复。
