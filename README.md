# raccoon2api-go

小浣熊 Windows / Linux API 网关，为获授权的办公小浣熊账号池提供 **OpenAI Chat Completions**、**OpenAI Responses** 和 **Anthropic Messages** 接口，同时支持 SSE、生图与改图、账号池、代理池和飞狐自动补号。

- **单文件部署**：纯 Go 标准库实现，管理面板通过 `go:embed` 内嵌进单个可执行文件，运行无需 Python 或桌面客户端。
- **协议兼容**。可接入 OpenAI SDK（`/v1`）与 Anthropic SDK（根地址）。网关将 Responses 和 Messages 转换为上游 Chat Completions 请求，再按客户端协议返回结果。
- **账号与出口隔离**：每个账号固定独立 `User-Agent`、独立代理出口，按权重、空闲度与会话亲和调度。
- **严格的出站保护**：每次上游 HTTP 调用原子扣减频率/每日预算并持久化，遇上游明确风控立即停止该账号并等待人工确认。对话可选在确认未发出或收到明确的余额拒绝后切换一次账号。
- **自动化运维**：支持 OAuth 浏览器授权、微信扫码、短信登录、JSON 批量导入导出，以及对接飞狐接码的自动补号。

## 目录

- [快速开始](#快速开始)
  - [Windows 本机使用](#windows-本机使用)
  - [Linux 快速启动](#linux-快速启动)
  - [首次配置与客户端接入](#首次配置与客户端接入)
- [API 与协议说明](#api-与协议说明)
- [并发与账号保护](#并发与账号保护)
- [账号池与代理池](#账号池与代理池)
- [飞狐接码与自动补号](#飞狐接码与自动补号)
- [JSON 备份与迁移](#json-备份与迁移)
- [部署与反向代理](#部署与反向代理)
- [配置参数参考](#配置参数参考)
- [管理 API 速查](#管理-api-速查)
- [开发与构建](#开发与构建)

> **合规提示**：请只添加、使用本人获授权的账号，并遵守上游服务条款。账号令牌、续期令牌与飞狐密码均以**明文**保存在数据目录，导出文件也包含明文令牌，务必限制文件访问权限。严禁同时运行两个实例读写同一数据目录。

---
<img width="1755" height="1048" alt="image" src="https://github.com/user-attachments/assets/d8891c26-857d-482d-852b-47c53b3da165" />

## 快速开始

### Windows 本机使用

解压 Windows x64 版本，在 PowerShell 运行：

```powershell
.\raccoon2api-go-windows-amd64.exe --local --port 8788
```

未设置密钥环境变量且无参数时也可直接双击启动（自动进入 `--local` 模式）。

- **监听与数据目录**：固定监听 `127.0.0.1`，数据存放在 `%LOCALAPPDATA%\raccoon2api-go`。
- **密钥位置**：首次启动生成 `%LOCALAPPDATA%\raccoon2api-go\local-keys.json`，重启沿用，不会覆盖损坏或已存在的文件。
  - `RACCOON_ADMIN_PASSWORD`：用于登录管理面板（打开 <http://127.0.0.1:8788/>）。
  - `RACCOON_API_KEY`：客户端调用 API 使用的密钥（与上者相互独立）。
- **前台退出与升级**：前台运行时按 `Ctrl+C` 退出。升级前先备份整个数据目录，关闭旧进程后替换可执行文件，再用相同参数启动。

### Linux 快速启动

发布压缩包内的可执行文件统一命名为 `raccoon2api-go`。`uname -m` 显示 `x86_64` 选 `amd64`，显示 `aarch64` 选 `arm64`。建议使用非 root 账号运行，并安装系统 CA 证书和 OpenSSL：

```sh
tar -xzf raccoon2api-go-linux-amd64.tar.gz
cd raccoon2api-go-linux-amd64
sh deploy/create-env.sh
set -a
. ./.env
set +a
./raccoon2api-go
```

- `deploy/create-env.sh` 以 `0600` 权限创建 `.env`（`umask 077` + 拒绝覆盖已有文件）。
- 仓库只提供 `.env.example`，不会提交真实 `.env`。从公开仓库历史中出现过的密钥应立即轮换。
- `RACCOON_ADMIN_PASSWORD` 和 `RACCOON_API_KEY` 均必填且**不能相同**；已有环境变量时可跳过生成脚本。
- 从源码构建时，执行 `make linux` 后直接运行 `./dist/raccoon2api-go-linux-amd64`。
- 默认监听 `127.0.0.1:8788`，远程管理建议使用 SSH 端口转发（见 [反向代理与远程管理](#反向代理与远程管理)）。

### 首次配置与客户端接入

1. **登录面板**：打开 `http://127.0.0.1:8788/`，用管理口令登录。新建数据目录或旧配置缺少 `raccoon.enabled` 时网关默认启用；已有配置里的手动暂停和「停止全部出站」状态重启后会保留。
2. **配置代理（可选）**：需要隔离出口 IP 时，先在「代理池」添加 HTTP、HTTPS、SOCKS5 或 SOCKS5H 代理，再添加账号。
3. **添加账号**：进入「账号池 → 添加账号」，支持浏览器授权（推荐）、微信扫码、短信登录或 JSON 导入。
   - 默认回调地址为本机 `http://127.0.0.1:8788/auth/callback`（授权页地址为上游 `/code/authorize`），远程部署可做 SSH 本地转发；若浏览器回跳失败，在原会话中粘贴回调信息提交即可。
   - **粘贴回调的兼容格式**（均严格校验 `state` 等于当前会话且一次性使用）：完整 `office-raccoon://auth/callback?code=...&state=...` 自定义协议地址（不含 userinfo/fragment）、与本次 `redirect` 完全一致的 HTTP(S) 回调链接、同端口回环别名（如 `localhost` 与 `127.0.0.1` 互换的 `http://.../auth/callback`），或直接以 `ac_` 开头的裸授权码字符串（可填在 `callback_url` 或 `code` 字段）。非回环域名的回调链接必须与初始 `redirect` 完全一致——若面板放在反向代理域名下且上游回跳域名不同，请先在配置中设置 `callback_base` 为该公网基础地址，而不是放宽校验到任意域名。业务码 `200035` 表示授权码已失效，会明确返回 HTTP `400`（`code=200035`）。
   - 授权链接一次性有效，10 分钟过期。扫码依赖官方页面，短信登录需手动通过图形验证。
4. **确认可用性**：点击「刷新目录」「刷新积分」确认模型列表、代理连通和额度。若网关处于暂停状态，点击一次「启用网关」即可（设置自动保存）。
5. **接入客户端**：
   - OpenAI SDK：Base URL 填 `http://127.0.0.1:8788/v1`，API Key 填 `RACCOON_API_KEY`。
   - Anthropic SDK：Base URL 填 `http://127.0.0.1:8788`（不带 `/v1` 也可），API Key 填 `RACCOON_API_KEY`。

JSON 导入账号示例（`refresh_token` 可省略，省略后令牌过期需重新授权）：

```json
[
  {"uid":"10001","nickname":"服务 A","access_token":"替换为自己的令牌","refresh_token":"替换为自己的续期令牌","weight":2},
  {"uid":"10002","nickname":"服务 B","access_token":"替换为第二个令牌","user_agent":"my-service/1.0 (Linux; worker-B)"}
]
```

- `uid` 建议填写真实稳定的账号 ID（省略时从 JWT 或凭据哈希推导；Windows 下会拒绝设备保留名如 `nul`、`con` 等）。
- `expires_at` 支持 Unix 秒或毫秒（也接受 RFC3339 字符串），省略时读取 JWT 的 `exp` 作为续期时间提示。

---

## API 与协议说明

### 端点映射与验证

除 `/health`、`/auth/callback` 和管理页面外，所有 `/v1/*` 接口都需要携带 `Authorization: Bearer <RACCOON_API_KEY>` 或 `X-Api-Key: <RACCOON_API_KEY>`。

| 客户端接口 | 上游或本地处理 |
|---|---|
| `GET /v1/models` | 各可用账号分别 `GET /api/web/llm/v2/model_catalog`，合并目录（可列隐藏模型、别名和图片模型） |
| `GET /v1/models/{id}` | 从目录查询单个模型，支持精确别名、通配别名及 `-p` 变体。找不到时返回 `404 model_not_found` |
| `POST /v1/chat/completions` | 流式、非流式均 `POST /api/web/llm/v2/chat/completions` |
| `POST /v1/responses` | 转换为上游 Chat Completions，返回 Responses JSON 或 SSE 事件流 |
| `GET /v1/responses/{id}`、`DELETE /v1/responses/{id}` | 读取或删除当前实例内显式保存的响应，均需 API 密钥 |
| `POST /v1/messages` | 流式、非流式均转换为上游 `POST /api/web/llm/v2/chat/completions`，再返回 Anthropic Messages 格式。接受客户端的 `anthropic-version` 和 `anthropic-beta` 请求头，转换后不会将这两个头发给上游 |
| `POST /v1/messages/count_tokens` | 本地近似估算（按字节数折算），不发起上游调用，不计预算 |
| `POST /v1/images/generations` | `POST /api/web/llm/v2/images/gen` |
| `POST /v1/images/edits` | `POST /api/web/llm/v2/images/edits`，接受 `multipart/form-data` 或 JSON |
| `POST /admin/accounts/credits` | 按 `uid` 查询 `/api/web/points/v1/balance`，保留 `data` 全部字段并附近期流水 |

快速验证命令：

```sh
curl -fsS http://127.0.0.1:8788/health
curl -fsS -H "Authorization: Bearer $RACCOON_API_KEY" http://127.0.0.1:8788/v1/models

curl -fsS http://127.0.0.1:8788/v1/chat/completions \
  -H "Authorization: Bearer $RACCOON_API_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"raccoon-8c4485","messages":[{"role":"user","content":"你好"}],"temperature":0.25,"max_tokens":256,"stream":false}'

curl -N http://127.0.0.1:8788/v1/messages \
  -H "x-api-key: $RACCOON_API_KEY" -H 'anthropic-version: 2023-06-01' -H 'Content-Type: application/json' \
  -d '{"model":"raccoon-8c4485","max_tokens":256,"stream":true,"messages":[{"role":"user","content":"你好"}]}'

curl -fsS http://127.0.0.1:8788/admin/accounts/credits \
  -H "Authorization: Bearer $RACCOON_ADMIN_PASSWORD" -H 'Content-Type: application/json' -d '{"uid":"10001"}'
```

### OpenAI Responses 与 CC Switch

CC Switch 选择 `openai_responses` 时，确认请求发往 `POST /v1/responses`。OpenAI SDK 的 Base URL 填 `http://127.0.0.1:8788/v1`。网关也接受 `/responses`、`/v1/v1/responses` 和末尾斜杠。

```sh
curl -N http://127.0.0.1:8788/v1/responses \
  -H "Authorization: Bearer $RACCOON_API_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"raccoon-8c4485","instructions":"用中文简短回答","input":"你好","stream":true,"store":false}'
```

- **输入和输出**。`input` 支持字符串或消息和工具历史数组。支持文本、用户图片 URL 或 Data URL、`instructions`、`max_output_tokens`、`temperature`、`top_p`、`text.format` 的文本、JSON 对象与 JSON Schema 模式。最终能力取决于上游模型。响应的 `model` 保留客户端请求名，实际提交的模型见用量日志。
- **工具**。支持 `function`、`tool_choice`、`parallel_tool_calls` 和并行参数增量。客户端执行函数后，用对应的 `call_id` 传回 `function_call_output`。网关会校验调用与结果的配对。上游返回的推理文本会转换为 `reasoning` 摘要项，历史推理项不回传上游。
- **多轮对话**。默认 `store: false`，客户端每轮携带完整历史。显式指定 `store: true` 后，成功完成的响应及其上下文只保留在当前进程内存中，最长 30 分钟，最多 128 条、序列化数据合计 64 MiB，超限先移除最早的记录。下一轮可用 `previous_response_id` 续接并复用会话，上一轮的 `instructions` 不会自动继承。多实例部署需将续接请求发回同一实例。过期、删除、重启或未保存的 ID 返回 `404 response_not_found`。持有网关 API 密钥和响应 ID 的客户端均可读取该响应，请妥善保管。
- **兼容范围**。不提供托管搜索、文件输入、后台任务、托管会话或自动截断。无法转换的工具和输入项会返回 `400`。客户端 `metadata` 可用于会话识别，不发给上游。思考控制参数沿用网关的清理策略。

### Claude Code 与 CC Switch 接入

选择 Anthropic Messages 协议，Base URL 填网关根地址（例如 `http://127.0.0.1:8788`），密钥使用 `RACCOON_API_KEY`。网关也兼容客户端重复拼接的 `/v1/v1/messages` 和末尾带斜线的 `/v1/messages/`。

模型可以直接填写 `GET /v1/models` 返回的 ID。若客户端固定请求 `claude-opus-5`，在管理面板的 `model_aliases` 中将该名称映射到账号可用的模型。例如，目录中有 `raccoon-8c4485` 时可配置 `{"claude-opus-5":"raccoon-8c4485"}`。别名只影响路由，模型能力和计费取决于实际目标。通过 `GET /v1/models/claude-opus-5` 返回的 `alias_of` 可核对目标，实际对话还需验证 `POST /v1/messages`。

### 核对模型路由

打开管理面板的 **用量日志 → 请求明细**，可按模型 ID 或别名规则搜索。Chat Completions、Messages 和 Responses 共用同一套规则。网关先匹配精确别名，再匹配最长通配前缀。没有匹配规则时按请求名查目录。以下示例假设目标模型均在账号目录内。

```json
{
  "claude-opus-5": "sn-kimi-k3-1-pro",
  "claude-sonnet-4-5": "sn-glm-5-4",
  "claude-haiku-4-5": "sn-deepseek-v4-1-flash-1214",
  "claude-*": "sn-deepseek-v4-1-flash-1214"
}
```

| 客户端请求模型 | 命中规则 | 最终上游模型 |
|---|---|---|
| `claude-opus-5` | 精确 `claude-opus-5` | `sn-kimi-k3-1-pro` |
| `claude-sonnet-4-5` | 精确 `claude-sonnet-4-5` | `sn-glm-5-4` |
| `claude-haiku-4-5` | 精确 `claude-haiku-4-5` | `sn-deepseek-v4-1-flash-1214` |
| `claude-other` | 通配 `claude-*` | `sn-deepseek-v4-1-flash-1214` |
| `sn-kimi-k3-1-pro` | 直连 | `sn-kimi-k3-1-pro` |

`/admin/usage` 和 `usage.jsonl` 中的 `requested_model` 是网关收到的名称，`alias_type` 和 `alias_rule` 记录规则类型及原文，`resolved_model` 是别名展开后的目标，`upstream_model` 是最后一次实际提交的模型 ID。若账号目录只含 `-p` 变体，面板会同时显示配置目标和实际提交值。未提交推理时显示「未提交」，历史记录缺失的路由信息显示为「—」。如果 CC Switch 已在本地改写模型名，网关只能记录改写后收到的名称。

### 模型与请求字段处理

**模型解析**

- 空模型和内置别名 `raccoon-chat-ml-5-5` 解析为默认模型 `raccoon-8c4485`。
- `model_aliases` 支持精确别名和 `前缀*` 通配（多个通配符匹配时取最长前缀），目标拼写按接单账号的实际目录自动匹配 `-p` 后缀（例如 `foo` 与 `foo-p` 互通）。
- 空模型别名同样支持 `-p` 互换，但**不会**把未验证的未知模型发给推理端：
  - 账号目录明确不含该模型 → `400 model_not_found`。
  - 目录为空、过期刷新失败、没有可用账号或出站停止 → `503`（具体错误码区分 `catalog_unavailable` 与 `outbound_stopped`）。
- 默认模型是目录解析的例外，但仍要求至少一个账号成功拉取到非空目录。

**字段清理与透传**

- **思考字段移除**：自动剥离 `reasoning_effort`、`thinking`、`raccoon_thinking_level` 等思考控制字段（含 `extra_body` 内和 `output_config.effort`），保留历史消息里的原生内容块；同时移除客户端误传的 `api_key`、`access_token` 等凭据字段。
- **数值保留**：`temperature`、`max_tokens` 原样保留（包括 `0` 温度和很小的 `max_tokens`），不做抬高重试；未指定 `max_tokens` 时，OpenAI 的 `max_completion_tokens` / `max_output_tokens` 会折算为 `max_tokens`。
- **OpenAI 白名单**：默认透传 `model`、`messages`、`stream`、`stream_options`、`temperature`、`max_tokens`、`tools`、`tool_choice`、`stop`、`top_p`、`response_format`、`n`、`seed`、`presence_penalty`、`frequency_penalty`、`logit_bias`、`user`、`parallel_tool_calls`、`logprobs`、`top_logprobs`、`service_tier`、`store`、`metadata`、`modalities`、`audio`、`prediction`。
  - `developer` 角色转换为 `system`，`stop` 字符串归一化为数组，函数工具 `name`/`parameters` 做基础规整。
  - `extra_body` 保留为对象发送（剔除思考字段及 `model`/`stream`/`max_tokens`/`temperature`/`messages` 冲突键后为空则删除）。
  - 其他自定义字段需加入 `chat_extra_fields` 才会发送，否则忽略。请避免在 `user`、`metadata` 中传入敏感信息。
- **Anthropic 协议转换**。网关转换 `system`、文本、图片、工具定义和工具调用历史。用户同时发送工具结果和新指令时，先回传结果，再发送新指令。上游返回的推理文本会转为 `thinking` 块，客户端历史里的思考块不转发。并行工具的参数分片按调用索引归并，每个工具只产生一个 `tool_use` 块。

**会话标识与亲和调度**

- **显式优先**：客户端显式传入 `X-Session-ID` 请求头时，网关使用它的稳定哈希作为内部会话标识（上游 `X-Raccoon-Session-ID` 仍按原有 `sess-0-` 前缀加截断哈希格式生成）。
- **隐式会话按消息链隔离**：未传会话标识时不再简单取第一条 user 消息哈希（避免两段开场白相同但内容无关的对话在上游串到同一个会话 ID），而是按消息前缀和安全的滑动窗口匹配分配内部会话 token。动态变化的 `system` / `developer` 提示词和易变缓存元数据不参与身份摘要：
  - 同一分支的后续轮次（`messages` 前缀延续一致）复用同一会话 token，保持多轮上下文连续。
  - 同一前缀下出现不同续写（分叉）时，新分支分配独立随机 token 并沿该分支的后续轮次一直沿用；原分支回来继续时仍映射回原 token。只有完全相同的未分叉前缀（如两段都刚发出同一句开场白）才暂时共用前缀 token，一旦后续分叉立即拆开。
  - 跟踪器存于内存（上限 16384 节点、空闲 TTL 2 小时，不保存原始消息正文只存摘要），写满时按最近最少使用策略回收旧分支，活跃会话会被保护，不会在满载后每轮改换标识。
  - 摘要映射以脱敏 `sessions.jsonl` 追加日志保存，重启后恢复未过期会话。文件只含摘要、随机内部 token 和时间，不保存消息正文、访问令牌或原始客户端标识。
- **账号亲和联动**：内部会话 token 同时作为 `sticky` 会话亲和键（粘性保持 2 小时），因此分叉后的分支在账号分配上也彼此独立。
- **工具调用历史**。OpenAI 的每个 `tool_calls[].id` 应唯一，下一轮对话前必须有且只有一条匹配的 `role=tool` 结果。相邻且不含正文和其他元数据的工具声明会合并。缺少结果、重复 ID、孤立结果均返回 `400 tool_history`，不丢弃历史消息。
- **对话故障切换**。在「服务设置 → 失败冷却与调度」开启 `chat_failover`，用 `chat_failover_retries` 设置单个请求最多换号几次。设为 `2` 时，首个账号失败后最多再试两个不同账号。每次换号都重新检查模型、冷却、并发和预算，所有尝试共用原请求的截止时间和全局推理名额。没有其他可用账号时提前结束。`err_threshold` 单独控制每个账号连续失败多少次后冷却。
  - Chat Completions、Messages 和 Responses 可在以下情况换号：网关确认尚未发出的拨号失败、上游 HTTP `402` 且业务码为 `1000007` 或 `14018` 的明确积分拒绝，以及上游实际返回且归类为限流的 HTTP `429`。连续 `429` 使用独立的 `chat_failover_429_retries`（默认 `2`），每次随机等待 `150–400` 毫秒后选择未用过的账号。
  - **普通 5xx 换号（`chat_failover_5xx`）** 是「对话故障切换」卡片内的独立子开关，默认 `false`。只有主开关开启、换号重试次数大于 `0` 且子开关开启时，上游实际返回并分类为服务故障的 HTTP `5xx` 才会触发换号。旧配置即使已开启 `chat_failover`，升级后也不会自动启用 5xx 换号。**5xx 返回前上游可能已开始生成或扣费，网关无法提供跨账号幂等保证，重试可能导致重复生成或扣费。** 请求进行中关闭子开关会立即停止后续换号；请求开始后才打开子开关不会扩大该请求的换号范围。
  - 本地限流、非 429 响应中的限流业务码、风控、权限拒绝、内容审核、上下文超限、连接建立后超时或中断、SSE 错误帧以及图像请求均不换号。已收到生成内容或用量，或已向客户端写出心跳或正文时也停止换号。原账号刷新令牌不占换号次数。
  - 用量日志中的 `attempts` 记录尝试过的账号数，`previous_account` 和 `failover_reason` 记录最后一次换号前的账号及原因。`upstream_posts` 单独统计实际提交次数。
- **Chat Completions 非流式响应**按上游原始 JSON 字节返回，保留真实模型、多 `choices`、`provider_specific_fields` 和 `usage`。客户端 API Key 无效返回 `401`。上游鉴权失败最多自动刷新令牌并重试一次，仍失败返回网关错误（不会透传上游原始错误正文，避免泄露敏感回显）。
- **细分错误分类（不罚号与换号边界）**：上游 HTTP 和 SSE 错误帧统一按以下优先级归类，业务码支持从顶层、`error` 和 `data` 嵌套容器提取（`code` / `error_code`）：
  - `context_length_exceeded`（输入超模型上下文，如 `maximum context length`、`prompt is too long`、`超出上下文` 等）：固定返回 HTTP `400`、`type=invalid_request_error`、`code=context_length_exceeded` 和固定文案（不回显上游阈值或请求 ID），方便 Claude Code 等客户端触发自动压缩上下文；**不冷却、不罚账号、不触发换号**。
  - `content_blocked`（明确审核码如 `100041`、`common_sensitive_words`、`sensitive_words_error`、`new_sensitive`、`1026`+审核词或 `81011`，或 HTTP 403 带审核措辞且不含登录失效字样）：固定返回 HTTP `400`（`code=content_blocked`），不回显被拒正文；即便上游把审核错误裹在 `429`/`5xx` 信封里也不会误罚账号或触发换号。
  - `edge_denied`（HTTP 403 空响应体或带 `X-TT-System-Error` 头，属边缘 WAF 拦截出口 IP）：返回 HTTP `503` 和固定提示，**不归为登录失效/账号风控，不计账号失败冷却**，也不换号重放。
  - 积分不足（业务码 `1000007`、`14018` 或余额不足明确措辞）优先于通用 `5xx`/`429` 信封归为 `402`（`Hold=credits`）；但 HTTP 本身为 `401` 时仍保持 `401` 以驱动令牌刷新逻辑，`200901–200905` 服务错误码也优先于 HTTP `401/403` 状态归为 `502` 上游服务错误。
  - IAM 账号遇到 `200901` 时，若尚未向客户端写出任何内容（含流式心跳），网关确认一次 IAM 会话，成功后用原账号、原令牌重放一次。非 IAM 账号不触发此操作。
  - 授权码换票业务码 `200035` 单独返回 HTTP `400`（`code=200035`，提示“授权码已失效，请重新发起登录”），与上游 `5xx` 服务故障（提示稍后重试）区分开。

### 流式响应与心跳

- **心跳机制**：流式请求从排队等账号、等上游响应头到接收正文全程由心跳保护。只要距离上次向客户端写数据超过 `stream_heartbeat_seconds`（默认 `15` 秒），就发送 `: keep-alive` 注释帧；设为 `0` 可关闭。
- **状态码与错误时机**：第一条写向客户端的数据（心跳或正文帧）会将 HTTP 状态提交为 `200`。
  - 在首次写入之前发生失败（如无可用账号、模型不存在、上游直接报错），客户端收到标准 HTTP 错误码和 JSON 错误体。
  - 首次写入之后发生失败（如上游超时、流中断、风控拦截），HTTP 状态保持 `200`。Responses 发出 `response.failed`，Chat Completions 和 Messages 发出错误及各自的结束标记。
- **Responses 事件**从 `response.created` 开始，按序发送文本、推理摘要和函数参数增量。成功以 `response.completed` 及完整输出快照结束。长度截断或内容过滤以 `response.incomplete` 结束。Responses 不发送 `[DONE]`。
- **结束与完整性**。Chat Completions 正常流以 `[DONE]` 结束，Anthropic 以 `message_stop` 结束。若上游未发结束标记但已完整收到各选项的 `finish_reason`/`stop_reason`，网关补发结束标记。多选项（`n`）输出缺少完成标记或流提前断开视为 `502 incomplete_stream`。
- **流式兼容**。OpenAI 工具参数分片中的空函数名会被移除，调用索引、参数和 SSE 事件元数据保留。Anthropic Messages 流会把上游 Chat Completions 增量转换为 `message_start`、`content_block_*`、`message_delta` 和 `message_stop` 事件。可用 `json_stream_fallback` 将上游误回的完整 JSON 转为流式响应。
- **不延长上游读取超时**：心跳只是向客户端保活，不会重置上游空闲计时器（受 `body_timeout_seconds` 限制）。已写出内容后绝不重放推理。

### 生图与改图

- **模型**：支持 `raccoon-image-gen`、`gpt-image-1`、`gpt-image-1-mini`、`gpt-image-2`、`gpt-image-2.5`、`dall-e-2`、`dall-e-3`。图像请求即使使用别名模型名，内部也统一按 `raccoon-image-gen` 调度。
- **数量与体积**：`n` 取值 `1–100`（默认 `1`）；改图最多 `16` 张，输入图片合计默认不超过 `12 MiB`。支持 PNG、JPEG、GIF、WebP（尺寸自动约束到上游允许范围）。
- **URL 图片安全策略**：改图 JSON 中传入 HTTP(S) URL 时，由网关单独下载：
  - 仅允许标准端口（80/443）的公网地址，禁止 userinfo、内网/保留 IP 和重定向，固定已校验 IP 拨号防 DNS rebinding。
  - 下载不带账号凭据、不走账号代理；下载请求计入全局预算（从开始检查地址时预留）。
  - 出站环境严格受限时请改用 multipart 上传或 base64。
- **积分预算与结算**：
  - 配置 `image_cost_points > 0` 且账号有余额快照时，网关按张数预留积分并冻结在 `imagePending` 中，结算后扣减本地快照余额；若开启 `reserve_credits` 但账号尚无余额快照，需先刷新积分才会分配。
  - 提交上游后若结果不明（如超时、连接中断、客户端断连），本地按预估成本扣减余额并将账号置为 `Hold=credits`（原因 `image_cost_unconfirmed`），在「积分」刷新确认余额后恢复，防止连续透支。
  - `image_cost_points = 0`（默认）时，在已知前后余额的情况下按成功前后差额自动学习估算成本，但无法预先保证实际费用。
  - 图像请求若返回 200 但不含有效图片数据，按 `502 unexpected_response` 处理。

---

## 并发与账号保护

### 并发上限与控制预留

「账号池」顶部可修改全局与单账号并发上限，单个账号的「管理」面板可单独覆盖。上限修改立即生效并持久化，调低时已在执行的请求继续跑完。

| 范围 | 配置项 | 默认值 | 作用 |
|---|---|---:|---|
| 全局推理 | `global_max_concurrent` | `32` | 所有账号合计允许同时执行的推理请求数（含排队和流式读取） |
| 单账号默认 | `max_concurrent` | `2` | 每个未单独覆盖的账号最多同时执行的推理请求数 |
| 指定账号 | 账号 JSON 的 `max_concurrent` | `0` | `0` 继承默认，正整数覆盖（仍受全局上限约束） |

- 并发取值范围为 `1–1000`（账号覆盖值可为 `0` 表示继承）。
- 全局推理名额已满立即返回 `429`；单账号已满时优先分配其他匹配账号，全部繁忙时最多等待 `busy_wait_seconds`（默认 `10` 秒，设为 `0` 立即拒绝），超时返回 `429`（带 `Retry-After`）。
- **模型限制**：在「服务设置」或「请求限制」中配置，例如 `"model_limits":{"sn-ok":{"rpm":30,"max_concurrent":3,"cooldown_seconds":45}}`。单个网关内所有账号共享模型并发和滚动 60 秒的尝试次数，`0` 表示不限。别名和目标模型都配置时须同时满足，忽略大小写和末尾 `-p`。并发已满时等待名额释放，RPM 超限直接返回 `429`。模型计数与模型冷却保存在内存中。
- **选号顺序**：跳过当前模型处于冷却的账号。优先使用有余量的粘性账号，否则先比较并发占用比例，再把已知无积分的账号排后，然后比较近 10 分钟 429 次数、按积分和权重调整的选中次数、上次使用时间和 UID。
- 模型目录、积分查询等后台或管理出站会同时受出站并发约束。本地 token 估算不占任何出站名额。独立的 HTTP 处理总数上限（`RACCOON_MAX_HANDLERS`）始终生效，建议为管理请求预留余量。

**控制预留（`control_reserve`）**

为防止长流占满并发后 token 无法续期，网关为续期、目录、积分及重授权等控制类请求提供额外名额：

- 新建配置默认 `control_reserve = 4`（即全局最多额外 4 个控制请求）；单账号可额外借用 `1` 个出站名额。
- 从旧版本升级、`settings.json` 中原本没有 `control_reserve` 字段时，默认沿用 `0`（保持原有聚合出站上限），需要时可在「设置 → 并发与限流」显式开启。取值范围 `0–1000`。
- 额外名额只供控制类请求使用，不用于扩大推理并发（推理仍受 `global_max_concurrent` 与 `max_concurrent` 硬限制），也不豁免 RPM 和每日预算。
- 控制名额满时，前台控制请求在 `busy_wait_seconds` 内等待空位，同批排队中凭据续期（`refresh`）优先落盘放行。

管理示例：

```sh
admin=http://127.0.0.1:8788/admin
auth="Authorization: Bearer $RACCOON_ADMIN_PASSWORD"

# 设置全局并发 8、单账号默认 2（同时可把 control_reserve 写为 4）
curl -fsS "$admin/settings" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"raccoon":{"global_max_concurrent":8,"max_concurrent":2,"control_reserve":4}}'

# 覆盖指定账号并发；批量设置可用 uids 数组代替 uid
curl -fsS "$admin/accounts/max-concurrent" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"uid":"10001","max_concurrent":5}'

# 恢复继承默认值
curl -fsS "$admin/accounts/max-concurrent" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"uid":"10001","max_concurrent":0}'
```

重新导入同一账号时，省略 `max_concurrent` 会保留原值。`GET /admin/state` 返回 `global_inflight`，各账号包含 `inflight`、`max_concurrent` 和 `effective_max_concurrent`。

### 频率、每小时与每日预算

多人共用一个 API Key 时共享全局额度，网关不区分使用人。请按服务许可与实际额度设置上限，程序不预设上游的“安全阈值”。

| 范围 | 滚动 60 秒 | 滚动 60 分钟 | 北京时间每日 | 说明 |
|---|---|---|---|---|
| 全局 | `global_rpm` | `global_hourly_limit` | `global_daily_limit` | `0` 表示不限 |
| 单账号默认 | `rpm` | — | `daily_limit` | `0` 表示不限 |
| 指定账号覆盖 | 账号 `rpm` | — | 账号 `daily_limit` | `0` 继承默认，正整数覆盖 |

- 每小时限制（`global_hourly_limit`）位于「请求限制 → 全局限制」卡片（也可在「设置 → 并发与限流」修改），统计窗口为**滚动 60 分钟**，与每分钟/每日预算同口径：所有出站 HTTP 请求合并计次。超限返回 HTTP `429`，`code=global_hourly` 并带 `Retry-After` 秒数。它的用量和计数时间戳随 `limits.json` / `limits.wal` 一起持久化，重启后窗口剩余额度不丢失。
- 每日额度按北京时间 `00:00` 重置；跨午夜后仍计算最近 60 秒和最近 60 分钟的滚动窗口。修改设置不清空已有计数。
- **与旧字段 `hourly_limit` 的区别**：`hourly_limit` 是原有的“单账号滚动 1 小时成功推理次数”内存预算（仅成功推理后计一次，重启清零）；新增的 `global_hourly_limit` 是出站 HTTP 请求层面的全局滚动小时预算（失败也计、持久化保存）。两者互不影响，可按需同时开启。
- **计次规则**：每次准备发往上游的 HTTP 请求在发送前原子预留预算——目录、推理、图片、认证续期、积分查询、后台任务、鉴权刷新后的重发分别计次；**失败也占用额度**，落盘预留后即使请求被取消或状态改变取消发送也不退还。首次对话若需先拉目录会占多次额度。
- **只计全局、不计单账号的请求**：登录前尚无账号身份的请求（扫码、短信登录、OAuth 换码）、代理探测、告警 Webhook、飞狐平台 HTTP 请求、远程图片下载。
- **不计次的请求**：命中本地目录缓存、`count_tokens` 本地估算、被本地限额直接拒绝（未预留预算）的请求。浏览器自身加载网页资源不占网关 HTTP 预算。
- **超限响应**：返回 HTTP `429`，`Retry-After` 为建议等待秒数。上游返回的 `429` 支持 `Retry-After` 秒数或 HTTP 日期。

预算管理示例：

```sh
curl -fsS "$admin/settings" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"raccoon":{"global_rpm":0,"global_daily_limit":0,"rpm":0,"daily_limit":0}}'
curl -fsS "$admin/accounts/limits" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"uid":"10001","max_concurrent":0,"rpm":0,"daily_limit":0}'
```

### 预算持久化与恢复

为防止进程崩溃后预算超发，出站预算采用**快照 + 预写日志（WAL）**持久化：

- `limits.json` 保存计数器快照，`limits.wal` 保存增量预留记录。
- 并发到达的预留请求会合并成一批，只做一次磁盘同步落盘；全局序号每推进约 `128` 次生成一次新快照并清理 WAL。同步磁盘期间不持有账号全局互斥锁。
- 重启时先读快照再重放 WAL（依靠单调递增序号幂等去重）。若遇到**只有 `limits.wal` 没有 `limits.json`、日志末尾不完整、内容损坏或序号断档**，网关会**拒绝启动**，以免超发。
- 写入失败时拒绝一切出站并标记 `budget_error`（恢复写盘能力后会自动重试）。
- **切勿单独删除 `limits.wal`**。出现异常时从一致的历史备份恢复整个数据目录。

### 暂停与停止全部出站

| 操作 | 推理请求 | 定时后台任务 | 管理员主动联网 | 补号任务 | 是否持久化 |
|---|---|---|---|---|---|
| **暂停网关**（`enabled=false`） | 拒绝（503 `disabled`） | 停止调度 | 允许 | 停止自动补号，已运行的手动任务可继续 | 是 |
| **停止全部出站**（`outbound_stopped=true`） | 拒绝（503 `outbound_stopped`） | 停止 | 全部阻止并取消在途请求 | 取消在途任务、关闭网关拉起的验证浏览器，禁止手动/自动补号和飞狐连接测试 | 是 |

- 两个开关在「请求限制」或「风险事件」页操作，也可通过 `POST /admin/settings` 设置 `{"raccoon":{"outbound_stopped":true}}`（恢复设 `false`）。
- 停止出站会取消 `g.outbound` 中的在途 HTTP 请求和浏览器会话，但**上游已经接收的任务仍可能计费**。
- 开启停止出站后，`/health` 仍正常返回，本地设置、`/messages/count_tokens` 与已缓存目录可继续读取（缓存读取要求非强制刷新）。重启后状态保留。

### 保护状态与恢复方式

| 状态标识 | 触发条件 | 行为 | 恢复方式 |
|---|---|---|---|
| `hold = "review"` | `200108`、`200109`、明确策略封禁，或 `200114` 且未指定模型（目录请求除外）或已关闭模型拒绝冷却 | 立即停止该账号并取消其在途请求；当前请求失败，**不换号重放**（流已开始则发错误事件） | 核实官方限制解除后，由管理员逐个调用 `/admin/accounts/recover` 并带 `{"confirm":true}`（需账号无在途请求） |
| `catalog_denied` | `/model_catalog` 单独返回 `200114` 且模型拒绝冷却已开启 | 该账号暂不参与目录路由，`catalog_denied_until` 标明截止时间；不使用旧目录推理，其他账号仍可提供目录 | 按 `model_denied_cooldown_seconds` 退避后重新拉取；显式账号封禁及续期拒绝仍按整号保护处理 |
| `model_cooldowns` | 首次模型限流，或指定模型的 `200114` | 只暂停该账号上的目标模型，其他模型仍可用 | 限流优先使用 `Retry-After`，其次为该模型的 `cooldown_seconds`，为 `0` 时使用全局软冷却并加 ±15% 抖动；`200114` 默认冷却 1800 秒 |
| `hold = "login"` | 鉴权 401 且自动刷新令牌后仍失败 | 暂停该账号推理 | 临时故障可限次续期，余额探测成功后恢复；永久拒绝或续期结果未知须重新授权（`limits` 状态变化时带版本保护，旧刷新结果不会覆盖新登录） |
| `hold = "credits"` | 上游 402 额度不足，或图片提交后结算结果不明 | 暂停普通请求，仍允许积分查询及每日签到核对 | 自动探测或手动刷新，余额严格高于 `reserve_credits` 时恢复 |
| `rate_until` 未到期 | 账号连续第二次及以后的模型限流，或无模型上下文的限流 | 整个账号暂停分配；推理成功重置连续计数 | 按 `Retry-After` 或软冷却指数退避至上限；期间**不能**通过「解除冷却」绕过 |
| 冷却 `cooldown_until` | 普通网络/5xx 错误连续达到阈值（`err_threshold`） | 暂时移出候选池 | 到期自动恢复；非限流/非保护状态下可点「解除冷却」 |
| `disabled` | 管理员手动停用 | 拒绝新分配，正在传输的流自然结束 | 点击「启用」恢复（会重新检查代理可用性） |

- 「风险事件」显示触发原因、时间、近期用量、刷新次数和恢复审计记录。
- `review` 保护同时持久化在 `limits.json`（`Review` 字段）。**常规解冷却、重新登录、导入同 UID、修改配置、重启服务都不会解除人工审核**；`recover` 也只修改本地状态，不代表上游已解封。
- 上游的 401/403/429 业务码（如 `200103`、`200001`）与 HTTP 200 携带的业务错误都会分类处理并生成风险事件。

### 审计与风险事件

- `audit.jsonl` 记录出站类别、后台标识、账号 UID、状态、耗时与风险事件；**不记录认证头、请求正文或上游错误原文**。达到 `32 MiB` 后轮转为 `audit.jsonl.1`（仅保留上一份）。
- 「风险事件」页（`/admin/risks`）直接读取内存中最近最多 `2000` 条非普通请求事件（启动时从两份日志文件重建一次），查询不会阻塞审计写入。`/admin/audit` 读取磁盘日志尾部。
- 审计目录和备份文件都应限制访问权限。

---

## 账号池与代理池

### 账号状态与运行约束

- 数据目录由 `RACCOON_DATA_DIR`（默认 `./data`）指定。首次启动生成 `settings.json`（也可预置 `configs/settings.example.json`，发布包内为根目录 `settings.example.json`）。
- 每个账号独立写入 `raccoon/<uid>.json`，先写临时文件并 `fsync` 再原子更名（Linux 权限 `0600`）。令牌明文存储，数据目录只对服务运行用户开放。
- **不要在不同服务间直接覆盖同一个旧 Hub 数据目录**，也不要让两个网关共用同一份可轮换 `refresh_token`。
- **在途请求与修改限制**：
  - 账号有请求在跑时**仍可**：停用、启用、改备注、分组、权重、`limits`/`max-concurrent`、保留积分、禁用模型列表、任务开关、重新授权登录。
  - 需要**等待账号无在途请求**才能执行：删除账号（不可撤销）、修改 `user-agent`、改绑代理 `proxy_slot`、人工恢复 `review` 状态。
- **模型目录缓存**：只有凭据、UA 或代理出口变化时才会清空重拉；改备注、分组、权重、启停保留目录缓存（TTL 默认 `600` 秒）。

### User-Agent 与代理绑定

每个账号有固定 `user_agent`，自动生成值形如 `raccoon2api-go/1.0 (Windows; instance/<随机串>)`，不嵌入 UID 或令牌。管理页可修改（拒绝空值、控制字符、超长或与别的账号重复）。模型目录、对话、图片、积分和续期请求都使用该账号自己的 UA 与代理。

代理池配置示例：

```json
{
  "proxy_slots": [
    {"id":"zone-a","name":"出口 A","url":"http://proxy.example.org:8080","enabled":true,"max_accounts":5},
    {"id":"zone-b","name":"出口 B","url":"socks5h://user:password@proxy.example.org:1080","enabled":true,"max_accounts":5}
  ]
}
```

- **绑定规则**：无代理池时直连。有代理池时按启用账号数选负载最少且未满容量的启用代理（`max_accounts=0` 表示不限），绑定持久化到账号文件。
- **不自动回退直连**：代理被停用、连接故障或容量不足时，账号只是不可用，**不会自动切到直连**。移除仍被账号绑定的代理前必须先重新分配这些账号。添加首个代理时必须能容纳现有未绑定账号（可一次提交完整代理列表自动分配）。
- **字段名区别**：账号导入/JSON 手动绑定用 `proxy_slot`；面板操作 `/admin/accounts/proxy` 用 `slot_id`。
- **地址格式要求**：代理 URL 必须显式写端口，路径只能为空或 `/`，不支持查询串或 fragment；协议限 `http`、`https`、`socks5`、`socks5h`。
- **`{uid}` / `{session}` 粘性会话占位符（住宅代理按账号固定出口 IP）**：可在代理 URL 的**账号密码（userinfo）段**（即 `@` 之前）使用 `{uid}` 或 `{session}`（也兼容 `%7Buid%7D`、`%7Bsession%7D` 编码），例如 `http://user-session-{session}:password@proxy.example.org:8080`。网关将其展开为 `sha256("wb-sticky:" + 账号UID)` 的前 12 位小写十六进制（同账号稳定不变、不暴露原始 UID、不含分隔符），并按展开后的完整 URL 缓存独立连接池。`{uid}` 和 `{session}` 在我们这里都以账号 UID 为种子，保证该账号所有请求保持同一出口 IP；占位符写在主机名、路径等 `@` 之后的位置或未知占位符 `{foo}` 会被校验拒绝。无账号身份的探测/补号等槽位级请求以槽位 ID 为种子展开。
- **安全与探针**：`GET /admin/state`、`/admin/settings` 返回的代理地址会脱敏密码；提交设置时与脱敏值完全相同的地址会沿用原密码。`POST /admin/proxies/test` 可无凭据探测出口到上游首页的连通性。
- **事务性绑定与故障恢复**：首次给未绑定账号分配代理池时，网关先写入不含凭据的待提交计划 `.binding-plan.json`，逐个写账号文件，最后以 `settings.json` 原子更名为提交点；中途失败或崩溃会在下次启动（或下次保存设置前）按摘要自动回滚或确认提交。**不要手动删除 `.binding-plan.json`**。

### 后台维护与告警

- 后台任务（续期 keepalive、积分刷新 credits、每日积分检查 checkin）共用一个容量 `16` 的有界队列，由单个 worker 串行执行，且跳过正忙、冷却、停用或已关闭任务（`tasks_disabled`）的账号。
- 默认间隔：续期 `1800` 秒（同时受 `min(refresh_skew_seconds, 300)` 约束）、积分 `3600` 秒、自动签到候选扫描 `60` 秒。扫描默认从北京时间 `08:00` 开始，可在「任务中心」用 `checkin_daily_time` 调整开始时间，例如 `08:05`。手动核对不受此限制。
- 令牌续期提前量 `refresh_skew_seconds` 默认 `300` 秒（有效窗口上限也是 `300` 秒），成功刷新后 `1` 分钟内复用有效凭据。IAM 令牌在续期后或首次使用前会做一次来源与有效期校验（`/iam/confirm`）。
- 在提交刷新令牌之前，网关先在账号文件中保存该令牌的摘要与时间。遇到网络中断、不完整响应或进程中断，`refresh_uncertain` 会提示需要重新授权。重启后不会自动重复提交同一枚结果未知的令牌。旧访问令牌尚未过期且未遭明确拒绝时可继续使用。重新授权取得新的刷新令牌后解除标记。导入和刷新时检查明确的身份冲突，JWT 声明仅用于排除冲突。
- `checkin_auto` **默认关闭**。开启后按账号做当日幂等签到，不再让所有账号每 6 小时整批重跑；`credits_auto_claim` 只控制自动刷新积分余额，与每日签到独立：
  - 先查 `type=income` 流水确认今日 `daily_grant` 已到账（按 `created_at` 日期判定）；已到账的账号当天标记 `done` 直接跳过，不再调 `daily-claim/prepare` 或刷余额。面板手动「签到」确认到账同样会记入当日完成状态。
  - 未到账、需人工验证或查询失败的账号按重试间隔补试（默认 `30` 分钟，`RACCOON_CHECKIN_RETRY_MINUTES` 覆盖），每日自动尝试次数封顶（默认 `5` 次含首次，`RACCOON_CHECKIN_MAX_ATTEMPTS` 覆盖，范围 `1–20`）。重启保留当日完成状态和重试进度，次日按北京时间重置。
  - 「任务中心」或 `GET /admin/checkin/history` 可查看今日各账号及最近 `checkin_history_days` 天的签到记录。历史中的尝试次数包含手动核对，手动核对不消耗自动重试额度。缩短保留天数会清理旧记录。
  - 批量签到前打乱账号顺序，且每个自动签到任务之间带 `3–8` 秒随机延时（可被停机取消中断），避免整池同一秒触发领取请求。`checkin_auto_browser` 默认关闭；仅在任务中心同时开启它时，自动签到才会尝试服务端浏览器直领。手动点击「签到」始终优先尝试直领，需要人工滑块时只返回官方页面链接。
- 限制/风控类事件可配置 Webhook 告警：`alert_webhook_url` + `alert_webhook_kind`（`json` / `feishu` / `wecom`），告警默认 `alert_dedup_seconds = 1800` 秒内按账号去重。Webhook 请求同样计入全局预算并受「停止全部出站」约束，但不使用账号绑定的代理池（使用独立 HTTP 客户端，10 秒超时，禁止跳转）。面板设置页把地址显示为 `***`，在面板勾选清除或接口显式置空可删除 Webhook。
- `usage.jsonl` 记录每次推理的元数据与用量（模型、账号、耗时、状态、token 用量），达到 `32 MiB` 轮转为 `usage.jsonl.1`。统计 `total_tokens` 优先于输入+输出分项，不会重复累加。通过鉴权的推理请求在解析失败、暂停、并发拒绝时也会留下记录，本地 `count_tokens` 不计入推理。`X-Request-ID` 关联用量与出站审计。`http_status` 是客户端响应状态，`status` 表示最终处理结果，`upstream_status`、`upstream_posts` 记录最后一次推理响应状态和已写出或已获响应的推理请求数。统计项 `local_rejections` 单列未出站的本地拒绝，`outbound_count` 包含目录、续期等控制请求。会话日志还记录脱敏 `session_tag`、来源、复用状态和 429 关联情况，面板汇总会话新建数、复用率及关联的限流次数。查询从内存读取最近 2000 条，重启时从两份日志尾部恢复。

### 任务中心与离线查看

1. 在账号池勾选目标，点击「建任务」，或在任务中心选择全部启用账号。支持刷新余额、刷新模型目录、检查续期、核对每日积分和探测恢复。每批最多 500 个账号，单个工作线程按顺序执行，显示逐项结果，保留本次启动以来最近 32 个任务。取消任务或停止出站会取消正在进行的调用，重启后不会续跑旧任务。
2. 也可以提交 `POST /admin/jobs/start`，例如 `{"action":"credits/refresh","uids":["one","two"]}`。`action` 还可用 `test`、`keepalive`、`checkin`、`probe-recover`。通过 `GET /admin/jobs` 查询进度和 `schedule.tasks.recovery` 调度状态，`POST /admin/jobs/cancel` 提交 `{"id":"任务 ID"}` 取消。
3. 停止出站后，`GET /admin/models` 可查看与当前账号凭据、路由匹配的内存或磁盘目录。`catalogs` 标明来源、抓取时间与过期状态。磁盘目录仅供管理查看，恢复出站后推理仍需在线目录验证。
4. 面板区分未查询、已知零余额及超过一小时的旧余额。单账号积分详情会实时刷新余额，并缓存最近 30 笔账单 10 分钟，显示该窗口收入、支出及净变化。账单接口暂时失败时标记旧值。账单缓存不参与图片结算或每日到账确认。

### 异常自动恢复

自动恢复默认开启，独立于每日签到开关。任务按账号错峰执行，所有网络探测都计入出站配额。保存失败先重试本地写入；积分不足时按退避间隔查询，最迟在下一个北京时间 08:05 后的扫描重新尝试。临时登录异常须续期和余额探测都成功才解除暂停；冷却到期仍有异常记录时，探测成功才清除失败记录。

「风险事件」和账号管理中的「探测恢复」对应 `POST /admin/accounts/probe-recover`，传 `{"uid":"one"}` 或 `{"uids":["one","two"]}`。手动操作可跳过扫描间隔，但不绕过续期次数上限、限流、冷却、停用、任务暂停或出站开关。使用中的账号、人工审核、续期结果未知以及登录遭永久拒绝（`200001`、`200003`、`200009`、`invalid_refresh`、`session_capped`）的账号不会被探测。尝试次数和探测时间仅保存在内存中；重启不会解除人工审核或清除续期结果未知标记。

### 社区活动

「社区活动」对应 `2026-winter`。活动签到与每日积分领取是两个流程。默认不选择账号、不发起活动请求、不抽奖。选择已授权账号并保存后，网关在北京时间 08:00 至当日结束期间每 30 分钟错开核对各账号。账号停用、受限、后台任务关闭、网关暂停或停止出站时不自动执行。

- 本人需在官方桌面端参与活动、同意规则并发送当日案例。网关根据当日日历显示已签到、需要手动完成或当日不在活动期。可在面板立即核对。活动是否开放以官方页面为准。
- 开启「自动抽奖」后，手动与定时核对都可能消耗已有抽奖机会。仅在当日签到已确认、剩余次数大于零时执行，每账号每个北京时间自然日默认最多一次。另行开启「自动用完当日全部抽奖次数」后最多 10 次，不购买次数。
- 每次请求前持久化待核实订单号，只有官方返回成功且次数恰好减少一次才确认。中断或响应不明会阻止该账号继续抽奖，即使跨日或重启也需先核实官方记录。`POST /admin/activity/resolve` 需要 `uid`、待核实记录的 `request_id` 和 `confirm:true`。人工核实后不再重试该日期的抽奖。
- `GET /admin/activity` 查看各账号状态和最近 200 条中奖及人工核实记录。`POST /admin/activity/check` 提交 `{"uid":"one"}`、`{"uids":["one","two"]}` 或 `{"all":true}`，仅核对已配置的活动账号。所有活动请求使用账号绑定的路由并计入出站预算。

---

## 飞狐接码与自动补号

「自动补号」页对接飞狐接码平台，用于在可用账号不足时自动完成「取号 → 浏览器滑块 → 短信下发 → 收码 → 登录入库」。

### 配置文件与凭据

- **存储与脱敏**：配置保存在数据目录 `feihu.json`（原子写入，0600），账号和密码**明文保存**，面板只显示掩码（密码仅显示 `*`，不回显任何字符）。编辑时账号或密码留空表示保留原值。
- **默认参数**：项目 ID 默认 `11825`（办公小浣熊），也可改为 `10499`（商汤科技）或其他正整数。内置 7 个飞狐备用接口域名（`feihuDefaultBases`）。
- **环境变量覆盖**：`FEIHU_API_USER`、`FEIHU_API_PASS`、`FEIHU_SMS_PROJECT_ID`、`FEIHU_SMS_BASE`（多个地址用逗号分隔）优先于面板配置。`FEIHU_SMS_BASE` 的覆盖不会写回 `feihu.json`，设置覆盖期间面板也不能改接口地址列表。
- **无效配置降级**：若 `feihu.json` 损坏或 `FEIHU_SMS_BASE` 格式非法，网关只停用飞狐功能并在状态中标记 `config_error`，其他网关功能照常运行，日志不会输出含密码的 URL。
- **配置热更新限制**：补号任务运行中（且新配置仍为启用状态）不能修改飞狐配置，需先点「停止当前任务」。将 `enabled` 改为 `false` 保存会直接中止正在运行的任务。

### 重试边界与调度策略

- **备用地址切换原则（防重复扣费）**：
  - 只有**明确 TCP 连接建立失败**（dial 阶段非超时错误）才会切换到下一个备用地址重发。
  - 连接建立后的任何超时、连接重置、HTTP 5xx/408、响应超限/非 JSON，会标记为**“取号结果暂时无法确认”**，任务每分钟自动重试，最长持续 1 小时，不会自动关闭 `auto_replenish`。仍建议核对飞狐订单，避免服务端已扣费但响应丢失。
  - 取号请求还会单独关闭 HTTP keep-alive，避免 Go 标准库对已复用连接做隐式重发。
  - 明确的业务拒绝或暂时无号（成功返回但没有手机号和订单号）属于可恢复失败，每分钟重试，不计入已成功取号额度。
  - 所有飞狐错误信息只保留错误码，不回显含 `token` 的请求链接或厂商原始敏感串。飞狐 `token` 缓存 24 小时（绑定账号、密码、接口地址哈希），仅在非取号请求遇 401/403 等鉴权失效时重登一次。
  - 飞狐所有 HTTP 请求都计入网关**全局**频率/每日预算，并受「停止全部出站」取消约束。
- **测试连接**：「测试飞狐连接与余额」使用独立的临时客户端会话调用 `userInfo`（不与缓存 token 互相污染），验证表单中刚填的或已保存的账号密码，返回余额和可取号额度。
- **自动补号触发条件**：每 `30` 秒检查一次。需同时满足：飞狐 `enabled` 与 `auto_replenish` 均开启、网关未暂停（`enabled=true`）且未停止出站、当前无补号任务在跑、不在 `NextRetryAt` 冷却期、可用账号数（排除停用、`Hold` 保护中和冷却中的账号）少于 `min_accounts`（`0` 表示不触发自动补号）。
- **单轮成本与时长硬上限**：
- 普通失败最多尝试 `max_attempts` 次外层重试（`1–10`）。明确暂无号码或取号响应暂时无法确认时，每分钟自动重试，最长持续 `1` 小时，成功取到号码后才消耗 `5` 次取号额度中的一次，不会因为一次异常直接关闭自动补号。
  - **整轮总超时 `1` 小时**。内层单个号码滑块验证最长 `200` 秒、等待飞狐短信最长 `130` 秒（`getMessage` 轮询强制 ≥10 秒节流）。
  - 本地限制/出站停止/预算错误、上游 429 或风控限制码会终止当前轮。暂无号码或取号结果暂时无法确认会每分钟重试。号码触发天级流控（`BUSINESS_LIMIT_CONTROL` / `Permits`）时释放该号并换下一个号（受剩余取号额度约束）。
- **冷却与释放订单**：
  - 自动任务整轮失败后等待 `retry_interval_minutes`（默认 `10` 分钟，范围 `1–1440`）再自动重试；手动任务失败**不会**改写自动任务的冷却时间。任意一次补号成功都会清零 `NextRetryAt`。
  - 号码使用完毕或失败时会尽力调用 `cancelRecv` 释放订单并清理缓存；但手动取消、停止出站、超时、预算耗尽或断网可能阻止释放请求送达。正常结束、失败或取消时网关都会尝试释放已知的未完结订单，仍建议定期到飞狐平台核对未完成订单。

### 浏览器与滑块验证

- **环境要求**：本机需安装 Chrome、Chromium 或 Edge（路径可用 `RACCOON_CHROMIUM_PATH` 指定，否则按常见安装路径和 `PATH` 自动探测）。
- **工作方式**：网关拉起独立临时用户目录的有头浏览器打开 `/captcha.html`，通过自实现的最小 CDP WebSocket 客户端控制。**不会发送 `Runtime.enable`**（避免被阿里云验证码 SDK 识别自动化），也不使用外部 chromedriver。
- **人工滑块**：浏览器自动点击触发验证按钮；出现滑块/拼图时需在弹出的窗口中**手动拖动完成**。之后收码、`send_sms`、`login_with_sms`、保存入库自动完成。
- **同出口 IP 与 UA**：
  - 阿里云验证要求浏览器验证请求与服务端 `send_sms` 使用同一出口 IP。配代理时，浏览器通过内置的本地回环 `HTTP CONNECT` 代理桥接入所选上游代理（支持 HTTP/HTTPS/SOCKS5/SOCKS5H 认证代理），服务端 `send_sms` 与 `login_with_sms` 固定走同一代理配置与同一会话 UA，账号入库后自动绑定该代理槽位。
  - 动态轮换 IP 的代理能否让浏览器和服务端拿到相同公网 IP 取决于代理商，请使用固定出口或会话保持型代理。
- **HTTPS 代理证书**：代理桥使用标准 TLS（TLS 1.2+，系统根证书池，校验代理主机名）连接 `https://` 代理后再发送 CONNECT。代理若使用自签名证书会握手失败，请为其配置受信任证书。
- **无显示 Linux**：未设置 `DISPLAY` 且非 Windows/macOS 时，自动查找并拉起 `Xvfb`（自动挑选空闲显示号），任务结束回收。浏览器若由 root 运行会自动附加 `--no-sandbox`（不建议 root 运行）。

### Docker 中的补号与 VNC

默认 `Dockerfile` 已内置 Chromium、中文字体、Xvfb 和可选的 `x11vnc`（无需另找 `Dockerfile.browser`）；不需要浏览器的极简环境可构建 `Dockerfile.slim`。详细启动命令见 [Docker 与 Docker Compose](#docker-与-docker-compose)。

---

## JSON 备份与迁移

### 导入与导出规则

- **导入**（「账号池 → 导入 JSON」或 `/admin/accounts/import`）：
  - 支持单个账号对象、数组、纯 `access_token` 字符串、OAuth 回调链接/授权码对象、Go 备份文件、codearts2api 备份 v1 文件。
  - 单次上限 `32 MiB`。支持 `preview=1` 预览和 `mode=skip`（跳过已有 UID，面板默认）/ `mode=update`（覆盖文件中显式提供的字段）。
  - 整批先做暂存校验（UID、UA 唯一性、代理容量、字段类型）再逐个落盘。若中途磁盘故障，错误信息会报告已成功保存的账号数（可能部分写入）。
  - 不显式指定 `mode` 时默认行为等价于 `update`。
  - 重导同 UID 不会解除人工 `review` 保护；若原状态是 `login` 且 `access_token` 已变更，会自动清除登录失效标记。重新导入省略 `max_concurrent` 保留原值。
- **导出**（「导出 JSON」或 `/admin/accounts/export`）：
  - 必须明确勾选 `uid`/`uids` 或 `all: true`，空选择不会导出全部。导出超过 `32 MiB` 会拒绝并要求分批。
  - `format=go`（默认）：保留 UA、并发、请求限制、代理 ID 和账号调度配置（目标服务需先建好同名代理槽位）。单条导出为对象，多条为带 `format: "raccoon2api-go/accounts"` 的对象。
  - `format=codearts`：生成 codearts2api `dsh-codearts-auth/backup` v1 结构（凭据 JSON 字符串放在 `credentials` 映射里），仅交换小浣熊账号和凭据，不携带 Go 调度参数。凭据引用或 ID 冲突时拒绝导出。
  - 导出不含代理密码、运行计数、本地审核/冷却状态；**但包含明文 `access_token` 与 `refresh_token`**，请妥善保管。

导入导出示例：

```sh
umask 077
curl -fsS "$admin/accounts/export" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"all":true,"format":"go"}' -o accounts.json
curl -fsS "$admin/accounts/export" -H "$auth" -H 'Content-Type: application/json' \
  -d '{"uids":["10001"],"format":"codearts"}' -o channel.json
curl -fsS "$admin/accounts/import?preview=1&mode=skip" -H "$auth" -H 'Content-Type: application/json' --data-binary @accounts.json
curl -fsS "$admin/accounts/import?mode=skip" -H "$auth" -H 'Content-Type: application/json' --data-binary @accounts.json
```

### 完整迁移与一致性备份

- 完整迁移最稳妥的方式是**先停止服务进程**，再整体备份数据目录和外部环境变量/`.env` 文件。
- 若在停机前拷贝文件或做在线快照，必须保证以下文件来自**同一时间点**，否则恢复时可能触发预算序号断档或代理绑定回滚：
  - `settings.json`
  - `limits.json` 以及存在时的 `limits.wal`
  - `raccoon/` 下全部账号文件
  - `feihu.json`（若使用飞狐）
  - `checkin-history.json`（每日签到进度及历史）
  - `winter-*.json`（每账号抽奖日志和 `winter-prizes.json` 中奖历史；保留以防重复提交）
  - `cache/` 包含模型目录和近期账单，按隐私数据保护。可选迁移，丢失后需联网重新获取
  - `.binding-plan.json`（若存在未完成的代理分配事务，原样保留给启动恢复逻辑处理）
- 旧配置文件会保留其显式保存的设置（例如旧配置里的 `credits_auto_claim`），升级后请核对；新安装默认关闭自动积分领取检查。

---

## 部署与反向代理

### systemd 服务

在发布包解压目录执行（首次生成密钥后请妥善保管 `/etc/raccoon2api-go.env`）：

```sh
sudo install -m 0755 raccoon2api-go /usr/local/bin/
sudo sh deploy/create-env.sh /etc/raccoon2api-go.env
sudo install -m 0644 deploy/raccoon2api-go.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now raccoon2api-go
sudo systemctl status raccoon2api-go
```

systemd 单元使用 `DynamicUser=yes` 动态用户和 `0700` 权限的 `/var/lib/raccoon2api-go` 持久目录，并启用了沙箱隔离（`ProtectSystem=strict`、`NoNewPrivileges` 等）。服务停止宽限期 `35` 秒（对应网关收到 SIGTERM 后最长 `30` 秒排空连接）。

### Docker 与 Docker Compose

源码目录下先生成 `.env`（已有则跳过）再启动：

```sh
sh deploy/create-env.sh
docker compose up -d --build
```

- **两个镜像文件**：
  - `Dockerfile`（默认，`docker compose` 直接使用）：基于 Debian slim，内置 Chromium、中文字体、Xvfb、x11vnc 和启动脚本，已配 `shm_size: "256mb"`，支持开箱即用的补号和手动短信滑块。容器内以 `65532` 非 root 用户运行，`read_only: true` + `/tmp` tmpfs + 数据卷 `/data`。
  - `Dockerfile.slim`：基于 `scratch` 的极简静态二进制镜像，不含浏览器。构建命令：`docker build -f Dockerfile.slim -t raccoon2api-go:slim .`。
- **远程 VNC 拖动滑块**（仅浏览器版镜像）：
  1. 在 `.env` 中添加 `RACCOON_VNC=1` 和 `RACCOON_VNC_PASSWORD=你的强密码`（若 `RACCOON_VNC=1` 但未设密码，启动脚本会拒绝启动以防未授权访问）。
  2. 放开 `docker-compose.yml` 中注释掉的 `"127.0.0.1:5900:5900"` 映射（务必只绑定回环地址）。
  3. 本地执行 `ssh -N -L 5900:127.0.0.1:5900 user@server` 转发后，用 VNC 客户端连接 `127.0.0.1:5900`。
- 也可不用 Compose 直接运行：

```sh
docker build -t raccoon2api-go:browser .
docker run -d --name raccoon --env-file .env --shm-size=256m \
  -p 127.0.0.1:8788:8788 -p 127.0.0.1:5900:5900 \
  -v raccoon_data:/data raccoon2api-go:browser
```

### 反向代理与远程管理

- **SSH 转发（最推荐的远程管理方式）**：服务保持默认 `127.0.0.1:8788` 监听，在本地执行：
  ```sh
  ssh -N -L 8788:127.0.0.1:8788 user@server
  ```
  浏览器打开 `http://127.0.0.1:8788/` 即可。
- **反向代理要求**：
  - 管理 Cookie 只有在请求本身使用 TLS，或 TLS 在可信反向代理处终止且该代理位于 `RACCOON_TRUSTED_PROXIES`、并发送 `X-Forwarded-Proto: https` 时才会带 `Secure` 属性；`RACCOON_PUBLIC_ORIGIN` 不会强制该属性。
  - 关闭响应缓冲（网关 SSE 已发送 `X-Accel-Buffering: no` 头，Nginx 侧仍建议确认 `proxy_buffering off`），读取超时调大到大于流式空闲上限（如 `600s`），并为 `/admin/*` 管理路径配置额外访问控制。
  - **务必在反向代理访问日志中关闭或脱敏 `/auth/callback` 的查询参数**（其中含一次性 OAuth `code` 与 `state`）。

**管理鉴权与防爆破**

- 管理端支持两种凭证：管理口令作为 `Authorization: Bearer`（客户端 API Key 与管理口令不能相同），或面板登录后的 `raccoon_admin` Cookie（`HttpOnly`、`SameSite=Strict`、`Path=/admin`，持久有效期 30 天）。Cookie 剩余有效期少于 15 天时会滑动续期为 30 天，并持久化到 `admin-sessions.json`；密码轮换、退出登录或过期会使会话失效，内存中最多保留 64 个会话。
- Cookie 请求必须满足 CSRF 防护：登录接口要求 `Content-Type: application/json`；除 `GET` 外的所有 Cookie 认证请求必须带请求头 `X-Raccoon-Admin: 1`。跨源预检不会放行 `/admin/*`（`/v1/*` 开放 CORS，但要求 Bearer Key）。
- **失败限流**：管理登录接口和直接 Bearer 口令认证**共享**按 IP 统计的失败窗口——滚动 60 秒内失败 `8` 次后返回 `429 admin_rate_limit` 及 `Retry-After`（未携带任何口令的首次访问不计入猜测次数）。成功认证后清空该 IP 计数。
- **可信反向代理 `RACCOON_TRUSTED_PROXIES`**：默认按直连来源 IP（`RemoteAddr`）限流。放在反向代理后时，必须配置真实代理网段（逗号分隔 CIDR，例如 `127.0.0.1/32,::1/128`）。仅当直连对端属于可信网段时，网关才会信任 `X-Forwarded-Proto: https` 来设置 Cookie 的 `Secure`，并从 `X-Forwarded-For` **从右向左**提取第一个非可信地址作为客户端 IP，避免伪造请求头绕过限流或误封代理地址。

---

## 配置参数参考

### 环境变量

多数整数型环境变量仅在大于 `0` 时生效（`RACCOON_CHAT_DEADLINE_SECONDS` 允许 `0` 表示关闭对话总预算）。已保存进 `settings.json` 的显式配置优先级高于同名初始环境变量。

| 参数 | 默认值 | 说明 |
|---|---:|---|
| `RACCOON_HOST` / `RACCOON_PORT` | `127.0.0.1` / `8788` | 监听地址；Docker 镜像内默认设为 `0.0.0.0` |
| `RACCOON_DATA_DIR` | `./data` | 数据目录（`--local` 模式下强制为 `%LOCALAPPDATA%\raccoon2api-go`） |
| `RACCOON_API_KEY` / `RACCOON_ADMIN_PASSWORD` | 空 | API 密钥与管理口令，两者均必填且必须不同（`--local` 模式由本地密钥文件提供） |
| `RACCOON_MAX_HANDLERS` | `96` | 全部 HTTP 请求的最大并发处理数，超出立即返回 `503 busy` |
| `RACCOON_MAX_CONCURRENT_CHAT` | `32` | 配置文件缺少 `global_max_concurrent` 时的初始全局推理并发 |
| `RACCOON_MAX_PAYLOAD_BYTES` | `16777216`（16 MiB） | 普通 JSON 请求体上限（字节数） |
| `RACCOON_MAX_IMAGE_PAYLOAD_BYTES` | `25165824`（24 MiB） | 图像请求体上限（字节数） |
| `RACCOON_MAX_TOTAL_INPUT_IMAGE_BYTES` | `12582912`（12 MiB） | 改图输入图片解码后合计字节上限 |
| `RACCOON_UPSTREAM_POOL` | `1` | 设为 `"0"` 时禁用上游连接复用（`DisableKeepAlives`） |
| `RACCOON_UPSTREAM_POOL_MAX_IDLE` | `4` | 每个出口主机最大空闲连接数 |
| `RACCOON_UPSTREAM_POOL_IDLE_SECONDS` | `60` | 空闲连接回收秒数 |
| `RACCOON_CHAT_DEADLINE_SECONDS` | 不覆盖（配置默认 `360`） | 启动时强制覆盖对话总预算秒数，`0` 表示关闭总预算 |
| `RACCOON_KEEPALIVE_INTERVAL` | `1800` | 后台续期检查间隔（秒），实际还会与 `min(skew,300)` 取小 |
| `RACCOON_CREDITS_INTERVAL` | `3600` | 自动积分刷新间隔（秒），仅 `credits_auto_claim` 开启时生效 |
| `RACCOON_CHECKIN_INTERVAL` | `60` | 自动签到候选扫描间隔（秒，最小 15），仅在 `checkin_auto` 开启且达到每日开始时间后扫描 |
| `RACCOON_CHECKIN_RETRY_MINUTES` | `30` | 单个账号自动签到未到账/失败后的最小重试间隔（分钟） |
| `RACCOON_CHECKIN_MAX_ATTEMPTS` | `5` | 单个账号当日自动签到最大尝试次数（含首次，`1–20`） |
| `RACCOON_TRUSTED_PROXIES` | 空 | 可信反向代理 CIDR（逗号分隔），决定 `X-Forwarded-For` 与 `X-Forwarded-Proto` 是否被信任 |
| `RACCOON_CHROMIUM_PATH` | 自动探测 | 自动补号使用的 Chrome / Chromium / Edge 可执行文件路径 |
| `RACCOON_LOCAL_ORIGIN` | `http://127.0.0.1:<回调端口>` | 补号浏览器访问本机验证页的 origin（一般无需修改） |
| `FEIHU_API_USER` / `FEIHU_API_PASS` | 空 | 飞狐平台 API 账号/密码（覆盖面板值） |
| `FEIHU_SMS_PROJECT_ID` | `11825` | 飞狐项目 ID（覆盖面板值） |
| `FEIHU_SMS_BASE` | 内置 7 个域名 | 飞狐接口地址列表（逗号分隔，覆盖面板值且不写回文件） |
| `RACCOON_VNC` / `RACCOON_VNC_PASSWORD` | 空 | 仅浏览器版 Docker 入口脚本使用：设为 `"1"` 并配置密码后启动 x11vnc |

### 命令行参数

`--local`、`--host`、`--port`、`--data-dir`、`--api-key`、`--admin-password`（命令行直接传密钥可能留在 shell 历史中，生产环境优先用环境变量）。

### `raccoon` 常用配置项

可在「设置」页修改或通过 `POST /admin/settings` 以 `{"raccoon":{...}}` 局部更新（只更新提交的字段）。示例见 `configs/settings.example.json`。管理接口会拒绝未知设置项和不匹配的字段类型。旧文件中的未知设置项在启动时记录迁移警告，请在保存前核对。账号文件中的扩展字段会在本地写回时保留，不会自动导出到管理面板。

| 字段 | 默认 | 说明 |
|---|---:|---|
| `enabled` / `outbound_stopped` | `true` / `false` | 网关启用开关 / 停止全部出站开关 |
| `global_max_concurrent` / `max_concurrent` | `32` / `2` | 全局 / 单账号默认推理并发 |
| `control_reserve` | `4`（新装） | 控制类请求额外全局并发名额（单账号最多借 1 个），旧配置未写默认 `0` |
| `busy_wait_seconds` | `10` | 单账号满载或前台控制名额满时的最长等待秒数 |
| `global_hourly_limit` | `0` | 全局滚动 60 分钟出站请求上限（0 不限），所有出站 HTTP 计次并持久化 |
| `models_ttl_seconds` | `600` | 账号模型目录缓存有效期（秒） |
| `include_upstream_hidden` | `true` | `/v1/models` 是否列出上游标记为隐藏的模型 |
| `images_enabled` | `true` | 是否开放图像生成/编辑端点与图像别名 |
| `model_aliases` | `{}` | 模型别名映射，支持 `前缀*` 通配 |
| `model_limits` | `{}` | 每模型 `rpm`、`max_concurrent` 和 `cooldown_seconds`，均为非负整数。提交完整映射替换，`null` 或 `{}` 清空 |
| `model_denied_cooldown_seconds` | `1800` | `200114` 模型服务拒绝冷却秒数，范围 `0–86400`；`0` 恢复人工审核 |
| `json_stream_fallback` | `false` | 将完整 OpenAI JSON 响应转成 SSE |
| `chat_failover` | `false` | 允许对话在未发出的拨号失败、指定积分拒绝（402 + `1000007`/`14018`）或上游 HTTP 429 限流时换号重试 |
| `chat_failover_5xx` | `false` | 「对话故障切换」子开关。需主开关开启且 `chat_failover_retries > 0`，允许普通上游 HTTP 5xx 换号，可能导致重复生成或扣费 |
| `chat_failover_retries` | `1` | 一般错误额外换号 `0–10` 次，首次尝试不计。`0` 关闭所有换号 |
| `chat_failover_429_retries` | `2` | 连续 HTTP 429 额外换号 `0–10` 次。通过设置接口只提交 `chat_failover_retries` 时同步更新此值 |
| `checkin_daily_time` | 空 | 北京时间 `HH:MM`，留空默认 `08:00` |
| `checkin_history_days` | `14` | 签到历史保留天数 `1–90`，`0` 使用默认值 |
| `activity_uid` | 空 | 兼容旧版的单个社区活动账号 |
| `activity_uids` | `[]` | 与 `activity_uid` 合并去重；两者均为空时关闭活动核对 |
| `activity_auto_draw` | `false` | 签到确认后使用已有抽奖机会，默认每账号每天至多一次 |
| `activity_auto_draw_all` | `false` | 仅开启自动抽奖时生效，每账号每天至多 10 次 |
| `chat_extra_fields` | `[]` | OpenAI 白名单之外额外放行的请求字段名 |
| `timeout_seconds` | `30` | 普通上游控制请求（目录、积分、续期）超时秒数；同时作为拨号超时 |
| `chat_deadline_seconds` | `360` | 非流式与流式对话的总预算（排队、刷新、流读取合计），`0` 关闭 |
| `body_timeout_seconds` / `stream_timeout_seconds` | `300` / `600` | 上游响应体读取超时；`body_timeout_seconds` 非 0 时优先，作为流式空闲超时 |
| `image_timeout_seconds` | `300` | 图像上游请求超时（秒） |
| `stream_heartbeat_seconds` | `15` | SSE 客户端心跳间隔秒数，`0` 关闭 |
| `refresh_skew_seconds` | `300` | 令牌提前续期窗口（秒），实际有效窗口限制在 `300` 内 |
| `auto_recovery_enabled` | `true` | 开启异常自动恢复 |
| `recovery_interval_seconds` | `300` | 异常扫描间隔（30–86400 秒，0 使用默认值） |
| `credit_probe_interval_seconds` | `1800` | 积分探测初始退避间隔（60–86400 秒，0 使用默认值） |
| `recovery_max_auth_attempts` | `3` | 临时登录异常最多尝试续期次数（1–10，0 使用默认值） |
| `auth_cooldown_seconds` / `auth_cooldown_max_seconds` | `60` / `1800` | 续期探测失败的初始退避和最大退避秒数，逐次翻倍 |
| `image_cost_points` | `0` | 单张图片预估积分成本，`0` 时在成功后按余额差自动估算 |
| `hourly_limit` | `0` | 单账号滚动小时推理预算（`0` 关闭） |
| `callback_base` | 空 | OAuth 回调基础地址（默认 `http://127.0.0.1:<端口>`） |
| `alert_webhook_url` / `alert_webhook_kind` | 空 / `json` | 告警地址与格式（`json`、`feishu`、`wecom`） |

部分旧版字段（如 `image_timeout_retries`、`image_limiter_retries`、`restrict_ttl_seconds` 等）仅为兼容读取旧配置保留，不再触发图像自动重发或风控自动解封。

---

## 管理 API 速查

管理请求认证方式：`Authorization: Bearer <管理口令>`，或登录后的 Cookie + `X-Raccoon-Admin: 1`（非 GET 请求）。除特别说明外，写接口均为 `POST`，请求体为 JSON。

- **无需管理认证**：`GET /health`、`GET /`（面板）、`GET /captcha.html`（沙箱隔离的验证码页）、`GET /auth/callback`（OAuth 回跳）；`POST /admin/login`、`POST /admin/logout`。
- **状态与查询（GET）**：
  - `/admin/state`（总状态与脱敏配置；`/admin/accounts`、`/admin/proxies`、`/admin/settings` 当前同样返回完整状态对象）
  - `/admin/jobs`、`/admin/checkin/history`、`/admin/activity`、`/admin/models`、`/admin/usage?limit=200`（上限 `2000`）、`/admin/audit?limit=200`、`/admin/risks?limit=200`（上限均为 `2000`）、`/admin/feihu`
- **设置与通用操作（POST `/admin/...`）**：
  - `settings`（支持局部更新 `raccoon` 和 `proxy_slots`；`proxy_slots` 省略时保留原代理池）
  - `jobs/start`、`jobs/cancel`、`activity/check`、`activity/resolve`
  - `proxies/test`、`models/refresh`、`keepalive`、`test`、`credits/refresh`
  - `feihu/settings`、`feihu/test`、`feihu/start`、`feihu/stop`
- **账号相关（POST `/admin/accounts/...`）**：
  - 导入导出与限制：`import`、`export`、`limits`、`max-concurrent`、`recover`（仅支持单 `uid` + `confirm:true`）
  - 交互登录：`qr/start`、`qr/poll`、`sms/send`、`sms/login`、`oauth/start`、`oauth/poll`、`oauth/callback`、`oauth/cancel`
  - 运维与批量操作：`enable`、`disable`、`set-all`（需 `enabled: true/false`）、`delete`、`test`、`credits`、`checkin`、`probe-recover`、`tasks`
  - 属性修改：`note`、`group`、`weight`、`disabled-models`、`reserve-credits`、`clear-cooldown`、`proxy`、`user-agent`
  - `clear-model-cooldown`：传 `{"uid":"one","model":"sn-ok"}`，`model` 为空字符串时清除此账号的全部模型冷却。不改变人工审核、账号限流或近 10 分钟的 `recent_429` 计数。`/admin/state` 的 `model_cooldowns` 只返回尚未到期的模型及 Unix 秒时间戳。
  - 批量操作可传 `uids` 数组（`set-all` 支持空选择表示全部），逐项执行；若遇 429、人工保护码或停止出站，会提前中断并保留 HTTP 错误状态。`results` 中列出已完成和失败的项，未执行的项标记为 `skipped:true`。

账号字段校验注意：`weight` 须为 `1–100` 整数；`reserve_credits` 须为非负数；`disabled_models` 须为字符串数组且元素不能为空（传 `[]` 清空，不支持 `null`）。

---

## 开发与构建

要求 **Go 1.23+**（Docker 构建镜像使用 `golang:1.25`）。项目目录结构：

```text
.
├── cmd/raccoon2api-go/    # 程序入口（main）
├── internal/gateway/      # 网关核心：HTTP、调度、限流持久化（budget.go）、代理事务（bindings.go）、登录、补号与测试
├── web/                   # 管理面板静态资源（panel.html、accounts.js、qr.js、captcha.html）与 go:embed
├── configs/               # 配置模板 settings.example.json
├── licenses/              # 第三方参考代码许可证
├── deploy/                # systemd 单元、.env 生成脚本与浏览器容器入口脚本
└── scripts/pack/          # 跨平台发布打包工具（Go 编写）
```

常用命令：

- `make test`：运行 `go vet ./...` 和全部本地模拟上游测试（默认超时 `60s`，无需真实上游账号）。
- `make linux` / `make windows`：交叉编译 `CGO_ENABLED=0` 静态二进制到 `dist/`。
- `make package`（或 `go run ./scripts/pack`）：交叉编译 `linux/amd64`、`linux/arm64`、`windows/amd64` 三个目标，生成 `.tar.gz` / `.zip`、源码包 `raccoon2api-go-source.tar.gz` 和 `SHA256SUMS`。打包脚本会自动把 `.sh` 脚本换行归一化为 LF，仓库 `.gitattributes` 同样约束 `*.sh text eol=lf`，避免 Windows 检出导致 Linux 容器/脚本无法执行。

测试与联调环境变量：`WB_RACCOON_ORIGIN`、`WB_RACCOON_LLM_BASE`、`WB_RACCOON_AUTH_BASE`、`WB_RACCOON_POINTS_BASE`、`WB_RACCOON_POINTS_V2_BASE` 可将上游指向可信测试服务。**勿将真实令牌发送到不可信的覆盖地址**（这些地址同样不能带 userinfo）。

### GitHub Releases 自动发布

[Release 工作流](https://github.com/cjw414522569/raccoon2api-go/actions/workflows/release.yml) 的触发行为如下。`publish` 只有在同一次运行的 Docker 全矩阵成功后才会更新 Release；Docker 失败时不会留下声称镜像可用的发布说明。

| 触发方式 | GitHub Release | Docker 镜像 |
|---|---|---|
| Actions **Run workflow**（`workflow_dispatch`） | 只构建并上传 `release-packages` 工件，保留 7 天；不创建或更新 Release | 不运行 Docker 发布 |
| 推送到 `main` | 创建或更新 `latest` 预发布 Release，说明对应提交和滚动镜像 | GHCR 更新滚动标签 `latest` / `slim`、`main` / `main-slim` 及 `sha-*`；配置 Docker Hub 凭据时同步镜像 |
| 推送精确的 `vX.Y.Z` 标签 | 创建正式 Release；已存在的同名 Release 会用 `--clobber` 更新已验证的压缩包 | 只更新版本标签 `vX.Y.Z` / `vX.Y.Z-slim` 及 `sha-*`，不会更新 `latest` / `slim`；配置 Docker Hub 凭据时同步镜像 |

确认待发布提交后创建并推送一个新标签。例如，发布下一修订版时可执行以下命令。

```sh
git tag -a v1.2.1 -m "Raccoon2API-Go v1.2.1"
git push origin refs/tags/v1.2.1
```

工作流会运行 `go vet`、竞态测试和 `go run ./scripts/pack`，核对压缩包中的程序与编译结果，再将 Windows x64、Linux x64、Linux ARM64 三个压缩包及其 `SHA256SUMS` 发布至 [Releases](https://github.com/cjw414522569/raccoon2api-go/releases)。正式版发布说明由 GitHub 自动生成并补充对应的 Docker 镜像信息。只有发布任务使用内置令牌的仓库写权限，无需配置个人访问令牌。

### 参考来源与行为边界
- 登录流程和备份结构参考[ `codearts2api` ](https://github.com/zhuweiyou/codearts2api)


## 特别感谢

<img src="https://cdn3.ldstatic.com/original/3X/9/7/97ed5d6d97f4c7f3dc0670d097bf457527c375f5.png" alt="linuxDoLogo" width="150" />

感谢 [Linux DO 社区](https://linux.do/)提供交流和支持。
