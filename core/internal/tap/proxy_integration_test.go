package tap

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func TestWebSocketUpgrade(t *testing.T) {
	origin := httptest.NewServer(websocket.Handler(func(conn *websocket.Conn) {
		var message string
		if err := websocket.Message.Receive(conn, &message); err != nil {
			t.Error(err)
			return
		}
		if err := websocket.Message.Send(conn, "echo: "+message); err != nil {
			t.Error(err)
		}
	}))
	defer origin.Close()
	s, _, proxy := rig(t, nil, nil)
	conn, err := net.DialTimeout("tcp", proxy.Host, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, err = fmt.Fprintf(conn, "GET %s/echo HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", origin.URL, strings.TrimPrefix(origin.URL, "http://"), origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	res, err := http.ReadResponse(reader, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 101 || res.Header.Get("Sec-Websocket-Accept") != "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=" {
		t.Fatalf("upgrade failed: %s %v", res.Status, res.Header)
	}
	// One masked client text frame, with a four-byte mask and one-byte payload.
	if _, err := conn.Write([]byte{0x81, 0x81, 1, 2, 3, 4, 'a' ^ 1}); err != nil {
		t.Fatal(err)
	}
	frame := make([]byte, 9)
	if _, err := io.ReadFull(reader, frame); err != nil || frame[0] != 0x81 || frame[1] != 7 || string(frame[2:]) != "echo: a" {
		t.Fatalf("bad echo frame %q: %v", frame, err)
	}
	f := getPage(t, s, 1).Flows[0]
	if f.Status != 101 || !strings.Contains(f.Protocol, "WebSocket") {
		t.Fatalf("missing handshake metadata: %+v", f)
	}
}

func TestVergeDiscoveryAndExplicitUpstream(t *testing.T) {
	const target = "http://test.invalid/over-upstream"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() != target {
			t.Errorf("upstream got %s", r.URL)
		}
		fmt.Fprint(w, "through upstream")
	}))
	defer upstream.Close()
	address := mustURL(t, upstream.URL).Host
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime.json")
	record := json.RawMessage(fmt.Sprintf("{\"pid\":%d,\"mixed_port\":%s}", os.Getpid(), port))
	if err := writeJSONFile(path, record); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got, state := discoverVerge(ctx, dir, path); got != upstream.URL || state != "runtime" {
		t.Fatalf("Verge discovery returned %q %q", got, state)
	}
	if got, state := discoverVerge(ctx, dir, path, address); got != "" || state != "unavailable" {
		t.Fatalf("discovered Tap's own listener: %q %q", got, state)
	}
	if _, err := parseUpstream(ctx, upstream.URL, address); err == nil {
		t.Fatal("accepted Tap's own listener as upstream")
	}
	selected, err := parseUpstream(ctx, upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	_, _, proxy := rig(t, nil, selected)
	transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
	defer transport.CloseIdleConnections()
	res, err := (&http.Client{Transport: transport, Timeout: 5 * time.Second}).Get(target)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if res.StatusCode != 200 || err != nil || string(b) != "through upstream" {
		t.Fatalf("unexpected response %d %q: %v", res.StatusCode, b, err)
	}
}
