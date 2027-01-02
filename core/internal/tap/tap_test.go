package tap

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

func rig(t *testing.T, roots *x509.CertPool, upstream *url.URL, bypass ...string) (*Store, *CA, *url.URL) {
	t.Helper()
	dir := t.TempDir()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := OpenCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	proxy := NewProxy(ca, store, upstream, bypass, roots)
	server := httptest.NewServer(proxy)
	t.Cleanup(func() {
		proxy.Close()
		server.Close()
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store, ca, mustURL(t, server.URL)
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func getPage(t *testing.T, s *Store, n int) page {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		wake := s.wake()
		p, err := s.list(ctx, filters{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Flows) >= n {
			return p
		}
		select {
		case <-wake:
		case <-ctx.Done():
			t.Fatalf("wanted %d captures, got %d", n, len(p.Flows))
		}
	}
}

func TestHTTPProxyHeadersAndTrailers(t *testing.T) {
	var authority string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, _ := io.ReadAll(r.Body)
		if string(payload) != "sent" || r.Trailer.Get("X-Req-Trailer") != "req" || r.Host != authority || r.Header.Get("X-Hop") != "" || len(r.Header.Values("X-Repeat")) != 2 {
			t.Errorf("origin got host=%q body=%q headers=%v trailer=%v", r.Host, payload, r.Header, r.Trailer)
		}
		w.Header().Set("Connection", "X-Private")
		w.Header().Set("X-Private", "removed")
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		w.Header().Set("Trailer", "X-Res-Trailer")
		fmt.Fprint(w, "received")
		w.Header().Set("X-Res-Trailer", "res")
	}))
	defer origin.Close()
	authority = strings.TrimPrefix(origin.URL, "http://")
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	s, _, proxy := rig(t, nil, nil)
	conn, err := net.DialTimeout("tcp", proxy.Host, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "POST %s/hello?q=ok HTTP/1.1\r\nHost: example.test\r\nConnection: X-Hop\r\nX-Hop: remove\r\nX-Repeat: a\r\nX-Repeat: b\r\nTransfer-Encoding: chunked\r\nTrailer: X-Req-Trailer\r\n\r\n4\r\nsent\r\n0\r\nX-Req-Trailer: req\r\n\r\n", origin.URL)
	res, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "POST"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || string(b) != "received" || res.StatusCode != 200 || res.Trailer.Get("X-Res-Trailer") != "res" || res.Header.Get("X-Private") != "" || len(res.Header.Values("Set-Cookie")) != 2 {
		t.Fatalf("bad response: %v %q %v trailer=%v", res.Status, b, err, res.Trailer)
	}
	id := getPage(t, s, 1).Flows[0].ID
	f, _, err := s.get(context.Background(), id)
	if err != nil || f.ReqSize != 4 || f.ResSize != 8 || f.RequestTrailers.Get("X-Req-Trailer") != "req" || f.ResponseTrailers.Get("X-Res-Trailer") != "res" {
		t.Fatalf("bad capture: %+v %v", f, err)
	}
}

func TestIPConnectWithServerNamePreservesOriginTLS(t *testing.T) {
	for _, tc := range []struct {
		name, address string
		upstream      bool
		bypass        []string
	}{
		{"ipv4-excluded", "127.0.0.1:0", false, []string{"*.example.com"}},
		{"ipv4-no-exclusion", "127.0.0.1:0", true, nil},
		{"ipv6-excluded", "[::1]:0", true, []string{"relay.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			listener, err := net.Listen("tcp", tc.address)
			if err != nil {
				if strings.HasPrefix(tc.address, "[") {
					t.Skipf("IPv6 loopback unavailable: %v", err)
				}
				t.Fatal(err)
			}
			const name = "relay.example.com"
			origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.TLS.ServerName != name || r.Host != name {
					t.Errorf("unexpected SNI or Host: %q %q", r.TLS.ServerName, r.Host)
				}
				fmt.Fprint(w, "origin")
			}))
			origin.Listener.Close()
			origin.Listener = listener
			origin.StartTLS()
			defer origin.Close()
			var upstream *url.URL
			if tc.upstream {
				upstream = startLoopbackConnectProxy(t, 0, 0)
			}
			store, ca, proxy := rig(t, nil, upstream, tc.bypass...)
			roots := x509.NewCertPool()
			roots.AddCert(origin.Certificate())
			roots.AddCert(ca.root)
			tr := &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{ServerName: name, RootCAs: roots}}
			defer tr.CloseIdleConnections()
			req, err := http.NewRequest(http.MethodGet, origin.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = name
			res, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			if err != nil || string(data) != "origin" || !res.TLS.PeerCertificates[0].Equal(origin.Certificate()) {
				t.Fatalf("expected unchanged origin response and certificate: %q, %v", data, err)
			}
			if len(getPage(t, store, 0).Flows) != 0 || ca.cached(mustURL(t, origin.URL).Hostname()) != nil {
				t.Fatal("IP tunnel with domain SNI was captured or issued a local certificate")
			}
		})
	}
}

