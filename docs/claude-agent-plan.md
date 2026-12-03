# Zeno：Claude Agent、多供应商与密钥隔离

状态：终审通过。本文只记录方案，不代表已经实现。

## 结论

三件事一起做：

1. 助手改用 Claude Agent SDK，停掉宿主机上的 `pi` 进程。
2. 每个用户一个小容器，与他的 QEMU 云电脑并排跑在这台机器上。容器不挂本机目录，也没有供应商密钥。
3. 供应商密钥用 AES-256-GCM 存在本机。只有 sandboxd 的转发口在发出上游请求时解密。小容器只访问转发口，转发口再去 DeepSeek、Anthropic 或其他供应商。

谁能操作哪台云电脑，由 MCP 服务端用容器凭证决定。hook 和日志脱敏是额外一层，不是这道锁。

## 约束

- 服务只跑在这台本机。本机关机，服务就停。不另租机器。
- 浏览器里要能看着 AI 操作云电脑。QEMU、x11vnc 和 `/ws/vnc/{user}` 保持不动。
- 模型接口按租户配置。DeepSeek 必须能用。官方 Claude、通义、Moonshot、OpenAI 兼容接口也要能选。
- Claude 不能读、不能改这台本机的文件，也不能在本机执行命令。它唯一能操作的电脑是该用户自己的云电脑。
- 一个租户的密钥不能被另一个租户读到，也不能被本租户的普通成员读到。平台管理员也不能把旧密钥读回来。
- 人接管云电脑时，桌面、命令行和截图里不能出现我们注入的密钥或容器凭证。

## 现状

这些是代码里已经发生的事，方案要逐条收口。

- `internal/brain/manager.go` 的 `ensureProc` 在宿主机上启动 `pi`。`--no-builtin-tools` 只是启动参数，进程仍看得到本机文件。
- `prepareUserFiles` 把 `APIKey` 写进 `data/pi/agents/<用户>/models.json`。`writeJSONFile` 用 `0644`。
- 密钥同时出现在两处字段：`ProviderAccount.api_key`，以及 `normalizeBrain` 同步到顶层的 `BrainConfig.api_key`。文件在 `data/pi/tenants/<租户>/brain-config.json` 和全局 `data/pi/brain-config.json`。
- `overlay` 在租户密钥为空时继承全局密钥。`ZENO_LLM_API_KEY` 也会覆盖配置。没有自己密钥的租户因此在花机主的额度。
- `GET /api/brain/config` 对普通成员只返回是否已配置和模型名。租户 owner、租户 admin、平台 admin 会拿到打码后的密钥。打码不是加密，磁盘上仍是原文。
- `handleMCPLoopbackOnly` 只检查来源 IP 是不是回环，然后把请求交给 `ServeHTTP`。`resolveUser` 按 `?user=`、`X-Sandbox-User`、参数 `user_id` 的顺序取用户，都没有时返回 `alice`。`ExecuteTool` 在用户 id 为空时再次落成 `alice`。这三处是今天的授权依据，方案里全部删除，不留作回退。
- `ExecuteTool` 把完整 `args` 放进 `tool_start` 事件的 `Data`，把命令行、stdout、stderr 放进 `tool_output`。`readStderr` 把进程 stderr 原文发成 `brain_log`。`withRecoveryAndSecurityHeaders` 把 panic 值写进 `log.Printf`。这四个写入点今天都没有脱敏。

云电脑工具已经存在于 `internal/mcp/server.go`：`bash_exec`、文件读写和列目录、浏览器键鼠、截图。这条工具面保留，调用方式改掉。

## 比较后不选的做法

放置：

| 方案 | 不选的原因 |
| --- | --- |
| 循环留在本机，只约定去调云电脑 | hook 或参数漏一次，本机文件和明文密钥就暴露了 |
| Claude 跑在 QEMU 桌面里面 | 用户一接管就可能看到密钥，虚拟机还得自己访问供应商 |
| 只靠 hook | hook 是模型进程里的规矩。官方文档写明，只拦 Write 和 Edit 时，Bash 仍能写文件 |

