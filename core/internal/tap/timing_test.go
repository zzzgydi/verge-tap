package tap

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func waitFlowDetail(t *testing.T, s *Store, id int64, pred func(Flow) bool) Flow {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		wake := s.wake()
		f, _, err := s.get(ctx, id)
		if err == nil && pred(f) {
			return f
		}
		select {
		case <-wake:
		case <-ctx.Done():
			f, _, _ := s.get(context.Background(), id)
			t.Fatalf("timed out waiting for flow %d condition; last=%+v timing=%+v", id, f.Summary, f.Timing)
		}
	}
}

func waitFirstFlow(t *testing.T, s *Store) Flow {
	t.Helper()
	p := getPage(t, s, 1)
	f, _, err := s.get(context.Background(), p.Flows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestTimingDirectHTTPNewAndReused(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "hello timing")
	}))
	defer origin.Close()

	s, _, proxyURL := rig(t, nil, nil)
	client := &http.Client{
		Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL)},
		Timeout:   5 * time.Second,
	}
	defer client.Transport.(*http.Transport).CloseIdleConnections()

	doGet := func() {
		t.Helper()
		res, err := client.Get(origin.URL + "/ping")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 200 || string(body) != "hello timing" {
			t.Fatalf("unexpected reply %d %q: %v", res.StatusCode, body, err)
		}
	}

	doGet()
	p1 := getPage(t, s, 1)
	f1, _, err := s.get(context.Background(), p1.Flows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if f1.Timing == nil {
		t.Fatal("missing timing on first direct HTTP request")
	}
	tm1 := f1.Timing
	if tm1.TransportMode != transportModeDirect {
		t.Fatalf("transport_mode = %q, want %q", tm1.TransportMode, transportModeDirect)
	}
	if tm1.ConnectionReused == nil || *tm1.ConnectionReused {
		t.Fatalf("first request connection_reused = %v, want false", tm1.ConnectionReused)
	}
	if tm1.TCPMS == nil || *tm1.TCPMS < 0 {
		t.Fatalf("expected direct tcp_ms >= 0, got %v", tm1.TCPMS)
	}
	if tm1.TLSMS != nil || tm1.ProxyDNSMS != nil || tm1.ProxyTCPMS != nil || tm1.ProxyConnectUsed != nil || tm1.ProxyConnectMS != nil {
		t.Fatalf("unexpected proxy/tls fields on direct HTTP: %+v", tm1)
	}
	if tm1.ConnReadyAtMS == nil || tm1.RequestSentAtMS == nil || tm1.FirstResponseByteAtMS == nil || tm1.UpstreamHeadersAtMS == nil {
		t.Fatalf("missing request/header milestones: %+v", tm1)
	}
	if tm1.FirstBodyByteMS == nil || tm1.FirstDownstreamWriteAtMS == nil || tm1.BodyEndMS == nil {
		t.Fatalf("missing body/downstream milestones: %+v", tm1)
	}
	if tm1.FirstDownstreamFlushAtMS != nil {
		t.Fatal("observing a short fixed-length reply should not force a flush")
	}
	if tm1.EndReason != endReasonCompleted {
		t.Fatalf("end_reason = %q, want %q", tm1.EndReason, endReasonCompleted)
	}
	if f1.HeadersMS == nil {
		t.Fatal("missing response header timestamp")
	}
	if *tm1.ConnReadyAtMS > *tm1.UpstreamHeadersAtMS || *tm1.UpstreamHeadersAtMS > *f1.HeadersMS || *tm1.FirstBodyByteMS > *tm1.FirstDownstreamWriteAtMS || *tm1.FirstDownstreamWriteAtMS > *tm1.BodyEndMS || *tm1.BodyEndMS > f1.Duration {
		t.Fatalf("non-monotonic unified timestamps: flow.HeadersMS=%d flow.Duration=%d timing=%+v", *f1.HeadersMS, f1.Duration, tm1)
	}

	// Verify JSON encoding keeps 0ms / false pointers and omits nil fields.
	raw, err := json.Marshal(tm1)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if v, ok := fields["connection_reused"]; !ok || v != false {
		t.Fatalf("expected explicit connection_reused=false in json, got %s", raw)
	}
	if _, ok := fields["tcp_ms"]; !ok {
		t.Fatalf("expected tcp_ms in json even when 0, got %s", raw)
	}
	if _, ok := fields["first_body_byte_ms"]; !ok {
		t.Fatalf("expected first_body_byte_ms in json, got %s", raw)
	}
	for _, absent := range []string{"tls_ms", "proxy_connect_ms", "proxy_tcp_ms", "local_mock"} {
		if _, ok := fields[absent]; ok {
			t.Fatalf("expected %s omitted in json, got %s", absent, raw)
		}
	}

	// Second request should reuse the upstream keep-alive connection.
	doGet()
	p2 := getPage(t, s, 2)
	f2, _, err := s.get(context.Background(), p2.Flows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if f2.Timing == nil {
		t.Fatal("missing timing on reused request")
	}
	tm2 := f2.Timing
	if tm2.TransportMode != transportModeDirect {
		t.Fatalf("reused transport_mode = %q, want %q", tm2.TransportMode, transportModeDirect)
	}
	if tm2.ConnectionReused == nil || !*tm2.ConnectionReused {
		t.Fatalf("second request connection_reused = %v, want true", tm2.ConnectionReused)
	}
	if tm2.DNSMS != nil || tm2.TCPMS != nil || tm2.TLSMS != nil || tm2.ProxyConnectUsed != nil || tm2.ProxyConnectMS != nil {
		t.Fatalf("reused request must omit dial phases: %+v", tm2)
	}
	if tm2.ConnReadyAtMS == nil || tm2.UpstreamHeadersAtMS == nil || tm2.FirstBodyByteMS == nil || tm2.BodyEndMS == nil || tm2.EndReason != endReasonCompleted {
		t.Fatalf("missing milestones on reused request: %+v", tm2)
	}
}

func TestTimingDirectHTTPSNewAndReused(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "tls ok")
	}))
	defer origin.Close()

	roots := x509.NewCertPool()
	roots.AddCert(origin.Certificate())
	s, ca, proxyURL := rig(t, roots, nil)

	clientRoots := x509.NewCertPool()
	clientRoots.AddCert(ca.root)
	transport := &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{RootCAs: clientRoots, MinVersion: tls.VersionTLS12},
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

	for i := range 2 {
		res, err := client.Get(origin.URL + fmt.Sprintf("/tls-%d", i))
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 {
			p := getPage(t, s, i+1)
			f, _, _ := s.get(context.Background(), p.Flows[0].ID)
			t.Fatalf("req %d status=%d proto=%s body=%q flow=%+v timing=%+v", i, res.StatusCode, res.Proto, body, f.Summary, f.Timing)
		}
	}

	p := getPage(t, s, 2)
	// list() returns newest first.
	fReused, _, err := s.get(context.Background(), p.Flows[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	fNew, _, err := s.get(context.Background(), p.Flows[1].ID)
	if err != nil {
		t.Fatal(err)
	}

	if fNew.Timing == nil || fNew.Timing.TransportMode != transportModeDirect {
		t.Fatalf("unexpected direct HTTPS timing: %+v", fNew.Timing)
	}
	if fNew.Timing.ConnectionReused == nil || *fNew.Timing.ConnectionReused {
		t.Fatalf("first HTTPS request should not be reused: %+v", fNew.Timing)
	}
	if fNew.Timing.TCPMS == nil || fNew.Timing.TLSMS == nil {
		t.Fatalf("expected direct HTTPS tcp_ms and tls_ms: %+v", fNew.Timing)
	}
	if fNew.Timing.ProxyConnectUsed != nil || fNew.Timing.ProxyTLSMS != nil {
		t.Fatalf("unexpected proxy fields on direct HTTPS: %+v", fNew.Timing)
	}

	if fReused.Timing == nil || fReused.Timing.ConnectionReused == nil || !*fReused.Timing.ConnectionReused {
		t.Fatalf("second HTTPS request should be reused: %+v", fReused.Timing)
	}
	if fReused.Timing.TCPMS != nil || fReused.Timing.TLSMS != nil || fReused.Timing.DNSMS != nil {
		t.Fatalf("reused HTTPS request must omit dial/tls durations: %+v", fReused.Timing)
	}
}

func TestTimingUpstreamProxyHTTPNoConnect(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			t.Errorf("unexpected CONNECT for plain HTTP target")
			http.Error(w, "unexpected connect", 400)
			return
		}
		_, _ = io.WriteString(w, "via http proxy")
	}))
	defer upstream.Close()

	s, _, proxyURL := rig(t, nil, mustURL(t, upstream.URL))
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

	res, err := client.Get("http://target.invalid/plain")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || string(body) != "via http proxy" {
		t.Fatalf("unexpected reply %q: %v", body, err)
	}

	f := waitFirstFlow(t, s)
	if f.Timing == nil {
		t.Fatal("missing timing")
	}
	tm := f.Timing
	if tm.TransportMode != transportModeUpstreamProxy || tm.ProxyScheme != "http" {
		t.Fatalf("got mode=%q scheme=%q", tm.TransportMode, tm.ProxyScheme)
	}
	if tm.ConnectionReused == nil || *tm.ConnectionReused {
		t.Fatalf("expected new upstream proxy conn: %+v", tm)
	}
	if tm.ProxyTCPMS == nil {
		t.Fatalf("expected proxy_tcp_ms on upstream proxy dial: %+v", tm)
	}
	if tm.DNSMS != nil || tm.TCPMS != nil || tm.TLSMS != nil {
		t.Fatalf("target dns/tcp/tls must be nil over plain HTTP proxy: %+v", tm)
	}
	if tm.ProxyConnectUsed != nil || tm.ProxyConnectMS != nil || tm.ProxyConnectStatus != 0 {
		t.Fatalf("plain HTTP over proxy must not report CONNECT: %+v", tm)
	}
	if tm.UpstreamHeadersAtMS == nil || tm.FirstBodyByteMS == nil || tm.EndReason != endReasonCompleted {
		t.Fatalf("missing completion timing: %+v", tm)
	}
}

