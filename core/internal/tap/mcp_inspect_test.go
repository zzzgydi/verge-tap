package tap

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type rpcEnvelope struct {
	JSONRPC string `json:"jsonrpc"`
	ID      any    `json:"id"`
	Result  struct {
		StructuredContent json.RawMessage `json:"structuredContent"`
		Tools             []struct {
			Name string `json:"name"`
		} `json:"tools"`
	} `json:"result"`
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func callMCPTool(t *testing.T, handler http.Handler, host, token, name string, args any) (int, rpcEnvelope, string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      name,
			"arguments": args,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(payload))
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	handler.ServeHTTP(rr, req)
	var env rpcEnvelope
	_ = json.Unmarshal(rr.Body.Bytes(), &env)
	return rr.Code, env, rr.Body.String()
}

func callMCPMethod(t *testing.T, handler http.Handler, host, token, method string, params any) (int, rpcEnvelope, string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	if err != nil {
		t.Fatal(err)
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/mcp", bytes.NewReader(payload))
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	handler.ServeHTTP(rr, req)
	var env rpcEnvelope
	_ = json.Unmarshal(rr.Body.Bytes(), &env)
	return rr.Code, env, rr.Body.String()
}

func mustInspectResult(t *testing.T, env rpcEnvelope, raw string) inspectFlowResult {
	t.Helper()
	if env.Error != nil {
		t.Fatalf("unexpected RPC error: %+v raw=%s", env.Error, raw)
	}
	var out inspectFlowResult
	if err := json.Unmarshal(env.Result.StructuredContent, &out); err != nil {
		t.Fatalf("decode inspect result: %v raw=%s", err, raw)
	}
	return out
}

func commitSyntheticFlow(t *testing.T, s *Store, f Flow, reqBody, resBody []byte) int64 {
	t.Helper()
	c := s.Begin(f)
	if c == nil {
		t.Fatal("Begin returned nil")
	}
	if len(reqBody) > 0 {
		s.Add(c, 0, reqBody)
	}
	if len(resBody) > 0 {
		s.Add(c, 1, resBody)
	}
	done := make(chan captureResult, 1)
	c.result = done
	s.Finish(c)
	res := <-done
	if res.err != nil {
		t.Fatalf("commit synthetic flow: %v", res.err)
	}
	return res.id
}

func gzipBytes(t *testing.T, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestMCPInspectDefaultDeniedAndOldTokenBoundary(t *testing.T) {
	dir := t.TempDir()
	// Persist an old MCP token before daemon startup to verify legacy tokens stay metadata-only by default.
	oldToken := "1111111111111111111111111111111111111111111111111111111111111111"
	if err := os.WriteFile(filepath.Join(dir, "mcp-token.json"), []byte(`{"mcp":"`+oldToken+`"}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	readyR, readyW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{
			Dir:           dir,
			ProxyPort:     0,
			APIPort:       0,
			Upstream:      "direct",
			NoRuntimeFile: true,
			ReadyJSON:     readyW,
			Version:       "test",
		})
	}()
	var ready readyMessage
	if err := json.NewDecoder(readyR).Decode(&ready); err != nil {
		cancel()
		t.Fatalf("read ready json: %v", err)
	}
	_ = readyR.Close()
	_ = readyW.Close()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run exited with error: %v", err)
		}
	})

	if ready.MCPToken != oldToken {
		t.Fatalf("expected persisted legacy mcp token %q, got %q", oldToken, ready.MCPToken)
	}

	// Send one synthetic loopback request through the proxy.
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "sid=super-secret-cookie")
		_, _ = io.WriteString(w, `{"ok":true,"secret":"top-secret-value"}`)
	}))
	defer origin.Close()

	tr := &http.Transport{Proxy: http.ProxyURL(mustURL(t, "http://"+ready.ProxyAddr))}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest("POST", origin.URL+"/private/path?token=query-secret", strings.NewReader(`{"api_key":"req-secret"}`))
	req.Header.Set("Authorization", "Bearer header-secret")
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(res.Body)
	res.Body.Close()

	mcpCall := func(method string, params any) rpcEnvelope {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		hreq, _ := http.NewRequest("POST", "http://"+ready.APIAddr+"/mcp", bytes.NewReader(body))
		hreq.Header.Set("Content-Type", "application/json")
		hreq.Header.Set("Authorization", "Bearer "+oldToken)
		hres, err := (&http.Client{Timeout: 5 * time.Second}).Do(hreq)
		if err != nil {
			t.Fatal(err)
		}
		defer hres.Body.Close()
		raw, _ := io.ReadAll(hres.Body)
		if hres.StatusCode != 200 {
			t.Fatalf("expected 200, got %d: %s", hres.StatusCode, raw)
		}
		var env rpcEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal mcp reply: %v raw=%s", err, raw)
		}
		return env
	}

	// Verify tools/list advertises both tap_inspect_flow and tap_wait_events.
	listEnv := mcpCall("tools/list", map[string]any{})
	var hasInspect, hasWait bool
	for _, tool := range listEnv.Result.Tools {
		if tool.Name == "tap_inspect_flow" {
			hasInspect = true
		}
		if tool.Name == "tap_wait_events" {
			hasWait = true
		}
	}
	if !hasInspect || !hasWait {
		t.Fatalf("tools/list missing expected tools: inspect=%v wait=%v", hasInspect, hasWait)
	}

	// Wait for captured flow via tap_list_flows.
	var flowID int64
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		env := mcpCall("tools/call", map[string]any{"name": "tap_list_flows", "arguments": map[string]any{}})
		var listed struct {
			Flows []safeFlow `json:"flows"`
		}
		_ = json.Unmarshal(env.Result.StructuredContent, &listed)
		if len(listed.Flows) > 0 {
			flowID = listed.Flows[0].ID
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if flowID == 0 {
		t.Fatal("captured flow never appeared in tap_list_flows")
	}

	// tap_status must report mcp_allow_content: false.
	statusEnv := mcpCall("tools/call", map[string]any{"name": "tap_status", "arguments": map[string]any{}})
	var statusOut struct {
		MCPAllowContent bool `json:"mcp_allow_content"`
	}
	if err := json.Unmarshal(statusEnv.Result.StructuredContent, &statusOut); err != nil || statusOut.MCPAllowContent {
		t.Fatalf("expected mcp_allow_content=false, got %+v err=%v", statusOut, err)
	}

	// Calling tap_inspect_flow with only id returns summary + available metadata and zero content.
	baseEnv := mcpCall("tools/call", map[string]any{"name": "tap_inspect_flow", "arguments": map[string]any{"id": flowID}})
	rawBase := string(baseEnv.Result.StructuredContent)
	out := mustInspectResult(t, baseEnv, rawBase)
	if out.ContentAllowed || out.Path != nil || out.Query != nil || out.RequestHeaders != nil || out.ResponseHeaders != nil || out.RequestBody != nil || out.ResponseBody != nil || out.SSE != nil || out.WS != nil {
		t.Fatalf("unexpected content returned when disabled: %+v", out)
	}
	if !out.Available.Path || !out.Available.Query || out.Available.RequestBodyBytes == 0 || out.Available.ResponseBodyBytes == 0 {
		t.Fatalf("expected available metadata populated: %+v", out.Available)
	}
	for _, leaked := range []string{"private", "secret", "Bearer", "Set-Cookie", "top-secret"} {
		if strings.Contains(rawBase, leaked) {
			t.Fatalf("summary leaked %q: %s", leaked, rawBase)
		}
	}

	// Every include_* switch must be rejected explicitly with -32003 and leak nothing.
	switches := []string{
		"include_path",
		"include_query",
		"include_request_headers",
		"include_response_headers",
		"include_request_body",
		"include_response_body",
		"include_sse",
		"include_ws",
	}
	for _, sw := range switches {
		env := mcpCall("tools/call", map[string]any{
			"name":      "tap_inspect_flow",
			"arguments": map[string]any{"id": flowID, sw: true},
		})
		if env.Error == nil || env.Error.Code != rpcErrPermissionDenied {
			t.Fatalf("switch %s expected -32003 error, got %+v", sw, env.Error)
		}
		if strings.Contains(env.Error.Message, "secret") || strings.Contains(env.Error.Message, "private") {
			t.Fatalf("error message leaked flow content: %q", env.Error.Message)
		}
	}
}

func TestMCPInspectSelectiveIsolationAndRedaction(t *testing.T) {
	s, _, _ := rig(t, nil, nil)
	api := NewAPI(s, Runtime{APIAddr: "127.0.0.1:9999"}, "ui-tok", "mcp-tok")
	api.mcpAllowContent = true

	reqJSON := `{"model":"gpt-test","max_tokens":512,"usage":{"prompt_tokens":42},"auth":{"api_key":"sk-live-secret-12345678901234567890","password":"pw-secret"},"note":"Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3OCJ9.sig12345678901234","pem":"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAsecretkeydata\n-----END RSA PRIVATE KEY-----"}`
	resJSON := `{"id":"resp-1","choices":[{"text":"hello world"}],"credentials":{"session_token":"sess-secret-999"},"usage":{"completion_tokens":18,"total_tokens":60}}`

	id1 := commitSyntheticFlow(t, s, Flow{
		Summary: Summary{
			Method:      "POST",
			Scheme:      "https",
			Host:        "sub.example.com",
			Path:        "/v1/chat/completions?model=gpt-test&api%5Fkey=qs-key-secret&token=qs-tok-secret#access_token=frag-secret",
			Status:      200,
			Protocol:    "HTTP/1.1",
			ContentType: "application/json; charset=utf-8",
		},
		RequestHeaders: http.Header{
			"Content-Type":        {"application/json"},
			"Authorization":       {"Bearer req-header-secret"},
			"Proxy-Authorization": {"Basic c2VjcmV0OnBhc3M="},
			"Cookie":              {"session=cookie-secret"},
			"X-Api-Key":           {"x-api-key-secret"},
			"Referer":             {"https://user:pass-secret@app.example.com/page?sig=ref-sig-secret&ok=1"},
			"X-Custom-Note":       {"prefix Bearer inline-hdr-secret suffix"},
		},
		RequestTrailers: http.Header{
			"X-Req-Trailer":   {"ok-trailer"},
			"X-Trailer-Token": {"trailer-secret"},
		},
		ResponseHeaders: http.Header{
			"Content-Type":     {"application/json; charset=utf-8"},
			"Content-Encoding": {"gzip"},
			"Set-Cookie":       {"sid=set-cookie-secret; HttpOnly"},
			"Location":         {"https://next.example.com/cb?code=loc-code-secret&step=2"},
			"X-Request-Id":     {"req-123"},
		},
		UpstreamProtocol: "HTTP/2.0",
		Error:            `Get "https://secret-sub.example.com/hidden/url?token=err-tok-secret": context deadline exceeded`,
	}, []byte(reqJSON), gzipBytes(t, []byte(resJSON)))

	id2 := commitSyntheticFlow(t, s, Flow{
		Summary: Summary{
			Method:      "GET",
			Scheme:      "https",
			Host:        "other.example.com",
			Path:        "/second",
			Status:      200,
			Protocol:    "HTTP/1.1",
			ContentType: "text/plain",
		},
	}, nil, []byte("second-flow-payload"))

	// 1. Default inspect with only id: no content sections, sanitized error.
	_, env, raw := callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{"id": id1})
	out := mustInspectResult(t, env, raw)
	if !out.ContentAllowed || out.Path != nil || out.Query != nil || out.RequestHeaders != nil || out.ResponseHeaders != nil || out.RequestBody != nil || out.ResponseBody != nil || out.SSE != nil || out.WS != nil {
		t.Fatalf("empty flags must return summary only: %+v", out)
	}
	if out.Error != "timeout" || strings.Contains(out.Error, "hidden") || strings.Contains(out.Error, "err-tok-secret") {
		t.Fatalf("error field leaked URL or token: %q", out.Error)
	}

	// 2. include_path ONLY: no query, no headers, no bodies.
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{"id": id1, "include_path": true})
	out = mustInspectResult(t, env, raw)
	if out.Path == nil || out.Path.Status != "ok" || out.Path.Value != "/v1/chat/completions" {
		t.Fatalf("bad path section: %+v", out.Path)
	}
	if out.Query != nil || out.RequestHeaders != nil || out.ResponseHeaders != nil || out.RequestBody != nil || out.ResponseBody != nil {
		t.Fatalf("include_path leaked extra sections: %s", raw)
	}

	// 3. include_query ONLY: redacted query, no path, no fragment.
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{"id": id1, "include_query": true})
	out = mustInspectResult(t, env, raw)
	if out.Path != nil || out.Query == nil || out.Query.Status != "ok" {
		t.Fatalf("bad query section: %+v", out)
	}
	if !strings.Contains(out.Query.Value, "model=gpt-test") ||
		!strings.Contains(out.Query.Value, "api%5Fkey=[REDACTED]") ||
		!strings.Contains(out.Query.Value, "token=[REDACTED]") ||
		strings.Contains(out.Query.Value, "secret") ||
		strings.Contains(out.Query.Value, "/v1/chat") {
		t.Fatalf("query redaction or isolation failed: %q", out.Query.Value)
	}

	// 4. include_request_headers ONLY.
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{"id": id1, "include_request_headers": true})
	out = mustInspectResult(t, env, raw)
	if out.RequestHeaders == nil || out.ResponseHeaders != nil || out.RequestBody != nil || out.ResponseBody != nil {
		t.Fatalf("request_headers isolation failed: %s", raw)
	}
	for _, sensitive := range []string{"Authorization", "Proxy-Authorization", "Cookie", "X-Api-Key"} {
		if got := out.RequestHeaders.Headers[sensitive]; len(got) != 1 || got[0] != "[REDACTED]" {
			t.Fatalf("header %s not redacted: %v", sensitive, got)
		}
	}
	if got := out.RequestHeaders.Headers["Referer"][0]; strings.Contains(got, "pass-secret") || strings.Contains(got, "ref-sig-secret") || !strings.Contains(got, "ok=1") {
		t.Fatalf("Referer not sanitized: %q", got)
	}
	if got := out.RequestHeaders.Headers["X-Custom-Note"][0]; strings.Contains(got, "inline-hdr-secret") || !strings.Contains(got, "Bearer [REDACTED]") {
		t.Fatalf("inline header token not scrubbed: %q", got)
	}
	if out.RequestHeaders.Trailers["X-Req-Trailer"][0] != "ok-trailer" || out.RequestHeaders.Trailers["X-Trailer-Token"][0] != "[REDACTED]" {
		t.Fatalf("request trailers not redacted: %+v", out.RequestHeaders.Trailers)
	}

	// 5. include_response_headers ONLY.
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{"id": id1, "include_response_headers": true})
	out = mustInspectResult(t, env, raw)
	if out.ResponseHeaders == nil || out.RequestHeaders != nil || out.ResponseBody != nil {
		t.Fatalf("response_headers isolation failed: %s", raw)
	}
	if out.ResponseHeaders.Headers["Set-Cookie"][0] != "[REDACTED]" || out.ResponseHeaders.Headers["X-Request-Id"][0] != "req-123" {
		t.Fatalf("response headers mismatch: %+v", out.ResponseHeaders.Headers)
	}
	if loc := out.ResponseHeaders.Headers["Location"][0]; strings.Contains(loc, "loc-code-secret") || !strings.Contains(loc, "step=2") {
		t.Fatalf("Location header not sanitized: %q", loc)
	}

	// 6. include_request_body ONLY: nested JSON redaction + numeric LLM token counts preserved + no response/headers/path.
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{"id": id1, "include_request_body": true})
	out = mustInspectResult(t, env, raw)
	if out.RequestBody == nil || out.ResponseBody != nil || out.RequestHeaders != nil || out.ResponseHeaders != nil || out.Path != nil || out.Query != nil {
		t.Fatalf("request_body isolation failed: %s", raw)
	}
	if out.RequestBody.Status != "ok" || out.RequestBody.Text == nil || out.RequestBody.NextOffset != nil {
		t.Fatalf("unexpected request_body status: %+v", out.RequestBody)
	}
	text := *out.RequestBody.Text
	for _, secret := range []string{"sk-live-secret", "pw-secret", "eyJhbGci", "secretkeydata", "sig123456"} {
		if strings.Contains(text, secret) {
			t.Fatalf("request body leaked %q: %s", secret, text)
		}
	}
	for _, keep := range []string{`"model":"gpt-test"`, `"max_tokens":512`, `"prompt_tokens":42`} {
		if !strings.Contains(text, keep) {
			t.Fatalf("request body lost safe field %q: %s", keep, text)
		}
	}

	// 7. include_response_body ONLY: gzip auto-decoded + redacted + zero confirmation when switching to id2.
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{"id": id1, "include_response_body": true})
	out = mustInspectResult(t, env, raw)
	if out.ResponseBody == nil || out.RequestBody != nil || out.ResponseBody.Status != "ok" || out.ResponseBody.Text == nil {
		t.Fatalf("unexpected response_body: %+v", out)
	}
	if strings.Contains(*out.ResponseBody.Text, "sess-secret-999") || !strings.Contains(*out.ResponseBody.Text, `"hello world"`) || !strings.Contains(*out.ResponseBody.Text, `"total_tokens":60`) {
		t.Fatalf("response body redaction mismatch: %s", *out.ResponseBody.Text)
	}

	// Switch directly to second flow without any confirmation token.
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{"id": id2, "include_response_body": true})
	out = mustInspectResult(t, env, raw)
	if out.ResponseBody == nil || out.ResponseBody.Status != "ok" || *out.ResponseBody.Text != "second-flow-payload" {
		t.Fatalf("second flow inspect failed: %+v", out.ResponseBody)
	}
}

func TestMCPInspectRedactBeforePaginationAndUTF8Boundary(t *testing.T) {
	s, _, _ := rig(t, nil, nil)
	api := NewAPI(s, Runtime{APIAddr: "127.0.0.1:9999"}, "ui-tok", "mcp-tok")
	api.mcpAllowContent = true

	// Craft payload >20 KiB with multi-byte UTF-8 and secrets positioned across 16 KiB and small page boundaries.
	prefix := strings.Repeat("诊断中文数据ab", 1100) // ~22 KB
	secretKey := "sk-boundary-secret-0123456789abcdef9999"
	secretJWT := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.boundarySig9876543210"
	body := fmt.Sprintf(`{"a_prefix":"%s","b_api_key":"%s","c_note":"Bearer %s","d_tail":"结束完成"}`, prefix, secretKey, secretJWT)

	id := commitSyntheticFlow(t, s, Flow{
		Summary: Summary{
			Method:      "POST",
			Scheme:      "https",
			Host:        "api.example.com",
			Path:        "/v1/paginated",
			Status:      200,
			ContentType: "application/json",
		},
		RequestHeaders: http.Header{"Content-Type": {"application/json"}},
	}, []byte(body), nil)

	// Paginate with small adversarial page size (97 bytes) AND default 16 KiB.
	for _, pageSize := range []int{97, 16384} {
		var offset int64
		var combined strings.Builder
		pages := 0
		for {
			_, env, raw := callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
				"id":                   id,
				"include_request_body": true,
				"max_body_bytes":       pageSize,
				"request_body_offset":  offset,
			})
			out := mustInspectResult(t, env, raw)
			sec := out.RequestBody
			if sec == nil || sec.Text == nil {
				t.Fatalf("page %d missing text: %+v", pages, sec)
			}
			if !utf8.ValidString(*sec.Text) {
				t.Fatalf("page %d split UTF-8 rune", pages)
			}
			for _, forbidden := range []string{secretKey, "boundary-secret", secretJWT, "boundarySig"} {
				if strings.Contains(*sec.Text, forbidden) {
					t.Fatalf("page %d leaked %q", pages, forbidden)
				}
			}
			combined.WriteString(*sec.Text)
			pages++
			if sec.HasMore {
				if sec.Status != "more" || sec.NextOffset == nil || *sec.NextOffset <= offset {
					t.Fatalf("invalid continuation on page %d: %+v", pages, sec)
				}
				offset = *sec.NextOffset
			} else {
				if sec.Status != "ok" || sec.NextOffset != nil {
					t.Fatalf("final page must be ok without next_offset: %+v", sec)
				}
				break
			}
		}
		full := combined.String()
		if pages < 2 {
			t.Fatalf("expected multiple pages for pageSize=%d, got %d", pageSize, pages)
		}
		if !strings.Contains(full, `"b_api_key":"[REDACTED]"`) || !strings.Contains(full, `"d_tail":"结束完成"`) {
			t.Fatalf("reconstructed sanitized body missing expected markers")
		}
		for _, forbidden := range []string{secretKey, "boundary-secret", secretJWT, "boundarySig"} {
			if strings.Contains(full, forbidden) {
				t.Fatalf("concatenated pages reconstructed secret %q", forbidden)
			}
		}
	}

	// Out-of-range offset and mid-UTF-8 rune offset must return -32602.
	_, env, _ := callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                   id,
		"include_request_body": true,
		"request_body_offset":  999999,
	})
	if env.Error == nil || env.Error.Code != -32602 {
		t.Fatalf("expected -32602 for out-of-range offset, got %+v", env.Error)
	}

	// Find a non-ASCII rune offset to test mid-rune rejection.
	_, firstEnv, raw := callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                   id,
		"include_request_body": true,
		"max_body_bytes":       128,
	})
	firstText := *mustInspectResult(t, firstEnv, raw).RequestBody.Text
	midRuneOffset := int64(strings.Index(firstText, "诊")) + 1
	_, env, _ = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                   id,
		"include_request_body": true,
		"request_body_offset":  midRuneOffset,
	})
	if env.Error == nil || env.Error.Code != -32602 {
		t.Fatalf("expected -32602 for mid-UTF-8 offset %d, got %+v", midRuneOffset, env.Error)
	}
}

func TestMCPInspectSSEAndWSPaginationAndRedaction(t *testing.T) {
	s, _, _ := rig(t, nil, nil)
	api := NewAPI(s, Runtime{APIAddr: "127.0.0.1:9999"}, "ui-tok", "mcp-tok")
	api.mcpAllowContent = true

	sseID := commitSyntheticFlow(t, s, Flow{
		Summary: Summary{
			Method:      "POST",
			Scheme:      "https",
			Host:        "stream.example.com",
			Path:        "/events",
			Status:      200,
			ContentType: "text/event-stream",
			IsSSE:       true,
			SSECount:    5,
		},
		Events: []SSEEvent{
			{Offset: 10, Event: "meta", ID: "1", Data: `{"access_token":"sse-secret-1","step":1}`},
			{Offset: 20, Event: "delta", ID: "2", Data: `Bearer sse-secret-2 hello`},
			{Offset: 30, Event: "delta", ID: "3", Data: `{"text":"chunk-3"}`},
			{Offset: 40, Event: "delta", ID: "4", Data: `{"text":"chunk-4"}`},
			{Offset: 50, Event: "done", ID: "5", Data: `[DONE]`},
		},
	}, nil, nil)

	var sseOffset int
	var collected []inspectSSEEvent
	for {
		_, env, raw := callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
			"id":          sseID,
			"include_sse": true,
			"sse_offset":  sseOffset,
			"max_events":  2,
		})
		out := mustInspectResult(t, env, raw)
		if out.SSE == nil || out.RequestBody != nil || out.ResponseBody != nil || out.WS != nil {
			t.Fatalf("SSE isolation failed: %s", raw)
		}
		collected = append(collected, out.SSE.Events...)
		if out.SSE.HasMore {
			if out.SSE.Status != "more" || out.SSE.NextOffset == nil {
				t.Fatalf("expected next_sse_offset: %+v", out.SSE)
			}
			sseOffset = *out.SSE.NextOffset
		} else {
			if out.SSE.Status != "ok" || out.SSE.NextOffset != nil {
				t.Fatalf("expected final ok without next_sse_offset: %+v", out.SSE)
			}
			break
		}
	}
	if len(collected) != 5 {
		t.Fatalf("expected 5 SSE events, got %d", len(collected))
	}
	if strings.Contains(collected[0].Data, "sse-secret-1") || !strings.Contains(collected[0].Data, "[REDACTED]") {
		t.Fatalf("SSE event 0 not redacted: %q", collected[0].Data)
	}
	if strings.Contains(collected[1].Data, "sse-secret-2") || !strings.Contains(collected[1].Data, "Bearer [REDACTED] hello") {
		t.Fatalf("SSE event 1 not redacted: %q", collected[1].Data)
	}

	// WebSocket flow with Core's "utf8" encoding and a binary frame.
	wsID := commitSyntheticFlow(t, s, Flow{
		Summary: Summary{
			Method:       "GET",
			Scheme:       "wss",
			Host:         "ws.example.com",
			Path:         "/socket",
			Status:       101,
			Protocol:     "HTTP/1.1 / WebSocket",
			IsWebSocket:  true,
			WSFrameCount: 3,
		},
	}, nil, nil)

	frames := []WSFrame{
		{Seq: 1, Direction: "send", Opcode: "text", Size: 40, Offset: 5, Preview: `{"token":"ws-secret-1","msg":"hi"}`, Encoding: "utf8"},
		{Seq: 2, Direction: "recv", Opcode: "binary", Size: 16, Offset: 10, Preview: "AQIDBA==", Encoding: "base64"},
		{Seq: 3, Direction: "recv", Opcode: "text", Size: 20, Offset: 15, Preview: `{"reply":"world"}`, Encoding: "utf8"},
	}
	for _, fr := range frames {
		enc, _ := json.Marshal(fr)
		if _, err := s.db.Exec("INSERT INTO ws_frames VALUES (?,?,?)", wsID, fr.Seq, enc); err != nil {
			t.Fatal(err)
		}
	}

	var afterSeq int64
	var wsCollected []inspectWSFrame
	for {
		_, env, raw := callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
			"id":           wsID,
			"include_ws":   true,
			"ws_after_seq": afterSeq,
			"max_frames":   2,
		})
		out := mustInspectResult(t, env, raw)
		if out.WS == nil {
			t.Fatalf("missing ws section: %s", raw)
		}
		wsCollected = append(wsCollected, out.WS.Frames...)
		if out.WS.HasMore {
			if out.WS.Status != "more" || out.WS.NextAfterSeq == nil {
				t.Fatalf("missing next_ws_after_seq: %+v", out.WS)
			}
			afterSeq = *out.WS.NextAfterSeq
		} else {
			if out.WS.Status != "ok" || out.WS.NextAfterSeq != nil {
				t.Fatalf("unexpected final ws status: %+v", out.WS)
			}
			break
		}
	}
	if len(wsCollected) != 3 {
		t.Fatalf("expected 3 ws frames, got %d", len(wsCollected))
	}
	if wsCollected[0].Binary || wsCollected[0].PayloadPreview == nil || strings.Contains(*wsCollected[0].PayloadPreview, "ws-secret-1") || !strings.Contains(*wsCollected[0].PayloadPreview, `"msg":"hi"`) {
		t.Fatalf("utf8 ws frame 1 broken: %+v", wsCollected[0])
	}
	if !wsCollected[1].Binary || wsCollected[1].PayloadPreview != nil {
		t.Fatalf("binary ws frame 2 must omit preview: %+v", wsCollected[1])
	}
	if wsCollected[2].Binary || wsCollected[2].PayloadPreview == nil || *wsCollected[2].PayloadPreview != `{"reply":"world"}` {
		t.Fatalf("utf8 ws frame 3 broken: %+v", wsCollected[2])
	}
}

func TestMCPInspectStatusesBudgetAndErrors(t *testing.T) {
	s, _, _ := rig(t, nil, nil)
	api := NewAPI(s, Runtime{APIAddr: "127.0.0.1:9999"}, "ui-tok", "mcp-tok")
	api.mcpAllowContent = true

	// 1. Empty flow (no query, no body, no SSE/WS).
	emptyID := commitSyntheticFlow(t, s, Flow{
		Summary: Summary{Method: "GET", Scheme: "https", Host: "empty.example.com", Path: "/empty", Status: 204},
	}, nil, nil)
	_, env, raw := callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                    emptyID,
		"include_query":         true,
		"include_request_body":  true,
		"include_response_body": true,
		"include_sse":           true,
		"include_ws":            true,
	})
	out := mustInspectResult(t, env, raw)
	if out.Query.Status != "empty" || out.RequestBody.Status != "empty" || out.ResponseBody.Status != "empty" || out.SSE.Status != "empty" || out.WS.Status != "empty" {
		t.Fatalf("expected all empty statuses: %+v", out)
	}

	// 2. Active (pending) SSE flow with no written body or events yet.
	pendingID := commitSyntheticFlow(t, s, Flow{
		Summary: Summary{Method: "POST", Scheme: "https", Host: "live.example.com", Path: "/stream", Status: 200, Active: true, IsSSE: true, ContentType: "text/event-stream"},
	}, nil, nil)
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                    pendingID,
		"include_response_body": true,
		"include_sse":           true,
	})
	out = mustInspectResult(t, env, raw)
	if out.ResponseBody.Status != "pending" || out.SSE.Status != "pending" {
		t.Fatalf("expected pending statuses: body=%+v sse=%+v", out.ResponseBody, out.SSE)
	}

	// 3. Binary body -> unsupported, metadata only, no text.
	binID := commitSyntheticFlow(t, s, Flow{
		Summary:         Summary{Method: "GET", Scheme: "https", Host: "cdn.example.com", Path: "/img.png", Status: 200, ContentType: "image/png"},
		ResponseHeaders: http.Header{"Content-Type": {"image/png"}},
	}, nil, []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00})
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                    binID,
		"include_response_body": true,
	})
	out = mustInspectResult(t, env, raw)
	if out.ResponseBody.Status != "unsupported" || !out.ResponseBody.Binary || out.ResponseBody.Text != nil || out.ResponseBody.ContentType != "image/png" || out.ResponseBody.CapturedSize != 9 {
		t.Fatalf("expected binary unsupported metadata: %+v", out.ResponseBody)
	}

	// 4. Unsupported Content-Encoding -> unsupported without leaking raw header value.
	badEncID := commitSyntheticFlow(t, s, Flow{
		Summary:         Summary{Method: "GET", Scheme: "https", Host: "enc.example.com", Path: "/enc", Status: 200, ContentType: "text/plain"},
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}, "Content-Encoding": {"secret-custom-codec"}},
	}, nil, []byte("opaque"))
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                    badEncID,
		"include_response_body": true,
	})
	out = mustInspectResult(t, env, raw)
	if out.ResponseBody.Status != "unsupported" || strings.Contains(out.ResponseBody.Reason, "secret-custom-codec") {
		t.Fatalf("bad unsupported encoding response: %+v", out.ResponseBody)
	}

	// 5. Missing body file on disk -> explicit read_error without filesystem path leak.
	missingFileID := commitSyntheticFlow(t, s, Flow{
		Summary:         Summary{Method: "GET", Scheme: "https", Host: "disk.example.com", Path: "/gone", Status: 200, ContentType: "text/plain"},
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
	}, nil, []byte("will be removed"))
	_, missingName, err := s.get(context.Background(), missingFileID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.bodyPath(missingName, 1)); err != nil {
		t.Fatal(err)
	}
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                    missingFileID,
		"include_response_body": true,
	})
	out = mustInspectResult(t, env, raw)
	if out.ResponseBody.Status != "read_error" || out.ResponseBody.Error == "" || strings.Contains(out.ResponseBody.Error, s.dir) {
		t.Fatalf("expected safe read_error for missing file: %+v", out.ResponseBody)
	}

	// 6. Corrupted gzip -> explicit read_error.
	badGzipID := commitSyntheticFlow(t, s, Flow{
		Summary:         Summary{Method: "GET", Scheme: "https", Host: "gz.example.com", Path: "/badgz", Status: 200, ContentType: "application/json"},
		ResponseHeaders: http.Header{"Content-Type": {"application/json"}, "Content-Encoding": {"gzip"}},
	}, nil, []byte("not-a-valid-gzip-stream"))
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                    badGzipID,
		"include_response_body": true,
	})
	out = mustInspectResult(t, env, raw)
	if out.ResponseBody.Status != "read_error" || out.ResponseBody.Error == "" {
		t.Fatalf("expected read_error for corrupt gzip: %+v", out.ResponseBody)
	}

	// 7. Capture-truncated JSON body -> text-level redaction + status "truncated" + reason.
	truncJSON := `{"ok":true,"api_key":"sk-truncated-secret-value`
	truncID := commitSyntheticFlow(t, s, Flow{
		Summary:         Summary{Method: "POST", Scheme: "https", Host: "trunc.example.com", Path: "/trunc", Status: 200, ContentType: "application/json"},
		ResponseHeaders: http.Header{"Content-Type": {"application/json"}},
	}, nil, []byte(truncJSON))
	// Mark response body as truncated in DB to simulate capture truncation.
	if _, err := s.db.Exec(`UPDATE flows SET detail=json_set(CAST(detail AS TEXT),'$.response_body.truncated',json('true')) WHERE seq=?`, truncID); err != nil {
		t.Fatal(err)
	}
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                    truncID,
		"include_response_body": true,
	})
	out = mustInspectResult(t, env, raw)
	if out.ResponseBody.Status != "truncated" || !out.ResponseBody.Truncated || out.ResponseBody.Reason == "" || out.ResponseBody.Text == nil {
		t.Fatalf("expected truncated status with reason: %+v", out.ResponseBody)
	}
	if strings.Contains(*out.ResponseBody.Text, "sk-truncated-secret-value") || !strings.Contains(*out.ResponseBody.Text, "[REDACTED]") {
		t.Fatalf("truncated JSON leaked secret: %q", *out.ResponseBody.Text)
	}

	// 8. NDJSON and form-urlencoded redaction.
	ndjson := "{\"step\":1,\"token\":\"nd-secret-1\"}\n{\"step\":2,\"text\":\"ok\"}"
	formBody := "grant_type=client_credentials&client_secret=form-secret-2&scope=read"
	ndID := commitSyntheticFlow(t, s, Flow{
		Summary:         Summary{Method: "POST", Scheme: "https", Host: "nd.example.com", Path: "/nd", Status: 200, ContentType: "application/x-ndjson"},
		RequestHeaders:  http.Header{"Content-Type": {"application/x-www-form-urlencoded"}},
		ResponseHeaders: http.Header{"Content-Type": {"application/x-ndjson"}},
	}, []byte(formBody), []byte(ndjson))
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                    ndID,
		"include_request_body":  true,
		"include_response_body": true,
	})
	out = mustInspectResult(t, env, raw)
	if strings.Contains(*out.RequestBody.Text, "form-secret-2") || !strings.Contains(*out.RequestBody.Text, "client_secret=[REDACTED]") {
		t.Fatalf("form-urlencoded not redacted: %q", *out.RequestBody.Text)
	}
	if strings.Contains(*out.ResponseBody.Text, "nd-secret-1") || !strings.Contains(*out.ResponseBody.Text, `"text":"ok"`) {
		t.Fatalf("NDJSON not redacted: %q", *out.ResponseBody.Text)
	}

	// 9. Total response budget exhaustion (64 KiB cap across request_body + response_body + SSE): must NOT fake EOF.
	bigReq := strings.Repeat("R", 50<<10)
	bigRes := strings.Repeat("S", 50<<10)
	bigID := commitSyntheticFlow(t, s, Flow{
		Summary:         Summary{Method: "POST", Scheme: "https", Host: "big.example.com", Path: "/big", Status: 200, ContentType: "text/plain", IsSSE: true, SSECount: 2},
		RequestHeaders:  http.Header{"Content-Type": {"text/plain"}},
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
		Events: []SSEEvent{
			{Offset: 10, Event: "message", Data: "sse-1"},
			{Offset: 20, Event: "message", Data: "sse-2"},
		},
	}, []byte(bigReq), []byte(bigRes))
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                    bigID,
		"include_request_body":  true,
		"include_response_body": true,
		"include_sse":           true,
		"max_body_bytes":        65536,
	})
	out = mustInspectResult(t, env, raw)
	if !out.BudgetExhausted {
		t.Fatalf("expected top-level budget_exhausted=true")
	}
	if out.ResponseBody.Status != "more" || !out.ResponseBody.HasMore || !out.ResponseBody.BudgetExhausted || out.ResponseBody.NextOffset == nil {
		t.Fatalf("response_body budget exhaustion must report status=more and next_offset: %+v", out.ResponseBody)
	}
	if out.SSE.Status != "more" || !out.SSE.HasMore || !out.SSE.BudgetExhausted || out.SSE.NextOffset == nil || *out.SSE.NextOffset != 0 {
		t.Fatalf("sse budget exhaustion must report status=more and next_sse_offset=0: %+v", out.SSE)
	}
	// Follow-up call for SSE succeeds cleanly.
	_, env, raw = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":          bigID,
		"include_sse": true,
		"sse_offset":  *out.SSE.NextOffset,
	})
	out = mustInspectResult(t, env, raw)
	if out.SSE.Status != "ok" || len(out.SSE.Events) != 2 {
		t.Fatalf("SSE follow-up after budget exhaustion failed: %+v", out.SSE)
	}

	// 10. Parameter validation errors.
	for _, badArgs := range []map[string]any{
		{},
		{"id": 0},
		{"id": -1},
		{"id": emptyID, "unknown_flag": true},
		{"id": emptyID, "max_body_bytes": -1},
		{"id": emptyID, "max_body_bytes": 65537},
		{"id": emptyID, "request_body_offset": -1},
		{"id": emptyID, "sse_offset": -1},
		{"id": emptyID, "max_events": 51},
		{"id": emptyID, "ws_after_seq": -1},
		{"id": emptyID, "max_frames": 51},
	} {
		_, env, _ := callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", badArgs)
		if env.Error == nil || env.Error.Code != -32602 {
			t.Fatalf("args %+v expected -32602, got %+v", badArgs, env.Error)
		}
	}

	// 11. Cleared history must return flow not found, never switch to another flow.
	if err := s.Clear(context.Background()); err != nil {
		t.Fatal(err)
	}
	_ = commitSyntheticFlow(t, s, Flow{
		Summary: Summary{Method: "GET", Scheme: "https", Host: "new.example.com", Path: "/after-clear", Status: 200},
	}, nil, []byte("new"))
	_, env, _ = callMCPTool(t, api, "127.0.0.1:9999", "mcp-tok", "tap_inspect_flow", map[string]any{
		"id":                    emptyID,
		"include_response_body": true,
	})
	if env.Error == nil || env.Error.Code != -32602 || env.Error.Message != "flow not found" {
		t.Fatalf("expected flow not found after clear, got %+v", env.Error)
	}
}

