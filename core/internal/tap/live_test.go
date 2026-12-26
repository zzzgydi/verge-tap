package tap

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLiveWebSocketCapacityEviction(t *testing.T) {
	s, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c := s.Begin(Flow{Summary: Summary{IsWebSocket: true, Status: 101}})
	live := s.startLive(c, "")
	live.input[0].observe(wireFrame(0x81, true, []byte("hello")))
	result := make(chan captureResult, 1)
	c.result = result
	s.Finish(c)
	var recorded captureResult
	select {
	case recorded = <-result:
	case <-ctx.Done():
		t.Fatal("capture did not complete")
	}
	frames, err := s.wsFrames(ctx, recorded.id, 0, 10)
	if recorded.err != nil || err != nil || len(frames.Frames) != 1 {
		t.Fatalf("initial capture: %v %v %v", recorded, frames, err)
	}
	var bytes int64
	if err := s.db.QueryRowContext(ctx, "SELECT body_bytes FROM flows WHERE seq=?", recorded.id).Scan(&bytes); err != nil {
		t.Fatal(err)
	}
	s.diskLimit.Store(bytes)
	newFlow := s.Begin(Flow{Summary: Summary{Method: "GET", Path: "/new"}})
	newFlow.result = result
	s.Finish(newFlow)
	select {
	case newer := <-result:
		if newer.err != nil {
			t.Fatal(newer.err)
		}
	case <-ctx.Done():
		t.Fatal("new capture did not complete")
	}
	if _, err := s.wsFrames(ctx, recorded.id, 0, 10); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("evicted flow query: %v", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM ws_frames").Scan(&count); err != nil || count != 0 {
		t.Fatalf("orphan frames: %d %v", count, err)
	}
}

