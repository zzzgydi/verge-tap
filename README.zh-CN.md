# Verge Tap

[English](README.md) · **简体中文**

Verge Tap 是本地 HTTP/HTTPS 抓包工具。Go 守护进程负责代理和保存记录，NSH 桌面端用来查找请求、查看正文和导出 cURL。检测到 Verge 的 mixed-port 后，可让请求经 Verge 出站。

## 独立内核

只需要代理、抓包或 Sidecar 时，可直接使用 [verge-tapd](docs/core.md)。参见 [启动参数、HTTP/SSE 与 MCP](docs/tapd-api.md)。从源码运行只需 Go 1.25+。

~~~sh
make build
./bin/verge-tapd --upstream direct
~~~

### 按需诊断

先用 `tap_list_flows` 定位请求，再用 `tap_wait_events` 等待响应正文或 SSE 事件。响应头到达、正文首字节、SSE 注释和首个事件是不同的观测点。它们不能直接说明客户端何时显示了文本。

独立 MCP 默认只提供元数据。若需要分析业务内容，启动时显式加上 `--mcp-allow-content`。已授权客户端可用 `tap_inspect_flow` 指定一条流和需要的部位，分段读取脱敏内容。未选中的部位不会返回，连续读取无需逐次确认。脱敏后的内容仍可能包含业务数据。详见[按需读取协议](docs/mcp-inspect.md)。

宿主可使用 `--temporary-capture` 复用本地 CA，并将会话数据、配置和规则放入隔离目录。该模式关闭独立 MCP，正常退出时删除临时目录。Verge 负责选择目标、管理时限和记录审计信息。

## 桌面端

安装 Go 1.25 或更新版本和 NSH CLI 0.11。NSH 使用自带的原生 Rust 运行时。安装方法见 [NSH 官方文档](https://nsh.dev/docs/installation.md)。

~~~sh
make dev
~~~

也可以分开启动。桌面端会读取守护进程写入的本机连接信息。

~~~sh
make build
./bin/verge-tapd --upstream auto
~~~

~~~sh
make app
~~~

复制窗口顶部的代理地址，将测试客户端的 HTTP 和 HTTPS 代理指向该地址。以下命令可生成一条 HTTP 记录。

~~~sh
curl --proxy http://127.0.0.1:8787 http://example.com/
~~~

抓取 HTTPS 时，使用窗口「CA 证书」里的路径，在要抓包的客户端导入 `ca-cert.pem`，或通过 cURL 的 `--cacert` 仅为本次请求加载。根私钥保存在同目录的 `ca-identity.pem`。请保留在自己的账户下。

| 选项 | 用法 |
| --- | --- |
| `--version` | 显示守护进程版本。 |
| `--proxy-port 8787` | 指定代理端口。使用 `0` 自动分配。 |
| `--api-port 0` | 指定控制端口。默认自动分配。 |
| `--upstream auto` | 自动检测 Verge。可改用 `direct` 或指定 `http://` / `https://` 上游。 |
| `--bypass api.example.com,*.pinned.example` | 对固定证书或 mTLS 域名使用原始 CONNECT 隧道。 |
| `--bypass-file hosts.txt` | 每行一个直通域名，可用 `#` 添加注释。 |
| `--dir PATH` | 指定配置与抓包目录。自定义目录可用 `VERGE_TAP_API`（地址）和 `VERGE_TAP_TOKEN`（`tokens.json` 的 `ui` 字段）让桌面端连接。 |

验证命令为 `make test` 和 `make check`。如果 NSH 未加入 `PATH`，可以通过 `make dev NSH=/path/to/nsh` 指定它。

## 独立内核发布

在 macOS 或 Linux 使用支持 race 检测的 Go 工具链、C 编译器和 Python 3.10+。内核本身使用 `CGO_ENABLED=0` 交叉编译。无需 NSH。

~~~sh
make release-core
make verify-core
(cd "dist/core/$(cat core/VERSION)" && shasum -a 256 -c SHA256SUMS.txt)  # Linux 可用 sha256sum -c SHA256SUMS.txt
~~~

- 默认版本由 `core/VERSION` 管理。可用 `make release-core VERSION=0.1.0-rc.1` 试包，复验时传相同的 `VERSION`。内核和桌面端独立发版。
- 打包先运行模块校验、`go vet` 和 race 测试，再生成 `dist/core/<版本>/` 下的三个 tar.gz、一个 ZIP 和 `SHA256SUMS.txt`。内含使用说明、协议与许可证。归档文件名不带版本前缀 v。
- `make verify-core` 校验四包的摘要与布局，并在匹配的平台启动解包后的程序，验证版本、Sidecar、MCP、证书下载、HTTP 抓包、清空与退出。Windows 可运行 `python -B scripts/release_core.py verify`。
- GitHub Actions 的 Core release checks 会用同一组候选包跑 macOS arm64、Linux amd64/arm64 和 Windows amd64。只上传 CI 产物。确认全部通过再发布四个原始归档和摘要文件。供 Verge 发现的正式版须使用 `vX.Y.Z` 标签，设为 latest，并检查 GitHub 资产摘要。
- macOS 默认使用 Go 链接器的临时签名。可在 Mac 上传入 `SIGN_IDENTITY` 为独立程序签名；脚本不办理公证。若重新签名或重新封装，须用最终归档重新生成摘要并在目标平台复验。

## macOS 桌面端发布

在 macOS 上使用 Go、NSH 0.11 和 Xcode Command Line Tools 执行以下命令。发布前会运行 Go race 测试、`go vet` 和 `nsh check`。

~~~sh
make release
make release VERSION=0.2.0 SIGN_IDENTITY="Developer ID Application: Example (TEAMID)"
shasum -a 256 -c dist/SHA256SUMS.txt
~~~

- `VERSION` 默认读取 `app/nsh.json` 中的版本。预发布后缀用于归档文件名和 `verge-tapd --version`，macOS App 的显示版本使用数字部分。
- `SIGN_IDENTITY` 默认以 `-` 进行 ad hoc 签名，适合本机使用。向其他用户分发时，使用 Developer ID 签名，并另行对 App 或 DMG 公证。
- `SKIP_TESTS=1` 可在本机调试打包时跳过前置校验。
- 将 1024×1024 PNG 放在 `app/assets/icon.png` 即可替换 App 图标。缺少该文件时使用系统默认图标。

`dist/` 包含可直接双击的 `Verge Tap.app`、带有 `Applications` 快捷方式的压缩 DMG、独立的 `verge-tapd` CLI 归档和 `SHA256SUMS.txt`。App 会复用已有的守护进程，或在启动时拉起内置版本并在退出时停止它。依然可以用 `make package` 在 `app/.nsh/out/` 生成供外部守护进程使用的试用包。

[架构与 API](docs/architecture.md)　[Verge 运行状态协议](docs/runtime.md)　[MIT 许可证](LICENSE)
