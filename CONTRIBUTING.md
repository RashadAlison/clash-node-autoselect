# 参与节点优选开发

欢迎用中文或英文提交问题和 Pull Request。请从最新的 `main` 建立分支。修改选点策略、提权边界或升级流程时，请说明兼容性和回退方式。

## 日常开发

在仓库根目录使用 Go 1.25 或更高版本。默认测试只需 Go 标准库，无需安装系统服务或配置真实订阅。

```sh
go build ./...
go vet ./...
go test ./...
```

[GitHub 工作流](.github/workflows/ci.yml)在 Linux、Windows 和 macOS 运行共享测试和[模拟客户端](native/examples/demo-client/main.go)。按修改范围选择额外检查。

| 修改范围 | 验证重点 |
| --- | --- |
| [策略](native/policy)、[备用池](native/pool)、[队列](native/queue) | 对变化的输入给出预期选择，覆盖保护期、冷却或失败分支 |
| [共享后台](native/backend)、[监控](native/watch) | 复用模拟控制器，检查选点、回退、异常退出后的状态及探测次数 |
| [桌面协议](native/control)、新客户端 | 按[接入指南](native/DESKTOP_CN.md)运行演示，验证过期请求、手选和恢复自动 |
| Linux 守护、SQLite、GTK 窗口和托盘 | 按[原生版手册](native/README_CN.md#离线验证和发布构建)构建，在隔离会话验证相关场景 |
| [部署工具](native/release/deploy) | 使用模拟安装验证版本清单、互斥、升级、单次回退和托盘状态恢复 |
| JSON 配置模板 | `go test ./tools/check-public` |
| [提供方配置合并](provider-profile.js) | `node --test test_provider_profile.js` |

优先为能够复现的故障增加小型行为测试。多组输入可以共用同一个模拟环境。已有检查覆盖目标时，直接复用即可。不要在日常测试中切换真实节点、重启服务或注入实机故障。

## Linux 专项检查

完整服务需要 cgo、C 编译器、SQLite 和 libyaml 开发库。以普通用户运行以下命令。

```sh
go vet -tags linuxservice ./...
go test -tags linuxservice -race -timeout 90s ./...
```

[部署工具](native/release/deploy)和部署测试使用 Go 标准库，可在 Linux 上单独运行。

```sh
go test -count=1 ./native/release/deploy
```

`go test ./...` 已包含 [400 组固定模拟输入](native/backend/testdata/decisions.jsonl)的[决策回放](native/backend/replay_test.go)和[运行状态兼容性验证](native/backend/legacy_test.go)。有意调整策略时，请解释受影响的输入和新预期。不要用真实日志或状态替换模拟数据。

[部署测试环境](native/release/deploy/host_linux_test.go)通过 `TestMain` 为 HOME、XDG、临时目录和当前工作目录分配私有路径，将 PATH 指向空目录并清除桌面会话变量。新增测试请复用 `testHost` 的模拟文件系统，为命令、信号和套接字注入替身。代码仍能直接访问系统资源，禁止访问真实配置、服务或进程。

GTK 自动化由 [bench.sh](native/desktop/bench.sh) 按需编译，在独立的 Xvfb 和 D-Bus 会话中运行。依赖和用法见[原生版手册](native/README_CN.md#离线验证和发布构建)。

## 提交合并请求

1. 只暂存相关文件。行为或配置变化请同步更新[中文说明](README_CN.md)。
2. 运行 `git diff --cached --check` 和 `go run ./tools/check-public`，再人工核对暂存差异。检查工具会扫描整个 Git 暂存区，只提示条目序号、行号和类别，无法识别所有隐私信息。
3. 提交后、推送前，在完整克隆中运行 `go run ./tools/check-public --history BASE..HEAD`（将 `BASE` 换成已审核的基线提交；首次发布用 `--history HEAD`）。它按 `git rev-list --reverse` 的顺序逐个检查提交说明、作者、提交者和文件快照，包括后来删除的内容。身份检查以 GitHub 用户名与对应的 noreply 邮箱为准。请另行核对账号可见性、时间与时区、标签和发布附件。CI 只检查检出的快照，不能替代这一步。
4. 确认无敏感内容后再推送到自己的 Fork，向上游 `main` 提交 Pull Request。写明改动原因、测试结果、未覆盖项和配置迁移要求。
5. 问题、截图、附件和提交中均不要包含真实节点或订阅、个人路径、令牌、配置、日志、候选规模、探测用量和本机实测数据。复现场景请用 `--demo`、独立构造的样本、回环地址和 `.invalid` 域名。