func startLoopbackConnectProxy(t *testing.T, delay time.Duration, rejectStatus int) *url.URL {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "connect only", http.StatusMethodNotAllowed)
			return
		}
		if delay > 0 {
			time.Sleep(delay)
		}
		if rejectStatus != 0 {
			http.Error(w, "connect rejected", rejectStatus)
			return
		}
		remote, err := net.DialTimeout("tcp", r.Host, 3*time.Second)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			remote.Close()
			return
		}
		defer conn.Close()
		defer remote.Close()
		_, _ = buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n")
		_ = buf.Flush()
		tunnel(&bufferedConn{conn, buf.Reader}, remote)
	}))
	t.Cleanup(server.Close)
	return mustURL(t, server.URL)
}

func TestTimingUpstreamProxyHTTPSRealConnectAndFailure(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "through connect")
	}))
	defer origin.Close()

	roots := x509.NewCertPool()
	roots.AddCert(origin.Certificate())

	t.Run("connect_success_and_reuse", func(t *testing.T) {
		upstreamProxy := startLoopbackConnectProxy(t, 35*time.Millisecond, 0)
		s, ca, proxyURL := rig(t, roots, upstreamProxy)
		clientRoots := x509.NewCertPool()
		clientRoots.AddCert(ca.root)
		transport := &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{RootCAs: clientRoots, MinVersion: tls.VersionTLS12},
		}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

		for range 2 {
			res, err := client.Get(origin.URL + "/connect")
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || string(body) != "through connect" {
				t.Fatalf("unexpected body %q: %v", body, err)
			}
		}

		p := getPage(t, s, 2)
		fReused, _, err := s.get(context.Background(), p.Flows[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		fNew, _, err := s.get(context.Background(), p.Flows[1].ID)
		if err != nil {
			t.Fatal(err)
		}

		tm := fNew.Timing
		if tm == nil || tm.TransportMode != transportModeUpstreamProxy || tm.ProxyScheme != "http" {
			t.Fatalf("unexpected timing: %+v", tm)
		}
		if tm.ConnectionReused == nil || *tm.ConnectionReused {
			t.Fatalf("expected new connection: %+v", tm)
		}
		if tm.DNSMS != nil || tm.TCPMS != nil {
			t.Fatalf("target dns/tcp must stay nil behind proxy: %+v", tm)
		}
		if tm.ProxyTCPMS == nil {
			t.Fatalf("expected proxy_tcp_ms: %+v", tm)
		}
		if tm.ProxyConnectUsed == nil || !*tm.ProxyConnectUsed || tm.ProxyConnectStatus != 200 {
			t.Fatalf("expected real CONNECT 200: %+v", tm)
		}
		if tm.ProxyConnectMS == nil || *tm.ProxyConnectMS < 25 {
			t.Fatalf("expected proxy_connect_ms >= 25ms, got %v (%+v)", tm.ProxyConnectMS, tm)
		}
		if tm.TLSMS == nil || tm.ProxyTLSMS != nil {
			t.Fatalf("expected target tls_ms without proxy_tls_ms: %+v", tm)
		}
		if tm.EndReason != endReasonCompleted {
			t.Fatalf("end_reason = %q, want completed", tm.EndReason)
		}

		tm2 := fReused.Timing
		if tm2 == nil || tm2.ConnectionReused == nil || !*tm2.ConnectionReused {
			t.Fatalf("expected reused tunnel connection: %+v", tm2)
		}
		if tm2.ProxyTCPMS != nil || tm2.ProxyConnectUsed != nil || tm2.ProxyConnectMS != nil || tm2.TLSMS != nil {
			t.Fatalf("reused tunnel must omit dial/connect/tls phases: %+v", tm2)
		}
	})

	t.Run("connect_rejected", func(t *testing.T) {
		upstreamProxy := startLoopbackConnectProxy(t, 10*time.Millisecond, http.StatusBadGateway)
		s, ca, proxyURL := rig(t, roots, upstreamProxy)
		clientRoots := x509.NewCertPool()
		clientRoots.AddCert(ca.root)
		transport := &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: &tls.Config{RootCAs: clientRoots, MinVersion: tls.VersionTLS12},
		}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

		res, err := client.Get(origin.URL + "/rejected")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", res.StatusCode)
		}

		f := waitFirstFlow(t, s)
		if f.Timing == nil {
			t.Fatal("missing timing")
		}
		tm := f.Timing
		if tm.ProxyConnectUsed == nil || !*tm.ProxyConnectUsed || tm.ProxyConnectStatus != 502 || tm.ProxyConnectMS == nil {
			t.Fatalf("expected real CONNECT 502 observation: %+v", tm)
		}
		if tm.TLSMS != nil || tm.UpstreamHeadersAtMS != nil || tm.FirstBodyByteMS != nil {
			t.Fatalf("failed CONNECT must not record TLS or upstream response: %+v", tm)
		}
		if tm.EndReason != endReasonUpstreamError {
			t.Fatalf("end_reason = %q, want %q", tm.EndReason, endReasonUpstreamError)
		}
	})
}

