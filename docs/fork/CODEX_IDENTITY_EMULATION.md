# Codex 出站身份仿真（fork 专有）

本文档是 fork `lp380490944/sub2api` 中 **Codex（ChatGPT OAuth）出站身份仿真** 的唯一权威说明：设计宗旨、每一层的出站形态、开关、运维操作与验收方法。上游（Wei-Shaw/sub2api）没有这些能力；同步上游后如有冲突，以本文档的宗旨为准。

参照物有两个，优先级如下：
1. **真实客户端抓包表**（Codex Desktop → 中继 → 网关的二次抓包，2026-09 由运维提供）——决定"形态"
2. **CLIProxyAPI**（`router-for-me/CLIProxyAPI`，`internal/runtime/executor/codex_executor_request.go` 与 `helps/utls_client.go`）——决定"逻辑"

原则：形态以抓包表为准，逻辑以 CPA 为准，不自行发挥；CPA 没做的（rustls ClientHello、HTTP/2 SETTINGS、头顺序、Accept-Encoding）本 fork 也不做。

---

## 0. 为什么需要

生产链路是 **Codex 客户端 → NewAPI 中继 → sub2api → chatgpt.com/backend-api/codex**。中继剥掉全部客户端身份头（sub2api 看到的 UA 是 `Go-http-client/1.1`），只有请求体完整。上游对客户端身份做分桶降载（`server_is_overloaded` / 503）：出站身份越不像真实客户端，越先被甩。

上游 sub2api 的 off 模式出站是：自称 `codex-tui/<ver>`，却**零个**真实 TUI 必发的会话头；反而发两个真实客户端从不发的下划线头（`session_id` / `conversation_id`，16 位 hex）；体内 `prompt_cache_key` 被账号命名空间改成 v4 形状，`session_id ≠ thread_id`，`root_turn_id` / `context_window_id` 原样透传别人的值；TLS/HTTP2 是 Go 默认指纹。2026-09-08 账号 CRM-PRO-20 全天 548 请求 333 次 503 事件。

仿真分三层，每层独立开关、独立灰度：

| 层 | 内容 | 开关 | 状态 |
|---|---|---|---|
| 1 会话身份 | `codex_fingerprint_mode = thread` | 账号 `extra.codex_fingerprint_mode` | 已上线（v0.2.1-ws2） |
| 2 客户端身份 | originator / User-Agent / version 的 OS 形态 | 账号 `credentials.user_agent` | 上游已有机制，本 fork 只定义用法 |
| 3 传输层 | Chrome ClientHello + HTTP/2 + 每请求一连接（CPA 同款） | 账号 `extra.codex_transport = chrome-h2` | 已上线（v0.2.1-ws3） |

---

## 1. 第一层：会话身份（`codex_fingerprint_mode = "thread"`）

代码：`backend/internal/service/openai_codex_fingerprint_thread.go`（派生、原值捕获、存储、去混淆）、`openai_codex_fingerprint.go`（thread 分支）、`repository/gateway_cache.go`（`Get/SetCodexThreadID`）。

### 1.1 出站形态（验收标准）

| 项 | 真实 Codex | thread 模式出站 |
|---|---|---|
| `session-id` / `thread-id` / `x-client-request-id` 头 | 三者相等，v7 | 相等 = 派生 thread |
| `x-codex-parent-thread-id` 头 | 有父线程时发 | 客户端原值存在才发（同规则派生） |
| `session_id` / `conversation_id` 头 | 从不发 | **删除** |
| `x-codex-installation-id` 头 | 每设备 v4 | 账号级 v4（同 device 模式） |
| `x-codex-window-id` 头 | `<thread>:<n>` | `<派生 thread>:<n>`，n 沿用客户端原后缀，无则 `0`（CPA） |
| `x-codex-turn-metadata` 头 | JSON | `{session_id, thread_id, turn_id, root_turn_id, installation_id, window_id, window_number, context_window_id}`，客户端原有其它键保留并同步改写；不注入 `turn_started_at_unix_ms`；总是发送 |
| 体 `prompt_cache_key` | = session | = 派生 thread（缺失则注入） |
| 体 `client_metadata.*` | 与头一致 | session/thread/turn/root_turn/installation/window/turn-metadata 与头逐字段镜像 |
| UUID 版本 | 会话类 v7（48 bit 毫秒时间戳），installation v4 | 同左；原值是 v7 时**沿用原时间戳** |
| 响应体 | 客户端看到自己的 id | 派生值 → 原值 逐对替换（CPA `applyCodexIdentityExposeResponsePayload` 对等） |
| originator / UA / version | 客户端自报 | 不动（见第二层） |

