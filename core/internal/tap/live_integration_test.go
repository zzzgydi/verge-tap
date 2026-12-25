package tap

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func liveAPI(t *testing.T, s *Store) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(nil)
	server.Config.Handler = NewAPI(s, Runtime{APIAddr: server.Listener.Addr().String()}, "ui-test", "mcp-test")
	server.Start()
	t.Cleanup(server.Close)
	return server
}

func openEvents(t *testing.T, api *httptest.Server, route string) *bufio.Scanner {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, api.URL+"/api/events?"+route, nil)
	req.Header.Set("X-Tap-Token", "ui-test")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { res.Body.Close() })
	if res.StatusCode != 200 {
		t.Fatal(res.Status)
	}
	scanner := bufio.NewScanner(res.Body)
	scanner.Buffer(make([]byte, 4096), 256<<10)
	return scanner
}

func nextEvent(t *testing.T, scanner *bufio.Scanner, kind string, into any) {
	t.Helper()
	for scanner.Scan() {
		if scanner.Text() != "event: "+kind {
			continue
		}
		if !scanner.Scan() {
			break
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(scanner.Text(), "data: ")), into); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("missing %s event: %v", kind, scanner.Err())
}

func apiRequest(t *testing.T, api *httptest.Server, method, path string, want int, into any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, method, api.URL+path, nil)
	req.Header.Set("X-Tap-Token", "ui-test")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != want {
		t.Fatalf("%s %s returned %d, want %d", method, path, res.StatusCode, want)
	}
	if into != nil {
		if err := json.NewDecoder(res.Body).Decode(into); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLiveSSEWithSlowStorage(t *testing.T) {
	for _, coding := range []string{"identity", "gzip"} {
		t.Run(coding, func(t *testing.T) {
			next := make(chan struct{})
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				var body io.Writer = w
				var flush = func() {}
				if coding == "gzip" {
					w.Header().Set("Content-Encoding", coding)
					gz := gzip.NewWriter(w)
					defer gz.Close()
					body, flush = gz, func() { _ = gz.Flush() }
				}
				send := func(s string) {
					_, _ = io.WriteString(body, s)
					flush()
					w.(http.Flusher).Flush()
				}
				send("id: 3\r\nevent: delta\r\ndata: first\r\n\r\n")
				select {
				case <-next:
				case <-r.Context().Done():
					return
				}
				send("data: " + strings.Repeat("x", sseLineLimit+10) + "\n\n" + strings.Repeat("data: more\n\n", sseEventLimit) + "data: incomplete")
				<-r.Context().Done()
			}))
			defer origin.Close()
			s, _, proxy := rig(t, nil, nil)
			api := liveAPI(t, s)
			events := openEvents(t, api, "kind=sse&after_seq=0")
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.Exec("UPDATE state SET seq=seq WHERE singleton=1"); err != nil {
				t.Fatal(err)
			}
			transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
			defer transport.CloseIdleConnections()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, origin.URL, nil)
			res, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if first, err := bufio.NewReader(res.Body).ReadString('\n'); first != "id: 3\r\n" || err != nil {
				t.Fatalf("forwarding behind write lock: %q %v", first, err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			var summary Summary
			nextEvent(t, events, "flow", &summary)
			var first streamDelta
			nextEvent(t, events, "sse", &first)
			if first.FlowID != summary.ID || first.Seq <= summary.Seq || first.Total != 1 || len(first.Events) != 1 || first.Events[0].Data != "first" || first.Events[0].Event != "delta" || first.Events[0].ID != "3" {
				t.Fatalf("first delta: %+v", first)
			}
			route := fmt.Sprintf("/api/flows/%d", summary.ID)
			var flow Flow
			apiRequest(t, api, http.MethodGet, route, 200, &flow)
			if !flow.Active || flow.SSECount != 1 || len(flow.Events) != 1 {
				t.Fatalf("active capture: %+v", flow)
			}
			close(next)
			last := first
			for last.Total < sseEventLimit+2 {
				var update streamDelta
				nextEvent(t, events, "sse", &update)
				if update.Seq <= last.Seq || update.FlowID != first.FlowID || update.Total != last.Total+update.Count {
					t.Fatalf("bad sequence: %+v", update)
				}
				last = update
			}
			apiRequest(t, api, http.MethodGet, route, 200, &flow)
			if !flow.Active || !flow.SSETruncated || flow.SSECount != sseEventLimit+2 || len(flow.Events) != sseEventLimit || !flow.Events[1].Truncated || len(flow.Events[1].Data) != sseDataLimit || flow.Events[2].ID != "3" {
				t.Fatalf("capture limits: total=%d kept=%d truncated=%v", flow.SSECount, len(flow.Events), flow.SSETruncated)
			}
			cancel()
		})
	}
}