func TestTimingRulesDelayReplaceMockAndBreakpointPreRead(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		body := "origin payload"
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
		_, _ = io.WriteString(w, body)
	}))
	defer origin.Close()

	dir := t.TempDir()
	mockDir := filepath.Join(dir, "mock")
	if err := os.MkdirAll(mockDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mockDir, "local.txt"), []byte("mocked locally"), 0600); err != nil {
		t.Fatal(err)
	}

	tap := startLocalTapWithConfig(t, Config{Dir: dir, VergeRuntime: filepath.Join(dir, "no-verge.json")})
	tap.call(http.MethodPatch, "/api/settings", map[string]any{"upstream_mode": "direct"}, nil)
	originHost := mustURL(t, origin.URL).Host
	rulesText := strings.Join([]string{
		fmt.Sprintf("%s/delay resDelay://60", originHost),
		fmt.Sprintf("%s/replace resBody://(local-replacement)", originHost),
		fmt.Sprintf("%s/mock file:///mock/local.txt", originHost),
		fmt.Sprintf("%s/break break://response", originHost),
		fmt.Sprintf("%s/break-edit break://response", originHost),
		fmt.Sprintf("%s/break-abort break://response", originHost),
	}, "\n")
	tap.call(http.MethodPut, "/api/rules", Rules{Groups: []RuleGroup{{ID: "t", Name: "timing", Enabled: true, Source: rulesText}}}, nil)

	client := tap.through()
	defer client.Transport.(*http.Transport).CloseIdleConnections()

	fetchLatestFlow := func(path string) Flow {
		t.Helper()
		var p page
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			tap.call(http.MethodGet, "/api/flows?limit=20", nil, &p)
			for _, row := range p.Flows {
				if row.Path == path && !row.Active {
					var detail Flow
					tap.call(http.MethodGet, fmt.Sprintf("/api/flows/%d", row.ID), nil, &detail)
					return detail
				}
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("flow for %s not found", path)
		return Flow{}
	}

	t.Run("resdelay_separates_upstream_headers_and_headers_ms", func(t *testing.T) {
		res, err := client.Get(origin.URL + "/delay")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(res.Body)
		res.Body.Close()

		f := fetchLatestFlow("/delay")
		if f.Timing == nil || f.Timing.UpstreamHeadersAtMS == nil {
			t.Fatalf("missing timing: %+v", f.Timing)
		}
		tm := f.Timing
		if tm.RuleDelayMS == nil || *tm.RuleDelayMS < 45 {
			t.Fatalf("expected rule_delay_ms >= 45, got %v", tm.RuleDelayMS)
		}
		if tm.ResponseRulesMS == nil || *tm.ResponseRulesMS < 45 {
			t.Fatalf("expected response_rules_ms >= 45, got %v", tm.ResponseRulesMS)
		}
		if *f.HeadersMS-*tm.UpstreamHeadersAtMS < 45 {
			t.Fatalf("expected post-rule headers_ms (%d) - upstream_headers_at_ms (%d) >= 45", *f.HeadersMS, *tm.UpstreamHeadersAtMS)
		}
		if !tm.LocalResponseEdited || tm.LocalMock || tm.ResponseBodyReplaced {
			t.Fatalf("unexpected local markers: %+v", tm)
		}
		if tm.FirstBodyByteMS == nil || tm.EndReason != endReasonCompleted {
			t.Fatalf("missing body/end fields: %+v", tm)
		}
	})

	t.Run("resbody_replacement_does_not_fake_upstream_body", func(t *testing.T) {
		res, err := client.Get(origin.URL + "/replace")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(body) != "local-replacement" {
			t.Fatalf("body = %q err=%v", body, err)
		}

		f := fetchLatestFlow("/replace")
		tm := f.Timing
		if tm == nil {
			t.Fatal("missing timing")
		}
		if tm.TransportMode != transportModeDirect || tm.UpstreamHeadersAtMS == nil {
			t.Fatalf("expected real upstream headers before local body replacement: %+v", tm)
		}
		if !tm.ResponseBodyReplaced || !tm.LocalResponseEdited || tm.LocalMock {
			t.Fatalf("unexpected replacement flags: %+v", tm)
		}
		if tm.FirstBodyByteMS != nil {
			t.Fatalf("replaced response body must not report first_body_byte_ms: %+v", tm)
		}
		if tm.FirstDownstreamWriteAtMS == nil || tm.BodyEndMS == nil || tm.EndReason != endReasonCompleted {
			t.Fatalf("missing downstream/end fields: %+v", tm)
		}
	})

	t.Run("local_mock_does_not_fake_upstream", func(t *testing.T) {
		res, err := client.Get(origin.URL + "/mock")
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(body) != "mocked locally" {
			t.Fatalf("body = %q err=%v", body, err)
		}

		f := fetchLatestFlow("/mock")
		tm := f.Timing
		if tm == nil {
			t.Fatal("missing timing")
		}
		if tm.TransportMode != transportModeLocalMock || !tm.LocalMock {
			t.Fatalf("expected local_mock mode: %+v", tm)
		}
		if tm.ConnectionReused != nil || tm.DNSMS != nil || tm.TCPMS != nil || tm.TLSMS != nil || tm.UpstreamHeadersAtMS != nil || tm.FirstResponseByteAtMS != nil || tm.FirstBodyByteMS != nil {
			t.Fatalf("local mock must not report upstream timing fields: %+v", tm)
		}
		if tm.FirstDownstreamWriteAtMS == nil || tm.BodyEndMS == nil || tm.EndReason != endReasonCompleted {
			t.Fatalf("missing downstream/end fields on mock: %+v", tm)
		}
	})

	resumeBreak := func(t *testing.T, editedBody *string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var list []pendingBreak
			tap.call(http.MethodGet, "/api/breakpoints/pending", nil, &list)
			if len(list) > 0 {
				time.Sleep(55 * time.Millisecond)
				payload := edit{}
				if editedBody != nil {
					payload.Body = editedBody
				}
				tap.call(http.MethodPost, "/api/breakpoints/pending/"+list[0].ID+"/resume", payload, nil)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("breakpoint did not appear")
	}

	t.Run("response_breakpoint_preread_records_first_body_byte_before_resume", func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			res, err := client.Get(origin.URL + "/break")
			if err != nil {
				done <- err
				return
			}
			body, readErr := io.ReadAll(res.Body)
			res.Body.Close()
			if readErr != nil {
				done <- readErr
				return
			}
			if string(body) != "origin payload" {
				done <- fmt.Errorf("unexpected body %q", body)
				return
			}
			done <- nil
		}()

		resumeBreak(t, nil)
		if err := <-done; err != nil {
			t.Fatal(err)
		}

		f := fetchLatestFlow("/break")
		tm := f.Timing
		if tm == nil || tm.UpstreamHeadersAtMS == nil || tm.FirstBodyByteMS == nil || tm.FirstDownstreamWriteAtMS == nil {
			t.Fatalf("missing timing fields: %+v", tm)
		}
		if !tm.ResponseBodyPreRead {
			t.Fatalf("expected response_body_preread=true: %+v", tm)
		}
		if tm.ResponseBodyReplaced {
			t.Fatalf("expected response_body_replaced=false when body not edited: %+v", tm)
		}
		if tm.ResponseRulesMS == nil || *tm.ResponseRulesMS < 45 {
			t.Fatalf("expected response_rules_ms >= 45ms, got %v", tm.ResponseRulesMS)
		}
		if *tm.FirstBodyByteMS >= *f.HeadersMS {
			t.Fatalf("expected first_body_byte_ms (%d) < post-breakpoint headers_ms (%d)", *tm.FirstBodyByteMS, *f.HeadersMS)
		}
		if *tm.FirstDownstreamWriteAtMS < *f.HeadersMS {
			t.Fatalf("expected first_downstream_write_at_ms (%d) >= headers_ms (%d)", *tm.FirstDownstreamWriteAtMS, *f.HeadersMS)
		}
	})

	t.Run("response_breakpoint_preread_with_body_edit", func(t *testing.T) {
		done := make(chan error, 1)
		go func() {
			res, err := client.Get(origin.URL + "/break-edit")
			if err != nil {
				done <- err
				return
			}
			body, readErr := io.ReadAll(res.Body)
			res.Body.Close()
			if readErr != nil {
				done <- readErr
				return
			}
			if string(body) != "edited body" {
				done <- fmt.Errorf("unexpected body %q", body)
				return
			}
			done <- nil
		}()

		edited := "edited body"
		resumeBreak(t, &edited)
		if err := <-done; err != nil {
			t.Fatal(err)
		}

		f := fetchLatestFlow("/break-edit")
		tm := f.Timing
		if tm == nil || !tm.ResponseBodyPreRead || !tm.ResponseBodyReplaced || !tm.LocalResponseEdited || tm.FirstBodyByteMS == nil {
			t.Fatalf("expected preread + replaced markers with real upstream first_body_byte_ms: %+v", tm)
		}
	})

	t.Run("response_breakpoint_abort_sets_aborted_end_reason", func(t *testing.T) {
		done := make(chan int, 1)
		go func() {
			res, err := client.Get(origin.URL + "/break-abort")
			if err != nil {
				done <- -1
				return
			}
			_, _ = io.ReadAll(res.Body)
			res.Body.Close()
			done <- res.StatusCode
		}()

		deadline := time.Now().Add(5 * time.Second)
		aborted := false
		for time.Now().Before(deadline) {
			var list []pendingBreak
			tap.call(http.MethodGet, "/api/breakpoints/pending", nil, &list)
			if len(list) > 0 {
				tap.call(http.MethodPost, "/api/breakpoints/pending/"+list[0].ID+"/abort", nil, nil)
				aborted = true
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if !aborted {
			t.Fatal("abort breakpoint did not appear")
		}
		if status := <-done; status != http.StatusForbidden {
			t.Fatalf("status = %d, want 403", status)
		}
		f := fetchLatestFlow("/break-abort")
		if f.Timing == nil || f.Timing.EndReason != endReasonAborted || !f.Timing.ResponseBodyPreRead {
			t.Fatalf("expected aborted end_reason after preread: %+v", f.Timing)
		}
	})
}

type blockingResponseWriter struct {
	header       http.Header
	status       int
	writeStarted chan struct{}
	releaseWrite chan struct{}
	writeOnce    sync.Once
	writeErr     error
	flushErr     error
}

func (w *blockingResponseWriter) Header() http.Header { return w.header }
func (w *blockingResponseWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
}
func (w *blockingResponseWriter) Write(p []byte) (int, error) {
	if w.writeStarted != nil {
		w.writeOnce.Do(func() { close(w.writeStarted) })
	}
	if w.releaseWrite != nil {
		<-w.releaseWrite
	}
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return len(p), nil
}
func (w *blockingResponseWriter) Flush() {}
func (w *blockingResponseWriter) FlushError() error {
	return w.flushErr
}

func TestTimingFirstBodyByteVisibleWhileDownstreamBlocked(t *testing.T) {
	sendBody := make(chan struct{})
	finishOrigin := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-sendBody:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "data: chunk-1\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-finishOrigin:
		case <-r.Context().Done():
		}
	}))
	defer origin.Close()

	dir := t.TempDir()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ca, err := OpenCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	proxy := NewProxy(ca, store, nil, nil, nil)
	defer proxy.Close()

	bw := &blockingResponseWriter{
		header:       http.Header{},
		writeStarted: make(chan struct{}),
		releaseWrite: make(chan struct{}),
	}
	u := mustURL(t, origin.URL+"/sse")
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, u.String(), nil)
	if err != nil {
		t.Fatal(err)
	}

	forwardDone := make(chan struct{})
	go func() {
		defer close(forwardDone)
		proxy.forward(bw, req, u.Host, u.Scheme, nil)
	}()

	// 1. Before upstream sends body bytes, initial live row has timing snapshot with no first_body_byte_ms.
	p := getPage(t, store, 1)
	id := p.Flows[0].ID
	initial := waitFlowDetail(t, store, id, func(f Flow) bool {
		return f.Active && f.Timing != nil && f.Timing.UpstreamHeadersAtMS != nil
	})
	if initial.Timing.FirstBodyByteMS != nil || initial.Timing.FirstDownstreamWriteAtMS != nil {
		t.Fatalf("expected no body/write milestones before body arrives: %+v", initial.Timing)
	}

	// 2. Upstream sends first body byte; downstream Write blocks.
	close(sendBody)
	select {
	case <-bw.writeStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("proxy did not attempt downstream Write after upstream sent body")
	}

	// 3. Even while downstream Write is blocked, first_body_byte_ms must become visible!
	whileBlocked := waitFlowDetail(t, store, id, func(f Flow) bool {
		return f.Active && f.Timing != nil && f.Timing.FirstBodyByteMS != nil
	})
	if whileBlocked.Timing.FirstDownstreamWriteAtMS != nil || whileBlocked.Timing.FirstDownstreamFlushAtMS != nil {
		t.Fatalf("downstream write/flush must remain nil while Write is blocked: %+v", whileBlocked.Timing)
	}

	// 4. Unblock downstream Write -> write and flush milestones become visible.
	close(bw.releaseWrite)
	afterWrite := waitFlowDetail(t, store, id, func(f Flow) bool {
		return f.Active && f.Timing != nil && f.Timing.FirstDownstreamWriteAtMS != nil && f.Timing.FirstDownstreamFlushAtMS != nil
	})
	if *afterWrite.Timing.FirstBodyByteMS > *afterWrite.Timing.FirstDownstreamWriteAtMS {
		t.Fatalf("first_body_byte_ms (%d) > first_downstream_write_at_ms (%d)", *afterWrite.Timing.FirstBodyByteMS, *afterWrite.Timing.FirstDownstreamWriteAtMS)
	}

	// 5. Complete stream -> inactive with body_end_ms and completed reason.
	close(finishOrigin)
	<-forwardDone
	final := waitFlowDetail(t, store, id, func(f Flow) bool {
		return !f.Active && f.Timing != nil && f.Timing.EndReason == endReasonCompleted
	})
	if final.Timing.BodyEndMS == nil {
		t.Fatalf("missing body_end_ms on completed stream: %+v", final.Timing)
	}
}

