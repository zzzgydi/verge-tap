<div align="center">

# Verge Tap

**Inspect, mock, and debug local HTTP/HTTPS, SSE, and WebSocket traffic.**

A pure-Go local capture proxy (`verge-tapd`) with an optional native macOS desktop app — built to run standalone or as an embedded sidecar for [Verge](https://github.com/zzzgydi/verge).

[简体中文](README.zh-CN.md) · [Documentation](#documentation) · [Releases](https://github.com/zzzgydi/verge-tap/releases) · [MIT License](LICENSE)

[![Core](https://img.shields.io/badge/Core-Go%201.25%2B%20(CGO__ENABLED%3D0)-00ADD8?logo=go)](docs/core.md)
[![Platforms](https://img.shields.io/badge/macOS%20%7C%20Linux%20%7C%20Windows-Standalone%20Core-4b5563)](docs/core.md)
[![Desktop](https://img.shields.io/badge/Desktop-macOS%20(NSH%200.11)-black?logo=apple)](docs/development.md)
[![License](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

</div>

---

## Features

- **Live HTTP/HTTPS, SSE & WebSocket Capture** — Dynamic per-host TLS interception (HTTP/1.1 & HTTP/2), incremental Server-Sent Events and bidirectional WebSocket frame capture, automatic gzip/deflate/Brotli/Zstandard decoding, phase timings, and cURL export.
- **Whistle-Style Rules, Breakpoints & Composer** — Organize rule groups and named values to map local files, mock response bodies, modify headers, inject delays, override status codes, or rewrite URLs, alongside interactive request/response breakpoints and a built-in request composer.
- **Pure-Go Core & Native Desktop App** — `verge-tapd` cross-compiles with `CGO_ENABLED=0` and embedded SQLite WAL storage for macOS (`arm64`), Linux (`amd64`/`arm64`), and Windows (`amd64`/`arm64`); pair it with the optional native macOS desktop viewer (NSH, Light & Dark themes) or run headless.
- **Verge Integration & Sidecar Mode** — Auto-detects a running [Verge](https://github.com/zzzgydi/verge) instance's mixed port (`--upstream auto`), supports domain bypass for certificate pinning/mTLS, structured host sidecar lifecycle (`--ready-json`), and isolated temporary capture sessions (`--temporary-capture`).
- **Mobile & LAN Capture** — Optionally listen on a private IPv4 address (`--lan-host`) and download the local CA certificate on phones or LAN devices from `http://tap.local/` (with an in-app QR code).
- **Read-Only Local MCP Server** — Loopback `POST /mcp` JSON-RPC server (6 read-only tools) exposing redacted flow metadata by default, with explicit `--mcp-allow-content` opt-in for bounded, redacted on-demand inspection.

---

## Getting Started

### Standalone Core (`verge-tapd`)

Download the archive for your platform (`darwin-arm64`, `linux-amd64`, `linux-arm64`, `windows-amd64`, or `windows-arm64`) from [GitHub Releases](https://github.com/zzzgydi/verge-tap/releases), or build from source with Go 1.25+:

```sh
make build
./bin/verge-tapd --upstream direct
```

### Desktop App (macOS)

Download `Verge-Tap-<version>-darwin-<arch>.dmg` from [GitHub Releases](https://github.com/zzzgydi/verge-tap/releases) once published, or run locally with Go 1.25+ and [NSH CLI 0.11](https://nsh.dev/docs/installation.md):

```sh
make dev
```

> If no prebuilt release is published yet—or for HTTPS CA setup, CLI options, and release packaging—see [Development & Releases](docs/development.md). Keep your local CA private key (`ca-identity.pem`) and token files restricted to your own user account.

---

## Documentation

| Guide | What's inside |
| --- | --- |
| [Development & Releases](docs/development.md) | Desktop dev setup, CLI options, HTTPS CA quick test, core & macOS release builds, verification |
| [Standalone Core Guide](docs/core.md) | Downloading, SHA-256 verification, standalone usage, and agent diagnostics |
| [CLI, HTTP/SSE & MCP Reference](docs/tapd-api.md) | Sidecar handshake, HTTP control plane, live SSE/WS events, streaming diagnostics, and 6 MCP tools |
| [MCP On-Demand Inspection](docs/mcp-inspect.md) | `--mcp-allow-content` security boundaries, `tap_inspect_flow` schema, pagination, and redaction |
| [Architecture](docs/architecture.md) | Proxy pipeline, SQLite WAL storage, body limits, and control-plane authentication |
| [Verge Runtime Protocol](docs/runtime.md) | `runtime.json`, `tokens.json`, and automatic Verge `mixed-port` discovery |

---

## License

Released under the [MIT License](LICENSE).
