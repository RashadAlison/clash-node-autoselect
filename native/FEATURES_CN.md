# 原生版功能验收清单

本清单由节点优选项目维护者维护，适用于 2.4.0 的共享 Go 后端、Linux 服务和 GTK 桌面。2026-12-25 核对探测测试入口。下表列出验收范围和可复用的离线检查，未验收项不得视作通过。

共享测试覆盖[模拟决策](backend/replay_test.go)、[运行状态兼容](backend/legacy_test.go)、[探测次数](backend/probe_budget_test.go)、[离线协议演示](backend/demo_test.go)、[首次启动和异常状态](backend/desktop_test.go)及[Linux 桥接](backend/bridge_linux_test.go)。[桌面接入指南](DESKTOP_CN.md)介绍[模拟客户端](examples/demo-client)和平台边界。自动化测试不覆盖 Windows 或 macOS 真实桌面、代理订阅和生产部署。

|编号|功能及验收边界|实现和验证范围|
|---|---|---|
|01|自动识别或显式选择受管组、动态订阅、可切换节点、组间跟随、可选的自定义正则限制|[候选范围测试](backend/candidates_test.go)、TestMockController、TestFileTriggerAndMigration。只要求实际写入的组同时支持目标，默认不限制地区|
|02|多目标两阶段探测、每目标成功、超时、并发上限、延迟中位数、P95、极差、丢包、历史惩罚、全局故障排除、Peak EWMA|已实现，policy 的 Measure、Record、History 和全局故障边界测试，双目标模拟，400 组决策回放|
|03|健康和降级候选排序、改善门槛、冷却、重复确认、备用池提前复测、历史过期清理|已实现，TestChoose、TestDegraded、TestProposalsAndLink，固定模拟决策回放|
|04|按来源和地区分散的备用池、轮换、有效期、新鲜证据、分批快速恢复、全扫冷却和当前出口分段复核|已实现，TestStandbyDiversityAndRotation、TestOutageAfterFourFailedWaves。确认硬故障时分批试用，限制额外复测总数|
|05|物理默认路由识别、离线暂停、明确故障绕过保护、慢请求及断流软恢复、分级隔离、认证和限流豁免|已实现，TestHealth、TestRecovery、TestReadOnlyAndOffline、TestIsolation。默认路由只表明本机物理链路存在|
|06|主组联动、独立与自动模式、多组同时人工改动、嵌套跟随、手选保护及解除、规则模式和 GLOBAL 防直连|已实现，TestManual、TestProposalsAndLink、TestInterruptedAndRollback。保留跟随组引用|
|07|预检、逐组读回、主出口 HTTP 及 TLS 源端口连接链核验、同隧道复用、候选失败回退、并发手选保护、仅清理故障旧连接|已实现，TestRouteViaLocalTLS、TestInterruptedAndRollback、TestRecovery。失败只恢复本事务仍持有的组|
|08|共享运行锁、生命周期标志、维护门禁、明确 Selector 耐久快照、原子保存、异常退出恢复、旧 JSON 未知字段及敏感权限|已实现，TestLegacyStateRoundTrip、TestInterruptedAndRollback、TestFileTriggerAndMigration。未完成事务在下一个持锁任务前修复|
|09|CPA 日志持续追踪、请求最终结果归因、地区证据、重试、独立阈值、去重、待处理事件过期与空闲派发、断流识别|已实现，watch 的 TestTail、TestWindows、TestOutcomes、TestClassify。按事件类型派发，没有专用出口时不派发专线修复|
|10|控制器鉴权和配置缓存、认证失败关闭处置、持续故障复查、IPC 与 owner helper、进程检查和重启冷却|守护职责移到独立单位。TestSupervisor、TestSecretRotation。优先让现有 owner helper 接管内核进程和 IPC，持续不可用时才走服务恢复。未在现网重启内核|
|11|CPA 本地 IPv4、容器身份、启动宽限、HTTP 任意状态存活、锁内复检、持久预算和失败计费|已实现，TestHTTP、TestLiveness、TestBudget、TestCPAURL。只在隔离替身上执行重启测试|
|12|可选 Codex 生成检查、Gemini 凭据发现、地域和配额分类、专用出口预览、分配、IP 去重、检查修复、回退和预算|已实现可选路径，TestControlCanaries、TestCredentialDiscoveryAndGeo、TestTrace 和 pool 事务组。使用模拟数据，不对真实账号发起生成或重分配|
|13|CLI 默认选点、--config、--verbose、--summary/-s、--status、--dry-run、--recover、--resume-auto、--check-primary、--check-exits、--assign-exits、--preview-exits、--allow-live-reassignment|--dry-run 只读最近决策，--verbose 输出精简。管理窗口恢复自动仅解锁，CLI 的 --resume-auto 会执行正常选点。监控由原生服务统一调度|
|14|界面只读状态、候选节点、来源地区、搜索筛选、排序、趋势、样本时间、操作确认、手选倒计时、恢复自动、切换原因及结果、键盘及滚动|[Go 桌面测试](desktop/bench)通过 cgo 使用 X11 和 GIO，覆盖 dashboard、keys、filters、rates、health、operations。出口检查与最近有效延迟分别标时，单次探测失败保留在成功率和趋势图中。新增失败及回退结果，服务返回最多 500 条，窗口显示最近 200 条|
|15|按节点、地区、来源、关键词和例外设定候选范围，不提供手动或批量测速|桌面支持 status、switch、resume、set_pool 和 set_probes。影子模式只接受 status。TestCandidateScope、TestDynamicRules、TestProviderChangedDuringSwitch 和 GTK 的 pool 场景覆盖订阅刷新、失效保护、来源变更与界面操作|
|16|托盘单实例、登录自启、菜单、关闭释放资源、重新打开、无桌面守护、启动项及服务恢复|已实现。lifecycle、menu、backend、supervised 覆盖独立窗口、重复启动、面板重建、注册重试、异常重启、主动退出和注销清理。使用隔离 D-Bus、Xvfb 和临时用户服务。使用隔离的登录项与面板，不重启或注销实际桌面|
|17|配置增强、订阅、凭据及外部 owner helper 边界|[配置增强测试](../test_provider_profile.js)使用模拟定义。部署不应改写订阅或凭据。禁止混合版本写入和未经授权的实机故障演练|
|18|版本化本地通信、用户隔离、任务抢占与合并、受限历史库和退出清理|TestSocket、queue 测试、TestEmergencyPreemption、TestRetention、TestServiceSoak、TestDailyVolume。写入事务期间延迟抢占，避免半切换|
|19|两项后台服务独立恢复，保留主动停机、互斥及维护门禁|[隔离测试](tests/systemd-shadow)使用真实只读进程与守护替身，验证异常终止、正常退出、连续失败、配置恢复和运行目录保留。未对生产服务注入故障|
|20|[版本记录迁移](README_CN.md#迁移版本记录)、[升级与单次回退](README_CN.md#原生版本升级与回退)、桌面与托盘维护|[部署测试](release/deploy)使用临时安装目录和命令、信号与套接字替身，核对清单、版本摘要、旧单元停用、原生服务和托盘状态。默认支持单次回退，也可按主机[只保留当前版](README_CN.md#只保留当前版)。两种模式均测试升级失败后的恢复|
|21|[全池检查与轮换抽样](../README_CN.md#探测设置)、不可达节点退避、定时优选与备用共用日预算、手选和恢复单独计数|[抽样测试](policy/sampling_test.go)使用合成候选池验证轮换覆盖和失败退避，[预算测试](backend/probe_budget_test.go)核对探测次数、额度缩减和暂停。[协议测试](control/control_test.go)、[Linux 桥接](backend/bridge_linux_test.go)与 GTK 的 probes 场景核对字段、只读限制和保存后刷新|

守护进程以 root 身份负责存活恢复，选点、监控、桌面和运行状态归普通用户。配置未启用的可选能力仍纳入离线验收。增强脚本仅作用于显式指定的目标。