func TestTimingEndReasons(t *testing.T) {
	t.Run("upstream_read_error", func(t *testing.T) {
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 100\r\nContent-Type: text/plain\r\n\r\npartial")
			_ = buf.Flush()
			conn.Close()
		}))
		defer origin.Close()

		s, _, proxyURL := rig(t, nil, nil)
		transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
		defer transport.CloseIdleConnections()
		res, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Get(origin.URL + "/truncate")
		if err == nil {
			_, _ = io.ReadAll(res.Body)
			res.Body.Close()
		}

		f := waitFirstFlow(t, s)
		if f.Timing == nil || f.Timing.FirstBodyByteMS == nil || f.Timing.BodyEndMS == nil || f.Timing.EndReason != endReasonUpstreamReadError {
			t.Fatalf("expected upstream_read_error with first_body_byte_ms & body_end_ms: %+v (err=%q)", f.Timing, f.Error)
		}
	})

	t.Run("downstream_write_error", func(t *testing.T) {
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "payload")
		}))
		defer origin.Close()

		dir := t.TempDir()
		store, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ca, err := OpenCA(dir)
		if err != nil {
			t.Fatal(err)
		}
		proxy := NewProxy(ca, store, nil, nil, nil)
		defer proxy.Close()

		bw := &blockingResponseWriter{
			header:   http.Header{},
			writeErr: errors.New("broken pipe"),
		}
		u := mustURL(t, origin.URL+"/write-fail")
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, u.String(), nil)
		proxy.forward(bw, req, u.Host, u.Scheme, nil)

		f := waitFirstFlow(t, store)
		if f.Timing == nil || f.Timing.FirstBodyByteMS == nil || f.Timing.FirstDownstreamWriteAtMS != nil || f.Timing.BodyEndMS == nil || f.Timing.EndReason != endReasonDownstreamWriteError {
			t.Fatalf("expected downstream_write_error without write success: %+v", f.Timing)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		headersSent := make(chan struct{})
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			close(headersSent)
			<-r.Context().Done()
		}))
		defer origin.Close()

		dir := t.TempDir()
		store, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ca, err := OpenCA(dir)
		if err != nil {
			t.Fatal(err)
		}
		proxy := NewProxy(ca, store, nil, nil, nil)
		defer proxy.Close()

		ctx, cancel := context.WithCancel(context.Background())
		u := mustURL(t, origin.URL+"/cancel")
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { _ = recover() }()
			proxy.forward(&blockingResponseWriter{header: http.Header{}}, req, u.Host, u.Scheme, nil)
		}()
		<-headersSent
		cancel()
		<-done

		p := getPage(t, store, 1)
		f := waitFlowDetail(t, store, p.Flows[0].ID, func(f Flow) bool { return !f.Active })
		if f.Timing == nil || f.Timing.EndReason != endReasonCanceled {
			t.Fatalf("expected canceled end_reason: %+v", f.Timing)
		}
	})

	t.Run("timeout", func(t *testing.T) {
		release := make(chan struct{})
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer func() { close(release); origin.Close() }()

		dir := t.TempDir()
		store, err := OpenStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ca, err := OpenCA(dir)
		if err != nil {
			t.Fatal(err)
		}
		proxy := NewProxy(ca, store, nil, nil, nil)
		defer proxy.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		defer cancel()
		u := mustURL(t, origin.URL+"/timeout")
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		proxy.forward(&blockingResponseWriter{header: http.Header{}}, req, u.Host, u.Scheme, nil)

		f := waitFirstFlow(t, store)
		if f.Timing == nil || f.Timing.EndReason != endReasonTimeout {
			t.Fatalf("expected timeout end_reason: %+v", f.Timing)
		}
	})

	t.Run("upstream_error_and_bodyless_204", func(t *testing.T) {
		// Unused closed loopback port for dial error.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		closedAddr := ln.Addr().String()
		ln.Close()

		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		}))
		defer origin.Close()

		s, _, proxyURL := rig(t, nil, nil)
		transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
		defer transport.CloseIdleConnections()
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

		res1, err := client.Get("http://" + closedAddr + "/down")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(res1.Body)
		res1.Body.Close()

		res2, err := client.Get(origin.URL + "/empty")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.ReadAll(res2.Body)
		res2.Body.Close()

		p := getPage(t, s, 2)
		f204, _, err := s.get(context.Background(), p.Flows[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		fDown, _, err := s.get(context.Background(), p.Flows[1].ID)
		if err != nil {
			t.Fatal(err)
		}

		if fDown.Timing == nil || fDown.Timing.EndReason != endReasonUpstreamError {
			t.Fatalf("expected upstream_error on closed port: %+v", fDown.Timing)
		}
		if f204.Timing == nil || f204.Timing.EndReason != endReasonCompleted || f204.Timing.FirstBodyByteMS != nil || f204.Timing.BodyEndMS != nil {
			t.Fatalf("expected 204 completed without body timestamps: %+v", f204.Timing)
		}
	})
}

