# Development, Usage & Releases

This document collects local development workflows, common CLI flags, HTTPS certificate setup, on-demand diagnostic notes, and release packaging procedures for both `verge-tapd` and the macOS desktop app.

---

## Desktop App Development

Install **Go 1.25+** and **[NSH CLI 0.11](https://nsh.dev/docs/installation.md)** (NSH bundles its own native Rust runtime).

Run daemon and desktop app together:

```sh
make dev
```

Or run them in separate terminals (the desktop app discovers local connection details written by the daemon):

```sh
# Terminal 1
make build
./bin/verge-tapd --upstream auto

# Terminal 2
make app
```

Verify Go tests and desktop build:

```sh
make test
make check
```

If `nsh` is not in your `PATH`, pass `NSH=/path/to/nsh` (e.g., `make dev NSH=/path/to/nsh`).

---

## Quick HTTP / HTTPS Capture Test

Copy the proxy address from the top of the desktop window (or `127.0.0.1:8787` by default) and configure your test client's HTTP/HTTPS proxy:

```sh
curl --proxy http://127.0.0.1:8787 http://example.com/
```

For HTTPS capture, locate `ca-cert.pem` in the app's CA certificate panel (or `<data_dir>/ca-cert.pem`). Import it into your test client, or pass `--cacert` to `curl` for a single request. Keep the root private key (`ca-identity.pem`) in the same directory accessible only to your own user account.

---

## Common CLI Options

See [CLI, HTTP, SSE, and MCP reference](tapd-api.md) for the complete flag list, including sidecar flags (`--ready-json`, `--exit-on-stdin-eof`, `--parent-pid`, `--no-runtime-file`, `--lan-host`, `--temporary-capture`, `--mcp-allow-content`).

| Option | Purpose |
| --- | --- |
| `--version` | Print the daemon version. |
| `--proxy-port 8787` | Set the proxy port. Use `0` to pick a free port. |
| `--api-port 0` | Set the control port. Defaults to an auto-assigned port. |
| `--upstream auto` | Auto-detect Verge. Use `direct` or an explicit `http://` or `https://` upstream to override it. |
| `--bypass api.example.com,*.pinned.example` | Use an unmodified CONNECT tunnel for certificate pinning or mTLS. |
| `--bypass-file hosts.txt` | Read one bypass host per line. Use `#` for comments. |
| `--dir PATH` | Choose a settings and capture directory. For a custom location, set `VERGE_TAP_API` to the API address and `VERGE_TAP_TOKEN` to the `ui` field in `tokens.json` when starting the app. |

---

## On-Demand Diagnostics & Temporary Capture

- **Streaming diagnostics**: Find a request with `tap_list_flows`, then use `tap_wait_events` to wait for body bytes or an SSE event. Response headers, first body byte, SSE comments, and the first SSE event are distinct observations and do not indicate when a client rendered text.
- **Opt-in MCP content inspection**: Standalone MCP exposes metadata only by default. Start `verge-tapd` with `--mcp-allow-content` to let authorized MCP clients call `tap_inspect_flow` for one flow and selected sections. Returned pages are bounded and redacted, unselected sections are omitted, and no per-page confirmation is required. Redacted output may still contain business data. See [MCP On-Demand Inspection](mcp-inspect.md).
- **Host temporary capture**: Hosts can pass `--temporary-capture` to reuse the local CA while isolating session data, settings, and rules in a private temporary subdirectory. This disables standalone MCP and deletes the temporary directory on normal exit; the host (such as Verge) manages targets, expiry, and auditing.

---

## Standalone Core Releases

Requires macOS or Linux with a race-enabled Go toolchain, a C compiler, and Python 3.10+. The core itself cross-compiles with `CGO_ENABLED=0`; NSH is not required.

```sh
make release-core
make verify-core
(cd "dist/core/$(cat core/VERSION)" && shasum -a 256 -c SHA256SUMS.txt)
# On Linux, sha256sum -c SHA256SUMS.txt also works.
```

- **Separate release cycle**: Core version is managed in `core/VERSION`. Test a release candidate with `make release-core VERSION=0.1.0-rc.1` and pass the same `VERSION` to `make verify-core`.
- **Outputs**: Runs Go module checks, `go vet`, and race tests, then writes three `.tar.gz` archives (`darwin-arm64`, `linux-amd64`, `linux-arm64`), two `.zip` archives (`windows-amd64`, `windows-arm64`), and `SHA256SUMS.txt` under `dist/core/<version>/`. Archives include usage notes, protocol docs, and `LICENSE`. Filenames omit the leading `v`.
- **Verification**: `make verify-core` validates all five archives and runs the matching binary on the host (testing version output, sidecar startup, MCP, certificate download, HTTP capture, clearing, and shutdown). On Windows, run `python -B scripts/release_core.py verify`.
- **CI & Publishing**: GitHub Actions runs **Core release checks** (`.github/workflows/core.yml`) across macOS `arm64`, Linux `amd64`/`arm64`, and Windows `amd64`/`arm64` using the same candidate archives. After checks pass, publish the five archives and `SHA256SUMS.txt`. For Verge discovery, tag as `vX.Y.Z`, mark as latest, and verify GitHub asset digests.
- **macOS signing**: The Go linker applies an ad-hoc signature by default. Set `SIGN_IDENTITY` on macOS to sign the standalone binary; notarization is a separate step. After signing or repackaging, regenerate checksums and re-verify on each target.

---

## macOS Desktop Releases

Requires macOS with Go 1.25+, NSH 0.11, and Xcode Command Line Tools. Packaging runs Go race tests, `go vet`, and `nsh check` before building.

```sh
make release
make release VERSION=0.2.0 SIGN_IDENTITY="Developer ID Application: Example (TEAMID)"
shasum -a 256 -c dist/SHA256SUMS.txt
```

- `VERSION` defaults to `app/nsh.json`. Prerelease suffixes appear in archive names and `verge-tapd --version`; the macOS `.app` displays the numeric version.
- `SIGN_IDENTITY` defaults to `-` (local ad-hoc signing). For public distribution, sign with a Developer ID certificate and notarize the app or DMG separately.
- Set `SKIP_TESTS=1` to skip preflight checks when debugging packaging locally.
- Place a `1024×1024` PNG at `app/assets/icon.png` to override the default system icon.

Outputs under `dist/`:
- `Verge Tap.app` — Standalone macOS bundle (reuses a running daemon, or starts the bundled `verge-tapd` and stops it on exit)
- `Verge-Tap-<version>-darwin-<arch>.dmg` — Compressed DMG with an `/Applications` shortcut
- `verge-tapd-<version>-darwin-<arch>.tar.gz` — Standalone CLI archive
- `SHA256SUMS.txt` — SHA-256 digests for the DMG and CLI archive

Use `make package` to build a local test bundle under `app/.nsh/out/` that connects to an external daemon.