func TestFinalCommitTransientBusyRetries(t *testing.T) {
	prev := finalCommitBackoffs
	finalCommitBackoffs = []time.Duration{40 * time.Millisecond, 60 * time.Millisecond, 100 * time.Millisecond}
	t.Cleanup(func() { finalCommitBackoffs = prev })

	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.db.SetMaxOpenConns(1)
	if _, err := s.db.Exec("PRAGMA busy_timeout=40"); err != nil {
		t.Fatal(err)
	}

	c := s.Begin(Flow{Summary: Summary{IsSSE: true, Status: 200, Method: "GET", Path: "/retry"}})
	s.startLive(c, "")
	id := getPage(t, s, 1).Flows[0].ID

	// Hold a write lock from an independent connection long enough to fail attempt 1, then release before retries exhaust.
	dsn := sqliteDSN(filepath.Join(dir, "flows.sqlite"), "")
	blocker, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	tx, err := blocker.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("UPDATE state SET seq=seq WHERE singleton=1"); err != nil {
		t.Fatal(err)
	}

	result := make(chan captureResult, 1)
	c.result = result
	s.Finish(c)
	time.Sleep(70 * time.Millisecond)
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-result:
		if got.err != nil {
			t.Fatalf("expected retry to succeed, got %v", got.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("final commit timed out")
	}
	flow, _, err := s.get(context.Background(), id)
	if err != nil || flow.Active {
		t.Fatalf("expected inactive flow after retry: flow=%+v err=%v", flow, err)
	}
}

func TestFinalCommitPersistentFailureCleansUpLiveRow(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	c := s.Begin(Flow{Summary: Summary{IsSSE: true, Status: 200, Method: "GET", Path: "/fail"}})
	s.startLive(c, "")
	id := getPage(t, s, 1).Flows[0].ID

	// Inject a deterministic failure on the final flow_updates insert for the existing live flow.
	if _, err := s.db.Exec(`CREATE TRIGGER fail_final_commit BEFORE INSERT ON flow_updates
		WHEN NEW.kind='flow' AND EXISTS(SELECT 1 FROM flows WHERE seq=NEW.flow_id)
		BEGIN SELECT RAISE(ABORT, 'injected final commit failure'); END;`); err != nil {
		t.Fatal(err)
	}

	result := make(chan captureResult, 1)
	c.result = result
	s.Finish(c)
	select {
	case got := <-result:
		if got.err == nil {
			t.Fatal("expected injected failure")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("final commit timed out")
	}

	flow, _, err := s.get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, high, reset, err := s.updates(t.Context(), id, filters{}); err != nil || !reset || high <= id {
		t.Fatalf("stale cursor after failed commit %d %v %v", high, reset, err)
	}
	if flow.Active || flow.Error != "capture finalization failed" {
		t.Fatalf("expected failed live row to be finalized inactive, got active=%v error=%q", flow.Active, flow.Error)
	}
}

func TestMCPTokenPersistedBeforeRemovingSessionTokens(t *testing.T) {
	dir := t.TempDir()
	tokensPath := filepath.Join(dir, "tokens.json")
	original := []byte("{\"ui\":\"old-ui\",\"mcp\":\"rotated-mcp-token\"}\n")
	if err := os.WriteFile(tokensPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	// Make mcp-token.json a non-empty directory so persisting MCP token fails.
	mcpDir := filepath.Join(dir, "mcp-token.json")
	if err := os.Mkdir(mcpDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mcpDir, "block"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}

	// 1. openControls with NoRuntimeFile must not remove tokens.json if saving mcp-token.json fails.
	_, err := openControls(context.Background(), dir, dir, Config{NoRuntimeFile: true, Upstream: "direct"}, nil)
	if err == nil {
		t.Fatal("expected openControls to fail when mcp-token.json cannot be written")
	}
	if got, readErr := os.ReadFile(tokensPath); readErr != nil || string(got) != string(original) {
		t.Fatalf("tokens.json lost on openControls failure: %q %v", got, readErr)
	}

	// 2. clearSessionTokens must not remove tokens.json if persistMCP fails.
	c := &controls{dir: dir}
	c.tokens.Store(&credentials{UI: "ui", MCP: "rotated-mcp-token"})
	if err := c.clearSessionTokens(); err == nil {
		t.Fatal("expected clearSessionTokens to fail when mcp-token.json cannot be written")
	}
	if got, readErr := os.ReadFile(tokensPath); readErr != nil || string(got) != string(original) {
		t.Fatalf("tokens.json lost on clearSessionTokens failure: %q %v", got, readErr)
	}
}

func TestSQLiteDSN(t *testing.T) {
	const query = "_pragma=busy_timeout(3000)"
	cases := []struct {
		name string
		path string
		want string
	}{
		{"unix", "/tmp/verge-tap/flows.sqlite", "file:///tmp/verge-tap/flows.sqlite?" + query},
		{"windows drive", "C:/Users/alice/AppData/Roaming/verge-tap/flows.sqlite", "file:///C:/Users/alice/AppData/Roaming/verge-tap/flows.sqlite?" + query},
		{"windows special chars", "C:/Users/alice #1/dir?%/flows.sqlite", "file:///C:/Users/alice%20%231/dir%3F%25/flows.sqlite?" + query},
		{"windows unc", "//server/share/verge-tap/flows.sqlite", "file:////server/share/verge-tap/flows.sqlite?" + query},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sqliteDSN(tc.path, query)
			if got != tc.want {
				t.Fatalf("sqliteDSN(%q) = %q, want %q", tc.path, got, tc.want)
			}
			parsed, err := url.Parse(got)
			if err != nil {
				t.Fatal(err)
			}
			if parsed.Host != "" {
				t.Fatalf("DSN %q has invalid authority %q", got, parsed.Host)
			}
		})
	}

	specialDir := filepath.Join(t.TempDir(), "tap #1%dir")
	s, err := OpenStore(specialDir)
	if err != nil {
		t.Fatalf("OpenStore(%q): %v", specialDir, err)
	}
	defer s.Close()
	c := s.Begin(Flow{Summary: Summary{Method: "GET", Host: "example.test", Path: "/ok", Status: 200}})
	s.Finish(c)
	if p := getPage(t, s, 1); len(p.Flows) != 1 || p.Flows[0].Path != "/ok" {
		t.Fatalf("unexpected flows in special dir: %+v", p)
	}
}

func TestOpenStoreCrashRecovery(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	c := s.Begin(Flow{Summary: Summary{Method: "GET", Host: "example.test", Path: "/stream", Status: 200, IsSSE: true}})
	s.Add(c, 1, []byte("data: hello\n\n"))
	s.Finish(c)
	id := getPage(t, s, 1).Flows[0].ID
	flow, name, err := s.get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an unclean crash leaving capture_active=true and an orphaned body file.
	flow.Active = true
	activeDetail, err := json.Marshal(flow)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("UPDATE flows SET detail=? WHERE seq=?", activeDetail, id); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(dir, "bodies", strings.Repeat("a", 32)+".response")
	if err := os.WriteFile(orphan, []byte("orphan"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	recovered, _, err := reopened.get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if _, high, reset, err := reopened.updates(t.Context(), id, filters{}); err != nil || !reset || high <= id {
		t.Fatalf("stale cursor after restart %d %v %v", high, reset, err)
	}
	if recovered.Active {
		t.Fatal("reopened store kept crashed flow capture_active=true")
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("orphan body file was not removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "bodies", name+".response")); err != nil {
		t.Fatalf("valid flow body file was removed: %v", err)
	}
}

func TestRunWithoutUserConfigDir(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("AppData", "")
	t.Setenv("APPDATA", "")
	t.Setenv("VERGE_DATA_DIR", "")

	for _, upstream := range []string{"direct", "auto"} {
		t.Run(upstream, func(t *testing.T) {
			l := startLocalTapWithConfig(t, Config{
				Dir:       t.TempDir(),
				ProxyAddr: "127.0.0.1:0",
				APIAddr:   "127.0.0.1:0",
				Upstream:  upstream,
			})
			if l.runtime.UpstreamKind != "direct" {
				t.Fatalf("expected direct upstream fallback, got %+v", l.runtime)
			}
		})
	}
}

func TestVergeProfileCRLFDiscovery(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	profilesDir := filepath.Join(root, "Verge", "profiles")
	if err := os.MkdirAll(profilesDir, 0700); err != nil {
		t.Fatal(err)
	}
	yaml := fmt.Sprintf("port: 7891\r\nmixed-port: %s\r\n", port)
	if err := os.WriteFile(filepath.Join(profilesDir, "runtime-config.yaml"), []byte(yaml), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VERGE_DATA_DIR", "")
	got, state := discoverVerge(context.Background(), root, "")
	if got != "http://127.0.0.1:"+port || state != "profile" {
		t.Fatalf("discoverVerge CRLF = (%q, %q), want (http://127.0.0.1:%s, profile)", got, state, port)
	}
}