func wireFrame(first byte, masked bool, payload []byte) []byte {
	frame := []byte{first}
	var maskBit byte
	if masked {
		maskBit = 128
	}
	switch n := len(payload); {
	case n < 126:
		frame = append(frame, maskBit|byte(n))
	case n < 65536:
		frame = binary.BigEndian.AppendUint16(append(frame, maskBit|126), uint16(n))
	default:
		frame = binary.BigEndian.AppendUint64(append(frame, maskBit|127), uint64(n))
	}
	if !masked {
		return append(frame, payload...)
	}
	mask := []byte{11, 22, 33, 44}
	frame = append(frame, mask...)
	for i, b := range payload {
		frame = append(frame, b^mask[i%4])
	}
	return frame
}

func expectWire(r io.Reader, want []byte) error {
	data := make([]byte, len(want))
	if _, err := io.ReadFull(r, data); err != nil {
		return err
	}
	if !bytes.Equal(want, data) {
		return fmt.Errorf("wire bytes differ (%d bytes)", len(want))
	}
	return nil
}

func TestLiveWebSocketFrames(t *testing.T) {
	for _, secure := range []bool{false, true} {
		t.Run(fmt.Sprintf("tls=%v", secure), func(t *testing.T) {
			toServer := [][]byte{
				wireFrame(0x01, true, []byte("hel")),
				wireFrame(0x89, true, []byte("ping")),
				wireFrame(0x80, true, []byte("lo")),
				wireFrame(0x82, true, bytes.Repeat([]byte{0xff, 0x01}, 70)),
				wireFrame(0x88, true, []byte{3, 232}),
			}
			toClient := [][]byte{
				wireFrame(0x81, false, []byte("hello")),
				wireFrame(0x8a, false, []byte("ping")),
				wireFrame(0x82, false, bytes.Repeat([]byte{0xff, 0x01}, 32768)),
				wireFrame(0x88, false, []byte{3, 232}),
			}
			abnormal := []byte{0xc1, 0x81, 1, 2, 3, 4, 'x' ^ 1}
			afterBad := wireFrame(0x81, true, []byte("still forwarding"))
			oversized := binary.BigEndian.AppendUint64([]byte{0x82, 127}, wsCaptureMaxFrame+1)
			afterBig := wireFrame(0x81, false, []byte("still forwarding"))
			originDone := make(chan error, 1)
			origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, buf, err := http.NewResponseController(w).Hijack()
				if err != nil {
					originDone <- err
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
				_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=\r\n\r\n")
				if err := buf.Flush(); err != nil {
					originDone <- err
					return
				}
				for _, frame := range toServer {
					if err := expectWire(buf, frame); err != nil {
						originDone <- err
						return
					}
				}
				for _, frame := range toClient {
					if _, err := conn.Write(frame); err != nil {
						originDone <- err
						return
					}
				}
				for _, frame := range [][]byte{abnormal, afterBad} {
					if err := expectWire(buf, frame); err != nil {
						originDone <- err
						return
					}
				}
				if _, err := conn.Write(append(oversized, afterBig...)); err != nil {
					originDone <- err
					return
				}
				originDone <- nil
			}))
			roots := x509.NewCertPool()
			if secure {
				origin.StartTLS()
				roots.AddCert(origin.Certificate())
			} else {
				origin.Start()
			}
			defer origin.Close()
			s, ca, proxy := rig(t, roots, nil)
			api := liveAPI(t, s)
			events := openEvents(t, api, "after_seq=0")
			conn, err := net.DialTimeout("tcp", proxy.Host, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(6 * time.Second))
			target := mustURL(t, origin.URL)
			requestTarget := "ws://" + target.Host + "/echo"
			reader := bufio.NewReader(conn)
			if secure {
				fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target.Host, target.Host)
				res, err := http.ReadResponse(reader, &http.Request{Method: http.MethodConnect})
				if err != nil || res.StatusCode != 200 {
					t.Fatalf("CONNECT: %v %v", res, err)
				}
				trust := x509.NewCertPool()
				trust.AddCert(ca.root)
				client := tls.Client(conn, &tls.Config{ServerName: target.Hostname(), RootCAs: trust, NextProtos: []string{"http/1.1"}})
				if err := client.Handshake(); err != nil {
					t.Fatal(err)
				}
				conn, reader, requestTarget = client, bufio.NewReader(client), "/echo"
			}
			fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", requestTarget, target.Host)
			res, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
			if err != nil || res.StatusCode != 101 {
				t.Fatalf("upgrade: %v %v", res, err)
			}
			for _, frame := range toServer {
				if _, err := conn.Write(frame); err != nil {
					t.Fatal(err)
				}
			}
			for _, frame := range toClient {
				if err := expectWire(reader, frame); err != nil {
					t.Fatal(err)
				}
			}
			var summary Summary
			nextEvent(t, events, "flow", &summary)
			var update streamDelta
			for update.Total < 9 {
				nextEvent(t, events, "ws", &update)
			}
			if update.FlowID != summary.ID || update.Seq <= summary.Seq || update.LastFrameSeq != 9 {
				t.Fatalf("WS event: %+v", update)
			}
			route := fmt.Sprintf("/api/flows/%d", summary.ID)
			var flow Flow
			apiRequest(t, api, http.MethodGet, route, 200, &flow)
			if !flow.Active || !flow.IsWebSocket || flow.WSFrameCount != 9 || flow.WSTruncated {
				t.Fatalf("WS detail: %+v", flow)
			}
			var frames []WSFrame
			var cursor int64
			for {
				var page wsPage
				apiRequest(t, api, http.MethodGet, fmt.Sprintf("%s/ws-frames?after_seq=%d&limit=2", route, cursor), 200, &page)
				frames = append(frames, page.Frames...)
				cursor = page.Next
				if cursor == 0 {
					break
				}
			}
			var send, recv []WSFrame
			for i, frame := range frames {
				if frame.Seq != int64(i+1) {
					t.Fatal("frame sequence gap")
				}
				if frame.Direction == "send" {
					send = append(send, frame)
				} else {
					recv = append(recv, frame)
				}
			}
			if len(send) != 5 || len(recv) != 4 || send[0].Opcode != "text" || send[0].Encoding != "utf8" || send[0].Preview != "hel" || send[1].Opcode != "ping" || send[2].Opcode != "continuation" || send[2].Preview != "lo" || send[3].Size != 140 || send[3].Preview != base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0xff, 0x01}, 70)) || send[4].Opcode != "close" || recv[0].Preview != "hello" || recv[1].Opcode != "pong" || recv[2].Opcode != "binary" || recv[2].Size != 65536 || !recv[2].Truncated || recv[3].Opcode != "close" {
				t.Fatalf("send=%v recv=%v", send, recv)
			}
			if _, err := conn.Write(append(abnormal, afterBad...)); err != nil {
				t.Fatal(err)
			}
			if err := expectWire(reader, append(oversized, afterBig...)); err != nil {
				t.Fatal(err)
			}
			if err := <-originDone; err != nil {
				t.Fatal(err)
			}
			for !update.Truncated {
				update = streamDelta{}
				nextEvent(t, events, "ws", &update)
			}
			if update.Total != 9 {
				t.Fatalf("unexpected frames after parse failure: %+v", update)
			}
			apiRequest(t, api, http.MethodGet, route+"/ws-frames?limit=0", 400, nil)
			apiRequest(t, api, http.MethodPost, "/api/flows/clear", 204, nil)
			apiRequest(t, api, http.MethodGet, route+"/ws-frames", 404, nil)
			var remaining int
			if err := s.db.QueryRow("SELECT count(*) FROM ws_frames").Scan(&remaining); err != nil || remaining != 0 {
				t.Fatalf("orphan frames: %d %v", remaining, err)
			}
		})
	}
}

