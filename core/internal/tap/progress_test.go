package tap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStreamObservations(t *testing.T) {
	for _, media := range []string{"text/event-stream", "application/x-ndjson", "application/json"} {
		t.Run(media, func(t *testing.T) {
			s, _, proxy := rig(t, nil, nil)
			api := liveAPI(t, s)
			send, finish := make(chan struct{}), make(chan struct{})
			defer close(finish)
			sse := media == "text/event-stream"
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", media)
				w.WriteHeader(200)
				w.(http.Flusher).Flush()
				select {
				case <-send:
				case <-r.Context().Done():
					return
				}
				chunk := "{\"private\":true}\n"
				if sse {
					chunk = strings.Repeat(": keep-alive\r\n\r\n", 4)
				}
				fmt.Fprint(w, chunk)
				w.(http.Flusher).Flush()
				select {
				case <-finish:
				case <-r.Context().Done():
				}
			}))
			defer origin.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "GET", origin.URL+"/private?token=hidden", nil)
			client := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}
			done := make(chan error, 1)
			go func() {
				res, err := client.Do(req)
				if err == nil {
					defer res.Body.Close()
					var buf bytes.Buffer
					_, err = buf.ReadFrom(res.Body)
				}
				done <- err
			}()
			first := getPage(t, s, 1).Flows[0]
			if !first.Active || first.Timing == nil || first.Timing.FirstBodyByteMS != nil || first.SSECount != 0 {
				t.Fatalf("before body %+v", first)
			}
			close(send)
			got, err := s.wait(ctx, waitArgs{FlowID: first.ID, Until: "first_body_byte", Timeout: 2500})
			if err != nil || got.Timeout || got.Snapshot == nil || got.Snapshot.Timing.FirstBodyByteMS == nil {
				t.Fatalf("first byte %+v %v", got, err)
			}
			for got.Snapshot.ResponseSize == 0 || (sse && got.Snapshot.StreamProgress.SSECommentCount < 4) {
				got, err = s.wait(ctx, waitArgs{After: &got.Next, FlowID: first.ID, Timeout: 2000})
				if err != nil || got.Timeout || got.Snapshot == nil {
					t.Fatalf("no progress %+v %v", got, err)
				}
			}
			if got.Snapshot.SSECount != 0 || got.Snapshot.StreamProgress.FirstSSEEventMS != nil || got.Snapshot.StreamProgress.LastActivityMS == nil {
				t.Fatalf("partial flow %+v", got)
			}
			if sse && (got.Snapshot.StreamProgress.FirstSSECommentMS == nil || got.Snapshot.StreamProgress.LastSSECommentMS == nil) {
				t.Fatal("missing heartbeats")
			}
			var snapshot map[string]any
			apiRequest(t, api, "GET", fmt.Sprintf("/api/flows/%d?view=metadata", first.ID), 200, &snapshot)
			encoded, _ := json.Marshal(snapshot)
			if bytes.Contains(encoded, []byte("private")) || bytes.Contains(encoded, []byte("headers\"")) {
				t.Fatal("unsafe metadata")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("cancelled client did not exit")
			}
		})
	}
}