func TestTimingTrackerRaceAndSnapshotIsolation(t *testing.T) {
	tracker := newTimingTracker(time.Now())
	tracker.beginRoundTrip(mustURL(t, "http://127.0.0.1:7890"), "https")

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 50 {
				tracker.onDNSStart(httptrace.DNSStartInfo{Host: "127.0.0.1"})
				tracker.onDNSDone(httptrace.DNSDoneInfo{})
				tracker.onConnectStart("tcp", "[::1]:7890")
				tracker.onConnectStart("tcp", "127.0.0.1:7890")
				tracker.onConnectDone("tcp", "127.0.0.1:7890", nil)
				tracker.onConnectDone("tcp", "[::1]:7890", context.Canceled)
				tracker.onProxyConnectStart()
				tracker.onProxyConnectResponse(200)
				tracker.onTLSHandshakeStart()
				tracker.onTLSHandshakeDone(tls.ConnectionState{}, nil)
				tracker.onGotConn(httptrace.GotConnInfo{Reused: false})
				tracker.onWroteRequest(httptrace.WroteRequestInfo{})
				tracker.onGotFirstResponseByte()
				_ = tracker.snapshot()
			}
		})
	}
	wg.Wait()

	// Verify speculative dial lost to reused conn clears all dial fields and
	// late callbacks cannot repopulate them.
	tr2 := newTimingTracker(time.Now())
	tr2.beginRoundTrip(mustURL(t, "http://127.0.0.1:7890"), "https")
	tr2.onGetConn("127.0.0.1:7890")
	tr2.onConnectStart("tcp", "127.0.0.1:7890")
	tr2.onProxyConnectStart()
	tr2.onGotConn(httptrace.GotConnInfo{Reused: true})
	// Late callbacks from abandoned speculative dial:
	tr2.onConnectDone("tcp", "127.0.0.1:7890", nil)
	tr2.onProxyConnectResponse(200)
	tr2.onTLSHandshakeStart()
	tr2.onTLSHandshakeDone(tls.ConnectionState{}, nil)
	tr2.finishRoundTrip(nil)

	snap1 := tr2.snapshot()
	if snap1.ConnectionReused == nil || !*snap1.ConnectionReused {
		t.Fatalf("expected reused=true: %+v", snap1)
	}
	if snap1.ProxyTCPMS != nil || snap1.ProxyConnectUsed != nil || snap1.ProxyConnectMS != nil || snap1.TLSMS != nil {
		t.Fatalf("speculative dial leaked into reused timing: %+v", snap1)
	}

	// Verify snapshot pointer isolation.
	tr2.markFirstBodyByte()
	tr2.markFirstDownstreamWrite()
	tr2.markBodyEnd(endReasonCompleted)
	snap2 := tr2.snapshot()
	if snap1.FirstBodyByteMS != nil || snap1.BodyEndMS != nil {
		t.Fatalf("later mutations modified earlier snapshot: %+v", snap1)
	}
	if snap2.FirstBodyByteMS == nil || snap2.BodyEndMS == nil {
		t.Fatalf("expected milestones on snap2: %+v", snap2)
	}
	if snap1.ConnReadyAtMS == snap2.ConnReadyAtMS {
		t.Fatal("snapshots share *int64 pointer for ConnReadyAtMS")
	}
	if snap1.ConnectionReused == snap2.ConnectionReused {
		t.Fatal("snapshots share *bool pointer for ConnectionReused")
	}

	// Verify HTTPS upstream proxy separates proxy_tls_ms from target tls_ms,
	// and does not leak proxy TLS into target tls_ms for plain HTTP targets.
	trHTTPSProxy := newTimingTracker(time.Now())
	trHTTPSProxy.beginRoundTrip(mustURL(t, "https://proxy.invalid:8443"), "https")
	trHTTPSProxy.onGetConn("proxy.invalid:8443")
	trHTTPSProxy.onDNSStart(httptrace.DNSStartInfo{Host: "proxy.invalid"})
	trHTTPSProxy.onDNSDone(httptrace.DNSDoneInfo{})
	trHTTPSProxy.onConnectStart("tcp", "127.0.0.1:8443")
	trHTTPSProxy.onConnectDone("tcp", "127.0.0.1:8443", nil)
	trHTTPSProxy.onTLSHandshakeStart()
	trHTTPSProxy.onTLSHandshakeDone(tls.ConnectionState{}, nil)
	trHTTPSProxy.onProxyConnectStart()
	trHTTPSProxy.onProxyConnectResponse(200)
	trHTTPSProxy.onTLSHandshakeStart()
	trHTTPSProxy.onTLSHandshakeDone(tls.ConnectionState{}, nil)
	trHTTPSProxy.onGotConn(httptrace.GotConnInfo{Reused: false})
	trHTTPSProxy.finishRoundTrip(nil)
	sProxy := trHTTPSProxy.snapshot()
	if sProxy.ProxyDNSMS == nil || sProxy.ProxyTCPMS == nil || sProxy.ProxyTLSMS == nil || sProxy.ProxyConnectMS == nil || sProxy.TLSMS == nil {
		t.Fatalf("expected proxy_dns/tcp/tls + connect + target tls on https-proxy->https: %+v", sProxy)
	}
	if sProxy.DNSMS != nil || sProxy.TCPMS != nil {
		t.Fatalf("target dns/tcp must remain nil behind https proxy: %+v", sProxy)
	}

	trHTTPSProxyPlain := newTimingTracker(time.Now())
	trHTTPSProxyPlain.beginRoundTrip(mustURL(t, "https://proxy.invalid:8443"), "http")
	trHTTPSProxyPlain.onGetConn("proxy.invalid:8443")
	trHTTPSProxyPlain.onTLSHandshakeStart()
	trHTTPSProxyPlain.onTLSHandshakeDone(tls.ConnectionState{}, nil)
	trHTTPSProxyPlain.onGotConn(httptrace.GotConnInfo{Reused: false})
	trHTTPSProxyPlain.finishRoundTrip(nil)
	sProxyPlain := trHTTPSProxyPlain.snapshot()
	if sProxyPlain.ProxyTLSMS == nil || sProxyPlain.TLSMS != nil || sProxyPlain.ProxyConnectUsed != nil {
		t.Fatalf("https-proxy->http should set only proxy_tls_ms: %+v", sProxyPlain)
	}
}

