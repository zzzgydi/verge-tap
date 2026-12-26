package tap

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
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
	"syscall"
	"testing"
	"time"
)

type localTap struct {
	t       *testing.T
	dir     string
	runtime Runtime
	tokens  credentials
	cancel  context.CancelFunc
	done    chan error
}

func startLocalTap(t *testing.T, dir string) *localTap {
	t.Helper()
	return startLocalTapWithConfig(t, Config{Dir: dir})
}

func startLocalTapWithConfig(t *testing.T, cfg Config) *localTap {
	t.Helper()
	dir := cfg.Dir
	ctx, cancel := context.WithCancel(context.Background())
	l := &localTap{t: t, dir: dir, cancel: cancel, done: make(chan error, 1)}
	go func() { l.done <- Run(ctx, cfg) }()
	t.Cleanup(l.stop)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-l.done:
			l.done = nil
			t.Fatalf("daemon startup: %v", err)
		default:
		}
		if loadJSON(filepath.Join(dir, "runtime.json"), &l.runtime) == nil && l.runtime.APIAddr != "" && loadJSON(filepath.Join(dir, "tokens.json"), &l.tokens) == nil && l.tokens.UI != "" {
			return l
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("daemon did not start")
	return nil
}

func (l *localTap) stop() {
	l.cancel()
	if l.done != nil {
		select {
		case err := <-l.done:
			if err != nil {
				l.t.Errorf("daemon: %v", err)
			}
		case <-time.After(8 * time.Second):
			l.t.Error("daemon did not stop")
		}
		l.done = nil
	}
}

func (l *localTap) request(method, path, token string, data any) (*http.Response, []byte) {
	l.t.Helper()
	var body io.Reader
	if data != nil {
		j, err := json.Marshal(data)
		if err != nil {
			l.t.Fatal(err)
		}
		body = strings.NewReader(string(j))
	}
	req, err := http.NewRequest(method, "http://"+l.runtime.APIAddr+path, body)
	if err != nil {
		l.t.Fatal(err)
	}
	req.Header.Set("X-Tap-Token", token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		l.t.Fatal(err)
	}
	defer res.Body.Close()
	payload, err := io.ReadAll(res.Body)
	if err != nil {
		l.t.Fatal(err)
	}
	return res, payload
}

func (l *localTap) call(method, path string, data any, dst any) {
	l.t.Helper()
	res, raw := l.request(method, path, l.tokens.UI, data)
	if res.StatusCode >= 300 {
		l.t.Fatalf("%s %s: %d %s", method, path, res.StatusCode, raw)
	}
	if dst != nil {
		if err := json.Unmarshal(raw, dst); err != nil {
			l.t.Fatalf("%s %s: %v", method, path, err)
		}
	}
}

func (l *localTap) through() *http.Client {
	proxy, _ := url.Parse("http://" + l.runtime.ProxyAddr)
	transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
	l.t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport, Timeout: 5 * time.Second}
}

func responseText(res *http.Response) string {
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return string(body)
}

