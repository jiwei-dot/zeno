# Zeno — 个人 AI 电脑与持久工作空间

**Zeno** 为每位用户提供一台可随时休眠、瞬间恢复的专属云电脑，以及能真正动手操作桌面、浏览器与文件的 AI 搭档：
- **有限槽位支持更多并发用户**：比如物理内存只允许同时运行 **2 个槽位**，通过独立 `qcow2` 增量磁盘 + LRU 优先级休眠快照（`savevm` / `loadvm`）支持多用户按需无缝唤醒与接力使用。
- **宿主机 MCP 网关（兼容 `pi` 等 Agent）**：AI 大脑只连接宿主机暴露的 `/mcp` 工具（`bash_exec`, `file_read`, `file_write`, `file_list`, `browser_navigate`, `browser_click`, `browser_type`, `browser_screenshot` 等）。调用休眠中的用户电脑时，网关会自动调度槽位并恢复快照，对上层透明。
- **注册登录与 Claude 风格双栏工作台**：用户注册登录后即可拥有独立加密会话、专属云电脑画面（noVNC + 实时 AI 光标轨迹）与一键接管协作体验。

## 目录结构

- `cmd/sandboxd` — 宿主机控制面（槽位调度器 + MCP Server + WebSocket 事件/VNC 代理 + Web UI）
- `cmd/guest-agent` — 零依赖静态 Go 守护进程（编译后放入虚拟机内执行命令、文件、截图与时钟同步）
- `internal/driver` — 虚拟化后端抽象（`QEMUDriver` + 本地可直接验证调度逻辑的 `MockDriver`）
- `internal/qmp` — QEMU QMP Unix Socket 客户端（内存快照、气球驱动、状态控制）
- `internal/scheduler` — 多用户有限槽位调度与快照换出/恢复引擎
- `internal/mcp` — JSON-RPC 2.0 Streamable HTTP MCP 服务端
- `scripts/` — 宿主机环境准备与轻量 Ubuntu 云电脑镜像构建脚本

## 快速运行（Mock 模式，立即可用）

无需安装 QEMU，先在本地直接验证 **2 槽位支持 5 个用户 + MCP 工具调用 + Web 实时观察**：

```bash
export PATH=/home/jiwei/.local/go/bin:$PATH
go run ./cmd/sandboxd -driver mock -slots 2 -addr :8090
```

打开浏览器访问 `http://127.0.0.1:8090`。

## 切换为真实 QEMU + KVM 模式

1. 安装 QEMU 并加入 `kvm` 组（需要 `sudo` 密码）：
   ```bash
   chmod +x scripts/*.sh
   ./scripts/setup-host.sh
   ```
2. 重启终端会话使 `kvm` 组生效，然后构建轻量虚拟机基础镜像（Ubuntu 24.04 + Xvfb + Openbox + Chromium + `guest-agent`）：
   ```bash
   ./scripts/build-guest-image.sh ./data/images
   ```
3. 启动控制面：
   ```bash
   go run ./cmd/sandboxd -driver qemu -slots 2 -addr :8090
   ```

## 连接 `pi`（或任意 MCP Client）

将 MCP HTTP 端点指向特定用户沙箱（仅限宿主机回环地址访问）：
- `POST http://127.0.0.1:8090/mcp?user=alice`（或通过请求头 `X-Sandbox-User: alice`）

## 公网、多租户、多供应商、毫秒恢复