密钥：

| 方案 | 不选的原因 |
| --- | --- |
| 只加密磁盘，解密后放进容器环境变量 | `docker inspect` 和容器里的进程环境看得到密钥 |
| 钥匙串或 0600 文件，但 Claude 自己拿着密钥去请求 | 密钥还是进了容器 |
| 云上密钥保管 | 本机方案不依赖外网保管，断网就不能对话 |

选定的是：小容器不接触密钥，转发口持有密钥，MCP 服务端强制身份。

## 选定设计

### 谁和谁说话

```
浏览器 --noVNC--> sandboxd --127.0.0.1--> QEMU 云电脑
小容器 --内部网络--> sandboxd 转发口 --https--> 供应商
小容器 --内部网络--> sandboxd MCP --127.0.0.1--> 云电脑客机代理
```

小容器不直接连接 QEMU。客机代理今天通过 `hostfwd` 绑在宿主机的 `127.0.0.1` 上，容器访问不到这个地址，也不该访问。只有宿主机上的 sandboxd 去连它。

小容器和 sandboxd 之间用一个 Docker 网络，`internal: true`，没有到公网的路由。sandboxd 把转发口和 MCP 只绑在这个网络的网桥地址上，例如 `172.28.0.1`，不绑 `0.0.0.0`，也不绑宿主机的 `127.0.0.1`。这样：

- 容器访问不到宿主机回环，所以不能靠「连上 127.0.0.1」冒充本机。
- 局域网访问不到转发口和这条 MCP。
- 容器没有默认路由，不能自己去连 DeepSeek 或任意网站。模型请求只能打到转发口。

宿主机上的其他本机进程如果能路由到网桥地址，仍可能连上这两个端口。所以端口位置不是身份。每个请求还要带容器凭证。

### 容器凭证

sandboxd 启动小容器时生成 32 字节随机凭证，只放进该容器的环境变量。内存里只保存它的哈希，对应唯一的用户 id 和租户 id。

- 容器一停，凭证立刻作废。
- 凭证不写入云电脑命令、提示词、截图、日志和事件。
- MCP 和转发口都只认这个凭证。下面这些现有入口不再参与授权，代码里删掉，不能留着当凭证缺失时的回退：
  - `resolveUser` 读取的 `?user=`、`X-Sandbox-User` 和参数 `user_id`
  - `ExecuteTool` 在用户 id 为空时使用 `alice`
  - `handleMCPLoopbackOnly` 把「来源 IP 是回环」当成允许访问
- 没有凭证、凭证对不上，或对上的用户不属于该租户，请求拒绝。回环地址上的其他本机进程也过不了这一步。

机主能在本机上 `docker inspect` 看到这个凭证。他同样能读主密钥。本机方案不把机主算成需要防的人。

### 一次对话

1. 用户在网页发一句话。
2. sandboxd 按现有逻辑唤醒该用户的 QEMU。
3. 小容器没在跑就启动。没有本机目录挂载。启动参数禁用内置 Bash、Read、Edit、Write、Glob、Grep、WebFetch。环境里只有内部网络上的转发口地址、模型名和容器凭证。没有供应商密钥。
4. hook 配置随镜像带上。内置工具没禁用，或 hook 没加载，就不把这句对话送进去。
5. Claude 把 Messages 请求发到转发口。转发口用凭证确定租户，解密该租户当前供应商的密钥，按服务端配置里的地址转发。
6. Claude 要操作电脑时调用 MCP。用户只来自容器凭证。没有凭证的请求直接拒绝，包括 `initialize` 和 `tools/list`。
7. 网页仍用 noVNC 看这台云电脑。
8. 闲置或退出时停掉小容器并作废凭证。

### 转发口怎么选供应商