func TestWhistleOperatorsAndCapture(t *testing.T) {
	l := startLocalTap(t, t.TempDir())
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Added") != "yes" || r.Header.Get("X-Remove") != "" {
			t.Errorf("upstream header edits: %v", r.Header)
		}
		w.Header().Set("X-Remove", "secret")
		_, _ = io.WriteString(w, "original")
	}))
	defer upstream.Close()
	mock := filepath.Join(l.dir, "mock")
	if err := os.MkdirAll(mock, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mock, "sample.txt"), []byte("file mock"), 0600); err != nil {
		t.Fatal(err)
	}
	symlinked := true
	if err := os.Symlink(filepath.Join(l.dir, "settings.json"), filepath.Join(mock, "escape.txt")); err != nil {
		const privilegeNotHeld = syscall.Errno(1314) // ERROR_PRIVILEGE_NOT_HELD
		if runtime.GOOS != "windows" || !errors.Is(err, privilegeNotHeld) {
			t.Fatal(err)
		}
		t.Log("symlink escape check unavailable without Windows link privileges")
		symlinked = false
	}
	input := Rules{
		Groups: []RuleGroup{
			{"a", "forward", true, "# operator first\nreqHeaders://{request} /case # comment\n/case " + upstream.URL + "/new"},
			{"b", "mock", true, "/case resBody://{body} resHeaders://{response} statusCode://203 resDelay://40\n/file file:///mock/sample.txt\n/escape file:///mock/escape.txt\n/inline resBody://(a # b) " + upstream.URL},
			{"c", "disabled", false, "/case statusCode://409"},
		}, Values: map[string]string{"body": "from values", "request": `{"X-Added":"yes","X-Remove":null}`, "response": `{"X-Added":"reply","X-Remove":null}`},
	}
	// Use a dedicated origin for the inline-body rule to isolate request header assertions.
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "original") }))
	defer fallback.Close()
	input.Groups[1].Source = strings.Replace(input.Groups[1].Source, "/inline resBody://(a # b) "+upstream.URL, "/inline resBody://(a # b) "+fallback.URL, 1)
	l.call("PUT", "/api/rules", input, nil)
	client := l.through()
	req, _ := http.NewRequest("GET", "http://unused.invalid/case/child", nil)
	req.Header.Set("X-Remove", "yes")
	before := time.Now()
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if text := responseText(res); text != "from values" || res.StatusCode != 203 || res.Header.Get("X-Added") != "reply" || res.Header.Get("X-Remove") != "" || time.Since(before) < 40*time.Millisecond {
		t.Fatalf("unexpected reply %d %q %v", res.StatusCode, text, res.Header)
	}
	for route, want := range map[string]string{"file": "file mock", "inline": "a # b"} {
		r, err := client.Get("http://unused.invalid/" + route)
		if err != nil {
			t.Fatal(err)
		}
		if got := responseText(r); got != want {
			t.Fatalf("%s: %q", route, got)
		}
	}
	wantFlows := 3
	if symlinked {
		wantFlows = 4
		r, err := client.Get("http://unused.invalid/escape")
		if err != nil {
			t.Fatal(err)
		}
		if body := responseText(r); r.StatusCode != 502 {
			t.Fatalf("escaped mock root: %s", body)
		}
	}
	var page page
	deadline := time.Now().Add(3 * time.Second)
	for len(page.Flows) < wantFlows && time.Now().Before(deadline) {
		l.call("GET", "/api/flows?kind=matched", nil, &page)
		time.Sleep(time.Millisecond)
	}
	if len(page.Flows) != wantFlows {
		t.Fatalf("captured %d flows, want %d", len(page.Flows), wantFlows)
	}
	caseFlow := page.Flows[slices.IndexFunc(page.Flows, func(s Summary) bool { return strings.HasPrefix(s.Path, "/case") })]
	if len(caseFlow.MatchedRules) != 6 || caseFlow.MatchedRules[0].Group != "forward" || caseFlow.MatchedRules[2].Group != "mock" {
		t.Fatalf("rule metadata: %v", caseFlow.MatchedRules)
	}
	request, _ := http.NewRequest("GET", fmt.Sprintf("http://%s/api/events?after_seq=0&kind=matched", l.runtime.APIAddr), nil)
	request.Header.Set("X-Tap-Token", l.tokens.UI)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	events, err := http.DefaultClient.Do(request.WithContext(ctx))
	if err != nil {
		t.Fatal(err)
	}
	defer events.Body.Close()
	buffer := make([]byte, 4096)
	var content string
	for !strings.Contains(content, `"matched_rules"`) {
		n, err := events.Body.Read(buffer)
		if err != nil {
			t.Fatal(err)
		}
		content += string(buffer[:n])
	}
	if !strings.Contains(content, "event: flow") {
		t.Fatalf("unexpected SSE: %s", content)
	}
}

func TestMockRuleVirtualRoot(t *testing.T) {
	op, err := compileOperation("file:///mock/sub/demo.json", "test", 1, nil)
	if err != nil || op.value != filepath.Join("sub", "demo.json") {
		t.Fatalf("virtual mock path = %q, err = %v", op.value, err)
	}
	for _, rule := range []string{"file:///mock/../settings.json", "file:///mock//outside"} {
		if _, err := compileOperation(rule, "test", 1, nil); err == nil {
			t.Errorf("accepted %q", rule)
		}
	}
}

