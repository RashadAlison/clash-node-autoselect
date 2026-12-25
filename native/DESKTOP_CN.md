# 桌面客户端接入指南

本文由节点优选维护者维护，适用于 2.4.0 的 Go 后端和第 1 版本机协议。2026-12-25 核对探测协议示例。Linux 现有服务的交接和回退仍见[原生版手册](README_CN.md)。

## 先运行模拟节点

安装 Go 1.25 或更高版本。从仓库根目录执行。默认构建只需要 Go 标准库，可直接运行 `go test ./...`。

Linux 或 macOS 使用下面的命令。

```sh
go build -o node-agent ./native
printf '%s\n' '{"v":1,"op":"status"}' | ./node-agent --demo
go run ./native/examples/demo-client ./node-agent
```

Windows PowerShell 可在单独的终端中执行下面的命令。

```powershell
go build -o node-agent.exe ./native
'{"v":1,"op":"status"}' | .\node-agent.exe --demo
go run ./native/examples/demo-client .\node-agent.exe
```

最后一行是可选的 [Go 客户端示例](examples/demo-client/main.go)，展示了客户端怎样连续发请求。演示初始线路为 `JP Demo`。切到 `SG Demo` 时进入手动保护，尝试切到 `US Demo` 时出口核验失败，后端回退到 `SG Demo`。恢复自动选择后，保护截止时间变成 0，当前线路仍是 `SG Demo`。

[演示控制器](backend/demo.go)只模拟节点和探测结果。选点策略、队列、状态读写、切换事务、回退和协议都走实际代码。演示在临时目录中运行，正常退出后清理，不读取真实订阅、配置或凭据，也不发网络请求。用模拟节点录屏或提交问题。

## 后端和界面的分工

| 负责什么 | 实现入口 |
| --- | --- |
| 评估候选、手动保护、故障恢复、备用池和切换前后复核 | [选点引擎](backend/engine.go)、[策略](policy)、[事务与回退](backend/transaction.go) |
| 线路监控、自动调度、并发优先级和关闭时等待事务结束 | [共享服务](backend/service.go)、[任务队列](queue) |
| 生成展示数据和处理客户端请求 | [命令处理](backend/commands.go)、[协议校验与消息边界](control/control.go) |
| 系统权限、凭据、文件锁、原子替换、进程生命周期 | [文件适配](internal/localfile)、[Linux 服务](backend/daemon_linux.go)、[Windows 和 macOS 入口](backend/host_desktop.go) |
| 托盘、菜单栏、窗口、键盘操作、渲染和用户确认 | [Linux 参考客户端](desktop/protocol.vala)及各平台自行选择的界面框架 |

客户端可以是 Windows 托盘应用、macOS 菜单栏应用或另一套 Linux 面板。只需实现进程通信、展示和确认操作。后台独立做决定。界面刷新不发起测速，关闭窗口也不应中止监控。不要让界面直接访问 Mihomo、读取密钥、写状态文件、按延迟自行排名切换或绕开保护期。

## 进程如何连接

| 启动方式 | Linux | Windows 和 macOS |
| --- | --- | --- |
| `node-agent --demo` | 使用独立的模拟节点 | 同左 |
| `node-agent --stdio` | 只读桥接当前用户已有的服务 | 只读查看本机控制器，首次预览不创建状态 |
| `node-agent --stdio --manage` | 将已获用户确认的操作转交已有服务，沿用它的接管权限 | 启动一个可写的选点后端，持有独占锁并运行自动监控 |

Linux 原有 GTK 直接连接 Unix 域套接字。新客户端也可启动[标准输入输出桥接](backend/bridge_linux.go)，它会核对套接字对端 UID，不另起第二套选点队列。纯 Go 的 Linux 构建只供客户端和演示使用。完整 systemd 服务、SQLite、YAML 和特权守护需要 `CGO_ENABLED=1` 和 `-tags linuxservice`，请用[Linux 发布脚本](release/build.sh)构建。

Windows 和 macOS 的托盘或菜单栏进程负责持有后台子进程。只为该子进程建立专用输入、输出管道，标准错误单独处理，不要打开 TCP 端口。关闭窗口后保留管道，退出应用时关闭输入并等待子进程完成当前事务。主进程退出后，子进程收到 EOF 就停止调度。下次启动时会先检查未完成的事务。每个用户只能启动一个可写实例。

## 版本 1 消息

