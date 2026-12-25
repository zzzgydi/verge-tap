package tap

import (
	"bytes"
	"encoding/pem"
	"net/http"
	"time"
)

const certDownloadHost = "tap.local"
const certDownloadURL = "http://" + certDownloadHost + "/ca.crt"

const certInstructions = `<!doctype html>
<html lang="zh-CN">
<head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>安装 Verge Tap 根证书</title></head>
<body>
<h1>安装 Verge Tap 根证书</h1>
<p>确认此 HTTP 代理由你本人或受信任的管理员运行，再下载证书。</p>
<p><a href="/ca.crt">下载根证书（PEM）</a> | <a href="/ca.der">下载根证书（DER）</a></p>
<h2>iPhone 和 iPad</h2>
<p>在 Safari 下载 DER 证书。在「设置」中打开「已下载描述文件」并安装。接着进入「通用」→「关于本机」→「证书信任设置」，为 Verge Tap Local CA 启用完全信任。</p>
<h2>Android</h2>
<p>下载 DER 证书。在「设置」的安全选项中选择从存储设备安装 CA 证书，再选取下载的文件。部分应用只信任系统证书。</p>
<p>抓包结束后，从设备移除该证书。</p>
</body>
</html>
`

func (ca *CA) download(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	var data []byte
	switch r.URL.Path {
	case "", "/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		data = []byte(certInstructions)
	case "/ca.crt", "/ca.pem":
		w.Header().Set("Content-Disposition", `attachment; filename="verge-tap-ca.crt"`)
		data = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.root.Raw})
	case "/ca.der":
		w.Header().Set("Content-Disposition", `attachment; filename="verge-tap-ca.der"`)
		data = ca.root.Raw
	default:
		http.NotFound(w, r)
		return
	}
	if r.URL.Path != "" && r.URL.Path != "/" {
		w.Header().Set("Content-Type", "application/x-x509-ca-cert")
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
}