func TestRulePatterns(t *testing.T) {
	target, _ := url.Parse("https://api.example.com:443/v1/data?q=1")
	for _, pattern := range []string{"*.example.com/v1", "/v1/", "/^https:\\/\\/api\\.example/", "https://api.example.com:443/v1", "$https://api.example.com:443/v1/data?q=1"} {
		match, err := compilePattern(pattern)
		if err != nil {
			t.Fatalf("pattern %s: %v", pattern, err)
		}
		if _, ok := match(target); !ok {
			t.Fatalf("pattern %s did not match", pattern)
		}
	}
	other, _ := url.Parse("https://api.example.com/v10/data")
	for _, pattern := range []string{"/v1", "/v1/"} {
		match, err := compilePattern(pattern)
		if err != nil {
			t.Fatalf("pattern %s: %v", pattern, err)
		}
		if _, ok := match(other); ok {
			t.Fatalf("path prefix %s matched a different segment", pattern)
		}
	}
	match, _ := compilePattern("$https://api.example.com/v1/data")
	if _, ok := match(target); ok {
		t.Fatal("exact pattern matched query")
	}
	for _, line := range []string{`/api\/[()]/ statusCode://200`, `/token=['"][a-z]+['"]/i statusCode://200`} {
		if _, err := compileRules(Rules{Groups: []RuleGroup{{"re", "regex", true, line}}}); err != nil {
			t.Fatalf("regex rule %s: %v", line, err)
		}
	}
	for _, pattern := range []string{"/x file://../../secret", "/x resBody://{missing}", "/x reqHeaders://(Bad Header:x)"} {
		_, err := compileRules(Rules{Groups: []RuleGroup{{"a", "bad", true, pattern}}})
		if err == nil {
			t.Fatalf("accepted %s", pattern)
		}
	}
}

func waitPending(t *testing.T, l *localTap) pendingBreak {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		var pending []pendingBreak
		l.call("GET", "/api/breakpoints/pending", nil, &pending)
		if len(pending) > 0 {
			return pending[0]
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("breakpoint did not suspend")
	return pendingBreak{}
}

func TestBreakpointsAndComposer(t *testing.T) {
	l := startLocalTap(t, t.TempDir())
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		body, _ := io.ReadAll(r.Body)
		_, _ = fmt.Fprintf(w, "%s %s %s %s", r.Method, r.URL.Path, r.Header.Get("X-Edit"), body)
	}))
	defer upstream.Close()
	rules := Rules{Groups: []RuleGroup{{"g", "points", true, "/edit break://request\n/changed break://response"}}, Breakpoints: []Breakpoint{{"b", "/abort", "response", true}, {"c", "/disable", "response", true}}}
	l.call("PUT", "/api/rules", rules, nil)
	client := l.through()
	type reply struct {
		status int
		text   string
		err    error
	}
	send := func(path string) <-chan reply {
		received := make(chan reply, 1)
		go func() {
			r, err := client.Get(upstream.URL + path)
			if err != nil {
				received <- reply{err: err}
				return
			}
			received <- reply{status: r.StatusCode, text: responseText(r)}
		}()
		return received
	}
	// The response rule is bound to the original request's matched rules.
	received := send("/edit")
	hit := waitPending(t, l)
	data := "changed body"
	l.call("POST", "/api/breakpoints/pending/"+hit.ID+"/resume", edit{Method: "POST", URL: upstream.URL + "/changed", Headers: http.Header{"X-Edit": []string{"edited"}}, Body: &data}, nil)
	if r := <-received; r.err != nil || r.status != 200 || r.text != "POST /changed edited changed body" {
		t.Fatalf("edited request: %+v", r)
	}
	received = send("/changed")
	hit = waitPending(t, l)
	data = "edited response"
	l.call("POST", "/api/breakpoints/pending/"+hit.ID+"/resume", edit{Status: 202, Body: &data}, nil)
	if r := <-received; r.err != nil || r.status != 202 || r.text != data {
		t.Fatalf("edited response: %+v", r)
	}
	received = send("/abort")
	hit = waitPending(t, l)
	l.call("POST", "/api/breakpoints/pending/"+hit.ID+"/abort", nil, nil)
	if r := <-received; r.err != nil || r.status != 403 {
		t.Fatalf("aborted: %+v", r)
	}
	received = send("/disable")
	_ = waitPending(t, l)
	rules.Breakpoints[1].Enabled = false
	l.call("PUT", "/api/rules", rules, nil)
	if r := <-received; r.err != nil || r.status != 200 {
		t.Fatalf("released: %+v", r)
	}
	ctx, cancel := context.WithCancel(context.Background())
	canceled := make(chan error, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, "GET", upstream.URL+"/abort", nil)
		r, err := client.Do(req)
		if r != nil {
			r.Body.Close()
		}
		canceled <- err
	}()
	_ = waitPending(t, l)
	cancel()
	if err := <-canceled; err == nil {
		t.Fatal("canceled client received response")
	}
	var pending []pendingBreak
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		l.call("GET", "/api/breakpoints/pending", nil, &pending)
		if len(pending) == 0 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if len(pending) != 0 {
		t.Fatal("canceled request left pending")
	}
	var composed struct {
		ID int64 `json:"flow_id"`
	}
	l.call("POST", "/api/compose", edit{Method: "POST", URL: upstream.URL + "/compose", Body: &data}, &composed)
	var detail Flow
	l.call("GET", fmt.Sprintf("/api/flows/%d", composed.ID), nil, &detail)
	if detail.Method != "POST" || detail.Path != "/compose" || detail.ReqSize != int64(len(data)) {
		t.Fatalf("bad compose capture: %+v", detail)
	}
	r, _ := l.request("POST", "/api/compose", l.tokens.UI, edit{URL: "http://localhost:" + strings.Split(l.runtime.ProxyAddr, ":")[1] + "/"})
	if r.StatusCode != 400 {
		t.Errorf("compose allowed loop: %d", r.StatusCode)
	}
}

