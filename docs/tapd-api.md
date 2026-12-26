# verge-tapd 宿主与控制面契约

## 启动、就绪与退出

独立启动默认监听代理 `127.0.0.1:8787` 和自动分配的回环控制端口。数据目录默认为系统用户配置目录下的 `verge-tap/`。宿主可以这样启动 Sidecar，并在进程运行期间保留 stdin 管道的写端。

~~~sh
verge-tapd --data-dir "$TAP_DIR" --proxy-addr 127.0.0.1:0 --api-addr 127.0.0.1:0 \
  --upstream auto --ready-json --exit-on-stdin-eof --parent-pid "$HOST_PID"
~~~

| 参数 | 行为 |
| --- | --- |
| `--dir PATH` / `--data-dir PATH` | 配置、CA 和抓包目录。两个参数是别名，同时传入时使用最后一个参数。 |
| `--proxy-port N` / `--api-port N` | 在 `127.0.0.1` 监听。`0` 由系统分配端口。 |
| `--proxy-addr HOST:PORT` / `--api-addr HOST:PORT` | 覆盖对应的端口参数。支持回环 IP（含 `[::1]:PORT`）及 `localhost`（映射到 `127.0.0.1`）。当前 NSH 桌面端使用 `127.0.0.1`。 |
| `--upstream auto\|direct\|URL` | 使用 Verge 自动发现、直连或配置 HTTP(S) 上游。省略时加载已保存设置。 |
| `--verge-runtime PATH` | 指定自动发现使用的 Verge 运行文件。详见 [Verge 运行状态协议](runtime.md)。 |
| `--bypass HOSTS` / `--bypass-file PATH` | CONNECT 直通域名列表。`.example.com` 匹配根域和子域，`*.example.com` 只匹配子域。命令行列表以逗号分隔，文件每行一个域名，支持 `*.example.com` 和 `#` 注释。 |
| `--lan-host IPV4` | 额外在指定本机私有 IPv4 上以同一端口监听代理。控制面仍使用回环。 |
| `--exit-on-stdin-eof` | stdin 管道关闭或读失败时请求退出。 |
| `--parent-pid PID` | 启动时要求指定进程存在且未退出，运行中每 250 ms 检查；进程退出（Unix 下直接父进程托管或 macOS/Linux 僵尸态）时请求退出。推荐与 `--exit-on-stdin-eof` 同时启用，任一触发即退出。 |
| `--ready-json` | stdout 输出一行 UTF-8 JSON，末尾为 LF。日志和运行错误使用 stderr。 |
| `--no-runtime-file` | 在锁保护下清除残留的 `runtime.json` / `tokens.json`，本次运行也不创建这两个文件。宿主直接使用就绪消息，MCP 令牌照常持久化在独立的凭证文件。 |
| `--temporary-capture` | 供宿主托管的临时捕获模式。复用 `--data-dir` 的 CA（`ca-identity.pem` / `ca-cert.pem`）与目录锁（`daemon.lock`），其余状态（SQLite、`bodies/`、`mock/`、`settings.json`、`rules.json` 及会话文件）全部写入 `--data-dir` 内新建的唯一私有临时子目录并在正常退出时删除。若进程被强制终止，下次使用该数据目录启动并获得独占锁后，会清理带有会话标记的残留目录。不读取、清空、修改或泄露 `--data-dir` 中已有历史、规则、设置、`runtime.json` 或 MCP 凭证。拒绝 `--lan-host`，禁用独立 `POST /mcp`（不可通过 `PATCH /api/settings` 重新开启，且 `POST /api/settings/mcp/rotate-token` 返回 403），保留 UI 凭证的 `POST /api/inspect` 与 `POST /api/wait`。 |
| `--mcp-allow-content` | 允许本实例的独立 MCP 令牌按需读取脱敏内容，默认关闭。 |
| `--app-managed` | 退出时删除 `tokens.json` 并保留 MCP 凭证。启用任何保活开关时自动使用此退出行为。 |
| `--version` / `--help` | 打印版本或命令行帮助并退出。 |

代理、控制面及可选 LAN 监听绑定成功，数据目录锁定且运行文件已发布后，宿主可读取以下就绪消息。

~~~json
{"type":"ready","version":"dev","pid":4200,"proxy_addr":"127.0.0.1:8787","api_addr":"127.0.0.1:49152","ca_cert_path":"/path/to/verge-tap/ca-cert.pem","ui_token":"<64 hex characters>","mcp_token":"<64 hex characters>","upstream":"http://127.0.0.1:7890"}
~~~