func TestHTTPSMITMALPNAndBypass(t *testing.T) {
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, r.Proto) }))
	origin.EnableHTTP2 = true
	origin.StartTLS()
	defer origin.Close()
	root := x509.NewCertPool()
	root.AddCert(origin.Certificate())
	s, ca, proxy := rig(t, root, nil)
	clientRoot := x509.NewCertPool()
	clientRoot.AddCert(ca.root)
	for _, h2 := range []bool{false, true} {
		t.Run(fmt.Sprint(h2), func(t *testing.T) {
			tr := &http.Transport{Proxy: http.ProxyURL(proxy), ForceAttemptHTTP2: h2, TLSClientConfig: &tls.Config{RootCAs: clientRoot}}
			defer tr.CloseIdleConnections()
			res, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get(origin.URL + "/secure")
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data, _ := io.ReadAll(res.Body)
			want := "HTTP/1.1"
			if h2 {
				want = "HTTP/2.0"
			}
			if string(data) != "HTTP/2.0" || res.Proto != want || res.TLS.PeerCertificates[0].Issuer.CommonName != ca.root.Subject.CommonName {
				t.Fatalf("downstream=%s upstream=%s", res.Proto, data)
			}
		})
	}
	getPage(t, s, 2)
	bypassStore, _, bypassProxy := rig(t, nil, nil, "127.0.0.1")
	tr := &http.Transport{Proxy: http.ProxyURL(bypassProxy), TLSClientConfig: &tls.Config{RootCAs: root}}
	defer tr.CloseIdleConnections()
	res, err := (&http.Client{Transport: tr, Timeout: 5 * time.Second}).Get(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if !res.TLS.PeerCertificates[0].Equal(origin.Certificate()) {
		t.Fatal("bypass changed origin certificate")
	}
	if p := getPage(t, bypassStore, 0); len(p.Flows) != 0 {
		t.Fatal("bypass was captured")
	}
}

func checkPrivateFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows exposes the read-only attribute in Mode(), not the file ACL.
	if !info.Mode().IsRegular() || (runtime.GOOS != "windows" && info.Mode().Perm() != 0600) {
		t.Fatalf("unexpected file mode for %s: %v", path, info.Mode())
	}
}

func TestCAReuseAndSingleflight(t *testing.T) {
	dir := t.TempDir()
	ca, err := OpenCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	again, err := OpenCA(dir)
	if err != nil || !again.root.Equal(ca.root) {
		t.Fatalf("CA did not persist: %v", err)
	}
	checkPrivateFile(t, filepath.Join(dir, "ca-identity.pem"))
	var wg sync.WaitGroup
	results := make(chan *tls.Certificate, 32)
	for range cap(results) {
		wg.Go(func() {
			cert, err := ca.certificate("example.test")
			if err != nil {
				t.Error(err)
			}
			results <- cert
		})
	}
	wg.Wait()
	close(results)
	first := <-results
	for cert := range results {
		if cert != first {
			t.Fatal("duplicate signing")
		}
	}
	if err := first.Leaf.VerifyHostname("example.test"); err != nil {
		t.Fatal(err)
	}
}

