package tap

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

type tempTap struct {
	t      *testing.T
	dir    string
	ready  readyMessage
	cancel context.CancelFunc
	done   chan error
}

func startTemporaryTap(t *testing.T, cfg Config) *tempTap {
	t.Helper()
	cfg.TemporaryCapture = true
	if cfg.ProxyAddr == "" && cfg.ProxyPort == 0 {
		cfg.ProxyAddr = "127.0.0.1:0"
	}
	if cfg.APIAddr == "" && cfg.APIPort == 0 {
		cfg.APIAddr = "127.0.0.1:0"
	}
	pr, pw := io.Pipe()
	cfg.ReadyJSON = pw
	ctx, cancel := context.WithCancel(context.Background())
	tt := &tempTap{t: t, dir: cfg.Dir, cancel: cancel, done: make(chan error, 1)}
	go func() {
		err := Run(ctx, cfg)
		_ = pw.Close()
		tt.done <- err
	}()
	t.Cleanup(func() {
		_ = pr.Close()
		tt.stop()
	})
	var ready readyMessage
	decErr := make(chan error, 1)
	go func() {
		decErr <- json.NewDecoder(pr).Decode(&ready)
		_, _ = io.Copy(io.Discard, pr)
	}()
	select {
	case err := <-decErr:
		if err != nil {
			var runErr error
			select {
			case runErr = <-tt.done:
				tt.done = nil
			case <-time.After(2 * time.Second):
			}
			t.Fatalf("temporary capture ready handshake failed: decode=%v run=%v", err, runErr)
		}
		tt.ready = ready
		return tt
	case <-time.After(5 * time.Second):
		t.Fatal("temporary capture daemon did not emit ready handshake")
		return nil
	}
}

func (tt *tempTap) stop() {
	tt.cancel()
	if tt.done != nil {
		select {
		case err := <-tt.done:
			if err != nil {
				tt.t.Errorf("temporary daemon exit: %v", err)
			}
		case <-time.After(8 * time.Second):
			tt.t.Error("temporary daemon did not stop")
		}
		tt.done = nil
	}
}

func (tt *tempTap) request(method, path, token string, data any) (*http.Response, []byte) {
	tt.t.Helper()
	var body io.Reader
	if data != nil {
		j, err := json.Marshal(data)
		if err != nil {
			tt.t.Fatal(err)
		}
		body = bytes.NewReader(j)
	}
	req, err := http.NewRequest(method, "http://"+tt.ready.APIAddr+path, body)
	if err != nil {
		tt.t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("X-Tap-Token", token)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		tt.t.Fatal(err)
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(res.Body)
	if err != nil {
		tt.t.Fatal(err)
	}
	return res, payload
}

func (tt *tempTap) call(method, path string, data any, dst any) {
	tt.t.Helper()
	res, raw := tt.request(method, path, tt.ready.UIToken, data)
	if res.StatusCode >= 300 {
		tt.t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, raw)
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			tt.t.Fatalf("%s %s: %v (%s)", method, path, err, raw)
		}
	}
}

func listTempSessionDirs(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), ".temporary-capture-") {
			found = append(found, filepath.Join(dir, e.Name()))
		}
	}
	return found
}