地址已包含实际端口。`ca_cert_path` 为本机绝对路径。`upstream` 为空字符串表示直连，显式或自动上游只公布协议与主机端口。`--temporary-capture` 模式下就绪消息包含 `"temporary_capture":true` 且 `mcp_token` 为空字符串。握手中包含凭证，请通过宿主私有管道读取。启动失败时 stdout 没有就绪消息。参数解析错误退出码为 `2`，启动或运行错误退出码为 `1`，正常退出为 `0`。SIGINT、SIGTERM 或保活触发时关闭代理连接、退出控制面并排空已排队的捕获。守护进程正常退出时删除 `runtime.json`，托管模式同时删除 `tokens.json`；`--temporary-capture` 退出时删除其私有临时子目录而不改动 `--data-dir` 中的持久文件。`daemon.lock` 路径保留，退出时释放锁。

## HTTP 控制面

请求基地址为 `http://<api_addr>`，Host 必须精确匹配 `api_addr`。可省略 Origin；提供时须精确匹配基地址。传送 `X-Tap-Token: <ui_token>` 或 `Authorization: Bearer <ui_token>`。`/mcp` 使用独立的 `mcp_token`。成功响应默认是 JSON，控制面错误为纯文本，MCP JSON-RPC 错误除外。

| 方法和路径 | 请求和成功响应 |
| --- | --- |
| `GET /api/status` | 运行时字段（见 [运行状态协议](runtime.md)），`diagnostics`、`temporary_capture`、`paused`、`running`、`capture_count`、`commit_seq`、`dropped_flows`、`storage_errors`、`checkpoint`、`cert_download_url`。 |
| `GET /api/flows` | 按流 ID 降序列出摘要。过滤参数 `host`、`path`、`method`、`status`（100–599）、`keyword` 和 `kind`（`errors`、`matched`、`sse`、`api`）。`limit` 默认 100，范围 1–250。返回 `{flows, next_cursor?, commit_seq}`，将 `next_cursor` 传给下一页的 `cursor`。 |
| `GET /api/flows/{id}` | 摘要、请求与响应头及尾部字段、上游协议、响应头耗时、错误、正文引用和 SSE 事件。见下文。 |
| `GET /api/flows/{id}/body` | `side=request\|response`，可选字节 `offset`（默认 0）、`limit`（默认 32 KiB，上限 128 KiB）、`decode=true`。返回 `data`、`encoding`（`utf-8` 或 `base64`）、`offset`、`next_offset`、`has_more`、`truncated`，部分解码时可能有 `decode_error`。 |
| `GET /api/flows/{id}/curl` | 纯文本 cURL 命令，可能含原请求凭证。 |
| `GET /api/flows/{id}/ws-frames` | 帧序号严格大于 `after_seq`（默认 0）。`limit` 默认 100，范围 1–250。返回 `{frames, next_after_seq?}`，按帧序号升序，有下一页时传回游标。持久连接上继续跟进时可使用上次读取到的帧序号。 |
| `POST /api/flows/clear` | 清空流、正文及帧，丢弃清空时已在捕获的旧流。返回 204。 |
| `POST /api/inspect` | 传单流选择参数，返回已脱敏、分页的指定内容。仅接受 UI 凭证。 |
| `POST /api/wait` | 等待摘要变化。参数与结果同 `tap_wait_events`。 |
| `GET /api/events` | 控制面 SSE，支持恢复、过滤和断点通知。见下文。 |
| `GET /api/settings` / `PATCH /api/settings` | 读或修改 `upstream_mode`（`auto` / `direct` / `explicit`）、`upstream_url`、`bypass_hosts`、`paused`、`mcp_enabled`、`storage_mb`（16–10240）、`theme`（`light` / `dark`）。响应含 `mcp_token` 和 `runtime`。临时捕获模式下所有修改仅作用于本次会话临时目录，且禁止将 `mcp_enabled` 设为 `true`（返回 400）。 |
| `POST /api/settings/mcp/rotate-token` | 轮换 MCP 令牌，返回更新后的设置。临时捕获模式下返回 403。 |
| `GET /api/settings/certificate` | 返回 `path`、`proxy_addr`、`lan_addrs`、`lan_enabled`、`lan_addr` 和 `cert_download_url`。 |
| `GET /api/settings/certificate/pem` | 下载当前 CA 的 PEM（`ca-cert.pem`）。 |
| `GET /api/rules` / `PUT /api/rules` | 读或完整替换规则集 `{groups, values, breakpoints}`。组字段为 `id`、`name`、`enabled`、`source`。断点字段为 `id`、`pattern`、`stage`（`request` / `response`）、`enabled`。 |
| `GET /api/breakpoints/pending` | 返回当前待处理断点数组。 |
| `POST /api/breakpoints/pending/{id}/resume` | 继续断点，可提交 JSON 编辑 `{method?, url?, headers?, body?, status?}`，按阶段接受字段。无编辑时传 `{}`。返回 204。 |
| `POST /api/breakpoints/pending/{id}/abort` | 终止断点，返回 204。 |
| `POST /api/compose` | JSON `{url, method?, headers?, body?}`。请求走代理规则与抓包链路，返回 `{flow_id}`。 |
| `POST /mcp` | JSON-RPC 2.0。见下文。 |