func TestSSEFlushAndSummary(t *testing.T) {
	release := make(chan struct{})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		fmt.Fprint(w, "id: 1\r\nevent: delta\r\ndata: first\r\n\r\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprint(w, "data: second\ndata: third\n\ndata: discarded at EOF")
	}))
	defer origin.Close()
	s, _, proxy := rig(t, nil, nil)
	tr := &http.Transport{Proxy: http.ProxyURL(proxy)}
	defer tr.CloseIdleConnections()
	res, err := (&http.Client{Transport: tr, Timeout: 3 * time.Second}).Get(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	line, err := reader.ReadString('\n')
	if err != nil || line != "id: 1\r\n" {
		t.Fatalf("first event did not flush while origin was open: %q %v", line, err)
	}
	close(release)
	if _, err := io.ReadAll(reader); err != nil {
		t.Fatal(err)
	}
	id := getPage(t, s, 1).Flows[0].ID
	f, _, err := s.get(context.Background(), id)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for err == nil && f.Active {
		wake := s.wake()
		f, _, err = s.get(ctx, id)
		if err != nil || !f.Active {
			break
		}
		select {
		case <-wake:
		case <-ctx.Done():
			t.Fatal("SSE capture did not finish")
		}
	}
	if err != nil || !f.IsSSE || f.SSECount != 2 || len(f.Events) != 2 || f.Events[0].Event != "delta" || f.Events[1].ID != "1" || f.Events[1].Data != "second\nthird" {
		t.Fatalf("bad SSE summary: %+v %v", f, err)
	}
}

