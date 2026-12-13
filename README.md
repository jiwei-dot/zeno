# Zeno v2 — 轻量级多引擎 AI 云电脑工作台

**Zeno** 为小规模用户（≤ 10 人）提供一台**毫秒级冻结/唤醒**的专属持久化 Linux 云电脑，以及类似 T3 Code 的**多会话、多引擎** AI 编程与桌面协作工作台：

- **多引擎统一接入（与 T3 Code 一致的宿主机子进程模式）**：同一工作台内无缝切换 **Codex**（`codex app-server`）、**Antigravity**（`antigravity acp` 常驻保热/闲置回收）、**Grok**（`grok -p --output-format stream-json`）与 **Claude**（`claude -p --output-format stream-json`）。四者都是直接拉起本机官方 CLI 的子进程，共享完全一致的受控隔离机制：空工作目录、禁用/拦截宿主机工具、仅通过单轮随机租约 Token 访问本地 `127.0.0.1` 的 MCP 与密钥代理，且均支持 `host_login` 与 `api_key` 两种凭证模式。
- **多会话 + 跨引擎上下文交接**：每名用户可创建多个独立会话（Threads），每个会话支持多轮原生续聊；同一会话中途切换引擎时自动生成精简 `<context_handoff>` 交接上下文。
- **轻量云电脑 + 两级休眠整盘持久化（方案 A+）**：Docker 只专心跑每名用户的专属桌面容器（`zeno-desktop-<用户名>`，XFCE4 + Chrome + x11vnc + `guest-agent`），`/workspace` 与 `/home/ubuntu` 独立持久挂载在宿主机硬盘：
  - 短闲置自动 `docker pause` 冻在内存，再次唤醒 `docker unpause` **几十毫秒恢复**；
  - 久置或超过热内存池上限（`ZENO_MAX_WARM`）按 LRU 自动 `docker stop` **释放 100% 内存且保留整块容器盘**，下次 `docker start` 1~2 秒无损恢复；
  - 浏览器正在观看 noVNC 或接管时自动锁定，不会被误冻结；主动调用 `Reset` 可在保留 `/workspace` 与 `/home/ubuntu` 的前提下升级/重建桌面镜像。
- **实时画面 + 一键接管**：前端集成 noVNC 实时画面与 AI 操作光标轨迹，人类可随时接管桌面（接管期间锁定防冻结）。
- **平台统一凭证与隔离**：每名注册用户即独立空间；模型配置与加密密钥（AES-256-GCM）由管理员统一维护，既支持后台配置 API Key（经宿主机代理注入，密钥不进容器），也支持复用服务器本机登录态。

## 目录结构

- `cmd/sandboxd` — 控制面主程序（SQLite WAL 存储 + 认证鉴权 + 桌面生命周期 + MCP/Key Proxy + 多引擎协调器 + HTTP/WS 服务）
- `cmd/guest-agent` — 运行在云电脑容器内的静态 Go 代理（命令执行、文件读写、X11 键鼠/浏览器控制、截图）
- `internal/store` — 单文件 SQLite WAL 数据层与平台加密凭证存储
- `internal/auth` — 用户注册/登录、首个用户自动管理员、可选邮箱验证码
- `internal/sandbox` — Docker 桌面容器生命周期、毫秒级冻/解、桌面执行锁与闲置冻结
- `internal/mcp` — 基于单次随机租约 Token 鉴权的 JSON-RPC 2.0 MCP 网关
- `internal/proxy` — 宿主机密钥注入反向代理（支持 Anthropic Messages、OpenAI 透传及双向协议转换）
- `internal/engine` — 统一多引擎协调器与 `Codex` / `Antigravity` / `Claude` / `Grok` 适配器
- `internal/server` — REST API、WebSocket 事件流、noVNC TCP 代理与前端静态托管
- `web/` — Vite + React + TypeScript 工作台前端（构建输出至 `internal/server/dist`）
- `docker/` — 桌面镜像（`Dockerfile.sandbox`）

## 本地开发与构建

```bash
export PATH=/home/jiwei/.local/node/bin:/home/jiwei/.local/go/bin:$PATH

# 1. 构建前端
npm --prefix web install
npm --prefix web run build

# 2. 运行后端测试并编译
go test ./...
go build -o ./bin/sandboxd ./cmd/sandboxd

# 3. 启动（默认监听 127.0.0.1:8090）
./bin/sandboxd
```

## 公网部署

使用 `./scripts/deploy-public.sh` 一键构建前端与二进制，配合 [deploy/Caddyfile.example](deploy/Caddyfile.example)（或 [deploy/nginx.conf.example](deploy/nginx.conf.example)）与 [deploy/zeno.service](deploy/zeno.service) 暴露 HTTPS/WSS，完成后运行：

```bash
./scripts/smoke-check.sh http://127.0.0.1:8090
```
