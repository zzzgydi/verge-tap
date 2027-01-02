# verge-tapd 独立内核

独立内核可以直接运行，也可以由 Verge 等宿主管理。无需安装桌面端或 NSH。归档内含 [Sidecar 与 API 契约](tapd-api.md)、[运行状态协议](runtime.md) 和 [MCP 按需读取](mcp-inspect.md)。

## 安装与试用

当前版本只分发命令行内核。按操作系统和 CPU 选择 `verge-tapd-<版本>-<目标>`。Windows 使用 `.zip`，其他系统使用 `.tar.gz`。

| 系统 | 归档文件名中的目标 |
| --- | --- |
| macOS | Apple Silicon 选 `darwin-arm64`，Intel 选 `darwin-amd64` |
| Windows | x64 选 `windows-amd64`，ARM64 选 `windows-arm64`，32 位 x86 选 `windows-386` |
| Linux x86 | `linux-amd64`、`linux-386` |
| Linux ARM | `linux-arm64`、`linux-armv7`、`linux-armv6`、`linux-armv5` |
| 其他 Linux | `linux-loong64`、`linux-ppc64le`、`linux-riscv64`、`linux-s390x` |
| FreeBSD | `freebsd-amd64`、`freebsd-arm64` |
| OpenBSD | `openbsd-amd64`、`openbsd-arm64` |
| Android | `android-arm64` 命令行程序，需在允许执行二进制文件的环境中使用，不含 APK |

`amd64` 适用于 Intel 和 AMD 的 x86-64 处理器，`386` 需要 SSE2。ARM 请按系统位数与指令集选择。CI 在 macOS ARM64、Linux x64 / ARM64 和 Windows x64 / ARM64 上原生运行成品。其他目标提供交叉编译包，使用前请在目标设备验证。macOS ARM64 默认使用临时签名，Intel 版默认未签名，均未公证。

用同一版本的 `SHA256SUMS.txt` 核对下载文件的 SHA-256 后解压。macOS 用 `shasum -a 256 <归档>`，Linux 用 `sha256sum <归档>`，Windows 用 PowerShell 的 `Get-FileHash <归档> -Algorithm SHA256`。

在解压目录运行以下命令，Windows 将 `./verge-tapd` 换成 `.\verge-tapd.exe`。

~~~sh
./verge-tapd --version
./verge-tapd --dir ./tap-data --upstream direct --proxy-port 8787
~~~

在另一终端让测试客户端显式使用代理。先验证本地证书页，再验证一次 HTTPS。Windows PowerShell 请用 `curl.exe`。

~~~sh
curl --proxy http://127.0.0.1:8787 http://tap.local/
curl --proxy http://127.0.0.1:8787 --cacert ./tap-data/ca-cert.pem https://example.com/
~~~

只调试已获授权的流量。`--cacert` 仅对这次调用生效。默认监听回环地址。直接运行时可用 `--upstream auto` 发现 Verge，证书固定或双向 TLS 域名可用 `--bypass` 直通。

从 v0.1.1 起，如果 HTTPS 客户端通过 CONNECT 连接 IP 地址，同时在 TLS 握手中指定域名（SNI），内核会通过原有上游转发加密连接。客户端直接验证目标服务器证书。即使未设置排除规则，这类连接也不会被解密、记录或改写。使用域名的 CONNECT 和不带 SNI 的 IP 连接沿用原有规则。

按 Ctrl+C 停止，撤销测试客户端的代理设置。数据目录包含抓包正文、令牌和 CA 私钥，需保留在个人账户的私有目录中。清空抓包可调用 `POST /api/flows/clear`。若曾手动信任根证书，先移除信任，再按需删除测试数据目录。不要分享 `ca-identity.pem`、令牌文件或含凭证的就绪消息。


## Agent 诊断

用 `tap_list_flows` 获取摘要和提交位置，随后用 `tap_wait_events` 跟踪流。独立 MCP 令牌默认只能读取元数据。若要允许已授权客户端按需读取脱敏后的业务内容，在启动时加 `--mcp-allow-content`。这会对本实例全部已授权 MCP 客户端生效，包括持有旧令牌的客户端。切换授权对象时应先轮换令牌。宿主可以通过自身的读授权使用控制面 `/api/inspect`，无需向 Agent 提供控制面令牌。