平台管理员统一保存多个供应商账号：id、地址、模型名、哪一个正在使用。密钥是密文。网页对所有人，包括平台管理员，只返回「已配置」或空。只有平台管理员能更换密钥，不能读回旧值。租户成员看不到这项设置。留空保存表示不改原来的密钥。

转发目标只从这份服务端配置来。Claude 的请求体、请求头和查询参数都不能改地址，也不能改认证头。

地址规则：

- 只允许 `https`。
- 拒绝回环、链路本地、本机 Docker 网段，以及指向转发口自己的地址。防止密钥被送回内网。
- 不跟随会把请求带到另一个主机的重定向。收到这类重定向就失败，不把密钥再发出去。
- 自定义兼容端点是租户管理员写下来的信任目标。它仍然过上面的地址规则，也不能被单次请求临时换掉。

协议两条：

- Anthropic 协议：官方 Claude 的地址是 `https://api.anthropic.com`。DeepSeek 的地址是 `https://api.deepseek.com/anthropic`，模型用 `deepseek-flash` 或 `deepseek-v4-pro`。转发口替换密钥和最终地址，消息体原样转发。工具不走供应商托管的 MCP。DeepSeek 会忽略那类字段，工具只走我们自己的 MCP。
- OpenAI 协议：通义、Moonshot、OpenAI、Groq、OpenRouter、自定义兼容接口。转发口把 Messages 转成 Chat Completions，再把回复转回 Messages。工具调用字段要在这一层保持对应。这一层没转对，那些供应商上的助手会坏，但密钥仍然不会进容器。协议转换要单独测。

租户不配置密钥。平台管理员在部署配置里统一保存供应商和密钥，所有租户的对话都使用这一份。租户成员和租户管理员看不到密钥，也不能改。

### 密钥的加密和迁移

加密算法是 AES-256-GCM。每条密钥单独一个 96 位随机 nonce。附加认证数据带上租户 id 和供应商 id，避免把一条密文换到另一个租户或另一个供应商下还能解密使用。文件里有密钥版本号。

主密钥是 32 字节，放在 `data/` 以外的本机文件里，权限 0600，不进 git。丢失主密钥就无法恢复已加密的供应商密钥，只能让租户重新填写。不准备用密码学方式找回。

写入先写临时文件，校验成功再改名。文件权限 0600。轮换主密钥时用旧版本解密、用新版本加密，写完再停用旧主密钥。

下面这些地方今天可能有明文，迁移时都要处理，不能只加密某一份租户文件：

- 租户配置和全局配置里的 `ProviderAccount.api_key` 与顶层 `BrainConfig.api_key`。
- `ZENO_LLM_API_KEY`。只允许作为一次性导入来源，导入后不再从环境变量读取它来发请求。
- `data/pi/agents/<用户>/models.json` 里的 `apiKey`。之后这个文件不再写密钥，旧值删掉。
- 迁移过程的临时文件。写完就删。

备份可以包含密文，不能把主密钥和密文放进同一个包。已经写进会话 jsonl、事件历史或旧备份里的明文密钥，加密新文件救不回来。迁移说明要求机主更换这些已经落盘过的密钥，并删除已知的明文副本。

内存里明文只在单次上游请求期间存在，不放进跨请求缓存。

### 日志、事件和对话

脱敏发生在写入之前，用同一个函数处理字符串。下面每个现有写入点都要经过它，不能只在转发口自己的日志里做：

- `ExecuteTool` 发布 `tool_start` 之前。`Data` 里的工具参数先脱敏，再进入 `internal/events/bus.go`。事件总线保存的是脱敏后的副本。
- `ExecuteTool` 发布 `tool_output` 或失败用的 `tool_result` 之前。命令行、stdout、stderr、`err.Error()` 以及放进事件 `Data` 的执行结果先脱敏。
- `ServeHTTP` 在 `tools/call` 失败时，现在把 `err.Error()` 放进 JSON-RPC 响应的 `content[].text`。这个失败响应体先脱敏再写回。浏览器和模型都拿不到未脱敏的错误内容。
- `readStderr` 调用 `publish` 之前。stderr 原文不能直接成为 `brain_log`。
- `withRecoveryAndSecurityHeaders` 的 `log.Printf` 之前。panic 值先脱敏。失败响应只写固定的 `internal server error`，不把 panic 正文回给浏览器。
- 转发口自己的失败日志之前。只记供应商 id、状态码和租户 id，不记认证头、请求体和上游错误正文。

