# Verge 运行状态协议

Tap 默认使用操作系统的用户配置目录下的 `verge-tap/`，macOS 对应 `~/Library/Application Support/verge-tap/`。启动后原子写入 `runtime.json`，收到 SIGINT 或 SIGTERM 后删除。

~~~json
{
  "pid": 4200,
  "proxy_addr": "127.0.0.1:8787",
  "api_addr": "127.0.0.1:49152",
  "ca_cert_path": "/path/to/verge-tap/ca-cert.pem",
  "upstream": "http://127.0.0.1:7890",
  "upstream_kind": "verge",
  "verge_state": "profile",
  "started_at": "2026-12-24T13:00:00Z"
}
~~~

`upstream_kind` 可为 `verge`、`direct` 或 `explicit`。`verge_state` 区分 `runtime`、`profile` 与 `unavailable`。连接令牌存放在同目录的 `tokens.json`，字段 `ui` 和 `mcp` 分别用于桌面端与只读 MCP，在 macOS 和 Linux 上文件权限为 `0600`。Windows 使用所在目录继承的访问控制权限，请使用当前账户专用目录。上游地址只公布协议和主机端口。

Tap 在启动时优先读取 Verge 数据目录下的 `runtime.json`。约定字段如下。

~~~json
{"pid": 4300, "mixed_port": 7890}
~~~

Tap 检查 PID 仍存在，并能连通相应的本机 mixed-port。默认搜索系统配置目录中的 `Verge/` 和 `verge/`。设置 `VERGE_DATA_DIR` 可优先搜索其他数据目录，使用 `--verge-runtime PATH` 可指定唯一运行文件。未提供运行文件时兼容本机 Verge 的 `profiles/runtime-config.yaml`，读取顶层 `mixed-port` 并检查端口。该方式反映端口可达性。显式 `--upstream` 优先，Tap 拒绝选中自己的监听地址。

NSH 桌面端独立启动并通过上述文件连接 Go 进程。`make dev` 在同一终端启动两个进程，退出开发宿主时向 Go 发送 SIGTERM 并等待清理。Verge 可按同一约定读取 Tap 的 `runtime.json` 来展示本地抓包状态。