每个请求和响应各占一行 UTF-8 JSON，使用 LF 结束。包含换行在内，请求上限为 8192 字节，响应上限为 2 MiB。进程管道支持连续请求，逐条发送并等待对应响应。Linux 套接字每次连接只收发一条。不要合并标准错误和标准输出。

| 操作 | 必填字段 | 行为 |
| --- | --- | --- |
| `status` | `v`、`op` | 获取本次快照及 `revision` |
| `set_pool` | `v`、`op`、`pool`、`revision` | 保存候选范围，刷新备用计划，保留当前线路和手选保护 |
| `set_probes` | `v`、`op`、`settings`、`revision` | 保存每日预算和调度间隔，不触发即时探测 |
| `switch` | `v`、`op`、`target`、`revision` | 按用户确认的原始节点名切换，检查真实出口，失败时尝试回退 |
| `resume` | `v`、`op`、`revision` | 清除手选保护，交给后续调度，不强制立即换线 |

`v` 固定为整数 1。首次请求发送 `{"v":1,"op":"status"}`。写操作必须原样回传最近一次状态中的 64 位十六进制 `revision`。前端不要计算该字段或持久缓存它。只传表格列出的字段，重复键、内部任务、额外字段和手动测速请求都会被拒绝。

所有响应都有 `v` 和布尔值 `ok`。失败时 `message` 可用于提示用户。每次写入后都要重新读取状态，包括失败和超时。若版本已变，先展示最新状态，等待用户重新确认。不要自动重放旧的写请求。

| 状态字段 | 界面用法 |
| --- | --- |
| `current`、`choices`、`groups`、`mode` | 当前线路、组到选择的映射、组数和模式 |
| `online`、`monitoring`、`message` | 本地网络、后台监控和维护提示。只读客户端始终禁用管理按钮 |
| `health.state`、`node`、`at`、`reason` | 最近一次出口检查的结论、对应节点、检查时间和说明。状态未知或过期时不要当作正常 |
| `nodes[]` | `name`、`source`、`region`、`standby`、隔离截止时间 `isolated`，以及最近的 `samples`、`at`、`last_ms` 和 `last_at` |
| `pool` | 保存的规则，以及应用规则前的 `available` 和 `metadata`。旧后台缺少此字段时隐藏编辑入口 |
| `probes` | 探测设置、当日用量、上次全池检查和暂缓节点数。旧后台或统计不可用时可能省略此字段，此时隐藏设置入口，保留 `message` 提示 |
| `until`、`decision`、`events[]` | 手选保护截止时间、最近一次决策，以及按时间倒序的切换事件。事件包含 `at`、`old`、`new`、`kind`、`reason` 和 `result` |

时间戳单位为 Unix 秒，0 表示暂无记录或未生效。延迟单位为毫秒，样本中的 0 表示探测失败。最近有效延迟有自己的时间，不能用较新的失败样本时间代替。节点名和事件等文本均按普通文本显示。允许未来的响应增加字段，遇到未知状态应显示未知。

## 编辑候选范围

主列表展示 `nodes`。编辑器使用 `pool.available` 的完整节点名，按相同下标从 `pool.metadata` 读取 `region` 和 `source`。地区使用大写双字母代码，`ZZ` 表示未识别。空来源不提供勾选。这样用户能找回之前排除的节点。即使 `nodes` 变为空数组，也要保留修改规则和恢复全部的入口。

例如在 `--demo` 中只选新加坡和美国，同时排除一个例外节点。将下面的占位符替换成最新状态中的 `revision`。

```json
{"v":1,"op":"set_pool","revision":"<revision>","pool":{"mode":"include","names":[],"regions":["SG","US"],"exceptions":["US Demo"]}}
```

| `pool` 写入字段 | 含义 |
| --- | --- |
| `mode`、`names` | 必填。使用 `include` 只选或 `exclude` 排除。直接勾选的完整节点名单独算命中，没有时传 `[]` |
| `regions`、`sources`、`keywords` | 可选字符串数组。地区和来源精确匹配，关键词用忽略大小写的子串匹配。去掉关键词首尾空白，数组内去重 |
| `match_all` | 默认 `false`，上述三类条件任意一类命中即可。设为 `true` 时每个非空类别都须命中，同类中仍只需命中一项 |
| `exceptions` | 完整节点名数组，优先于其他条件。`include` 下始终排除这些节点，`exclude` 下始终保留这些节点 |