### 1.2 派生规则

- `deriveCodexThreadUUIDv7(seed, kind, original, unixMs)`：前 48 bit = 时间戳；余下由 `HMAC-SHA256(账号 seed, "sub2api:codex-thread-id:v1:" + kind + ":" + 原值)` 填充；版本位 7、变体位 RFC4122。同账号同原值恒等，不同账号必不同（对应 CPA `codexIdentityConfuseUUID`，CPA 输出 v5，这里按抓包表保 v7）。
- 会话输入优先级：`prompt_cache_key` → `client_metadata.thread_id` → 内容种子（与粘性路由同源）。
- 原值是 v7 → 纯函数派生（无状态）；非 v7 → `进程 L1 → Redis (codex_thread_id:<acct>:<hash>, SetNX, 7d) → 首见用 now 派生并落库`；Redis 不可用 → 纪元 2026-01-01 + HMAC 偏移的确定性时间戳（**从不**用 `now()` 生成需要稳定的 id）。
- turn：原值 v7 → 派生保时间戳（重试同 turn 不变）；无 → 每次 `Forward` 一个新 v7。`root_turn_id == turn_id`。
- 原值必须在账号命名空间改写（`applyCodexAccountIdentityClientMetadata*`）**之前**捕获。
- 一份 `codexFingerprintIDs` 走完体、头、响应还原；failover 换账号必重派生（`stageCodexFingerprintIDs` 的 accountID 守卫）。

### 1.3 覆盖路径

`/v1/responses`（非透传 + 透传）、`/v1/chat/completions` 桥、WS v2 头/体（复用 staged IDs）。不覆盖 messages 桥（它自行删/补身份）、compact。

---

## 2. 第二层：客户端身份（originator / User-Agent / version）

上游机制：账号 `credentials.user_agent` → `codexIdentityOverrideUA` → `resolveCodexOutboundIdentity`（`openai_codex_identity.go`）只取"客户端名 / OS / 终端"段，**版本段用同步版本重建**（`openai_codex_client_version_synced`，GitHub releases 每 6h 同步）。

本 fork 约定：四个共享账号不要用同一形态。模板（`0.0.0` 会被替换成同步版本，两处都替换）：

| 形态 | `credentials.user_agent` |
|---|---|
| Ubuntu TUI（默认，不填） | `codex-tui/<ver> (Ubuntu 22.4.0; x86_64) xterm-256color` |
| Mac iTerm（CPA 同款） | `codex-tui/0.0.0 (Mac OS 26.5.1; arm64) iTerm.app/3.6.11 (codex-tui; 0.0.0)` |

```sql
UPDATE accounts SET credentials = jsonb_set(credentials, '{user_agent}',
  '"codex-tui/0.0.0 (Mac OS 26.5.1; arm64) iTerm.app/3.6.11 (codex-tui; 0.0.0)"'), updated_at = now()
WHERE id = <acct>;
-- 回滚：UPDATE accounts SET credentials = credentials - 'user_agent' WHERE id = <acct>;
```

### 2.1 逐账号灰度：`extra.codex_identity`（v0.2.21 同步引入）

