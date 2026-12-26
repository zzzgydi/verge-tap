# 独立 Core MCP 按需内容读取（`tap_inspect_flow`）

本文档说明 `verge-tapd` 独立模式 `POST /mcp` 的按需内容读取开关 `--mcp-allow-content` 与 `tap_inspect_flow` 工具契约。

## 权限边界与启用方式

- 默认关闭：未传入 `--mcp-allow-content` 时，`POST /mcp` 严格保持既有只读元数据边界。旧版已持久化的 `mcp-token.json` / `tokens.json` 令牌默认无法读取路径、查询参数、请求/响应头、正文、SSE 或 WebSocket 内容。
- 显式启用：通过命令行参数开启独立 MCP 的脱敏内容读取能力：

```sh
verge-tapd --upstream direct --mcp-allow-content
```

- 无二次确认：启用 `--mcp-allow-content` 后，同一授权范围内的首次读取、连续翻页、切换其他流均直接返回脱敏内容，无需逐条确认。
- 参数不能提权：未启用 `--mcp-allow-content` 时，任何 `include_*=true` 调用都会被明确拒绝并返回 JSON-RPC 错误码 `-32003`（不泄露业务内容）；仅传 `id`（不开启任何 `include_*`）仍可返回脱敏摘要与可用内容类型。
- `tap_status` 返回新增布尔字段 `mcp_allow_content`，供客户端查询当前实例是否允许内容读取。

## `tap_inspect_flow` 入参

`id` 为必填正整数，禁止省略 `id` 批量拉取内容，未知字段会被拒绝（`-32602`）。所有 `include_*` 开关默认均为 `false`。

| 参数 | 类型 | 默认值 | 上限 / 约束 | 说明 |
| --- | --- | --- | --- | --- |
| `id` | integer | 必填 | `>= 1` | 目标流 ID |
| `include_path` | boolean | `false` | — | 返回脱敏路径（不含查询串和 fragment） |
| `include_query` | boolean | `false` | — | 返回脱敏查询参数（不含路径和 fragment） |
| `include_request_headers` | boolean | `false` | — | 返回脱敏请求头（及非空请求尾部的脱敏值） |
| `include_response_headers` | boolean | `false` | — | 返回脱敏响应头（及非空响应尾部的脱敏值） |
| `include_request_body` | boolean | `false` | — | 返回按页截取的脱敏请求正文 |
| `include_response_body` | boolean | `false` | — | 返回按页截取的脱敏响应正文 |
| `include_sse` | boolean | `false` | — | 返回脱敏 SSE 事件预览 |
| `include_ws` | boolean | `false` | — | 返回脱敏 WebSocket 帧预览 |
| `max_body_bytes` | integer | `16384` | `1..65536` | 单侧正文单页字节上限（同时约束单条 SSE/WS 载荷上限） |
| `request_body_offset` | integer | `0` | `>= 0` | 请求正文脱敏后字节续读偏移 |
| `response_body_offset` | integer | `0` | `>= 0` | 响应正文脱敏后字节续读偏移 |
| `sse_offset` | integer | `0` | `>= 0` | SSE 已捕获事件 0-based 续读索引 |
| `max_events` | integer | `20` | `1..50` | 单次最多返回 SSE 事件数 |
| `ws_after_seq` | integer | `0` | `>= 0` | 返回帧序号严格大于该值的 WebSocket 帧 |
| `max_frames` | integer | `20` | `1..50` | 单次最多返回 WebSocket 帧数 |

## 输出结构与状态语义

仅传 `id` 时，响应只包含 `flow`（`safeSummary`）、`content_allowed`、`upstream_protocol`（若有）、脱敏后的 `error`（若有）和 `available`（可用内容类型与大小/计数），不返回任何业务内容，也不读取磁盘正文文件。

只有显式设为 `true` 的 `include_*` 对应字段才会出现在响应中；请求响应正文不会捎带请求正文、路径、查询参数、头或流式记录。

每个已请求分区的 `status` 显式区分以下状态：

| 状态 | 含义 |
| --- | --- |
| 字段省略 | 未请求该分区 |
| `empty` | 确实为空（无内容或非对应协议） |
| `pending` | 流仍在活跃捕获中（`capture_active=true`），尚未写入字节/事件/帧 |
| `ok` | 当前已可读数据已读完 |
| `more` | 仍有后续数据或触发单次响应总预算，携带续读游标（`next_offset` / `next_sse_offset` / `next_ws_after_seq`） |
| `truncated` | 已到当前已捕获末尾，但采集本身或单次非分页分区发生截断（附 `reason`） |
| `unsupported` | 二进制正文或不支持的压缩编码（二进制正文仅返回类型与大小，不返回 `text`） |
| `read_error` | 正文文件缺失、解压失败或存储不可用（附不含原始凭证/路径/URL 的 `error`） |
| JSON-RPC `-32003` | 权限不足（未开启 `--mcp-allow-content` 却请求内容） |

### 有界预算与续读规则

- 单次调用总内容输出预算上限为 `64 KiB`（`65536` 字节）。
- 仅当存在后续可读数据时才返回 `next_offset`、`next_sse_offset` 或 `next_ws_after_seq`。
- 单次响应总预算耗尽时，对应分区返回 `status: "more"`、`has_more: true`、`budget_exhausted: true` 及续读游标，绝不冒充已读完。
- 历史流被清空或淘汰后返回 `-32602`（`flow not found`），不会自动切换到其他流。

## 脱敏与安全保障

- **复用既有控制面读取**：正文经 `Store.body(..., decode=true)` 自动解压（gzip/deflate/br/zstd），WebSocket 帧经 `Store.wsFrames` 按序号读取（兼容 `utf8` 与 `utf-8` 文本编码）。
- **先脱敏再分页**：对捕获并解压后的正文（上限 `4 MiB`）先完成结构化与文本级凭证脱敏，再按 `offset` 与 `max_body_bytes` 在 UTF-8 字符边界切片，避免敏感字段跨页拆分后被拼回。
- **凭证覆盖范围**：
  - 敏感请求/响应头及尾部（`Authorization`、`Proxy-Authorization`、`Cookie`、`Set-Cookie`、`X-Api-Key`、`CSRF`/`XSRF`、`Signature`、`Session`、`Token`、`Secret` 等）整体替换为 `[REDACTED]`；URL 类头（`Referer`、`Location`、`Origin` 等）脱敏 userinfo 与敏感查询参数。
  - 敏感查询参数与表单字段（含 percent-encoded 键名）、嵌套 JSON/NDJSON 敏感键（保留 LLM 数值计数如 `max_tokens`/`prompt_tokens`/`completion_tokens`/`total_tokens`）、`Bearer`/`Basic`/`Digest` 认证串、PEM 私钥块、JWT 及常见密钥前缀统一替换为 `[REDACTED]`。
  - 若采集截断导致 JSON 无法完整解析，隐藏不完整的 JSON，并在 `reason` 中说明。已截断的 SSE 和 WS 预览只返回遮盖标记。
  - 错误消息与传输层 `error` 字段会只使用固定的错误类别，不将原始头、URL、异常正文或 SSE 载荷带入错误。

## 调用示例

仅查摘要与可用内容：

```json
{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"tap_inspect_flow","arguments":{"id":42}}}
```

按页读取脱敏请求正文：

```json
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"tap_inspect_flow","arguments":{"id":42,"include_request_body":true,"max_body_bytes":2048,"request_body_offset":0}}}
```

分页读取 SSE 事件：

```json
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"tap_inspect_flow","arguments":{"id":42,"include_sse":true,"sse_offset":0,"max_events":3}}}
```