func TestTemporaryCaptureIsolationAndRestrictions(t *testing.T) {
	dir := t.TempDir()

	// Seed a realistic normal data directory by running a normal session first.
	normalOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "permanent-history-body")
	}))
	defer normalOrigin.Close()

	normal := startLocalTapWithConfig(t, Config{Dir: dir, Upstream: "direct"})
	normalMCPToken := normal.tokens.MCP
	normal.call("PATCH", "/api/settings", map[string]any{
		"upstream_mode": "direct",
		"bypass_hosts":  []string{"permanent-bypass.invalid"},
		"storage_mb":    64,
		"theme":         "dark",
		"mcp_enabled":   true,
	}, nil)
	normalRules := Rules{
		Groups: []RuleGroup{{ID: "perm", Name: "permanent", Enabled: true, Source: "/perm-rule statusCode://418"}},
		Values: map[string]string{"secret_val": "do-not-leak"},
	}
	normal.call("PUT", "/api/rules", normalRules, nil)
	if err := os.WriteFile(filepath.Join(dir, "mock", "permanent.txt"), []byte("permanent-mock-secret"), 0600); err != nil {
		t.Fatal(err)
	}
	res, err := normal.through().Get(normalOrigin.URL + "/permanent-flow")
	if err != nil {
		t.Fatal(err)
	}
	_ = responseText(res)
	var normalFlows page
	deadline := time.Now().Add(3 * time.Second)
	for len(normalFlows.Flows) == 0 && time.Now().Before(deadline) {
		normal.call("GET", "/api/flows", nil, &normalFlows)
		time.Sleep(5 * time.Millisecond)
	}
	if len(normalFlows.Flows) != 1 {
		t.Fatalf("expected 1 normal flow, got %d", len(normalFlows.Flows))
	}
	normal.call("PATCH", "/api/settings", map[string]any{"paused": true}, nil)

	// Verify normal status reports temporary_capture: false.
	var normalStatus struct {
		Diagnostics      bool `json:"diagnostics"`
		TemporaryCapture bool `json:"temporary_capture"`
		Paused           bool `json:"paused"`
		Count            int  `json:"capture_count"`
	}
	normal.call("GET", "/api/status", nil, &normalStatus)
	if !normalStatus.Diagnostics || normalStatus.TemporaryCapture || !normalStatus.Paused || normalStatus.Count != 1 {
		t.Fatalf("unexpected normal status: %+v", normalStatus)
	}
	normal.stop()

	// Also plant stale runtime.json, tokens.json, and mcp-token.json to verify
	// temporary mode (even with --no-runtime-file) does not load, update, or remove them.
	const staleRuntime = "{\"pid\":999999,\"proxy_addr\":\"127.0.0.1:1\"}\n"
	const staleTokens = "{\"ui\":\"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\",\"mcp\":\""
	if err := os.WriteFile(filepath.Join(dir, "runtime.json"), []byte(staleRuntime), 0600); err != nil {
		t.Fatal(err)
	}
	staleTokensContent := staleTokens + normalMCPToken + "\"}\n"
	if err := os.WriteFile(filepath.Join(dir, "tokens.json"), []byte(staleTokensContent), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "mcp-token.json"), []byte(fmt.Sprintf("{\"mcp\":%q}\n", normalMCPToken)), 0600); err != nil {
		t.Fatal(err)
	}

	readFile := func(rel string) []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return b
	}
	origCAIdentity := readFile("ca-identity.pem")
	origCACert := readFile("ca-cert.pem")
	origSettings := readFile("settings.json")
	origRules := readFile("rules.json")
	origMock := readFile(filepath.Join("mock", "permanent.txt"))
	origMCPToken := readFile("mcp-token.json")
	origBodyEntries, err := os.ReadDir(filepath.Join(dir, "bodies"))
	if err != nil {
		t.Fatal(err)
	}
	origBodyFiles := make(map[string][]byte, len(origBodyEntries))
	for _, e := range origBodyEntries {
		origBodyFiles[e.Name()] = readFile(filepath.Join("bodies", e.Name()))
	}

	// Reject LAN exposure in temporary capture mode.
	if err := Run(context.Background(), Config{
		Dir:              dir,
		ProxyAddr:        "127.0.0.1:0",
		APIAddr:          "127.0.0.1:0",
		Upstream:         "direct",
		LANHost:          "192.168.1.10",
		TemporaryCapture: true,
	}); err == nil || !strings.Contains(err.Error(), "--lan-host") {
		t.Fatalf("expected --lan-host rejection, got %v", err)
	}
	if dirs := listTempSessionDirs(t, dir); len(dirs) != 0 {
		t.Fatalf("temp session dir created despite --lan-host rejection: %v", dirs)
	}

	// Start temporary capture mode with --no-runtime-file and --mcp-allow-content
	// (which must still keep standalone /mcp disabled).
	temp := startTemporaryTap(t, Config{
		Dir:             dir,
		Upstream:        "direct",
		NoRuntimeFile:   true,
		AppManaged:      true,
		MCPAllowContent: true,
	})

	if !temp.ready.TemporaryCapture {
		t.Fatalf("ready message missing temporary_capture=true: %+v", temp.ready)
	}
	if temp.ready.MCPToken != "" || len(temp.ready.UIToken) != 64 {
		t.Fatalf("unexpected temporary ready tokens: ui=%d mcp=%q", len(temp.ready.UIToken), temp.ready.MCPToken)
	}
	if temp.ready.CACertPath != filepath.Join(dir, "ca-cert.pem") {
		t.Fatalf("temporary CA path = %q, want %q", temp.ready.CACertPath, filepath.Join(dir, "ca-cert.pem"))
	}

	// Verify unique private temp subdir exists under --data-dir.
	tempDirs := listTempSessionDirs(t, dir)
	if len(tempDirs) != 1 {
		t.Fatalf("expected 1 temp session dir, got %v", tempDirs)
	}
	if info, err := os.Stat(tempDirs[0]); err != nil {
		t.Fatal(err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0700 {
		t.Fatalf("temp session dir perm = %v, want 0700", info.Mode().Perm())
	}

	// Verify directory lock is held against concurrent startup.
	if err := Run(context.Background(), Config{
		Dir:       dir,
		ProxyAddr: "127.0.0.1:0",
		APIAddr:   "127.0.0.1:0",
		Upstream:  "direct",
	}); err == nil {
		t.Fatal("concurrent startup succeeded while temporary capture held daemon.lock")
	}

	// Verify GET /api/status confirms temporary_capture: true and does not load permanent state.
	var status struct {
		Diagnostics      bool   `json:"diagnostics"`
		TemporaryCapture bool   `json:"temporary_capture"`
		Paused           bool   `json:"paused"`
		Running          bool   `json:"running"`
		Count            int64  `json:"capture_count"`
		CACertPath       string `json:"ca_cert_path"`
		LANAddr          string `json:"lan_addr"`
	}
	temp.call("GET", "/api/status", nil, &status)
	if !status.Diagnostics || !status.TemporaryCapture || status.Paused || !status.Running || status.Count != 0 || status.LANAddr != "" {
		t.Fatalf("unexpected temporary status: %+v", status)
	}
	if status.CACertPath != filepath.Join(dir, "ca-cert.pem") {
		t.Fatalf("status ca_cert_path = %q", status.CACertPath)
	}

	// Verify GET /api/settings returns clean temporary defaults and never leaks permanent settings/MCP token.
	var settingsResp struct {
		Settings
		MCPToken string  `json:"mcp_token"`
		Runtime  Runtime `json:"runtime"`
	}
	temp.call("GET", "/api/settings", nil, &settingsResp)
	if settingsResp.MCPEnabled || settingsResp.MCPToken != "" || settingsResp.Paused || settingsResp.StorageMB != 256 || settingsResp.Theme != "light" || len(settingsResp.BypassHosts) != 0 {
		t.Fatalf("temporary settings leaked or wrong defaults: %+v", settingsResp)
	}

	// Verify GET /api/settings/certificate reports no LAN exposure.
	var certResp struct {
		Path       string   `json:"path"`
		LANAddrs   []string `json:"lan_addrs"`
		LANEnabled bool     `json:"lan_enabled"`
		LANAddr    string   `json:"lan_addr"`
	}
	temp.call("GET", "/api/settings/certificate", nil, &certResp)
	if certResp.LANEnabled || certResp.LANAddr != "" || len(certResp.LANAddrs) != 0 || certResp.Path != filepath.Join(dir, "ca-cert.pem") {
		t.Fatalf("unexpected certificate info in temporary mode: %+v", certResp)
	}

	// Verify GET /api/rules is empty (no permanent rules leaked).
	var rulesResp Rules
	temp.call("GET", "/api/rules", nil, &rulesResp)
	if len(rulesResp.Groups) != 0 || len(rulesResp.Values) != 0 || len(rulesResp.Breakpoints) != 0 {
		t.Fatalf("temporary rules leaked permanent rules: %+v", rulesResp)
	}

	// Verify standalone /mcp is rejected with any token and cannot be re-enabled via settings or rotate-token.
	mcpPing := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}
	for _, tok := range []string{"", temp.ready.UIToken, normalMCPToken} {
		r, body := temp.request("POST", "/mcp", tok, mcpPing)
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("POST /mcp with token len=%d got %d: %s", len(tok), r.StatusCode, body)
		}
	}
	if r, body := temp.request("PATCH", "/api/settings", temp.ready.UIToken, map[string]any{"mcp_enabled": true}); r.StatusCode != http.StatusBadRequest {
		t.Fatalf("PATCH /api/settings mcp_enabled=true got %d: %s", r.StatusCode, body)
	}
	if r, body := temp.request("POST", "/api/settings/mcp/rotate-token", temp.ready.UIToken, nil); r.StatusCode != http.StatusForbidden {
		t.Fatalf("POST /api/settings/mcp/rotate-token got %d: %s", r.StatusCode, body)
	}
	for _, tok := range []string{"", temp.ready.UIToken, normalMCPToken} {
		r, body := temp.request("POST", "/mcp", tok, mcpPing)
		if r.StatusCode != http.StatusUnauthorized {
			t.Fatalf("POST /mcp after re-enable attempt got %d: %s", r.StatusCode, body)
		}
	}

	// Verify temporary settings & rules updates work inside the session without modifying permanent files.
	temp.call("PATCH", "/api/settings", map[string]any{
		"storage_mb":   32,
		"theme":        "dark",
		"bypass_hosts": []string{"temp-only.invalid"},
	}, &settingsResp)
	if settingsResp.MCPEnabled || settingsResp.StorageMB != 32 || settingsResp.Theme != "dark" || !slices.Equal(settingsResp.BypassHosts, []string{"temp-only.invalid"}) {
		t.Fatalf("temporary settings update failed: %+v", settingsResp)
	}
	temp.call("PUT", "/api/rules", Rules{
		Groups: []RuleGroup{
			{ID: "tmp", Name: "temp-mock-check", Enabled: true, Source: "/read-perm-mock file:///mock/permanent.txt"},
		},
	}, nil)

	// Exercise controlled loopback HTTPS MITM (reusing --data-dir CA), mock isolation, /api/wait, and /api/inspect.
	tlsOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=top-secret-cookie")
		_, _ = io.WriteString(w, `{"message":"temp-loopback-ok","token":"secret-body-token"}`)
	}))
	defer tlsOrigin.Close()

	// Note: Proxy dials tlsOrigin using system roots, so test HTTP loopback for end-to-end
	// body capture and verify TLS CA reuse via CA cert match + tap.local/ca.pem.
	httpOrigin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=top-secret-cookie")
		_, _ = io.WriteString(w, `{"message":"temp-loopback-ok","access_token":"secret-body-token"}`)
	}))
	defer httpOrigin.Close()

	proxyURL, err := url.Parse("http://" + temp.ready.ProxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	proxyTransport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	defer proxyTransport.CloseIdleConnections()
	proxyClient := &http.Client{Transport: proxyTransport, Timeout: 5 * time.Second}

	// Verify tap.local/ca.pem serves the reused --data-dir CA certificate.
	caRes, err := proxyClient.Get("http://tap.local/ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	caPEM := responseText(caRes)
	if !bytes.Equal([]byte(caPEM), origCACert) {
		t.Fatal("temporary proxy served a different CA than --data-dir/ca-cert.pem")
	}

	// Verify HTTPS MITM signs leaf certs with the reused --data-dir CA.
	caPool := x509.NewCertPool()
	if !caPool.AppendCertsFromPEM(origCACert) {
		t.Fatal("failed to parse CA cert")
	}
	mitmTransport := &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{RootCAs: caPool},
	}
	defer mitmTransport.CloseIdleConnections()
	// Attempt MITM handshake against tlsOrigin; even though upstream cert is self-signed (502),
	// the TLS handshake with the Tap proxy succeeds iff the proxy presents a leaf signed by origCACert.
	mitmRes, err := (&http.Client{Transport: mitmTransport, Timeout: 5 * time.Second}).Get(tlsOrigin.URL + "/tls-check")
	if err != nil {
		t.Fatalf("MITM TLS handshake with reused CA failed: %v", err)
	}
	_ = responseText(mitmRes)
	if mitmRes.TLS == nil || len(mitmRes.TLS.PeerCertificates) == 0 || mitmRes.TLS.PeerCertificates[0].Issuer.CommonName != "Verge Tap Local CA" {
		t.Fatalf("unexpected MITM peer cert: %+v", mitmRes.TLS)
	}

	// Verify permanent mock file under --data-dir/mock is NOT accessible from temporary mode.
	mockRes, err := proxyClient.Get(httpOrigin.URL + "/read-perm-mock")
	if err != nil {
		t.Fatal(err)
	}
	mockBody := responseText(mockRes)
	if mockRes.StatusCode != http.StatusBadGateway || strings.Contains(mockBody, "permanent-mock-secret") {
		t.Fatalf("temporary mode leaked permanent mock file: %d %q", mockRes.StatusCode, mockBody)
	}

	// Wait for the two prior requests to commit so we get a clean after_seq cursor.
	var beforeFlows page
	waitDeadline := time.Now().Add(3 * time.Second)
	for len(beforeFlows.Flows) < 2 && time.Now().Before(waitDeadline) {
		temp.call("GET", "/api/flows", nil, &beforeFlows)
		time.Sleep(5 * time.Millisecond)
	}
	if len(beforeFlows.Flows) < 2 {
		t.Fatalf("expected 2 prior flows before wait, got %d", len(beforeFlows.Flows))
	}

	// Capture a loopback flow and verify /api/wait + /api/inspect with UI token.
	waitDone := make(chan waitResult, 1)
	go func() {
		var result waitResult
		temp.call("POST", "/api/wait", map[string]any{"after_seq": beforeFlows.Seq, "timeout_ms": 3000, "max_events": 10}, &result)
		waitDone <- result
	}()

	req, _ := http.NewRequest("GET", httpOrigin.URL+"/temp-capture-check?api_key=query-secret", nil)
	req.Header.Set("Authorization", "Bearer header-secret")
	capRes, err := proxyClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if got := responseText(capRes); !strings.Contains(got, "temp-loopback-ok") {
		t.Fatalf("unexpected loopback proxy response: %q", got)
	}

	waited := <-waitDone
	if waited.Timeout || len(waited.Events) == 0 {
		t.Fatalf("POST /api/wait did not observe temporary capture flow: %+v", waited)
	}

	// Find the HTTP loopback flow ID.
	var tempFlows page
	temp.call("GET", "/api/flows", nil, &tempFlows)
	var targetFlowID int64
	for _, f := range tempFlows.Flows {
		if strings.HasPrefix(f.Path, "/temp-capture-check") {
			targetFlowID = f.ID
			break
		}
	}
	if targetFlowID == 0 {
		t.Fatalf("temporary flow not found in /api/flows: %+v", tempFlows.Flows)
	}

	// Verify POST /api/inspect works with UI token and redacts sensitive fields.
	var inspected inspectFlowResult
	temp.call("POST", "/api/inspect", map[string]any{
		"id":                       targetFlowID,
		"include_path":             true,
		"include_query":            true,
		"include_request_headers":  true,
		"include_response_headers": true,
		"include_response_body":    true,
	}, &inspected)
	if !inspected.ContentAllowed || inspected.ResponseBody == nil || inspected.ResponseBody.Text == nil {
		t.Fatalf("POST /api/inspect missing response body: %+v", inspected)
	}
	if !strings.Contains(*inspected.ResponseBody.Text, "temp-loopback-ok") || strings.Contains(*inspected.ResponseBody.Text, "secret-body-token") {
		t.Fatalf("POST /api/inspect body unexpected or unredacted: %q", *inspected.ResponseBody.Text)
	}
	if inspected.RequestHeaders == nil || strings.Contains(fmt.Sprint(inspected.RequestHeaders.Headers), "header-secret") {
		t.Fatalf("POST /api/inspect leaked Authorization header: %+v", inspected.RequestHeaders)
	}

	// Clear temporary flows and verify only temporary flows are cleared.
	temp.call("POST", "/api/flows/clear", nil, nil)
	temp.call("GET", "/api/flows", nil, &tempFlows)
	if len(tempFlows.Flows) != 0 {
		t.Fatalf("temporary flows were not cleared: %+v", tempFlows.Flows)
	}

	// Stop temporary capture and verify its temporary subdirectory is removed.
	temp.stop()
	if remaining := listTempSessionDirs(t, dir); len(remaining) != 0 {
		t.Fatalf("temporary session dirs left behind after exit: %v", remaining)
	}

	// Verify every permanent file in --data-dir remained completely untouched.
	if !bytes.Equal(readFile("ca-identity.pem"), origCAIdentity) {
		t.Fatal("ca-identity.pem was modified")
	}
	if !bytes.Equal(readFile("ca-cert.pem"), origCACert) {
		t.Fatal("ca-cert.pem was modified")
	}
	if !bytes.Equal(readFile("settings.json"), origSettings) {
		t.Fatal("permanent settings.json was modified")
	}
	if !bytes.Equal(readFile("rules.json"), origRules) {
		t.Fatal("permanent rules.json was modified")
	}
	if !bytes.Equal(readFile("runtime.json"), []byte(staleRuntime)) {
		t.Fatal("permanent runtime.json was modified or deleted")
	}
	if !bytes.Equal(readFile("tokens.json"), []byte(staleTokensContent)) {
		t.Fatal("permanent tokens.json was modified or deleted")
	}
	if !bytes.Equal(readFile("mcp-token.json"), origMCPToken) {
		t.Fatal("permanent mcp-token.json was modified")
	}
	if !bytes.Equal(readFile(filepath.Join("mock", "permanent.txt")), origMock) {
		t.Fatal("permanent mock file was modified")
	}
	afterBodyEntries, err := os.ReadDir(filepath.Join(dir, "bodies"))
	if err != nil {
		t.Fatal(err)
	}
	if len(afterBodyEntries) != len(origBodyFiles) {
		t.Fatalf("permanent bodies count changed: got %d, want %d", len(afterBodyEntries), len(origBodyFiles))
	}
	for _, e := range afterBodyEntries {
		if !bytes.Equal(readFile(filepath.Join("bodies", e.Name())), origBodyFiles[e.Name()]) {
			t.Fatalf("permanent body %s was modified", e.Name())
		}
	}

	// Start normal mode again and verify original history, rules, settings, and MCP token still work.
	restarted := startLocalTapWithConfig(t, Config{Dir: dir})
	if restarted.tokens.MCP != normalMCPToken {
		t.Fatal("permanent MCP token was not preserved after temporary session")
	}
	var restoredSettings Settings
	restarted.call("GET", "/api/settings", nil, &restoredSettings)
	if !restoredSettings.Paused || restoredSettings.StorageMB != 64 || restoredSettings.Theme != "dark" || !restoredSettings.MCPEnabled || !slices.Equal(restoredSettings.BypassHosts, []string{"permanent-bypass.invalid"}) {
		t.Fatalf("permanent settings changed after temporary session: %+v", restoredSettings)
	}
	var restoredRules Rules
	restarted.call("GET", "/api/rules", nil, &restoredRules)
	if len(restoredRules.Groups) != 1 || restoredRules.Groups[0].ID != "perm" || restoredRules.Values["secret_val"] != "do-not-leak" {
		t.Fatalf("permanent rules changed after temporary session: %+v", restoredRules)
	}
	var restoredFlows page
	restarted.call("GET", "/api/flows", nil, &restoredFlows)
	if len(restoredFlows.Flows) != 1 || restoredFlows.Flows[0].Path != "/permanent-flow" {
		t.Fatalf("permanent flows changed after temporary session: %+v", restoredFlows.Flows)
	}
	mcpRes, mcpBody := restarted.request("POST", "/mcp", normalMCPToken, mcpPing)
	if mcpRes.StatusCode != http.StatusOK {
		t.Fatalf("normal mode /mcp stopped working after temporary session: %d %s", mcpRes.StatusCode, mcpBody)
	}
}

