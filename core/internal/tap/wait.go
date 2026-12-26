package tap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

type waitArgs struct {
	After   *int64 `json:"after_seq"`
	FlowID  int64  `json:"flow_id"`
	Host    string `json:"host"`
	Kind    string `json:"kind"`
	Until   string `json:"until"`
	Timeout int    `json:"timeout_ms"`
	Limit   int    `json:"max_events"`
}

type waitResult struct {
	Events    []safeFlow `json:"events"`
	Snapshot  *safeFlow  `json:"flow_snapshot,omitempty"`
	Next      int64      `json:"next_after_seq"`
	Timeout   bool       `json:"timed_out"`
	Reset     bool       `json:"reset_required"`
	Truncated bool       `json:"truncated"`
}

var errWaitArgs = errors.New("invalid wait parameters")
var errWaitBusy = errors.New("too many concurrent waits")
var errWaitMissing = errors.New("flow not found")

func (a *waitArgs) defaults() error {
	if a.Timeout == 0 {
		a.Timeout = 5000
	}
	if a.Limit == 0 {
		a.Limit = 50
	}
	if a.Timeout < 1 || a.Timeout > 15000 || a.Limit < 1 || a.Limit > 100 || len(a.Host) > 253 || a.FlowID < 0 || a.After != nil && *a.After < 0 {
		return errWaitArgs
	}
	switch a.Kind {
	case "", "sse", "api", "errors", "matched":
	default:
		return errWaitArgs
	}
	switch a.Until {
	case "", "any":
	case "first_body_byte", "first_sse_event", "completed":
		if a.FlowID == 0 {
			return errWaitArgs
		}
	default:
		return errWaitArgs
	}
	return nil
}

func (a waitArgs) reached(f safeFlow) bool {
	if !f.Active {
		return true
	}
	switch a.Until {
	case "first_body_byte":
		return f.Timing != nil && f.Timing.FirstBodyByteMS != nil
	case "first_sse_event":
		return f.SSECount > 0
	case "completed":
		return false
	}
	return true
}

func (s *Store) wait(ctx context.Context, a waitArgs) (waitResult, error) {
	out := waitResult{Events: []safeFlow{}}
	if err := a.defaults(); err != nil {
		return out, err
	}
	select {
	case s.waiters <- struct{}{}:
		defer func() { <-s.waiters }()
	default:
		return out, errWaitBusy
	}
	timer := time.NewTimer(time.Duration(a.Timeout) * time.Millisecond)
	defer timer.Stop()
	f := filters{FlowID: a.FlowID, Host: a.Host, Kind: a.Kind, Limit: 1, Metadata: true}
	if a.After != nil {
		out.Next = *a.After
	}
	first := true
	for {
		// Subscribe before reading so a commit between SELECT and select is not lost.
		wake := s.wake()
		if a.FlowID != 0 || first && a.After == nil {
			p, err := s.list(ctx, f)
			if err != nil {
				return out, err
			}
			if first && a.After == nil {
				out.Next = p.Seq
			}
			out.Snapshot = nil
			if a.FlowID != 0 && len(p.Flows) > 0 {
				snapshot := safeSummary(p.Flows[0])
				out.Snapshot = &snapshot
			}
		}
		first = false
		changes, high, reset, err := s.updates(ctx, out.Next, f)
		if err != nil {
			return out, err
		}
		if reset {
			out.Reset = true
			out.Next = high
			out.Snapshot = nil
			return out, nil
		}
		for _, u := range changes {
			var row Summary
			if err := json.Unmarshal(u.payload, &row); err != nil {
				return out, err
			}
			item := safeSummary(row)
			if a.FlowID != 0 {
				out.Snapshot = &item
			}
			out.Next = u.seq
			if a.reached(item) {
				out.Events = append(out.Events, item)
			}
			if len(out.Events) == a.Limit {
				out.Truncated = out.Next < high
				return out, nil
			}
		}
		if len(changes) < updatePageSize {
			out.Next = high
		}
		if len(changes) == updatePageSize && out.Next < high {
			continue
		}
		if len(out.Events) > 0 {
			return out, nil
		}
		if a.FlowID != 0 {
			if out.Snapshot == nil {
				return out, errWaitMissing
			}
			if !out.Snapshot.Active || (a.Until != "" && a.Until != "any" && a.reached(*out.Snapshot)) {
				return out, nil
			}
		}
		if out.Timeout {
			return out, nil
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-timer.C:
			out.Timeout = true
		case <-wake:
		}
	}
}

// A misspelled filter or an explicit zero must never widen a targeted wait.
func decodeWait(r io.Reader) (waitArgs, error) {
	var wire struct {
		waitArgs
		Flow json.RawMessage `json:"flow_id"`
	}
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if d.Decode(&wire) != nil || d.Decode(new(any)) != io.EOF {
		return waitArgs{}, errWaitArgs
	}
	args := wire.waitArgs
	if wire.Flow != nil && (json.Unmarshal(wire.Flow, &args.FlowID) != nil || args.FlowID <= 0) {
		return waitArgs{}, errWaitArgs
	}
	return args, nil
}

func (a *API) waitHTTP(w http.ResponseWriter, r *http.Request) {
	args, err := decodeWait(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil {
		http.Error(w, errWaitArgs.Error(), 400)
		return
	}
	result, err := a.store.wait(r.Context(), args)
	switch err {
	case nil:
		writeJSON(w, result)
	case errWaitMissing:
		http.Error(w, err.Error(), 404)
	case errWaitArgs:
		http.Error(w, err.Error(), 400)
	case errWaitBusy:
		http.Error(w, err.Error(), 409)
	default:
		http.Error(w, "wait failed", 500)
	}
}

func mcpWaitTool() map[string]any {
	return mcpTool("tap_wait_events", "Wait for redacted flow snapshots. Use after_seq to resume. For a flow_id, until may be any, first_body_byte, first_sse_event or completed. Timeout up to 15000 ms.", map[string]string{"after_seq": "integer", "flow_id": "integer", "until": "string", "host": "string", "kind": "string", "timeout_ms": "integer", "max_events": "integer"})
}

func (a *API) mcpWait(w http.ResponseWriter, r *http.Request, id, params json.RawMessage) {
	if len(params) == 0 {
		params = json.RawMessage("{}")
	}
	args, err := decodeWait(bytes.NewReader(params))
	if err != nil {
		rpcError(w, id, -32602, errWaitArgs.Error())
		return
	}
	out, err := a.store.wait(r.Context(), args)
	switch err {
	case nil:
		data, err := json.Marshal(out)
		if err != nil {
			rpcError(w, id, -32603, "wait failed")
			return
		}
		writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": id, "result": map[string]any{"structuredContent": out, "content": []map[string]string{{"type": "text", "text": string(data)}}}})
	case errWaitArgs, errWaitMissing:
		rpcError(w, id, -32602, err.Error())
	case errWaitBusy:
		rpcError(w, id, -32000, err.Error())
	default:
		rpcError(w, id, -32603, "wait failed")
	}
}