func TestCertificateDownloadThroughProxy(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("local certificate host reached upstream")
		w.WriteHeader(502)
	}))
	defer upstream.Close()
	s, ca, proxy := rig(t, nil, mustURL(t, upstream.URL), "tap.local")
	tr := &http.Transport{Proxy: http.ProxyURL(proxy)}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second}
	for _, tt := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/ca.crt", 200}, {"GET", "/ca.pem", 200}, {"GET", "/ca.der", 200}, {"GET", "/", 200}, {"HEAD", "/ca.crt", 200}, {"POST", "/ca.der", 405}, {"GET", "/missing", 404},
	} {
		req, _ := http.NewRequest(tt.method, "http://tap.local"+tt.path, nil)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != tt.status {
			t.Fatalf("%s %s: %v %v", tt.method, tt.path, res.Status, err)
		}
		if tt.method == "HEAD" {
			if len(data) != 0 || res.ContentLength == 0 {
				t.Fatal("bad HEAD response")
			}
		} else if tt.status == 200 && tt.path == "/" {
			if !bytes.Contains(data, []byte("安装 Verge Tap 根证书")) || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/html") {
				t.Fatal("missing install page")
			}
		} else if tt.status == 200 {
			if res.Header.Get("Content-Type") != "application/x-x509-ca-cert" || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment;") {
				t.Fatal(res.Header)
			}
			if tt.path != "/ca.der" {
				block, rest := pem.Decode(data)
				if block == nil || len(rest) != 0 || block.Type != "CERTIFICATE" {
					t.Fatal("bad PEM certificate")
				}
				disk, err := os.ReadFile(ca.Path)
				if err != nil || !bytes.Equal(data, disk) {
					t.Fatal("PEM differs from active root")
				}
				data = block.Bytes
			}
			cert, err := x509.ParseCertificate(data)
			if err != nil || !cert.Equal(ca.root) || cert.CheckSignatureFrom(cert) != nil {
				t.Fatalf("bad downloadable root: %v", err)
			}
		}
	}
	if res, err := client.Get("https://tap.local/ca.crt"); err == nil {
		res.Body.Close()
		t.Fatal("accepted certificate request over CONNECT")
	}
	for _, alias := range []string{"http://ｔａｐ。ｌｏｃａｌ/ca.crt", "http://tap。local/ca.crt", "http://tap.local。/ca.crt"} {
		res, err := client.Get(alias)
		if err != nil {
			t.Fatalf("%s: %v", alias, err)
		}
		data, readErr := io.ReadAll(res.Body)
		res.Body.Close()
		if readErr != nil || res.StatusCode != 200 || len(data) == 0 {
			t.Fatalf("%s: status=%s err=%v len=%d", alias, res.Status, readErr, len(data))
		}
	}
	if res, err := client.Get("https://ｔａｐ。ｌｏｃａｌ/ca.crt"); err == nil {
		res.Body.Close()
		t.Fatal("accepted IDNA tap.local over CONNECT")
	}
	if _, err := parseUpstream(context.Background(), "http://ｔａｐ。ｌｏｃａｌ:8080"); err == nil {
		t.Fatal("accepted IDNA tap.local as upstream")
	}
	var status struct {
		URL string `json:"cert_download_url"`
	}
	apiRequest(t, liveAPI(t, s), http.MethodGet, "/api/status", 200, &status)
	if status.URL != certDownloadURL {
		t.Fatalf("status URL %q", status.URL)
	}
}