func TestTimingNDJSONStreamingVisibleBeforeEOF(t *testing.T) {
	nextLine := make(chan struct{})
	finish := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-nextLine:
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, "{\"seq\":1}\n")
		w.(http.Flusher).Flush()
		select {
		case <-finish:
		case <-r.Context().Done():
		}
	}))
	defer origin.Close()

	s, _, proxyURL := rig(t, nil, nil)
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 5 * time.Second}

	res, err := client.Get(origin.URL + "/stream.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()

	p := getPage(t, s, 1)
	id := p.Flows[0].ID
	beforeBody := waitFlowDetail(t, s, id, func(f Flow) bool {
		return f.Active && f.Timing != nil && f.Timing.UpstreamHeadersAtMS != nil
	})
	if beforeBody.IsSSE || beforeBody.SSECount != 0 || beforeBody.Timing.FirstBodyByteMS != nil {
		t.Fatalf("unexpected pre-body NDJSON state: flow=%+v timing=%+v", beforeBody.Summary, beforeBody.Timing)
	}

	close(nextLine)
	reader := bufio.NewReader(res.Body)
	line, err := reader.ReadString('\n')
	if err != nil || line != "{\"seq\":1}\n" {
		t.Fatalf("read line = %q err=%v", line, err)
	}

	afterLine := waitFlowDetail(t, s, id, func(f Flow) bool {
		return f.Active && f.Timing != nil && f.Timing.FirstBodyByteMS != nil && f.Timing.FirstDownstreamFlushAtMS != nil
	})
	if afterLine.SSECount != 0 {
		t.Fatalf("NDJSON must not be parsed as SSE events: %+v", afterLine.Summary)
	}

	close(finish)
	_, _ = io.ReadAll(reader)
	final := waitFlowDetail(t, s, id, func(f Flow) bool {
		return !f.Active
	})
	if final.Timing == nil || final.Timing.BodyEndMS == nil || final.Timing.EndReason != endReasonCompleted {
		t.Fatalf("unexpected final NDJSON timing: %+v", final.Timing)
	}
}