func TestMCPInspectLoopbackProxyEndToEnd(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	readyR, readyW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, Config{
			Dir:             dir,
			ProxyPort:       0,
			APIPort:         0,
			Upstream:        "direct",
			NoRuntimeFile:   true,
			ReadyJSON:       readyW,
			Version:         "test",
			MCPAllowContent: true,
		})
	}()
	var ready readyMessage
	if err := json.NewDecoder(readyR).Decode(&ready); err != nil {
		cancel()
		t.Fatalf("read ready json: %v", err)
	}
	_ = readyR.Close()
	_ = readyW.Close()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run exited with error: %v", err)
		}
	})

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: delta\ndata: {\"token\":\"e2e-sse-secret\",\"text\":\"hello\"}\n\n")
		w.(http.Flusher).Flush()
		fmt.Fprint(w, "event: done\ndata: [DONE]\n\n")
	}))
	defer origin.Close()

	tr := &http.Transport{Proxy: http.ProxyURL(mustURL(t, "http://"+ready.ProxyAddr))}
	defer tr.CloseIdleConnections()
	req, _ := http.NewRequest("POST", origin.URL+"/v1/chat?api_key=e2e-qs-secret&stream=true", strings.NewReader(`{"secret":"e2e-req-secret","prompt":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer e2e-auth-secret")
	res, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(res.Body)
	res.Body.Close()

	mcpCall := func(name string, args any) (rpcEnvelope, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": name, "arguments": args},
		})
		hreq, _ := http.NewRequest("POST", "http://"+ready.APIAddr+"/mcp", bytes.NewReader(body))
		hreq.Header.Set("Content-Type", "application/json")
		hreq.Header.Set("Authorization", "Bearer "+ready.MCPToken)
		hres, err := (&http.Client{Timeout: 5 * time.Second}).Do(hreq)
		if err != nil {
			t.Fatal(err)
		}
		defer hres.Body.Close()
		raw, _ := io.ReadAll(hres.Body)
		if hres.StatusCode != 200 {
			t.Fatalf("expected 200, got %d: %s", hres.StatusCode, raw)
		}
		var env rpcEnvelope
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("unmarshal: %v raw=%s", err, raw)
		}
		return env, string(raw)
	}

	// Wait until flow finishes capturing.
	var flowID int64
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		env, _ := mcpCall("tap_list_flows", map[string]any{})
		var listed struct {
			Flows []safeFlow `json:"flows"`
		}
		_ = json.Unmarshal(env.Result.StructuredContent, &listed)
		if len(listed.Flows) > 0 && !listed.Flows[0].Active {
			flowID = listed.Flows[0].ID
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if flowID == 0 {
		t.Fatal("e2e SSE flow did not finish")
	}

	env, raw := mcpCall("tap_inspect_flow", map[string]any{
		"id":                      flowID,
		"include_path":            true,
		"include_query":           true,
		"include_request_headers": true,
		"include_request_body":    true,
		"include_sse":             true,
	})
	out := mustInspectResult(t, env, raw)
	if !out.ContentAllowed || out.Path.Value != "/v1/chat" || !strings.Contains(out.Query.Value, "api_key=[REDACTED]") || !strings.Contains(out.Query.Value, "stream=true") {
		t.Fatalf("e2e path/query mismatch: %+v %+v", out.Path, out.Query)
	}
	if out.RequestHeaders.Headers["Authorization"][0] != "[REDACTED]" {
		t.Fatalf("e2e auth header leaked: %+v", out.RequestHeaders)
	}
	if out.RequestBody.Text == nil || strings.Contains(*out.RequestBody.Text, "e2e-req-secret") || !strings.Contains(*out.RequestBody.Text, `"prompt":"hi"`) {
		t.Fatalf("e2e request body mismatch: %+v", out.RequestBody)
	}
	if len(out.SSE.Events) != 2 || strings.Contains(out.SSE.Events[0].Data, "e2e-sse-secret") || !strings.Contains(out.SSE.Events[0].Data, `"text":"hello"`) {
		t.Fatalf("e2e SSE events mismatch: %+v", out.SSE)
	}

	// Verify tap_wait_events is wired in mcp.go tools/call and returns immediately for completed flow.
	waitEnv, waitRaw := mcpCall("tap_wait_events", map[string]any{
		"flow_id":    flowID,
		"until":      "completed",
		"timeout_ms": 1000,
	})
	if waitEnv.Error != nil {
		t.Fatalf("tap_wait_events dispatch failed: %+v raw=%s", waitEnv.Error, waitRaw)
	}
	var waitOut waitResult
	if err := json.Unmarshal(waitEnv.Result.StructuredContent, &waitOut); err != nil || waitOut.Snapshot == nil || waitOut.Snapshot.ID != flowID || waitOut.Snapshot.Active {
		t.Fatalf("unexpected tap_wait_events result: %+v err=%v", waitOut, err)
	}
}