func TestActivePostSSETruncatedRequestBlocksCurl(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: live\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer origin.Close()
	s, _, proxy := rig(t, nil, nil)
	api := liveAPI(t, s)
	tr := &http.Transport{Proxy: http.ProxyURL(proxy)}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 8 * time.Second}

	t.Run("truncated request body rejected while active", func(t *testing.T) {
		events := openEvents(t, api, "kind=sse&after_seq=0")
		payload := bytes.Repeat([]byte("a"), bodyLimit+1024)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, origin.URL+"/big", bytes.NewReader(payload))
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if line, err := bufio.NewReader(res.Body).ReadString('\n'); err != nil || line != "data: live\n" {
			t.Fatalf("read sse: %q %v", line, err)
		}
		var summary Summary
		nextEvent(t, events, "flow", &summary)
		var flow Flow
		route := fmt.Sprintf("/api/flows/%d", summary.ID)
		apiRequest(t, api, http.MethodGet, route, 200, &flow)
		if !flow.Active || flow.ReqSize != int64(len(payload)) || flow.Request.Size != bodyLimit || !flow.Request.Truncated {
			t.Fatalf("expected truncated active POST SSE: active=%v reqSize=%d ref=%+v", flow.Active, flow.ReqSize, flow.Request)
		}
		apiRequest(t, api, http.MethodGet, route+"/curl", 409, nil)
		cancel()
	})

	t.Run("complete small request body allowed while active", func(t *testing.T) {
		events := openEvents(t, api, "kind=sse&after_seq=0")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, origin.URL+"/small", strings.NewReader("hello"))
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if line, err := bufio.NewReader(res.Body).ReadString('\n'); err != nil || line != "data: live\n" {
			t.Fatalf("read sse: %q %v", line, err)
		}
		var summary Summary
		for {
			nextEvent(t, events, "flow", &summary)
			if summary.Path == "/small" {
				break
			}
		}
		var flow Flow
		route := fmt.Sprintf("/api/flows/%d", summary.ID)
		apiRequest(t, api, http.MethodGet, route, 200, &flow)
		if !flow.Active || flow.ReqSize != 5 || flow.Request.Size != 5 || flow.Request.Truncated {
			t.Fatalf("expected complete active POST SSE: active=%v reqSize=%d ref=%+v", flow.Active, flow.ReqSize, flow.Request)
		}
		curlReq, _ := http.NewRequest(http.MethodGet, api.URL+route+"/curl", nil)
		curlReq.Header.Set("X-Tap-Token", "ui-test")
		curlRes, err := http.DefaultClient.Do(curlReq)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(curlRes.Body)
		curlRes.Body.Close()
		if curlRes.StatusCode != 200 || !strings.Contains(string(body), base64.StdEncoding.EncodeToString([]byte("hello"))) {
			t.Fatalf("curl export: status=%d body=%q", curlRes.StatusCode, body)
		}
		cancel()
	})
}

