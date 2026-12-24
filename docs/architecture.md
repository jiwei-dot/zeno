# YumiBot（Zeno 演进版）目标架构与 Phase 1 设计

> 状态：定稿设计文档（基于 `master` 提交 `732604d` 源码评审，尚未开始实现）
> 范围：目标产品形态、架构边界、数据模型、复用清单、Phase 1 垂直切片与 CI 验收清单。

## 1. 产品形态与硬性目标

面向非技术用户的多租户 AI 云电脑工作台：**打开固定 HTTPS 网址即可干活，背后由平台的账号池统一供能，用户及 Agent 绝对不能碰触宿主机、WSL2 或 Windows 本地文件，也不能获取真实凭证。**

核心体验：

- **每人一台专属云电脑**：独立 Docker 容器（XFCE + Chrome + `/workspace` + `/home/ubuntu`），闲置两级休眠（暂停内存 / 停机释放内存保留整盘），用户间互不影响。
- **默认 `Auto`（极简模式）**：用户直接发需求拿结果，无需关心背后使用了哪个模型、几个 Agent 或哪个账号。
- **管理员总开关（后端强制校验）**：
  - `allow_model_selection`：关闭时强制走 `Auto`；开启时仅暴露管理员勾选允许的模型/档位。
  - `show_execution_details`：关闭时仅展示主任务状态、最终答复与用户文件，隐藏子任务、模型、账号与工具参数；开启时展示执行过程。
  - `allow_multi_agent`：关闭时由单主 Agent 执行；开启时主 Agent 可通过统一的 `delegate_task` 工具在同一台云电脑中按需派生子 Agent 协作并汇总。
- **极简版 T3 Code 会话体验**：同一用户可自由并行多个会话；同一会话内可随时切换模型或切换 Agent（权威历史存于数据库，跨 Agent 自动生成交接包，共享同一 `/workspace`）；断网/刷新可恢复完整状态。
- **成本控制统一收口在网关**：所有模型调用（主任务、子任务、摘要、重试）一律经过统一账号池网关并记账，后续在网关层按每用户额度/余额计费与熔断。

### 明确不做（产品取舍）

- **不做**跨会话的桌面/浏览器排队锁（与本地开多个窗口并行跑 Agent 一致）。
- **不做**编排层的子 Agent 并发数或嵌套深度硬限制（成本统一由网关层每用户额度/余额控制）。
- **不做**重型 Task DAG 监控台或完整 IDE；仅提供轻量的 `delegate_task` 派活能力。

## 2. 物理与逻辑架构

当前公网入口复用已部署的上海轻量云（`Caddy` 终结 HTTPS + `frps` 反向隧道），无需改动转发层。

```mermaid
flowchart LR
    U["用户浏览器<br/>(HTTPS / WS / noVNC)"] --> EDGE["上海轻量云<br/>Caddy + frps"]
    EDGE -- "frpc 加密长连接" --> CP["控制面（门户与会话中心）<br/>用户/会话/Policy/任务服务"]
    CP --> DB["SQLite（zeno.db + master.key）<br/>仅控制面可访问"]
    CP --> SB["用户专属云电脑容器<br/>Agent CLI 原生干活 + 桌面 + Chrome<br/>零真实凭证"]
    SB -- "短期票据（仅允许调用指定接口）" --> GW["独立账号池网关<br/>挑号 / 429 换号 / 原子预留与结算"]
    GW --> API["模型供应商 API"]
    SB -. "allow_multi_agent=true<br/>短期票据调用" .-> CP
```

与当前 v2 实现的根本差异：

| 维度 | 当前 v2 实现（`732604d`） | 目标架构 |
| --- | --- | --- |
| Agent 运行位置 | 宿主机子进程，依赖 CLI 标志/黑名单屏蔽宿主工具 | **直接运行在用户云电脑容器内**，使用原生工具 |
| 凭证边界 | `host_login` 通过软链接把宿主机登录文件挂进会话目录；API Key 走同进程代理 | **所有真实凭证仅存在于独立网关**，容器内仅持有短期、可撤销、绑定作用域的票据 |
| 会话并发与派活 | 同进程 `Coordinator`，无 `delegate_task` | 任务服务统一签发主/子 `Turn` 票据，支持 `delegate_task` |
| 策略与细节展示 | 直接向 WebSocket 推送内部事件 | 服务端统一按 `ProductPolicy` 过滤 REST / WS / 历史 / 错误输出 |
| 成本控制 | 无账号池、无预留结算 | 网关每次请求前原子预留额度，按 `Attempt` 记录真实账号与用量 |