恢复全部只传 `"pool":{"mode":"all","names":[]}`。不要回传只读的 `available` 和 `metadata`。其他模式至少要有一项条件且当前结果不能为空。缺席的已选节点、来源或地区可在原模式下保留或取消，切换模式前需清除缺席项。保存时后端会重新核对订阅与选择，过期则刷新并重新确认。完整请求（含 LF）不得超过 8192 字节。大量节点可使用地区、来源或关键词规则。参考 [Go 规则实现](backend/candidates.go)和 [GTK 编辑器](desktop/pool.vala)。

## 编辑探测设置

从 `status` 响应读取顶层 `probes`。用 `--demo` 查看模拟响应。真实响应含本机用量、节点和活动时间，请勿公开。

- `day` 为后端本地日期，格式为 `YYYY-MM-DD`。延迟探测按任务开始日期计数。预算用量取 `scheduled`（定时优选）和 `standby`（备用维护）之和。若用户调低预算，已用次数可能高于新上限。
- `recovery`（故障恢复）和 `manual`（手动操作）单列，不扣常规预算。当前出口健康检查和专用出口探测不计入以上四项。
- `last_full` 是上次全池检查的 Unix 秒数，0 表示无记录。`deferred` 是候选池中暂缓探测的节点数，不含当前线路。

用 `probes.settings` 初始化表单。以下示例会暂停常规探测。用户确认后，将 `<revision>` 替换成对应快照的版本，提交完整的四个整数。不要回传 `probes` 外层对象或统计字段。

```json
{"v":1,"op":"set_probes","revision":"<revision>","settings":{"daily_limit":0,"interval_minutes":60,"standby_seconds":90,"full_hours":24}}
```

以下为协议允许的范围和[程序默认值](backend/probes.go)，不表示任何用户的实际配置或用量。

| `settings` 必填字段 | 范围 | 默认值 |
| --- | --- | --- |
| `daily_limit` | 0–1,000,000 次，0 暂停常规探测 | 15,000 |
| `interval_minutes` | 5–180 分钟 | 30 |
| `standby_seconds` | 60–180 秒 | 120 |
| `full_hours` | 6–24 小时 | 12 |

字段名区分大小写，缺项、重复键、额外键、`null` 和浮点数都会被拒绝。只读模式只展示用量和设置。管理模式保存后，后台持久化设置并更新调度，客户端重新请求 `status` 即可。抽样和预算规则见[探测设置](../README_CN.md#探测设置)，参考界面见 [GTK 实现](desktop/probes.vala)。

## Windows 和 macOS 连接真实控制器

这两个平台提供的是可供桌面开发者接入的后台进程。仓库尚未提供原生窗口、系统服务、签名安装包或自动升级。首次实机验证请使用独立的测试控制器。管理模式会实际探测和切换节点，不能同时运行另一套自动选点程序。

1. 在 macOS 的 `~/Library/Application Support/clash-node-autoselect` 或 Windows 的 `%AppData%\clash-node-autoselect` 预建专用目录。macOS 目录归本人、权限 0700，私有文件使用 0600。Windows 目录和密钥必须由当前用户拥有，访问控制只允许本人、SYSTEM 和内置管理员组，目录对本人的授权应继承到文件。权限无法确认时会拒绝启动。
2. 把 [desktop.example.json](desktop.example.json) 放到该目录，改名为 `desktop.json`。核对本机控制器和混合代理端口，按[候选范围](../README_CN.md#候选范围)检查选点组，首次启动时确保当前节点在可选列表中。将控制器认证值单独保存在同目录的单行私有文件 `controller.key`。后台每次请求前校验并读取，界面不传递它。
3. 先运行只读 `--stdio`，确认状态和候选正确。需要实际启用自动优选时，由常驻进程启动 `--stdio --manage`。断网或控制器尚未启动时，管理进程保留管道并重试。未就绪时不接受写操作。系统路由选择了隧道或缺少符合条件的网卡时会保守地暂停选点。
4. 状态、恢复快照、过渡记录和锁均留在此目录。若发现状态损坏或只有孤立的恢复文件，先保存私有副本并核查原因，勿直接清除文件。运行数据、真实配置、日志和截图均不得提交。

两平台的标准选点、监控、手选保护、回退使用同一套 Go 实现。进程内历史最多保留 7 天、2000 条事件，响应至多 500 条。重启后恢复手选记录、候选规则、探测设置、当日计数和轮换进度，其他事件及逐轮统计不持久化。Linux 使用 SQLite 并保留原有 CPA 日志监控、专用出口、容器守护和服务接管。其他平台暂不接入这些扩展。