func TestBreakpointTimeout(t *testing.T) {
	c := &controls{breaks: newBreakpoints(30 * time.Millisecond)}
	rules := &ruleSet{}
	c.rules.Store(rules)
	before := time.Now()
	if _, err := c.intercept(context.Background(), rules, pendingBreak{Stage: "request"}); err != nil || time.Since(before) < 30*time.Millisecond {
		t.Fatalf("timeout: %v", err)
	}
	if pending, _, _ := c.breaks.snapshot(); len(pending) != 0 {
		t.Fatal("breakpoint still pending")
	}
}

func TestReviewFixes(t *testing.T) {
	t.Run("inspectBodyTimeout", func(t *testing.T) {
		pr, pw := io.Pipe()
		defer pw.Close()
		before := time.Now()
		_, preview, err := inspectBody(context.Background(), pr, 32, "", 40*time.Millisecond, nil)
		if err == nil || preview != nil || time.Since(before) < 40*time.Millisecond {
			t.Fatalf("expected preview timeout, got err=%v preview=%v elapsed=%v", err, preview, time.Since(before))
		}
	})

	t.Run("publishRulesAtomic", func(t *testing.T) {
		c := &controls{breaks: newBreakpoints(2 * time.Second)}
		oldRules := &ruleSet{}
		newRules := &ruleSet{}
		c.rules.Store(oldRules)

		oldDone := make(chan error, 1)
		go func() {
			_, err := c.intercept(context.Background(), oldRules, pendingBreak{Stage: "request"})
			oldDone <- err
		}()
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if list, _, _ := c.breaks.snapshot(); len(list) == 1 {
				break
			}
			time.Sleep(time.Millisecond)
		}

		c.publishRules(newRules)
		if err := <-oldDone; err != nil {
			t.Fatalf("old waiter err: %v", err)
		}

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		newDone := make(chan error, 1)
		go func() {
			_, err := c.intercept(ctx, newRules, pendingBreak{Stage: "request"})
			newDone <- err
		}()
		deadline = time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if list, _, _ := c.breaks.snapshot(); len(list) == 1 {
				break
			}
			time.Sleep(time.Millisecond)
		}
		if list, _, _ := c.breaks.snapshot(); len(list) != 1 {
			t.Fatalf("expected new waiter to stay pending, got %d", len(list))
		}
		cancel()
		<-newDone
	})

	t.Run("ownListenerNormalizedPort", func(t *testing.T) {
		u, err := url.Parse("http://127.0.0.1:08888/")
		if err != nil {
			t.Fatal(err)
		}
		if err := isOwnListener(context.Background(), u, []string{"127.0.0.1:8888"}); err == nil {
			t.Fatal("leading-zero port bypassed own-listener check")
		}
		normalized, err := targetURL("http://127.0.0.1:08888/test")
		if err != nil || normalized.Host != "127.0.0.1:8888" {
			t.Fatalf("targetURL did not normalize port: %v %v", normalized, err)
		}
	})

	t.Run("mapRemoteSuffixAndQuery", func(t *testing.T) {
		l := startLocalTap(t, t.TempDir())
		var gotURI string
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotURI = r.URL.RequestURI()
			_, _ = io.WriteString(w, "ok")
		}))
		defer upstream.Close()
		input := Rules{Groups: []RuleGroup{{"m", "map", true, "http://api.example.com/v1 " + upstream.URL + "/mock?env=dev"}}}
		l.call("PUT", "/api/rules", input, nil)
		res, err := l.through().Get("http://api.example.com/v1/users/42?active=1")
		if err != nil {
			t.Fatal(err)
		}
		if responseText(res) != "ok" || gotURI != "/mock/users/42?env=dev&active=1" {
			t.Fatalf("unexpected forwarded URI: %q", gotURI)
		}
	})

	t.Run("breakpointRewriteSnapshotAndCurl", func(t *testing.T) {
		l := startLocalTap(t, t.TempDir())
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "rewritten")
		}))
		defer target.Close()
		l.call("PUT", "/api/rules", Rules{Groups: []RuleGroup{{"b", "break", true, "/orig break://request"}}}, nil)
		done := make(chan error, 1)
		go func() {
			res, err := l.through().Get("http://orig.invalid/orig?old=1")
			if err == nil {
				_ = responseText(res)
			}
			done <- err
		}()
		hit := waitPending(t, l)
		body := `{"secret":true}`
		l.call("POST", "/api/breakpoints/pending/"+hit.ID+"/resume", edit{
			Method:  "POST",
			URL:     target.URL + "/rewritten?new=2",
			Headers: http.Header{"Authorization": []string{"Bearer target-token"}},
			Body:    &body,
		}, nil)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		var page page
		for deadline := time.Now().Add(2 * time.Second); len(page.Flows) == 0 && time.Now().Before(deadline); {
			l.call("GET", "/api/flows", nil, &page)
			time.Sleep(5 * time.Millisecond)
		}
		if len(page.Flows) != 1 {
			t.Fatalf("expected 1 flow, got %d", len(page.Flows))
		}
		f := page.Flows[0]
		if f.Method != "POST" || f.Path != "/rewritten?new=2" || "http://"+f.Host != target.URL {
			t.Fatalf("flow snapshot mismatch: %+v", f)
		}
		res, raw := l.request("GET", fmt.Sprintf("/api/flows/%d/curl", f.ID), l.tokens.UI, nil)
		if res.StatusCode != 200 {
			t.Fatalf("curl status %d: %s", res.StatusCode, raw)
		}
		curlText := string(raw)
		if !strings.Contains(curlText, "--request 'POST'") || !strings.Contains(curlText, target.URL+"/rewritten?new=2") || strings.Contains(curlText, "orig.invalid") {
			t.Fatalf("curl mixed pre/post rewrite snapshot: %s", curlText)
		}
	})
}

