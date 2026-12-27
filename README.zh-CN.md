<div align="center">

# Verge Tap

**一站式调试本地 HTTP/HTTPS、SSE 与 WebSocket 流量。**

纯 Go 本地抓包内核（`verge-tapd`）与可选原生 macOS 桌面端，既可独立使用，也可作为 [Verge](https://github.com/zzzgydi/verge) 的内嵌抓包引擎运行。

[English](README.md) · [完整文档](#文档导航) · [下载发布版](https://github.com/zzzgydi/verge-tap/releases) · [MIT 许可证](LICENSE)

[![Core](https://img.shields.io/badge/Core-Go%201.25%2B%20(CGO__ENABLED%3D0)-00ADD8?logo=go)](docs/core.md)
[![Platforms](https://img.shields.io/badge/macOS%20%7C%20Linux%20%7C%20Windows-Standalone%20Core-4b5563)](docs/core.md)
[![Desktop](https://img.shields.io/badge/Desktop-macOS%20(NSH%200.11)-black?logo=apple)](docs/development.md)
[![License](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

</div>

---

## 核心特性

- **实时 HTTP/HTTPS、SSE 与 WebSocket 抓包** — 按主机动态签发证书进行 HTTP/1.1 与 HTTP/2 解密，实时增量捕获 SSE 事件流与双向 WebSocket 帧，自动解压 gzip / deflate / Brotli / Zstandard，记录阶段耗时并支持导出 cURL。
- **Whistle 风格规则、断点与发包器** — 按规则组与命名值管理本地文件映射、正文 Mock、请求/响应头改写、模拟延迟、状态码覆盖与地址重写，内置请求/响应交互式断点与重放发包器。
- **纯 Go 零 CGO 内核与原生桌面端** — `verge-tapd` 以 `CGO_ENABLED=0` 交叉编译并内置 SQLite WAL 存储，覆盖 macOS（`arm64`）、Linux（`amd64`/`arm64`）与 Windows（`amd64`/`arm64`）；既可纯命令行运行，也可搭配基于 NSH 构建的原生 macOS 桌面端（支持浅色 / 深色主题）。
- **Verge 联动与 Sidecar 托管** — 自动发现本机运行中的 [Verge](https://github.com/zzzgydi/verge) 混合端口（`--upstream auto`）经代理出站，支持证书固定/mTLS 域名直通、宿主结构化生命周期协议（`--ready-json`）与隔离临时抓包模式（`--temporary-capture`）。
- **局域网与手机抓包** — 支持在指定本机私有 IPv4 上开放代理监听（`--lan-host`），手机或局域网设备通过 `http://tap.local/` 或桌面端二维码即可快速下载安装 CA 证书。
- **内置只读本地 MCP Server** — 仅监听回环地址的 `POST /mcp` JSON-RPC 服务（6 个只读工具），默认只返回脱敏元数据，可通过 `--mcp-allow-content` 显式开启有界、脱敏的按需内容读取。

---

## 获取与运行

### 独立内核（`verge-tapd`）

前往 [GitHub Releases](https://github.com/zzzgydi/verge-tap/releases) 下载对应平台归档（`darwin-arm64`、`linux-amd64`、`linux-arm64`、`windows-amd64` 或 `windows-arm64`），或使用 Go 1.25+ 从源码构建：

```sh
make build
./bin/verge-tapd --upstream direct
```

### 桌面端（macOS）

待正式版发布后可从 [GitHub Releases](https://github.com/zzzgydi/verge-tap/releases) 下载 `Verge-Tap-<version>-darwin-<arch>.dmg`，或安装 Go 1.25+ 与 [NSH CLI 0.11](https://nsh.dev/docs/installation.md) 本地运行：

```sh
make dev
```

> 若尚未发布预编译版本，或需要查看 HTTPS 证书配置、完整启动参数与多平台发版步骤，请参见 [开发与发布指南](docs/development.md)。请妥善保管本地 CA 私钥（`ca-identity.pem`）与令牌文件，仅限当前个人账户访问。

---

## 文档导航

| 文档 | 内容说明 |
| --- | --- |
| [开发与发布指南](docs/development.md) | 桌面端联调、常用启动参数、HTTPS 证书试用、独立内核与 macOS 桌面端打包校验 |
| [独立内核使用说明](docs/core.md) | 下载校验 SHA-256、独立启动试用与 Agent 诊断要点 |
| [宿主与控制面契约](docs/tapd-api.md) | Sidecar 握手协议、HTTP 控制面、SSE/WS 实时事件、流诊断与 6 个 MCP 工具 |
| [MCP 按需内容读取](docs/mcp-inspect.md) | `--mcp-allow-content` 权限边界、`tap_inspect_flow` 入参与脱敏保障 |
| [架构设计](docs/architecture.md) | 代理转发链路、SQLite WAL 存储、正文上限与控制面鉴权 |
| [Verge 运行状态协议](docs/runtime.md) | `runtime.json`、`tokens.json` 与 Verge `mixed-port` 自动发现约定 |

---

## 许可证

基于 [MIT 许可证](LICENSE) 开源。
