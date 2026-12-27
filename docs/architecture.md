# 架构

客户端通过显式 HTTP 代理接入。HTTPS 先发送 CONNECT，Tap 对照域名列表决定原样建立隧道或进行 TLS 检查。后者按 CONNECT 主机名签发短期叶证书，并分别在客户端和源站两侧协商 HTTP/1.1 或 HTTP/2。WebSocket 通过 HTTP/1.1 Upgrade 原样双向转发。SSE 每次读取后立即刷新。旁路通过有界队列读取已经转发的字节，解析 SSE 事件与 WebSocket 帧并增量入库。

代理发送请求时删除逐跳头，保留重复头和尾部字段。Tap 的传输层只使用显式配置的上游或直接连接。两种本地监听默认使用 `127.0.0.1`，控制端口拒绝外部 Host 与 Origin。

Go 独占 SQLite 和正文文件。转发线程只向有界队列放入最多 32 KiB 的正文块。队列耗尽时，继续转发并标记正文截断。活动抓包槽耗尽时，状态接口递增 `dropped_flows`。WAL 元数据事务提交后才通知界面，正文按块追加到独立文件。每侧正文上限 4 MiB，默认保留最多 10,000 条与累计 256 MiB 逻辑捕获数据内的记录。SQLite `modernc.org/sqlite v1.50.0` 内置 SQLite 3.53.0，包含 3.51.3 引入的 WAL-reset 修复。每 10 秒运行一次被动 checkpoint。[SQLite 3.51.3 发布记录](https://sqlite.org/releaselog/3_51_3.html)

## 控制面

宿主启动参数、完整端点及增量载荷见 [verge-tapd 宿主与控制面契约](tapd-api.md)。

客户端使用 `X-Tap-Token` 或 `Authorization: Bearer`，将 Host 设为运行文件给出的 `api_addr`。原生客户端可以省略 Origin。提供 Origin 时必须精确匹配 `http://<api_addr>`。

| 方法和路径 | 行为 |
| --- | --- |
| `GET /api/status` | 监听地址、CA 路径、Verge 状态、抓包计数和 checkpoint 指标。 |
| `GET /api/flows` | 最新记录优先。支持 `host`、`path`、`method`、`status`、`keyword`、`limit` 与 `cursor`。 |
| `GET /api/flows/{id}` | 头字段、尾部字段、收到响应头和整体耗时、SSE 摘要。 |
| `GET /api/flows/{id}/body` | 以 `side=request` 或 `response` 指定正文。`offset`、`limit` 按字节分页，`decode=true` 支持 gzip、deflate、Brotli、Zstandard。返回 `next_offset`、`has_more` 和 `truncated`。二进制页以 Base64 返回。 |
| `GET /api/flows/{id}/curl` | 导出 shell 命令，可包含原请求凭证。请求体截断时返回 409。 |
| `POST /api/flows/clear` | 清空当时的记录和正文，丢弃已在抓取的旧请求，提交新的序号用于刷新。 |
| `GET /api/events` | 从 `after_seq` 或 `Last-Event-ID` 继续读取。可使用与列表相同的过滤条件。 |

列表返回同一个读事务中的 `flows`、`next_cursor` 和 `commit_seq`。首屏显示后，使用该序号跟进 SSE。`flow` 表示流摘要的首次提交或最终更新，`cursor` 表示过滤条件之外的提交进度。收到 `reset` 时重取首屏，适用于清空、过期或缺失超过 1,000 个提交的情况。

`POST /mcp` 提供 MCP JSON-RPC 流式 HTTP 的 JSON 响应模式。使用独立 MCP 令牌调用只读工具 `tap_status`、`tap_list_flows`、`tap_get_flow`、`tap_search_flows`、`tap_wait_events` 和 `tap_inspect_flow`。默认按白名单仅返回脱敏元数据；启动时显式传入 `--mcp-allow-content` 后，已授权客户端方可通过 `tap_inspect_flow` 按需读取有界、脱敏后的流内容（详见 [MCP 按需内容读取](mcp-inspect.md)）。原始正文、完整未脱敏凭证头与写操作留在受独立 UI 令牌保护的控制面。
