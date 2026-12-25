# Clash 节点优选

为 Mihomo（Clash Meta）自动选择节点、维护备用线路。主线路故障时，后端会复测候选节点，切换后核验实际出口。验证失败时，后端会尝试恢复原选择。

**Linux、Windows 和 macOS 共用一套 [Go 后端](native/backend)**，负责选点、监控、手选保护和故障恢复。前端通过本地协议接入，语言和界面框架自选。Linux 已提供 GTK 窗口和 XFCE 托盘，欢迎参与开发 Windows 托盘、macOS 菜单栏和其他 Linux 桌面客户端。

**候选范围由你决定。** 默认让组内所有可切换的节点参与，不限制地区。可以按地区、来源、名称关键词或具体节点设置[只选与排除规则](README_CN.md#候选范围)，也可以给个别节点设例外。订阅更新后，Go 后端会按同一套规则重新筛选。

**大池分批探测。** 后端轮换抽样，优先保留当前线路和近期表现好的备选，暂缓探测连续失败的节点。预算充足时定期检查全池。你可以在[探测设置](README_CN.md#探测设置)调整间隔和预算，在本机查看实际用量。

[运行离线演示](#运行离线演示) · [接入桌面前端](#接入桌面前端) · [参与后端开发](#参与后端开发) · [使用与配置](README_CN.md) · [贡献指南](CONTRIBUTING.md)

## 运行离线演示

在仓库根目录使用 **Go 1.25 或更高版本**。[示例客户端](native/examples/demo-client/main.go)会自动启动 `node-agent --demo`。它使用三个模拟节点，运行真实的选点、切换和回退逻辑，无需安装 Mihomo、导入订阅或启动桌面环境。

**Linux / macOS**

```sh
go build -o node-agent ./native
go run ./native/examples/demo-client ./node-agent
```

**Windows PowerShell**

```powershell
go build -o node-agent.exe ./native
go run ./native/examples/demo-client .\node-agent.exe
```

**三平台预期输出**

```text
当前节点 JP Demo  自动选择
当前节点 SG Demo  手选保护  SG Demo 成功
当前节点 SG Demo  手选保护  US Demo 已回退
当前节点 SG Demo  自动选择
```

第三行的回退是预期结果。`US Demo` 能通过延迟预检，但切换后出口验证失败，后端恢复 `SG Demo` 并保留手选保护。最后一步解除保护，等下一轮调度再决定是否换线。

## 接入桌面前端

### 先用模拟节点做一个状态视图

可以先在终端运行 `go run ./native --demo`，粘贴下面的请求并按回车。开发客户端时，启动已构建的 `node-agent --demo`（Windows 用 `node-agent.exe --demo`），向子进程的标准输入写入同一条请求，从标准输出读取一行响应。

```json
{"v":1,"op":"status"}
```

检查 `v == 1` 和 `ok == true`，用 `current` 显示当前节点，用 `nodes[].name` 填充列表。初始状态中，当前节点是 `JP Demo`，列表有三项。接下来可以加上出口健康状态 `health.state` 和切换记录 `events`。

| 界面操作 | `op` | 额外必填字段 | 客户端要做的事 |
| --- | --- | --- | --- |
| 刷新状态 | `status` | 无 | 展示已有结果，保存本次响应的 `revision`。刷新不会触发测速 |
| 设置候选范围 | `set_pool` | `pool`、`revision` | 用 `pool.available` 和 `pool.metadata` 预览范围，确认后[保存规则](native/DESKTOP_CN.md#编辑候选范围)。保存不会立即换线 |
| 调整探测频率与预算 | `set_probes` | `settings`、`revision` | 用 `probes` 显示今日用量，确认后[提交四项设置](native/DESKTOP_CN.md#编辑探测设置)。保存不会立即测速 |
| 手动选择 | `switch` | `target`、`revision` | 用户确认后，将选中行的原始 `name` 作为 `target` |
| 恢复自动 | `resume` | `revision` | 用户确认后解除手选保护，重新读取 `until`，值为 `0` 表示保护已解除 |

每个请求都带 `"v":1` 和 `op`。请求和响应各占一行 UTF-8 JSON，以 LF 结束。复用同一对管道，逐条发送并等待响应，单独处理标准错误。

**写操作前后都要读取状态。** 原样发回用户确认操作时对应的 `revision`。收到 `ok: false` 时可展示 `message`。无论成功、失败还是超时，都要重新请求 `status` 确认实际选择。若状态已变，需让用户重新确认，不能自动重放旧请求。

[协议字段与消息限制](native/DESKTOP_CN.md#版本-1-消息) · [Go 客户端示例](native/examples/demo-client/main.go) · [Linux 客户端实现](native/desktop/protocol.vala)

### 再连接各平台的后台

先用 `--stdio` 只读查看真实状态，禁用所有写操作。需要管理线路时，再用 `--stdio --manage` 启动进程。**管理模式会影响真实节点选择。**

| 平台 | 已有能力 | 新前端如何接入 |
| --- | --- | --- |
| Linux | systemd 服务、[GTK 3 窗口](native/desktop/ui.vala)和 [XFCE 托盘](native/desktop/tray.vala) | 启动 `node-agent --stdio`，[桥接进程](native/backend/bridge_linux.go)将请求交给已有服务。开启管理模式也复用同一服务 |
| Windows | Go 后台子进程，原生界面和安装包待开发 | 由托盘应用启动 `node-agent.exe --stdio` 并重定向输入输出。多个窗口共用托盘进程持有的连接 |
| macOS | Go 后台子进程，原生界面和安装包待开发 | 由菜单栏应用启动 `node-agent --stdio` 并持有管道。关闭设置窗口时保持后台运行 |

Windows 和 macOS 使用[同一个进程入口](native/backend/host_desktop.go)。按[配置指南](native/DESKTOP_CN.md#windows-和-macos-连接真实控制器)准备 [`desktop.json`](native/desktop.example.json) 和独立的密钥文件。管理模式会启动自动监控，每个用户只运行一个可写实例。关窗时保留管道，退出应用时关闭子进程的标准输入，等待它完成当前操作并退出。

Linux 默认构建提供离线演示和服务桥接。现有 GTK 客户端直接使用 [Unix 域套接字](native/backend/socket_linux.go)，每次连接收发一条请求和一条响应。完整服务需要 cgo 和 `linuxservice` 构建标签，详见 [Linux 构建与维护](native/README_CN.md#离线验证和发布构建)。部署工具仅适用于已有的完整 Linux 安装。

前端只负责交互和展示。请让 Go 后端独占控制器凭据和状态文件，避免在界面中另写选点或测速逻辑。

## 参与后端开发

三个平台都由 [`runService`](native/backend/service.go) 调度线路检查、备用维护和定期优选。后端综合延迟、成功率和历史质量评估候选，通过冷却时间和重复确认减少频繁切换。手选和故障恢复共用同一条任务队列，切换时逐组核对实际选择。

如果一个改动应在所有桌面生效，优先修改共享代码。平台入口负责进程生命周期、文件权限和通信，Linux 的 systemd 守护与 SQLite 历史库是独立扩展。

| 想改进的行为 | 从这里阅读代码 | 如何验证 |
| --- | --- | --- |
| 策略组识别、候选范围和名单校验 | [候选管理](native/backend/candidates.go)、[Linux 范围编辑器](native/desktop/pool.vala) | [模拟订阅与恢复测试](native/backend/candidates_test.go) |
| 候选评分、切换门槛和冷却时间 | [选点策略](native/policy/choose.go)、[历史质量](native/policy/history.go) | [回放 400 组模拟决策](native/backend/replay_test.go) |
| 线路监控、轮换抽样和备用维护 | [共享调度](native/backend/service.go)、[抽样策略](native/policy/sampling.go)、[任务队列](native/queue) | [轮换与退避](native/policy/sampling_test.go)、[探测次数](native/backend/probe_budget_test.go)、[任务抢占和合并](native/queue/queue_test.go) |
| 手选保护、出口核验和故障回退 | [选点引擎](native/backend/engine.go)、[切换事务](native/backend/transaction.go) | [模拟控制器](native/backend/demo.go)、[端到端演示测试](native/backend/demo_test.go) |
| 给所有前端增加状态字段 | [命令处理](native/backend/commands.go)、[协议校验](native/control/control.go)、[Linux 桥接](native/backend/bridge_linux.go) | [协议测试](native/control/control_test.go)、[桥接测试](native/backend/bridge_linux_test.go) |

在仓库根目录运行共享检查。默认构建和测试只需 Go 标准库。

```sh
go build ./...
go vet ./...
go test ./...
```

## 提交第一个 Pull Request

可以先用模拟节点做一个只读托盘菜单，或为现有策略补一个可复现的边界用例。新前端请说明目标平台、如何启动后台，以及关窗和退出应用时的行为。

从最新的 `main` 新建分支，按[贡献指南](CONTRIBUTING.md)选择专项测试。向上游 `main` 提交时，按 [Pull Request 模板](.github/pull_request_template.md)附上复现步骤、预期结果和已验证的平台。截图和测试数据请使用模拟节点，真实配置、订阅、令牌和日志请留在仓库外。
