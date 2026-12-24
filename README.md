# Verge Tap

Verge Tap 是本地 HTTP/HTTPS 抓包工具。Go 守护进程负责代理和保存记录，NSH 桌面端用来查找请求、查看正文和导出 cURL。检测到 Verge 的 mixed-port 后，可让请求经 Verge 出站。

## 开始使用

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

## macOS 发布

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