## 3. 安全与资源底线（源码已确认 vs 待验证）

### 3.1 当前源码中已确认需修复的边界问题

1. **宿主机下载软链接越界**：`internal/server/sandbox_handlers.go:106-130` 使用 `filepath.Clean` + `strings.HasPrefix` 后直接 `os.Open`，未防软链接越界，且缺少路径分隔符边界。须改用 Go 1.26 标准库 `os.OpenRoot(sb.WorkspaceDir)`，并校验为普通文件。
2. **附件上传边界**：`internal/server/thread_handlers.go:158-224` 需限制目录范围、文件类型与大小；前端仅传附件 ID，由服务端校验用户/会话归属后再组装路径（避免 `coordinator.go:558-561` 直接拼接外部路径）。
3. **宿主登录态与环境变量继承**：`internal/engine/codex.go`、`claude.go`、`grok.go` 继承 `os.Environ()` 并软链接宿主凭证；`internal/engine/antigravity.go` 共用单个 `warmACP` 进程且未隔离 `HOME`/环境变量。
4. **容器隔离不足**：
   - `internal/sandbox/docker.go:114-125` 未为每用户配置独立 Docker 网络，且缺少 `--pids-limit`、磁盘/日志与安全选项约束。
   - `cmd/guest-agent/main.go:23` 默认监听 `:18080`，操作接口无认证。
   - `docker/entrypoint.sh:117` 使用 `x11vnc -nopw`。
   - `docker/Dockerfile.sandbox:45` 配置了免密码 `sudo`（注意 `docker/entrypoint.sh:2-10` 启用了 `set -e` 并依赖 `sudo`，去 `sudo` 必须同步改造初始化流程）。
   - `docker/entrypoint.sh:77` 与 `cmd/guest-agent/cdp.go:21` 使用 Chrome `--no-sandbox`。
5. **代理 SSRF 防护不完整**：`internal/proxy/proxy.go:305-326` 仅校验 URL 字符串，未覆盖域名解析后的实际连接 IP。
6. **票据未区分用途与范围**：`internal/engine/coordinator.go:232-241` 将同一张租约同时用于 MCP 与模型代理，且缺少 `turn_id`、过期时间与用途字段。
7. **切号可能导致原生会话失效**：`thread_provider_sessions` 当前主键仅 `(thread_id, engine)`，切换账号后需重建会话并从数据库恢复上下文。

### 3.2 即使不做桌面锁与子 Agent 数量/深度限制，也必须守住的底线

- **网关原子预留扣费**：每次调用上游前按「输入 + 最大输出 + 付费工具」原子预留余额，结束后按实际结算；余额/账本不可用时 fail-closed 拒绝新增付费请求。所有模型调用（主任务、子任务、交接摘要、重试）都必须经过网关。
- **平台与账号维度保护**：用户余额、单账号额度、组织额度与平台总预算分别检查；遵守 `Retry-After`，区分限流/拥堵/配额耗尽后再切换账号；无可靠用量时标记为估算值而非供应商实际账单。
- **宿主机资源隔离（独立于计费）**：Docker 层限制每用户的 CPU、内存、`pids`、磁盘容量、磁盘 IO 与日志大小；禁止挂载 Docker socket、控制面数据目录、宿主机 `HOME` 及 Windows 盘（WSL2 关闭 `/etc/wsl.conf` 自动挂载 `/mnt/c`）。
- **任务生命周期清理**：根任务取消、余额耗尽或会话终止时，立即撤销根任务及所有后代任务的票据并终止关联进程。
- **网络隔离**：每用户独立网络，禁止访问其他用户容器、宿主机管理接口、云平台元数据与局域网私有 IP，仅放行允许的网关地址及外部网络。
- **物理边界说明**：Docker 共享宿主机内核，若对外承诺“任意恶意代码也绝对不影响个人电脑”，后续生产执行节点应与个人笔记本物理分离。