func TestWaitCursorAndPermissions(t *testing.T) {
	s, _, _ := rig(t, nil, nil)
	api := liveAPI(t, s)
	for i := 0; i < 3; i++ {
		s.Finish(s.Begin(Flow{Summary: Summary{Host: "test.local", Path: "/private"}}))
	}
	p := getPage(t, s, 3)
	zero := int64(0)
	out, err := s.wait(t.Context(), waitArgs{After: &zero, Limit: 2})
	if err != nil || len(out.Events) != 2 || !out.Truncated || out.Next != 2 {
		t.Fatalf("page %+v %v", out, err)
	}
	out, err = s.wait(t.Context(), waitArgs{After: &out.Next})
	if err != nil || len(out.Events) != 1 || out.Events[0].ID != 3 || out.Next != p.Seq {
		t.Fatalf("resume %+v %v", out, err)
	}
	out, err = s.wait(t.Context(), waitArgs{Timeout: 15})
	if err != nil || !out.Timeout || out.Next != p.Seq {
		t.Fatalf("timeout %+v %v", out, err)
	}
	for _, args := range []waitArgs{{Timeout: 15001}, {Until: "completed"}, {Kind: "unknown"}, {Limit: 101}} {
		if _, err := s.wait(t.Context(), args); err != errWaitArgs {
			t.Fatal("accepted invalid arguments")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.wait(ctx, waitArgs{}); err == nil || len(s.waiters) > 0 {
		t.Fatal("cancelled wait leaked")
	}
	for range cap(s.waiters) {
		s.waiters <- struct{}{}
	}
	if _, err := s.wait(t.Context(), waitArgs{}); err != errWaitBusy {
		t.Fatal("waiter cap")
	}
	for range cap(s.waiters) {
		<-s.waiters
	}
	scanner := openEvents(t, api, "flow_id=2&view=metadata")
	var filtered map[string]any
	nextEvent(t, scanner, "flow", &filtered)
	if filtered["id"] != float64(2) || filtered["path"] != nil {
		t.Fatalf("filter %+v", filtered)
	}
	apiRequest(t, api, "GET", "/api/events?flow_id=0", 400, nil)
	apiRequest(t, api, "GET", "/api/flows?flow_id=", 400, nil)
	apiRequest(t, api, "GET", "/api/flows?flow_id=1&flow_id=2", 400, nil)
	apiRequest(t, api, "POST", "/api/flows/clear", 204, nil)
	out, err = s.wait(t.Context(), waitArgs{After: &zero, FlowID: 1})
	if err != nil || !out.Reset || out.Snapshot != nil {
		t.Fatalf("reset %+v %v", out, err)
	}
}

func TestSSEWaitMilestones(t *testing.T) {
	s, _, _ := rig(t, nil, nil)
	c := s.Begin(Flow{Summary: Summary{IsSSE: true, Status: 200}})
	live := s.startLive(c, "")
	first := getPage(t, s, 1).Flows[0]
	live.input[0].observe([]byte(": one\n\ndata: sensitive\n\n"))
	got, err := s.wait(t.Context(), waitArgs{FlowID: first.ID, Until: "first_sse_event"})
	if err != nil || got.Timeout || got.Snapshot.StreamProgress.FirstSSEEventMS == nil {
		t.Fatalf("%+v %v", got, err)
	}
	live.input[0].observe([]byte(": two\n\n"))
	s.Finish(c)
	got, err = s.wait(t.Context(), waitArgs{FlowID: first.ID, Until: "completed"})
	if err != nil || got.Timeout || got.Snapshot.Active || got.Snapshot.StreamProgress.SSECommentCount != 2 {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestWaitStrictFiltersAndSecondPage(t *testing.T) {
	for _, input := range []string{`{"flowId":5}`, `{"flow_id":0}`, `{"flow_id":null}`, `{"flow_id":-1}`, `{}{}`} {
		if _, err := decodeWait(strings.NewReader(input)); err == nil {
			t.Fatal(input)
		}
	}
	args, err := decodeWait(strings.NewReader(`{"flow_id":1,"timeout_ms":2}`))
	if err != nil || args.FlowID != 1 || args.Timeout != 2 {
		t.Fatalf("%+v %v", args, err)
	}
	s, _, _ := rig(t, nil, nil)
	for range updatePageSize + 2 {
		commitSyntheticFlow(t, s, Flow{Summary: Summary{Host: "example.test"}}, nil, nil)
	}
	p := getPage(t, s, updatePageSize+2)
	zero := int64(0)
	out, err := s.wait(t.Context(), waitArgs{After: &zero, Limit: 100})
	if err != nil || len(out.Events) != updatePageSize+2 || out.Truncated || out.Next != p.Seq {
		t.Fatalf("%d %d %v", len(out.Events), out.Next, err)
	}
}

func TestIncompleteCredentialsAreNotPreviewed(t *testing.T) {
	for _, input := range []string{`{"credentials":["hidden"],"tail":"`, `{"tokens":{"a":"hidden"},"tail":"`} {
		text, reason := sanitizeInspectBodyText(input, "application/json", true)
		if strings.Contains(text, "hidden") || reason == "" || strings.Contains(sanitizeInspectEventText(input), "hidden") {
			t.Fatal("returned malformed JSON")
		}
	}
	encoded, err := json.Marshal(safeSummary(Summary{}))
	if err != nil || bytes.Contains(encoded, []byte("headers_ms")) {
		t.Fatal("unknown header timing was emitted")
	}
}

func TestWaitRetentionBoundary(t *testing.T) {
	s, _, _ := rig(t, nil, nil)
	// Advance the sequence without writing a thousand unrelated flow fixtures.
	if _, err := s.db.Exec("UPDATE state SET seq=1000 WHERE singleton=1"); err != nil {
		t.Fatal(err)
	}
	id := commitSyntheticFlow(t, s, Flow{Summary: Summary{Host: "example.test"}}, nil, nil)
	for _, tc := range []struct {
		after int64
		reset bool
	}{{0, true}, {1, false}, {id + 1, true}} {
		out, err := s.wait(t.Context(), waitArgs{FlowID: id, After: &tc.after, Timeout: 100})
		if err != nil || out.Reset != tc.reset || out.Next != id || out.Timeout {
			t.Fatalf("after %d: %+v %v", tc.after, out, err)
		}
		if tc.reset {
			if len(out.Events) > 0 || out.Snapshot != nil {
				t.Fatal("reset returned old data")
			}
		} else if len(out.Events) != 1 || out.Snapshot == nil || out.Snapshot.ID != id {
			t.Fatal("last retained update missing")
		}
	}
}