上游 `c591412c4`（v0.2.19 起）把网关默认身份从 `codex-tui` 改成 `codex_cli_rs`，并在 `resolveCodexOutboundIdentity` 里把一切 `codex-tui` 身份（含账号级 UA）强制归一为 CLI（理由：上游 #5198 记录 `codex-tui` 会收到 `server_is_overloaded`）。这会让所有订阅账号的 originator / UA 首段同时变化，因此 fork 加了账号级开关（`openai_codex_identity_legacy.go`）：

| `extra.codex_identity` | 出站身份 |
|---|---|
| `"tui"` | 保持合并前行为：不归一；未配 UA 时默认身份为 `codex-tui/<ver> (Ubuntu 22.4.0; x86_64) xterm-256color`；账号 UA 按原样配对 |
| 缺省 / 其它值 | 跟随上游：`codex_cli_rs`，TUI UA 被归一为 CLI |

覆盖路径：HTTP 转发、透传、WS、Messages 桥接、alpha search、用量查询、模型列表、插件身份、Live。已用同一组输入对比 v0.2.16-ws2 与本版（带标记）的 originator / UA / version，逐字节一致。

```sql
-- 发布前给现有订阅账号打标记（旧版本二进制忽略该字段，可提前写入）
UPDATE accounts SET extra = jsonb_set(COALESCE(extra,'{}'::jsonb), '{codex_identity}', '"tui"'), updated_at = now() WHERE id IN (<accts>);
-- 灰度某个账号到 CLI 身份：UPDATE accounts SET extra = extra - 'codex_identity', updated_at = now() WHERE id = <acct>;
-- 两种操作之后都要写 scheduler_outbox 的 account_changed 事件刷新调度快照
```

---

## 3. 第三层：传输层（`codex_transport = "chrome-h2"`）

CPA 对 chatgpt.com 的做法（`helps/utls_client.go` `utlsRoundTripper`）：

1. `utls.UClient(conn, &Config{ServerName: host}, utls.HelloChrome_Auto)`——Chrome ClientHello（不是 rustls）；
2. 握手后 `http2.Transport{}.NewClientConn(tlsConn)`，在 uTLS 连接上跑 HTTP/2（x/net/http2 默认 SETTINGS）；
3. 每请求一条新连接，响应体 `Close` 时关连接；
4. 代理 direct / socks5 / http；
5. 不设 Accept-Encoding（http2 自动 gzip）；不处理头顺序。

本 fork 实现（`backend/internal/pkg/tlsfingerprint/chrome_h2.go` + `repository/http_upstream.go` `DoWithTLS` 分支 + `openai_plugin_transport.go` `doOpenAIUpstream`）与 CPA 逐条相同，唯一有意的偏离：

- **建连阶段**（拨号 / 握手 / ALPN 非 h2 / h2 初始化）失败 → `slog.Warn("codex_chrome_h2_fallback")` 并回退现有 `Do`；请求发出后的错误不回退（不重复发非幂等请求）。理由：纽约代理线路质量不可控，不能因传输层试验损失请求。

不改：请求头/体、thread 身份、插件优先级（插件命中时不进传输层）、WS 路径（生产 ws=false）、https 代理（回退现有路径）。

开关：
```sql
UPDATE accounts SET extra = jsonb_set(coalesce(extra,'{}'::jsonb), '{codex_transport}', '"chrome-h2"', true), updated_at = now() WHERE id = <acct>;
-- 回滚：UPDATE accounts SET extra = extra - 'codex_transport' WHERE id = <acct>;
```

已知取舍：HTTP/2 SETTINGS / 伪头顺序仍是 Go 默认（CPA 同）；每请求一次握手经纽约 socks5 约 +150–250ms。

实测证据（2026-09-10，对 `https://tls.peet.ws/api/all`，同一出口）：

| 传输 | JA3 | JA4 | akamai HTTP/2 |
|---|---|---|---|
| Go 默认（现状） | `03117a8ed39ef02427ebbc39f121275c` | `t13d1312h2_f57a46bbacb6_f50d94e863eb` | `b4e6bd27e907d4aa4316619ce615fda4` |
| chrome-h2 | `43d6a32bc32bd4b3c670ff19cc6b151a` | `t13d1516h2_8daaf6152771_d8a2da3f94cd` | `b4e6bd27e907d4aa4316619ce615fda4` |