- **公网访问**：`sandboxd` 只监听本机，TLS 和 WebSocket 由 Caddy 或 Nginx 暴露。配置 `ZENO_PUBLIC_URL` 后，`GET /api/public` 会返回入口地址。一键编译和检查清单：`./scripts/deploy-public.sh`。
- **多供应商**：内置 OpenAI、Anthropic、DeepSeek、通义千问、Gemini、Moonshot、Groq、OpenRouter，以及自定义 OpenAI 兼容接口。密钥按租户保存，切换供应商不会清掉其它已保存的密钥。未填写密钥时，运行时沿用部署默认配置，但不会把默认密钥写进租户文件。
- **多租户**：注册即创建一个个人租户。租户所有者可以把已注册、且尚未加入其他团队的用户拉进同一租户。成员只能操作自己的云电脑；所有者和租户管理员能看到本租户机器列表并管理供应商。`ZENO_TENANT_DEFAULT_SLOTS` 限制该租户同时占用的内存槽，不会去抢别的租户还空着的槽。
- **毫秒级打开与恢复**：闲置时默认把云电脑冻在内存里（QEMU `stop`/`cont`，Docker `pause`/`unpause`）。再次打开走内存恢复，不重新启动虚拟机。只有槽位要让给别人，或控制面退出时，才把整机快照写到磁盘。冷启动和磁盘恢复仍然要按镜像大小计时，界面会标出 `memory` / `disk` / `cold` 和耗时。

## 生产部署（面向外部客户）

项目已在 `deploy/` 与 `scripts/` 目录提供完整的生产部署与运维模板：

### 1. 编译生产二进制

```bash
export PATH=/home/jiwei/.local/go/bin:$PATH
go build -o ./bin/sandboxd ./cmd/sandboxd
chmod +x scripts/*.sh
```

### 2. 配置环境变量

复制并按需编辑 [deploy/zeno.env.example](deploy/zeno.env.example)：
- **控制面与资源配额**：`ZENO_ADDR=127.0.0.1:8090`、`ZENO_DRIVER=qemu`、`ZENO_MAX_SLOTS`、`ZENO_MEMORY_MB`、`ZENO_IDLE_SUSPEND_SEC`。
- **管理员权限**：默认首个注册用户为管理员，也可通过 `ZENO_ADMIN_EMAILS`（逗号分隔）指定。只有管理员可查看/修改全局大模型设置（`/api/brain/config`）。
- **邮件验证码**：配置 `ZENO_RESEND_API_KEY` + `ZENO_RESEND_FROM` 或 `ZENO_SMTP_*` 后，注册自动强制开启真实邮箱验证码。

### 3. 配置 systemd 常驻守护与优雅停机

使用 [deploy/zeno.service](deploy/zeno.service) 托管 `sandboxd`：
- 进程异常退出时自动拉起（`Restart=on-failure`）。
- `SIGTERM` 停机时自动等待助手请求收敛并将运行中的虚拟机休眠保存快照后再退出，避免客户数据丢失或磁盘锁残留。

```bash
sudo cp deploy/zeno.service /etc/systemd/system/zeno.service
sudo systemctl daemon-reload
sudo systemctl enable --now zeno
sudo journalctl -u zeno -f
```

### 4. 配置 HTTPS 反向代理（Caddy / Nginx）

建议只让 `sandboxd` 监听 `127.0.0.1:8090`，对外由反向代理提供 HTTPS 与 WebSocket（`/ws/events/...`、`/ws/vnc/...`）透传。当请求携带 HTTPS 或 `X-Forwarded-Proto: https` 时，会话 Cookie 会自动启用 `Secure` 属性：
- Caddy 示例（自动申请续期证书）：[deploy/Caddyfile.example](deploy/Caddyfile.example)
- Nginx 示例：[deploy/nginx.conf.example](deploy/nginx.conf.example)

### 5. 健康检查与上线冒烟测试

- 存活探针：`GET /healthz`
- 就绪探针：`GET /readyz`（检查状态目录可写及 QEMU 基础镜像存在）
- 一键冒烟验证：

```bash
./scripts/smoke-check.sh http://127.0.0.1:8090
```

### 6. 数据备份建议

全部客户状态与持久化盘位于 `data/` 目录（`auth.json`、`state.json`、`brain/brain-config.json`、`disks/`、`brain/users/<用户>/sessions/`）。建议在停机休眠窗口或通过 `qcow2` 只读快照定期备份 `data/`。