主要状态码包括 400（输入、游标或编辑无效，或临时模式尝试开启 MCP）、401（令牌错误或 MCP 已关闭）、403（Host 或 Origin 无效，或临时模式禁止的 MCP 操作）、404（路径、流、正文或断点已不存在）、405（方法不支持）、409（请求正文截断，无法完整导出 cURL）、415（MCP Content-Type 错误）、422（正文文件读取或解码失败）、500（存储或设置写入失败）、503（compose 无法开始或完成抓包）。

### 流和实时事件

流的 `id` 在首次保存后固定，`commit_seq` 随提交全局递增。摘要字段还有 `method`、`scheme`、`host`、`path`、`status`、`protocol`、`content_type`、`req_size`、`res_size`、`duration_ms`、`is_sse`、`sse_event_count`、`is_websocket`、`ws_frame_count`、`matched_rules`（可选）和 `created_at`。详情另外包含 `request_headers`、`response_headers`、`request_trailers`、`response_trailers`、`upstream_protocol`、`error`、`request_body`、`response_body` 和 `sse_events`。正文引用是 `{captured_size, truncated}`。

打开 `/api/events?after_seq=<snapshot.commit_seq>` 跟进同一列表过滤条件。查询参数可省略，以 `Last-Event-ID` 恢复。`kind=breakpoints` 订阅断点通知。事件格式为 `id: <commit_seq>`、`event: <kind>`、`data: <JSON>`，以空行结束。

| 事件 | JSON |
| --- | --- |
| `flow` | 流摘要。普通流结束时提交，SSE 和 WebSocket 在开始与结束时提交。按摘要的 `id` 插入或更新。 |
| `sse` | `{commit_seq, flow_id, count, total, truncated, events?}`。`events` 是本批保留的事件预览。 |
| `ws` | `{commit_seq, flow_id, count, total, truncated, last_frame_seq?}`。收到通知后通过帧查询读取负载预览。 |
| `cursor` | `{commit_seq}`，筛选之外的提交推进游标。 |
| `reset` | `{commit_seq}`，提示重新读取快照。清空、容量淘汰使回放出现缺口、游标超过最新提交或落后超过 1000 次提交时触发。发送后结束订阅。 |
| `breakpoints` | `{pending_count}`。此通知沿用当前 SSE ID，独立于抓包提交序号。 |

SSE 预览格式为 `{offset_ms, event, id?, data, truncated}`。默认事件名为 `message`，事件 ID 继承最近的有效 `id`，多行 `data` 用换行连接。时间从抓包开始计，压缩事件使用解码时已收到的输入分块时间。最多保留前 128 个事件，每个 `data` 预览最多 1024 字节，事件名和 ID 各最多 256 字节。支持 identity、gzip、deflate、Brotli 和 Zstandard。批次每 100 ms 或 16 个事件提交。`count` 为本次增加的已解析事件数，`total` 为已解析总数，超过预览上限后继续计数。原始转发照常进行，捕获队列满或解码失败时将捕获标记为截断，计数只包含旁路实际解析到的事件。

WebSocket 帧格式如下。`seq` 是当前流内的观察序号，同方向维持线序。`size` 为未掩码的原始负载长度，`offset_ms` 从抓包开始计。

~~~json
{"seq":1,"direction":"send","opcode":"text","size":5,"offset_ms":12,"payload_preview":"hello","encoding":"utf8","truncated":false}
~~~

支持 `text`、`binary`、`continuation`、`ping`、`pong` 和 `close`。文本及文本分片若为有效 UTF-8 使用 `utf8`，其他帧使用 `base64`。每帧保留前 1024 字节，每方向最多保留 4096 帧。帧通知以 100 ms 或 64 帧为一批。异常掩码、保留位/opcode、非法帧格式、超过 16 MiB 的帧或捕获队列溢出会停止接收该连接的新捕获字节，标记 `ws_truncated`。代理保持原始字节转发。`ws://` 经过普通代理升级；`wss://` 经 CONNECT 与 TLS MITM 后使用 HTTP/1.1 Upgrade，直通域名只传输加密字节。容量淘汰和清空会同步删除 WebSocket 帧。

## 手机证书下载