func TestSettingsPersistenceAndMCP(t *testing.T) {
	dir := t.TempDir()
	l := startLocalTap(t, dir)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "upstream proxy") }))
	defer upstream.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "direct origin") }))
	defer origin.Close()
	input := Rules{Groups: []RuleGroup{{"p", "proxy", true, "/mapped proxy://" + strings.TrimPrefix(upstream.URL, "http://")}}}
	l.call("PUT", "/api/rules", input, nil)
	client := l.through()
	check := func(path, want string) {
		t.Helper()
		r, err := client.Get(origin.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		if got := responseText(r); got != want {
			t.Errorf("want %q, got %q", want, got)
		}
	}
	l.call("PATCH", "/api/settings", map[string]any{"upstream_mode": "direct"}, nil)
	check("/", "direct origin")
	check("/mapped", "upstream proxy")
	l.call("PATCH", "/api/settings", map[string]any{"upstream_mode": "explicit", "upstream_url": upstream.URL, "theme": "dark", "storage_mb": 64}, nil)
	check("/", "upstream proxy")
	l.call("PATCH", "/api/settings", map[string]any{"upstream_mode": "direct", "bypass_hosts": []string{"127.0.0.1"}}, nil)
	check("/mapped", "direct origin")
	l.call("PATCH", "/api/settings", map[string]any{"paused": true}, nil)
	check("/", "direct origin")
	req := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"}
	checkMCP := func(token string, code int) {
		t.Helper()
		res, body := l.request("POST", "/mcp", token, req)
		if res.StatusCode != code {
			t.Fatalf("MCP %d: %s", res.StatusCode, body)
		}
	}
	checkMCP(l.tokens.MCP, 200)
	l.call("PATCH", "/api/settings", map[string]bool{"mcp_enabled": false}, nil)
	checkMCP(l.tokens.MCP, 401)
	l.call("PATCH", "/api/settings", map[string]bool{"mcp_enabled": true}, nil)
	var rotated struct {
		Token string `json:"mcp_token"`
	}
	l.call("POST", "/api/settings/mcp/rotate-token", nil, &rotated)
	checkMCP(l.tokens.MCP, 401)
	checkMCP(rotated.Token, 200)
	checkMCP(l.tokens.UI, 401)
	for _, file := range []string{"settings.json", "tokens.json", "rules.json"} {
		checkPrivateFile(t, filepath.Join(dir, file))
	}
	l.stop()
	l = startLocalTap(t, dir)
	var persisted Settings
	l.call("GET", "/api/settings", nil, &persisted)
	if !persisted.Paused || persisted.StorageMB != 64 || !persisted.MCPEnabled || persisted.Theme != "dark" || persisted.UpstreamMode != "direct" || !slices.Equal(persisted.BypassHosts, []string{"127.0.0.1"}) {
		t.Fatalf("settings not persisted: %+v", persisted)
	}
	checkMCP(rotated.Token, 200)
}