## 4. 核心数据模型与策略过滤

```mermaid
erDiagram
    User ||--|| Sandbox : owns
    User ||--o{ Thread : owns
    Thread ||--o{ Turn : contains
    Turn o|--o{ Turn : delegates
    Turn ||--o{ ModelRequest : generates
    ModelRequest ||--o{ Attempt : attempts
    AccountPool ||--o{ Account : contains
    Account ||--o{ Attempt : serves
    Attempt ||--o{ LedgerEntry : records
```

- **`Turn`**（统一表达主任务与子任务）：`id`, `thread_id`, `parent_turn_id`, `root_turn_id`, `agent`, `model`, `requested_mode`, `status`。
- **`ModelRequest`**：`id`, `turn_id`, `idempotency_key`, `reserved_cost`。
- **`Attempt`**（账号归属记在此层，避免一次 Turn 多号切换丢账）：`id`, `request_id`, `account_id`, `provider_request_id`, `usage`, `usage_source`, `status`。
- **`Account`**：`id`, `pool_id`, `credential_ref`, `status`, `cooldown_until`。
- **`LedgerEntry`**：`id`, `user_id`, `attempt_id`, `type`, `amount`, `pricing_version`。
- **`ProductPolicy`**：`allow_model_selection`, `show_execution_details`, `allow_multi_agent`。

### `delegate_task` 鉴权与归属流程

1. 任务服务为每个主 `Turn` 签发短期票据，绑定 `user_id`、`sandbox_id`、`thread_id`、`turn_id`、权限范围与过期时间。
2. 主 Agent 调用 `delegate_task` 时仅提交任务内容及允许的参数；服务端忽略任何由容器传入的用户/计费归属字段。
3. 服务端校验票据、任务状态与 `allow_multi_agent`，继承原始 `user_id`、`sandbox_id`、`root_turn_id` 与预算，创建子 `Turn` 并签发独立子票据。
4. 取消根任务时，服务端级联撤销全部后代票据。

### 隐藏幕后执行细节的服务端过滤规则

- `internal/server/thread_handlers.go:283` 不再直接向 WebSocket 转发内部事件。
- REST、WebSocket、历史记录、断线重连与错误响应统一经过服务端视图投影：当 `show_execution_details=false` 时，仅输出主任务状态、简洁进度提示、最终答复与用户文件；子任务事件、账号 ID、模型、工具参数、原始日志与供应商错误均不返回客户端。
- 产品边界说明：用户既然可以操作自己的云电脑，仍可能通过进程/目录推断所装 CLI 名称；`show_execution_details=false` 约束的是产品界面与 API 输出，而真实供应商凭证必须始终不可获取。

## 5. 现有源码复用与改造清单

| 模块 | 策略 | 对应路径 |
| --- | --- | --- |
| 注册、登录、邮件验证 | 保留 | `internal/auth/service.go` |
| 云电脑生命周期 | 保留并补全休眠保护与容器安全参数 | `internal/sandbox/manager.go`、`internal/sandbox/docker.go` |
| 前端界面（聊天 / 文件 / VNC） | 保留并适配策略开关投影 | `web/src/components/ChatPane.tsx`、`FileBrowser.tsx`、`VncView.tsx` |
| 会话数据库 | 扩展 `Turn` / `ModelRequest` / `Attempt` / `Account` / `LedgerEntry` | `internal/store/store.go` |
| 跨引擎交接 | 保留增量读取逻辑，扩展交接内容与账号维度 | `internal/engine/coordinator.go` |
| 网关与协议转换 | 拆分为独立服务，复用协议转换，补全解析后 IP 校验与原子计费 | `internal/proxy/proxy.go`、`internal/proxy/translate.go` |
| 票据服务 | 扩展 `turn_id`、有效期、权限范围与级联撤销 | `internal/lease/store.go` |
| Agent 执行层 | 重做启动位置与环境隔离（移入容器），复用流式协议解析 | `internal/engine/{codex,claude,grok,antigravity}.go` |
| MCP 工具网关 | 移除“强行靠 MCP 操作本地文件/命令”的限制，仅保留确有需要的控制面工具 | `internal/mcp/server.go`、`internal/engine/types.go` |
| 桌面容器运行时 | 去掉免密码 `sudo` 与无认证接口，配置独立网络与资源上限 | `docker/Dockerfile.sandbox`、`docker/entrypoint.sh`、`cmd/guest-agent/` |
| 控制面事件输出 | 增加统一的服务端字段过滤 | `internal/server/thread_handlers.go`、`internal/events/bus.go` |

