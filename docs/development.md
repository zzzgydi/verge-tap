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

The release version comes from `core/VERSION`. To try a candidate, pass `VERSION=0.1.0-rc.1` to both make commands. The desktop version and NSH are independent.

The build verifies Go modules, runs `go vet` and race tests, then checks the Go build settings of every executable. The [target list](core.md) covers 18 Go OS/architecture pairs, with separate Linux ARMv5, ARMv6 and ARMv7 builds. The pinned SQLite dependencies and the pure-Go linker limit which entries from `go tool dist list` can build. Keep the list in `scripts/release_core.py` explicit so any missing build fails the release.

Each version directory contains 17 tarballs, 3 Windows ZIPs and `SHA256SUMS.txt`. Each archive contains the daemon, license and reference docs. Archive names omit the leading `v`.

`make verify-core` checks all digests and archive contents, then starts the host binary in normal and temporary modes. On Windows use `python -B scripts/release_core.py verify`. For compatible binaries, add one or more `--also-smoke` arguments, for example `python3 -B scripts/release_core.py verify --require-native --also-smoke linux-386` on x86-64 Linux with 32-bit support.

### Publishing the standalone core

1. Check that the release tag matches `v` followed by the contents of `core/VERSION`. The **Core release checks** workflow runs on main, pull requests, version tags and manual dispatch. It has read-only repository access and never publishes a release.
2. Wait for the entire workflow on the tagged commit to pass. Linux x64 builds the candidate. The same archives run on Linux x64 and ARM64, macOS ARM64, and Windows x64 and ARM64. The x64 jobs also exercise the corresponding 32-bit x86 executables.
3. Download `verge-tapd-candidate`, check the manifest and publish exactly the archives listed in it plus `SHA256SUMS.txt`. Exclude desktop artifacts and the outer CI artifact ZIP. For Verge discovery, use a stable `vX.Y.Z` tag, mark the release as latest and compare GitHub asset digests with the manifest.

The default macOS ARM64 binary has a Go linker ad-hoc signature. The Intel binary is unsigned. To sign both on macOS, set `SIGN_IDENTITY` when building. Notarization is separate. Regenerate and verify the final archives after any signing changes.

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