func TestAppManagedSessionCleanup(t *testing.T) {
	dir := t.TempDir()
	cli := startLocalTap(t, dir)
	cli.stop()
	app := startLocalTapWithConfig(t, Config{Dir: dir, AppManaged: true})
	if app.tokens.MCP != cli.tokens.MCP || app.tokens.UI == cli.tokens.UI {
		t.Fatal("App did not reuse the MCP token and rotate the UI token")
	}
	var rotated struct {
		Token string `json:"mcp_token"`
	}
	app.call("POST", "/api/settings/mcp/rotate-token", nil, &rotated)
	app.stop()
	for _, file := range []string{"runtime.json", "tokens.json"} {
		if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
			t.Fatalf("%s remains after App shutdown: %v", file, err)
		}
	}
	restarted := startLocalTap(t, dir)
	if restarted.tokens.MCP != rotated.Token || restarted.tokens.UI == app.tokens.UI {
		t.Fatal("restart did not reuse the rotated MCP token and rotate the UI token")
	}
}

func TestHTTPSBypassHotUpdate(t *testing.T) {
	l := startLocalTap(t, t.TempDir())
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "direct TLS") }))
	defer origin.Close()
	roots := x509.NewCertPool()
	roots.AddCert(origin.Certificate())
	proxy, _ := url.Parse("http://" + l.runtime.ProxyAddr)
	transport := &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	test := func(bypassed bool) {
		t.Helper()
		r, err := client.Get(origin.URL)
		if !bypassed {
			if err == nil {
				r.Body.Close()
				t.Fatal("client accepted the Tap leaf instead of the origin leaf")
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if text := responseText(r); text != "direct TLS" {
			t.Fatalf("unexpected TLS response: %s", text)
		}
	}
	l.call("PATCH", "/api/settings", map[string]any{"upstream_mode": "direct"}, nil)
	test(false)
	l.call("PATCH", "/api/settings", map[string]any{"bypass_hosts": []string{"127.0.0.1"}}, nil)
	test(true)
	l.call("PATCH", "/api/settings", map[string]any{"bypass_hosts": []string{}}, nil)
	test(false)
}