func TestWebSocketSlowClientUnblocksOnCloseWrite(t *testing.T) {
	prev := wsDrainTimeout
	wsDrainTimeout = 100 * time.Millisecond
	t.Cleanup(func() { wsDrainTimeout = prev })

	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = buf.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Accept: s3pPLMBiTxaQ9kYGzzhZRbK+xOo=\r\n\r\n")
		if err := buf.Flush(); err != nil {
			return
		}
		chunk := wireFrame(0x82, false, bytes.Repeat([]byte{0x42}, 32<<10))
		for range 512 {
			if _, err := conn.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer origin.Close()

	s, _, proxy := rig(t, nil, nil)
	api := liveAPI(t, s)
	events := openEvents(t, api, "after_seq=0")
	conn, err := net.DialTimeout("tcp", proxy.Host, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	target := mustURL(t, origin.URL)
	fmt.Fprintf(conn, "GET ws://%s/slow HTTP/1.1\r\nHost: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", target.Host, target.Host)
	reader := bufio.NewReader(conn)
	res, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil || res.StatusCode != 101 {
		t.Fatalf("upgrade: %v %v", res, err)
	}
	var started Summary
	nextEvent(t, events, "flow", &started)

	// Never read from client so proxy->client Write blocks on full TCP window, then half-close client write.
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var flow Flow
		apiRequest(t, api, http.MethodGet, fmt.Sprintf("/api/flows/%d", started.ID), 200, &flow)
		if !flow.Active {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("stalled WebSocket client kept capture active after CloseWrite")
}

func TestHTTP2ConnectCloseWaitsForInnerHandlers(t *testing.T) {
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: hi\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	origin.EnableHTTP2 = true
	origin.StartTLS()
	defer origin.Close()

	dir := t.TempDir()
	store, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := OpenCA(dir)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(origin.Certificate())
	proxy := NewProxy(ca, store, nil, nil, roots)
	server := httptest.NewServer(proxy)
	defer server.Close()

	clientRoots := x509.NewCertPool()
	clientRoots.AddCert(ca.root)
	tr := &http.Transport{
		Proxy:             http.ProxyURL(mustURL(t, server.URL)),
		ForceAttemptHTTP2: true,
		TLSClientConfig:   &tls.Config{RootCAs: clientRoots},
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 5 * time.Second}

	const streams = 4
	responses := make([]*http.Response, 0, streams)
	for i := range streams {
		res, err := client.Get(fmt.Sprintf("%s/stream/%d", origin.URL, i))
		if err != nil {
			t.Fatal(err)
		}
		if res.ProtoMajor != 2 {
			res.Body.Close()
			t.Fatalf("expected HTTP/2 over CONNECT, got %s", res.Proto)
		}
		if line, err := bufio.NewReader(res.Body).ReadString('\n'); err != nil || line != "data: hi\n" {
			res.Body.Close()
			t.Fatalf("stream %d read: %q %v", i, line, err)
		}
		responses = append(responses, res)
	}
	defer func() {
		for _, res := range responses {
			res.Body.Close()
		}
	}()
	getPage(t, store, streams)

	// Closing proxy and immediately closing store must wait for all inner HTTP/2 handlers without race.
	proxy.Close()
	server.Close()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	p := getPage(t, reopened, streams)
	if len(p.Flows) != streams {
		t.Fatalf("expected %d flows, got %d", streams, len(p.Flows))
	}
}