被抹掉的值包括供应商密钥、容器凭证、`Authorization`、`x-api-key` 和完整提示词。事件总线上已经存在的旧事件不回溯修改。迁移说明要求丢掉升级前的事件历史，因为里面可能有明文密钥。

这挡的是我们自己注入的值。挡不住用户把一把密钥打进云电脑或截图里。那是用户自己的输入，不把它算成方案失败。

在工具参数里搜索「已知密钥片段」可以做，只作为额外一层。编码、改写和截图都能绕过它，文档不把它写成保证。

### hook 的位置

容器启动时已经禁用内置本机工具。hook 再默认拒绝，只放行现有云电脑工具名：`bash_exec`、文件读、写、列目录、`browser_open`、`browser_click`、`browser_type` 以及其他现有 `browser_*`、`browser_screenshot`。

拒绝理由返回给模型，让它改走云电脑工具。hook 没有决定用户身份的职责。身份只在 MCP。

## 挡不住的事

- 能登录这台本机并读取 sandboxd 内存或主密钥文件的人，可以取出供应商密钥。
- 用户自己把密钥打进云电脑、聊天或截图。方案保证我们不注入，不保证用户不输入。
- OpenAI 协议转换若漏了工具字段，对应供应商的操作会失败。密钥隔离仍然成立。

## 不在这次实现里

- 界面改成单栏对话、云电脑从侧边按需展开。模型、技能、槽位和回放收进菜单。链路按本文做完后再改界面。
- 不把服务搬到公网云主机。
- 不把 Claude 放进 QEMU 桌面里面。

## 实现顺序

1. 按上面的范围加密密钥，停止把密钥写入 `models.json`，删掉旧明文副本。接口只返回是否已配置。
2. 建 `internal: true` 的 Docker 网络。转发口只绑网桥地址。先接通 DeepSeek 的 Anthropic 地址和官方 Anthropic。地址规则和重定向规则同时做。
3. 删除 `resolveUser`、`?user=`、`X-Sandbox-User`、`user_id` 和默认用户 `alice`。MCP 只认容器凭证，没有凭证就拒绝。
4. 启动不挂本机目录的小容器。禁用内置工具。环境里只有转发口、模型名和凭证。
5. 装上默认拒绝的 hook。两项缺一就不接对话。
6. 补 OpenAI 协议转换，并用带工具调用的对话验证字段没有丢。

## 评审记录

第一轮评审是 [Review Claude agent plan](t3-thread://v2/bd1cb21f-d806-4086-bcd9-686b0c177c11/thread:delegated-task:command%3Amcp%3Af5a3f6fa-ca6c-414f-9b96-1c25386e77e4%3Adelegate-task%3A34dda3ed-c927-4d12-9cb8-1f32737a6704)。当时的异议已经收进本文：加密范围、服务端身份、转发目标、容器到转发口的网络、整条链路的日志脱敏。hook 和密钥片段扫描不再被写成保证。

终审通过的记录是 [Re-check MCP error redaction](t3-thread://v2/bd1cb21f-d806-4086-bcd9-686b0c177c11/thread:delegated-task:command%3Amcp%3Af5a3f6fa-ca6c-414f-9b96-1c25386e77e4%3Adelegate-task%3A2291fd19-f863-4058-8693-be9c545498a0)。结论是通过，没有遗留意见。通过前补上的最后一条，是 `tools/call` 失败时返回的 `err.Error()` 也必须先脱敏。