func TestTemporaryCaptureCleanupWithoutNoRuntimeFileAndOnStartupError(t *testing.T) {
	t.Run("default runtime files stay inside temp subdir and vanish on exit", func(t *testing.T) {
		dir := t.TempDir()
		const existingRuntime = "{\"pid\":12345}\n"
		const existingTokens = "{\"ui\":\"1111\",\"mcp\":\"2222\"}\n"
		if err := os.WriteFile(filepath.Join(dir, "runtime.json"), []byte(existingRuntime), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "tokens.json"), []byte(existingTokens), 0600); err != nil {
			t.Fatal(err)
		}

		temp := startTemporaryTap(t, Config{Dir: dir, Upstream: "direct", NoRuntimeFile: false})
		tempDirs := listTempSessionDirs(t, dir)
		if len(tempDirs) != 1 {
			t.Fatalf("expected 1 temp subdir, got %v", tempDirs)
		}
		for _, name := range []string{"runtime.json", "tokens.json", "settings.json", "flows.sqlite"} {
			if _, err := os.Stat(filepath.Join(tempDirs[0], name)); err != nil {
				t.Fatalf("expected %s inside temp subdir: %v", name, err)
			}
		}
		if _, err := os.Stat(filepath.Join(tempDirs[0], "mcp-token.json")); !os.IsNotExist(err) {
			t.Fatalf("mcp-token.json should not be created in temporary mode: %v", err)
		}
		var tempTokens credentials
		if err := loadJSON(filepath.Join(tempDirs[0], "tokens.json"), &tempTokens); err != nil {
			t.Fatal(err)
		}
		if tempTokens.UI != temp.ready.UIToken || tempTokens.MCP != "" {
			t.Fatalf("unexpected temp tokens.json: %+v", tempTokens)
		}
		temp.stop()

		if remaining := listTempSessionDirs(t, dir); len(remaining) != 0 {
			t.Fatalf("temp subdir leaked: %v", remaining)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "runtime.json")); err != nil || string(got) != existingRuntime {
			t.Fatalf("parent runtime.json changed: %q %v", got, err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "tokens.json")); err != nil || string(got) != existingTokens {
			t.Fatalf("parent tokens.json changed: %q %v", got, err)
		}
	})

	t.Run("startup error cleans up temporary subdir", func(t *testing.T) {
		dir := t.TempDir()
		err := Run(context.Background(), Config{
			Dir:              dir,
			ProxyAddr:        "127.0.0.1:0",
			APIAddr:          "127.0.0.1:0",
			Upstream:         "not-a-valid-upstream",
			TemporaryCapture: true,
		})
		if err == nil {
			t.Fatal("expected invalid upstream error")
		}
		if remaining := listTempSessionDirs(t, dir); len(remaining) != 0 {
			t.Fatalf("temp subdir left behind after startup error: %v", remaining)
		}
	})
}

func TestTemporaryCaptureRecoversMarkedSessionsAndSupportsSuffixBypass(t *testing.T) {
	dir := t.TempDir()
	orphan := filepath.Join(dir, temporaryPrefix+"interrupted")
	unrelated := filepath.Join(dir, temporaryPrefix+"untouched")
	for _, path := range []string{orphan, unrelated} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "fixture"), []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(orphan, temporaryMarker), nil, 0600); err != nil {
		t.Fatal(err)
	}
	session := startTemporaryTap(t, Config{Dir: dir, Upstream: "direct", TemporaryCapture: true, Bypass: []string{".Example.com"}})
	defer session.stop()
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("interrupted capture still present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(unrelated, "fixture")); err != nil {
		t.Fatal(err)
	}
	patterns, err := normalizeBypass([]string{".Example.com", "*.pinned.test"})
	if err != nil {
		t.Fatal(err)
	}
	p := &Proxy{bypass: patterns}
	for host, want := range map[string]bool{"example.com": true, "a.example.com": true, "notexample.com": false, "pinned.test": false, "a.pinned.test": true} {
		if got := p.isBypass(host); got != want {
			t.Errorf("bypass %q = %v", host, got)
		}
	}
}