先将设备的 HTTP 代理配置为 Tap 地址，再通过该代理访问 `http://tap.local/` 查看中文指引。`GET` / `HEAD` 可访问 `/ca.crt`、`/ca.pem`（PEM）和 `/ca.der`（DER）。三个路径均返回 `application/x-x509-ca-cert` 附件。证书使用当前 Tap 根。保留主机 `tap.local` 的请求由本地处理，CONNECT 和其他非下载方法返回 405，HTTPS 证书下载不可用。控制面返回的 `cert_download_url` 为 `http://tap.local/ca.crt`。

## 流诊断

`GET /api/status` 返回 `diagnostics: true` 表示支持诊断接口。列表、详情和流摘要共享 `capture_active`、`headers_ms`、`sse_truncated`、`ws_truncated`、`timing`、`stream_progress`。未知观测可缺省，0 表示同毫秒。列表、单流和事件支持 `view=metadata`。列表、事件可以用 `flow_id` 限定单流。元数据订阅按流合并为最新摘要，不返回原始路径、请求头或事件正文。持续超过 100 ms 的分块及 NDJSON 响应也可在完成前观察。

- `timing` 中 DNS、TCP、TLS、代理 CONNECT、请求与响应规则及 `rule_delay_ms` 表示阶段耗时。连接复用时不补造建连耗时。代理各阶段有 `proxy_` 前缀。用 `transport_mode`、`connection_reused`、`proxy_connect_used`、`proxy_connect_status`、`local_mock`、`response_body_preread`、`response_body_replaced` 判断实际路径。
- 以抓包开始为零点。依次关注 `conn_ready_at_ms`、`request_sent_at_ms`、`first_response_byte_at_ms`、`upstream_headers_at_ms`，以及规则处理后的 `headers_ms`。预读时 `first_body_byte_ms` 可早于 `headers_ms`。下游写入与刷新为 `first_downstream_write_at_ms` 和 `first_downstream_flush_at_ms`，无法说明应用渲染时间。结束看 `body_end_ms` 与 `end_reason`。
- `stream_progress` 记录 `last_activity_ms`、`sse_comment_count`、`first_sse_comment_ms`、`last_sse_comment_ms`、`first_sse_event_ms`。注释不计为事件，首事件可能是控制消息。判断业务输出需显式选取事件。
- `tap_wait_events` 可指定 `host`、`kind`、`flow_id` 和 `after_seq`。省略游标从当前快照开始等。指定单流可传 `until` 为 `any`、`first_body_byte`、`first_sse_event` 或 `completed`。流提前结束也返回快照。默认等 5000 ms，最多 15000 ms。每个实例最多同时等 8 个请求。`max_events` 默认 50，最多 100。
- 返回 `events`、可选 `flow_snapshot`、`next_after_seq`、`timed_out`、`reset_required`、`truncated`。超时仍可续等。达到预算后沿返回位置续读。清空、崩溃恢复、游标超前或落后超过 1000 次提交时重新取列表快照。

## MCP

`POST /mcp` 使用 `Content-Type: application/json`、独立凭证和 JSON-RPC 2.0 请求（上限 16 KiB）。支持 `initialize`、`ping`、`tools/list`、`tools/call`。支持的协议版本为 `2025-11-25`、`2025-06-18`、`2025-03-26`，其余值返回 `2025-11-25`。带 ID 的请求返回 HTTP 200 和 JSON-RPC 响应，无 ID 的通知返回 202。工具结果包含 `structuredContent` 及同内容的文本项。六个工具均只读。

| 工具 | `arguments` | 结果 |
| --- | --- | --- |
| `tap_status` | `{}` | `running`、`capture_count`、`commit_seq`、`upstream_kind`。 |
| `tap_list_flows` | `{limit?, cursor?}` | `{flows, next_cursor, commit_seq}`。 |
| `tap_get_flow` | `{id}` | 单条脱敏流及允许公开的响应媒体类型。 |
| `tap_search_flows` | `{host, limit?, cursor?}` | 按主机名包含关系搜索，结果结构与列表相同。 |
| `tap_wait_events` | `{after_seq?, flow_id?, host?, kind?, until?, timeout_ms?, max_events?}` | 最新脱敏快照及续读位置。 |
| `tap_inspect_flow` | `{id, include_*?, ...}` | [按需读取](mcp-inspect.md)。仅传 ID 返回摘要及可用内容类型。 |

分页默认 50，最多 100。`cursor` 取上页 `next_cursor`（`0` 表示无后续页）。默认只提供元数据。读取未授权内容返回 `-32003`，等待并发超限返回 `-32000`。JSON-RPC 错误码为 `-32600`（请求无效）、`-32601`（方法不存在）、`-32602`（工具、参数或流 ID 无效）、`-32603`（内部错误）。
