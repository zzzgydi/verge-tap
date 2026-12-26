# Verge Tap

**English** · [简体中文](README.zh-CN.md)

Verge Tap is a local HTTP and HTTPS capture proxy. The Go daemon records traffic, and the NSH desktop app lets you search requests, inspect bodies, and export cURL commands. When the daemon detects Verge's mixed port, it can route outbound requests through Verge.

## Standalone core

Run [verge-tapd](docs/core.md) as a standalone proxy or an embedded sidecar. Building from source requires Go 1.25 or later. See the [CLI, HTTP, SSE, and MCP reference](docs/tapd-api.md) for the full interface.

~~~sh
make build
./bin/verge-tapd --upstream direct
~~~

### On-demand diagnostics

Find a request with `tap_list_flows`, then use `tap_wait_events` to wait for body bytes or an SSE event. Response headers, the first body byte, SSE comments, and the first event are separate observations. They cannot tell you when a client displayed text.

Standalone MCP exposes metadata by default. To inspect business data, start the daemon with `--mcp-allow-content`. Authorized clients can call `tap_inspect_flow` for one flow and select the sections they need. The daemon returns bounded, redacted pages, omits unselected sections, and requires no per-page confirmation. Redacted output may still contain business data. See the [inspection protocol](docs/mcp-inspect.md).

Hosts can use `--temporary-capture` to reuse the local CA while isolating session data, settings, and rules. This mode disables standalone MCP and removes the temporary directory on normal exit. Verge manages targets, expiry, and auditing.

## Desktop app

Install Go 1.25 or later and [NSH CLI 0.11](https://nsh.dev/docs/installation.md). NSH includes its native Rust runtime.

~~~sh
make dev
~~~

You can also start the daemon and app in separate terminals. The app reads local connection details written by the daemon.

~~~sh
make build
./bin/verge-tapd --upstream auto
~~~

~~~sh
make app
~~~

Copy the proxy address from the top of the window and set it as the test client's HTTP and HTTPS proxy. For a sample HTTP request, run

~~~sh
curl --proxy http://127.0.0.1:8787 http://example.com/
~~~

For HTTPS capture, find `ca-cert.pem` in the app's CA certificate panel. Import it into the test client or use cURL's `--cacert` for a single request. Keep the root private key, `ca-identity.pem`, in the same directory and accessible only to your account.

| Option | Purpose |
| --- | --- |
| `--version` | Print the daemon version. |
| `--proxy-port 8787` | Set the proxy port. Use `0` to pick a free port. |
| `--api-port 0` | Set the control port. The default picks a free port. |
| `--upstream auto` | Detect Verge automatically. Use `direct` or an explicit `http://` or `https://` upstream to override it. |
| `--bypass api.example.com,*.pinned.example` | Use an unmodified CONNECT tunnel for certificate pinning or mTLS. |
| `--bypass-file hosts.txt` | Read one bypass host per line. Use `#` for comments. |
| `--dir PATH` | Choose a settings and capture directory. For a custom location, set `VERGE_TAP_API` to the API address and `VERGE_TAP_TOKEN` to the `ui` field in `tokens.json` when starting the app. |

Run `make test` and `make check` to verify the code and desktop build. If NSH is outside your `PATH`, use `make dev NSH=/path/to/nsh`.

## Standalone core releases

Use macOS or Linux with a race-enabled Go toolchain, a C compiler, and Python 3.10 or later. The core cross-compiles with `CGO_ENABLED=0`. NSH is optional for core builds.

~~~sh
make release-core
make verify-core
(cd "dist/core/$(cat core/VERSION)" && shasum -a 256 -c SHA256SUMS.txt)  # Linux also supports sha256sum -c SHA256SUMS.txt
~~~

- The core and desktop app have separate release cycles. The core version comes from `core/VERSION`. To test a candidate, run `make release-core VERSION=0.1.0-rc.1` and pass the same `VERSION` to verification.
- Packaging checks Go modules, runs `go vet` and race tests, then writes three tar.gz archives, one ZIP, and `SHA256SUMS.txt` to `dist/core/<version>/`. Archives include usage notes, protocol documentation, and the license. Filenames omit the leading `v`.
- `make verify-core` checks all four archives and runs the matching binary on the host. It exercises version reporting, sidecar startup, MCP, certificate download, HTTP capture, clearing, and shutdown. On Windows use `python -B scripts/release_core.py verify`.
- GitHub Actions runs **Core release checks** on macOS arm64, Linux amd64 and arm64, and Windows amd64 using the same artifacts. After all checks pass, publish the original archives and checksum file. For Verge discovery, use a `vX.Y.Z` tag, mark the release as latest, and verify the GitHub asset digests.
- The Go linker applies an ad hoc signature on macOS. Set `SIGN_IDENTITY` on a Mac to sign the standalone binary. Notarization is a separate step. After signing or repackaging, regenerate checksums and verify the final archives on each target.

## macOS desktop releases

Install Go, NSH 0.11, and Xcode Command Line Tools on macOS. Packaging starts with Go race tests, `go vet`, and `nsh check`.

~~~sh
make release
make release VERSION=0.2.0 SIGN_IDENTITY="Developer ID Application: Example (TEAMID)"
shasum -a 256 -c dist/SHA256SUMS.txt
~~~

- `VERSION` defaults to the value in `app/nsh.json`. Prerelease suffixes appear in archive names and `verge-tapd --version`. The macOS app displays the numeric version.
- `SIGN_IDENTITY` defaults to `-` for local ad hoc signing. For distribution, sign with Developer ID and notarize the app or DMG separately.
- Use `SKIP_TESTS=1` to skip preflight checks while debugging packaging locally.
- Place a 1024×1024 PNG at `app/assets/icon.png` to override the system icon.

The `dist/` directory contains `Verge Tap.app`, a compressed DMG with an Applications shortcut, a standalone `verge-tapd` CLI archive, and `SHA256SUMS.txt`. The app reuses a running daemon or starts the bundled daemon and stops it on exit. Use `make package` to build a test app under `app/.nsh/out/` that connects to an external daemon.

[Architecture and API](docs/architecture.md) · [Verge runtime protocol](docs/runtime.md) · [MIT license](LICENSE)