TLS 指纹变为 Chrome 形态（15 套件 / 16 扩展 / GREASE）；HTTP/2 指纹与 Go 默认相同——这正是 CPA 的边界。

后台：账号编辑弹窗（OpenAI OAuth）「Codex 传输层指纹」下拉；批量编辑 / 新建弹窗未加，用 SQL 或编辑弹窗。

---

## 4. 运维手册

### 4.1 灰度顺序与判定
一次只动一个变量：先账号 11（CRM-PRO-20，历史 503 最重），看美国上午高峰（北京 14–16 点）的 `upstream_status: 503` 比率与首字 p50/p90，再依次 7 → 10 → 2。

### 4.2 开启 thread 模式（seed 已存在则不覆盖）
```sql
UPDATE accounts SET extra = jsonb_set(
  CASE WHEN extra ? 'codex_fingerprint_seed' THEN extra
       ELSE jsonb_set(coalesce(extra,'{}'::jsonb), '{codex_fingerprint_seed}', to_jsonb(gen_random_uuid()::text), true) END,
  '{codex_fingerprint_mode}', '"thread"', true), updated_at = now()
WHERE id = <acct>;
-- 回滚：jsonb_set(extra, '{codex_fingerprint_mode}', '"off"')
```
没有 seed 时模式静默不生效（与 device/session/full 一致）。

### 4.3 观测
- `SUB2API_DEBUG_CODEX_IDENTITY=1`（需重启）：每个出站请求打一行 `[CodexIdentityDebug] where=http|http_passthrough|ws account=… mode=… session-id=… thread-id=… x-client-request-id=… x-codex-window-id=… x-codex-turn-metadata=… session_id="" conversation_id="" body.prompt_cache_key=… body.client_metadata=…`。取头用 `getHeaderRaw`（`Header.Get` 会漏印 wire 大小写的头）。
- 503 事件：`docker compose logs sub2api | grep -E '"upstream_status": 503|currently overloaded'`，按 `account_id` / `model` / 小时聚合。
- 用量：`usage_logs` 中 `output_tokens=0 AND input_tokens=0` 的行 = 流中途失败。

### 4.4 改生产前
先 `SELECT` 读出当前值并落备份文件（`/root/acct<id>-<field>-<ts>.bak.txt`），再改；不要凭前一天的记忆判断当前值（2026-09-10 曾因此把并发 4 误当 15）。

---

## 5. 验收方法

- 单测：`go test ./internal/service/ -run 'Thread|CodexThread'`；端到端 `TestThreadModeE2E_*` 跑完整 `Forward()` 断言 §1.1 全部不变量；**变异检查**：删掉 thread 头分支或删掉"去下划线头"，e2e 必须转红。
- staging：prod dump 副本 + 真实账号（走同一代理）+ `SUB2API_DEBUG_CODEX_IDENTITY=1`，Desktop 形态体（完整 `client_metadata`）与 CLI 形态体（仅 `prompt_cache_key`）各两轮，逐项核对 §1.1；上游 200；探测后核对账号凭据 `expires_at` / token 前缀未变（防 refresh token 轮换）。
- 传输层：本地 h2 TLS 测试服务端抓 `ClientHelloInfo` 断言密码套件 / ALPN 与 `HelloChrome_Auto` 一致；手工对 `https://tls.peet.ws/api/all` 取 JA3 / JA4 / akamai h2 指纹作上线记录。

---

## 6. 变更记录