## 6. 供应商接入的前提与待验证项

**技术验证与商业授权必须分别通过**，以下事项当前均未实测：

- **API Key / 兼容协议**：验证目标原生 CLI 能否仅通过网关地址 + 短期票据完成流式输出、工具调用、上下文恢复与可靠用量上报；确认商业协议允许对应产品用途。
- **个人订阅 OAuth（Codex / Claude Code / Grok / Antigravity）**：各家公开条款对账号共享/转售/托管存在明确限制（其中 Claude Code 官方文档明确托管场景需最终用户自行认证并承担费用）。在取得适用授权并完成以下技术验证前，不作为对外商业默认供应来源：
  - 全新容器无任何本地登录文件仍能启动并完成任务；
  - 访问/刷新凭证全程不离开网关，续期不断流；
  - 切换账号后可从数据库上下文无损恢复；
  - 区分限流类型、遵守 `Retry-After`，且无精确用量时标注为估算值。

## 7. Phase 1 最小垂直切片

目标：先用 **1 个商业授权允许的 API Key 供应商 + 1 种支持原生工具的 Agent** 跑通端到端链路。

1. 保留现有 HTTPS 入口、登录、云电脑、聊天与文件界面；修复下载/上传文件边界（`os.OpenRoot`）、容器网络/资源/认证隔离。
2. 将 Agent 放入用户云电脑容器运行；独立网关托管真实凭证并接入短期票据与原子预留结算。
3. 实现统一 `Turn`、`ModelRequest`、`Attempt`、`LedgerEntry` 与同一种 Agent 的 `delegate_task`。
4. 默认 `Auto`，实现 3 个 `ProductPolicy` 开关与服务端统一输出过滤。

代表性验收场景：**「创建一份销售数据 CSV，通过 `delegate_task` 请另一个 Agent 核对合计金额并生成报告」** —— 用户可下载 2 个文件，后台可查询主任务与子任务的全部消耗。

## 8. CI 防回归检查清单

原则：每发现并修复一个安全/架构/计费问题，必须新增对应自动化检查并接入 `.github/workflows/ci.yml` 作为合并前必需检查。外部 PR 测试环境禁止接入真实订阅凭证与生产数据；除现有 `CGO_ENABLED=0` 构建外，单独运行启用 CGO 的 `go test -race`。

| 检查 | 通过条件 |
| --- | --- |
| `runtime-isolation` | Agent 在用户容器内以原生工具读写文件；无法访问其他用户容器、宿主机管理接口、局域网与 Windows 挂载盘 |
| `credential-hygiene` | 容器环境变量、配置文件、日志、浏览器响应中均无真实凭证；任务结束后票据立即失效 |
| `file-isolation` | 使用 `os.OpenRoot` 覆盖下载、上传、建目录，拒绝软链接、跨目录与非常规文件 |
| `billing-concurrency` | 并发请求的预留总额不超过用户余额；取消、断线与重复提交不重复扣费；所有模型调用经网关入账 |
| `delegation-attribution` | 主任务与多层子任务均归属发起用户，伪造用户标识无效；取消根任务后关联请求全部停止 |
| `policy-enforcement` | 覆盖 3 个管理员开关全部 8 种组合，校验 REST、WebSocket、历史与重连；关闭协作时直调接口被拒绝 |
| `persistence-and-limits` | 活跃任务期间不误休眠，停机再启文件仍在；单用户资源耗尽时其他用户与控制面仍可响应 |
| `proxy-policy` | 校验上游协议/域名白名单、DNS 解析后实际连接 IP、禁止重定向与请求体大小上限 |

每次新增供应商时，必须独立补充真实认证、额度耗尽、切换账号、流式中断与上下文恢复的回归检查（涉及真实供应商的测试使用受保护的独立测试预算账号）。