func TestCaptureBackpressureDoesNotDelayForwarding(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "still forwarded") }))
	defer origin.Close()
	s, _, proxy := rig(t, nil, nil)
	// Occupy the capture worker in SQLite, then exhaust the body queue.
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec("UPDATE state SET seq=seq"); err != nil {
		t.Fatal(err)
	}
	s.Finish(s.Begin(Flow{Summary: Summary{Path: "/blocked-write"}}))
	for range chunkSlots {
		s.chunks <- struct{}{}
	}
	defer func() {
		for range chunkSlots {
			<-s.chunks
		}
	}()
	tr := &http.Transport{Proxy: http.ProxyURL(proxy)}
	defer tr.CloseIdleConnections()
	res, err := (&http.Client{Transport: tr, Timeout: time.Second}).Get(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || string(data) != "still forwarded" {
		t.Fatalf("forwarded %q %v", data, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	f, _, err := s.get(context.Background(), getPage(t, s, 2).Flows[0].ID)
	if err != nil || f.ResSize != int64(len(data)) || !f.Response.Truncated || f.Response.Size != 0 {
		t.Fatalf("missing capture truncation: %+v %v", f, err)
	}
}

func TestCursorEventsAndMCP(t *testing.T) {
	s, _, _ := rig(t, nil, nil)
	ctx := context.Background()
	add := func(path string) {
		c := s.Begin(Flow{Summary: Summary{Host: "secret-subdomain.example.com", Method: "GET", Scheme: "https", Path: path, Status: 200, ContentType: "text/plain; token=not-for-mcp"}, RequestHeaders: http.Header{"Authorization": {"Bearer secret-auth"}, "Cookie": {"session=secret-cookie"}, "X-Api-Key": {"secret-api"}}, ResponseHeaders: http.Header{"Set-Cookie": {"secret-reply"}}})
		s.Finish(c)
	}
	add("/first?token=secret-path")
	add("/second")
	getPage(t, s, 2)
	first, err := s.list(ctx, filters{Limit: 1})
	if err != nil || first.Next != 2 || first.Seq != 2 {
		t.Fatalf("bad snapshot %+v %v", first, err)
	}
	add("/third")
	getPage(t, s, 3)
	second, err := s.list(ctx, filters{Before: first.Next, Limit: 1})
	if err != nil || len(second.Flows) != 1 || second.Flows[0].ID != 1 {
		t.Fatalf("bad next page %+v %v", second, err)
	}
	server := httptest.NewUnstartedServer(nil)
	address := server.Listener.Addr().String()
	server.Config.Handler = NewAPI(s, Runtime{APIAddr: address}, "ui-token", "mcp-token")
	server.Start()
	defer server.Close()
	req, _ := http.NewRequest("GET", server.URL+"/api/events?after_seq=2", nil)
	req.Header.Set("X-Tap-Token", "ui-token")
	res, err := (&http.Client{Timeout: 3 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	scanner := bufio.NewScanner(res.Body)
	readEvent := func(want string) string {
		t.Helper()
		for scanner.Scan() {
			if scanner.Text() == "event: "+want && scanner.Scan() {
				return strings.TrimPrefix(scanner.Text(), "data: ")
			}
		}
		t.Fatalf("missing %s: %v", want, scanner.Err())
		return ""
	}
	var flow Summary
	if json.Unmarshal([]byte(readEvent("flow")), &flow) != nil || flow.Seq != 3 || flow.Path != "/third" {
		t.Fatalf("bad event %+v", flow)
	}
	call := func(path, host, origin, key string) (int, string) {
		t.Helper()
		rr := httptest.NewRecorder()
		req := httptest.NewRequest("POST", path, strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"tap_get_flow\",\"arguments\":{\"id\":1}}}"))
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		server.Config.Handler.ServeHTTP(rr, req)
		return rr.Code, rr.Body.String()
	}
	code, data := call("/mcp", address, "", "mcp-token")
	if code != 200 || !strings.Contains(data, "example.com") || !strings.Contains(data, "text/plain") || strings.Contains(data, "secret") || strings.Contains(data, "not-for-mcp") || strings.Contains(data, "Cookie") {
		t.Fatalf("MCP leak or missing fields: %d %s", code, data)
	}
	for _, test := range []struct {
		path, host, origin, key string
		code                    int
	}{
		{"/mcp", "rebind.example", "", "mcp-token", 403},
		{"/mcp", address, "null", "mcp-token", 403},
		{"/mcp", address, "https://evil.example", "mcp-token", 403},
		{"/mcp", address, "", "ui-token", 401},
		{"/api/flows/clear", address, "", "mcp-token", 401},
		{"/%6dcp", address, "", "ui-token", 404},
	} {
		if code, _ := call(test.path, test.host, test.origin, test.key); code != test.code {
			t.Errorf("%+v got %d", test, code)
		}
	}
	if err := s.Clear(ctx); err != nil {
		t.Fatal(err)
	}
	if got := readEvent("reset"); !strings.Contains(got, "\"commit_seq\":4") {
		t.Fatalf("bad reset %s", got)
	}
	add("/after-clear")
	if p := getPage(t, s, 1); p.Seq != 5 || len(p.Flows) != 1 {
		t.Fatalf("bad post-clear snapshot %+v", p)
	}
}

func TestDecodedBodyPages(t *testing.T) {
	ctx := context.Background()
	s, _, _ := rig(t, nil, nil)
	payload := []byte(strings.Repeat("正文abc\n", 200))
	for _, test := range []struct {
		name, encoding string
		writer         func(io.Writer) io.WriteCloser
	}{
		{"gzip", "gzip", func(w io.Writer) io.WriteCloser { return gzip.NewWriter(w) }},
		{"zlib", "deflate", func(w io.Writer) io.WriteCloser { return zlib.NewWriter(w) }},
		{"raw deflate", "deflate", func(w io.Writer) io.WriteCloser {
			writer, _ := flate.NewWriter(w, flate.DefaultCompression)
			return writer
		}},
		{"brotli", "br", func(w io.Writer) io.WriteCloser { return brotli.NewWriter(w) }},
		{"zstd", "zstd", func(w io.Writer) io.WriteCloser { writer, _ := zstd.NewWriter(w); return writer }},
	} {
		t.Run(test.name, func(t *testing.T) {
			var packed bytes.Buffer
			writer := test.writer(&packed)
			if _, err := writer.Write(payload); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			c := s.Begin(Flow{ResponseHeaders: http.Header{"Content-Encoding": {test.encoding}}})
			s.Add(c, 1, packed.Bytes())
			wake := s.wake()
			s.Finish(c)
			<-wake
			row := getPage(t, s, 1).Flows[0]
			f, name, err := s.get(ctx, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			var decoded strings.Builder
			var offset int64
			for {
				p, err := s.body(ctx, f, name, 1, offset, 113, true)
				if err != nil || p.Encoding != "utf-8" || p.Next <= offset {
					t.Fatalf("invalid page: %+v %v", p, err)
				}
				decoded.WriteString(p.Data)
				if !p.More {
					break
				}
				offset = p.Next
			}
			if decoded.String() != string(payload) {
				t.Fatal("decoded pages changed the body")
			}
		})
	}
	var version string
	if err := s.db.QueryRow("SELECT sqlite_version()").Scan(&version); err != nil || version != "3.53.0" {
		t.Fatalf("unexpected SQLite version %q: %v", version, err)
	}
}