| 日期 | 版本 | 内容 |
|---|---|---|
| 2026-09-09 | v0.2.1-ws2 | 第一层 thread 模式上线；账号 11 开启 |
| 2026-09-10 | — | 账号 11 设 Mac UA（第二层） |
| 2026-09-10 | v0.2.1-ws3 | 第三层 chrome-h2 传输上线（02:23）；账号 11 开启，走 socks5 → HTTP/2.0 200 |
| 2026-09-11 | — | 抓包基线（`资料/`，本地不入库）：真实 Codex CLI 0.154 为 rustls 指纹 JA4 `t13d1009h2_61a7ad8aa9b6_f9531d972513`（10 套件含 0x00ff、11 扩展每连接随机序、无 GREASE/ECH、不发 accept-encoding）；chrome-h2 是 Chrome 形态，与 `codex-tui` UA 不自洽——待做 `codex_transport="codex-cli"` rustls 画像 + turn-metadata 键序保留 |
| 2026-09-24 | v0.2.8-ws1 | 同步上游 v0.2.8（GPT-6 Sol/Luna、Claude 版本 GitHub 同步 `EffectiveCLIVersion`）；chrome-h2 路径改走上游 `doUpstreamRequest`（响应体 Close 取消请求 ctx），语义不变 |
| 2026-10-14 | v0.2.16-ws1 | 同步上游 v0.2.16（399 commits：GPT-6.1 Sol 官方描述符/定价/`none`·`minimal` 本地拒绝、Haiku 5.5、余额在途预占、API Key 创建限额、迁移 241–245 均为加列/建表）。冲突 6 处全是"两边各加一段"：wire/wire_gen 保留 fork `CLIVersionTracker` 注入、`codexOAuthTransformOptions` 同时保留 fork `StripReasoningContent` 与上游 `ResponsesLite`、GPT-6 指令 switch 保留 #7528 的 Sol/Luna 分支（上游仍未合并 #7528）。fork 三层身份代码（thread / UA / chrome-h2）无改动 |
| 2026-10-15 | v0.2.16-ws2 | fork 补丁：GPT-6.1 Sol 的 `reasoning_effort`/`reasoning.effort`/`output_config.effort` 为 `none`/`minimal`、`thinking.type=disabled`、模型后缀 `-none/-minimal` 一律改写成 `low` 再转上游（上游 v0.2.16 是本地 400 拒绝）；`openai.ClampGPT61SolReasoningEffort` + `normalizeGPT61SolCompatRequest`，五个入口与 apicompat、原生 Responses 路径同步。身份层无改动 |
| 2026-11-12 | v0.2.16-ws3 | fork 补丁：`usage_logs.reasoning_tokens`（迁移 `246_add_usage_log_reasoning_tokens.sql`，可空加列、`IF NOT EXISTS`）持久化上游返回的 reasoning token 数，用于降智检测（同一推理强度下订阅账号思考量明显偏低）；管理端用量明细 DTO 增加 `reasoning_tokens`。不改任何出站请求。回退镜像到 ws2 无需改 schema |
| 2026-11-12 | v0.2.21-ws1 | 同步上游 v0.2.21（358 commits：Claude Fable/Mythos 5.2、GPT-6.1 Terra、推理强度映射策略、WS 首字计时、Responses 会话种子稳定、迁移见 `backend/migrations`）。冲突 16 个文件。**撤销 v0.2.16-ws2 的 GPT-6.1 Sol effort 改写**，回到上游本地 400（不擅自改写出站请求）。上游默认 Codex 身份改为 `codex_cli_rs` 并强制归一 TUI：fork 新增 `extra.codex_identity="tui"` 逐账号保留旧身份（§2.1），发布前须给现有订阅账号打标记。`cli_version_tracker` 测试版本号上调以高于上游新内置版本 2.1.321 |
| 2026-11-23 | v0.2.23-ws1 | 同步上游 v0.2.23（220 commits：GPT-6.2 Sol / GPT-6.2 Astra 支持与定价、Ultrafast 服务档与分组强制开关、分组用量汇总非阻塞重建，迁移 251–252）。冲突 6 个文件；fork 的 thread 模式调用点补上上游新增的 `codexClientSessionID` 参数。Codex 默认身份与 `extra.codex_identity` 开关无变化 |
| 2026-11-25 | v0.2.23-ws2 | OpenAI OAuth 瞬时 429（如 "Codex is at capacity"）的同账号重试加次数上限 3（`openAIOAuth429MaxSameAccountRetries`，经 `SameAccountRetryMax` 生效），超限即走正常换号。上游只按 2 分钟窗口约束，单个请求会在同一账号上空等到窗口结束（线上实例：13 次重试、120 秒）。窗口、冷却、Grok 路径不变 |
| 2026-11-27 | v0.2.23-ws3 | 上下文超限（"Your input exceeds the context window of this model"）统一回 `400 invalid_request_error`，不再是 502。上游只保证网关内部不换号，回给下游的仍是 502（开了自定义错误码的账号是通用 500），前置的 New-API 会当成上游故障换渠道重放一次（线上实例：同一请求打了两个渠道、多等约 12 秒）。覆盖 `/v1/responses`（非流式 `response.failed`、上游 5xx、API Key 透传，带 `code=context_length_exceeded`）、`/v1/chat/completions` 与 `/v1/messages`（缓冲与流式）。错误透传规则仍优先；不改任何出站请求 |
| 2026-12-06 | v0.2.23-ws4 | `/v1/messages`（OpenAI 账号）把上游 `web_search_call` 转成 Claude `server_tool_use` 时，只有取得到查询词（`action.query` 或 `action.queries`）才输出；`open_page` / `find_in_page` 只有 URL，原先输出 `{"query":""}` 的搜索块，等于报告一次没发生的搜索，前置 New-API 把它转回 Responses 时报 `unsupported Responses web-search action type ""`，Codex 类客户端联网搜索整单失败。现在这类动作不输出任何块，流式下只正常关闭当前块；真正的搜索输出不变。上游 v0.2.27 仍有此问题；不改任何出站请求 |
| 2026-12-14 | v0.2.23-ws5 | 渠道级模型映射（`channels.model_mapping`）命中时，`/v1/messages` 响应里的 `model`（非流式 body 与流式 `message_start`）改回客户端请求的模型名。上游只改写请求里的模型，响应原样带出映射后的模型名，前置 New-API 会把它记成"响应模型不一致"并展示给用户。复用 composite 路由已有的改回逻辑（`compositeClientModel`），只在渠道映射命中时生效；未配置渠道映射的请求不变；不改任何出站请求 |
| 2026-12-14 | v0.2.23-ws6 | 承接 ws5：渠道映射命中时，回给客户端的报错文本里的映射后模型名也改回客户端请求的模型名，覆盖本地 Claude 5.5 参数校验的 400、上游 400 原样透传的 body、以及经 `writeGatewayErrorResponse` 写出的报错。只改写回给客户端的文本，运维日志仍记真实模型；不改任何出站请求 |
| 2026-12-19 | v0.2.23-ws7 | Claude 5.5 / 5.2 系列收到旧式思考模式时不再本地回 400（`... requires adaptive thinking ...`），改为换成最接近的可用模式再转发：`thinking.type=enabled` → `adaptive` 并删 `budget_tokens`；Sonnet 5.5 的 `disabled` → `between_tools`。线上实例：渠道把 `claude-opus-5-5` 映射到 `claude-sonnet-5-5`，客户端按旧写法带 `enabled` / `disabled`，整单 400。覆盖 `/v1/messages`、`count_tokens`，以及 Chat Completions / Responses 入口（这两个入口本就不转发客户端的 `thinking` 字段，只是不再因它拒绝）。`adaptThinkingToClaude55` 回移自上游 composite 路由修复（f42dad9b7），上游只在路由改写模型时转换，fork 扩到所有入口。**本次会改写出站请求**，但只动原本必然被本地 400 的请求，上游能接受的请求原样不变。Opus 5.5 / Fable 5.2 / Mythos 5.2 的 `disabled` 没有等价模式，仍回 400；Sonnet 5.5 不接受的 `temperature` / `top_p` / `top_k` 与 `between_tools` 下的 `xhigh` / `max` 也仍回 400。不涉及账号冷却、限流、调度逻辑 |
