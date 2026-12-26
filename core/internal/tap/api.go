package tap

import (
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type API struct {
	version           string
	control           *controls
	proxy             *Proxy
	store             *Store
	runtime           Runtime
	uiToken, mcpToken string
	mcpAllowContent   bool
	mux               *http.ServeMux
}

func NewAPI(store *Store, runtime Runtime, uiToken, mcpToken string) *API {
	a := &API{store: store, runtime: runtime, uiToken: uiToken, mcpToken: mcpToken, mux: http.NewServeMux()}
	a.mux.HandleFunc("GET /api/status", a.status)
	a.mux.HandleFunc("GET /api/flows", a.list)
	a.mux.HandleFunc("GET /api/flows/{id}", a.flow)
	a.mux.HandleFunc("GET /api/flows/{id}/body", a.body)
	a.mux.HandleFunc("GET /api/flows/{id}/ws-frames", a.wsFrames)
	a.mux.HandleFunc("GET /api/flows/{id}/curl", a.curl)
	a.mux.HandleFunc("POST /api/flows/clear", a.clear)
	a.mux.HandleFunc("GET /api/events", a.events)
	a.mux.HandleFunc("POST /api/wait", a.waitHTTP)
	a.mux.HandleFunc("POST /api/inspect", a.inspectHTTP)
	a.mux.HandleFunc("POST /mcp", a.mcp)
	return a
}

func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Host != a.runtime.APIAddr {
		http.Error(w, "invalid Host", http.StatusForbidden)
		return
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 0 && (len(origins) != 1 || origins[0] != "http://"+a.runtime.APIAddr) {
		http.Error(w, "invalid Origin", http.StatusForbidden)
		return
	}
	// Reject noncanonical paths before choosing a credential domain.
	if r.URL.RawPath != "" || strings.Contains(r.URL.Path, "//") || strings.Contains(r.URL.Path, "/../") || strings.Contains(r.URL.Path, "/./") || strings.HasSuffix(r.URL.Path, "/") {
		http.NotFound(w, r)
		return
	}
	expected := a.uiToken
	if a.control != nil {
		creds := a.control.tokens.Load()
		expected = creds.UI
		if r.URL.Path == "/mcp" {
			expected = creds.MCP
			if a.control.temporaryCapture || !a.control.settings.Load().MCPEnabled {
				expected = ""
			}
		}
	} else if r.URL.Path == "/mcp" {
		expected = a.mcpToken
	}
	supplied := r.Header.Get("X-Tap-Token")
	if supplied == "" {
		supplied, _ = strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	if expected == "" || subtle.ConstantTimeCompare([]byte(supplied), []byte(expected)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	a.mux.ServeHTTP(w, r)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(value)
}

func (a *API) status(w http.ResponseWriter, r *http.Request) {
	var count, seq int64
	if err := a.store.db.QueryRowContext(r.Context(), "SELECT (SELECT count(*) FROM flows),seq FROM state WHERE singleton=1").Scan(&count, &seq); err != nil {
		http.Error(w, "storage unavailable", 500)
		return
	}
	runtime := a.runtime
	paused := false
	temporaryCapture := false
	if a.control != nil {
		runtime = a.control.runtime(runtime)
		paused = a.control.settings.Load().Paused
		temporaryCapture = a.control.temporaryCapture
	}
	writeJSON(w, struct {
		Runtime
		Diagnostics      bool     `json:"diagnostics"`
		TemporaryCapture bool     `json:"temporary_capture"`
		CertDownloadURL  string   `json:"cert_download_url"`
		Paused           bool     `json:"paused"`
		Running          bool     `json:"running"`
		Count            int64    `json:"capture_count"`
		Seq              int64    `json:"commit_seq"`
		Dropped          int64    `json:"dropped_flows"`
		Errors           int64    `json:"storage_errors"`
		Checkpoint       *Metrics `json:"checkpoint"`
	}{runtime, true, temporaryCapture, certDownloadURL, paused, true, count, seq, a.store.dropped.Load(), a.store.errors.Load(), a.store.metrics.Load()})
}

func queryInt(r *http.Request, key string, fallback, minValue, maxValue int64) (int64, error) {
	raw := r.URL.Query().Get(key)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < minValue || n > maxValue {
		return 0, fmt.Errorf("invalid %s", key)
	}
	return n, nil
}

func queryFilters(r *http.Request) (filters, error) {
	q := r.URL.Query()
	f := filters{Host: q.Get("host"), Path: q.Get("path"), Method: strings.ToUpper(q.Get("method")), Keyword: q.Get("keyword"), Kind: q.Get("kind")}
	var err error
	if q.Has("flow_id") && (q.Get("flow_id") == "" || len(q["flow_id"]) != 1) {
		return f, errors.New("invalid flow_id")
	}
	f.FlowID, err = queryInt(r, "flow_id", 0, 1, 1<<53-1)
	if err != nil {
		return f, err
	}
	f.Metadata = q.Get("view") == "metadata"
	if q.Get("view") != "" && !f.Metadata {
		return f, errors.New("invalid view")
	}
	status, err := queryInt(r, "status", 0, 100, 599)
	if err != nil {
		return f, err
	}
	limit, err := queryInt(r, "limit", 100, 1, 250)
	if err != nil {
		return f, err
	}
	f.Before, err = queryInt(r, "cursor", 0, 1, 1<<53-1)
	f.Status, f.Limit = int(status), int(limit)
	return f, err
}

func (a *API) list(w http.ResponseWriter, r *http.Request) {
	f, err := queryFilters(r)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	p, err := a.store.list(r.Context(), f)
	if err != nil {
		http.Error(w, "storage unavailable", 500)
		return
	}
	if f.Metadata {
		items := make([]safeFlow, 0, len(p.Flows))
		for _, flow := range p.Flows {
			items = append(items, safeSummary(flow))
		}
		writeJSON(w, map[string]any{"flows": items, "commit_seq": p.Seq, "next_cursor": p.Next})
		return
	}
	writeJSON(w, p)
}

func (a *API) lookup(w http.ResponseWriter, r *http.Request) (Flow, string, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "invalid flow ID", 400)
		return Flow{}, "", false
	}
	f, name, err := a.store.get(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return Flow{}, "", false
	}
	if err != nil {
		http.Error(w, "storage unavailable", 500)
		return Flow{}, "", false
	}
	return f, name, true
}

func (a *API) flow(w http.ResponseWriter, r *http.Request) {
	if f, _, ok := a.lookup(w, r); ok {
		if view := r.URL.Query().Get("view"); view != "" {
			if view != "metadata" {
				http.Error(w, "invalid view", 400)
				return
			}
			writeJSON(w, struct {
				safeFlow
				UpstreamProtocol string `json:"upstream_protocol,omitempty"`
				Error            string `json:"error,omitempty"`
			}{safeSummary(f.Summary), f.UpstreamProtocol, sanitizeInspectError(f.Error)})
			return
		}
		writeJSON(w, f)
	}
}

func (a *API) body(w http.ResponseWriter, r *http.Request) {
	f, name, ok := a.lookup(w, r)
	if !ok {
		return
	}
	var side int
	switch r.URL.Query().Get("side") {
	case "request":
	case "response":
		side = 1
	default:
		http.Error(w, "side must be request or response", 400)
		return
	}
	offset, err := queryInt(r, "offset", 0, 0, maxDecoded)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	limit, err := queryInt(r, "limit", 32<<10, 1, maxPreview)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	p, err := a.store.body(r.Context(), f, name, side, offset, int(limit), r.URL.Query().Get("decode") == "true")
	if err != nil {
		renderBodyError(w, err)
		return
	}
	writeJSON(w, p)
}

func (a *API) curl(w http.ResponseWriter, r *http.Request) {
	f, name, ok := a.lookup(w, r)
	if !ok {
		return
	}
	if f.Request.Truncated {
		http.Error(w, "request body was only partially captured", 409)
		return
	}
	var body []byte
	if f.Request.Size > 0 {
		var err error
		body, err = os.ReadFile(a.store.bodyPath(name, 0))
		if err != nil {
			renderBodyError(w, err)
			return
		}
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, exportCurl(f, body))
}

func (a *API) clear(w http.ResponseWriter, r *http.Request) {
	if err := a.store.Clear(r.Context()); err != nil {
		http.Error(w, "could not clear captures", 500)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func event(w io.Writer, name string, seq int64, data any) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", seq, name, encoded)
	return err
}

func (a *API) events(w http.ResponseWriter, r *http.Request) {
	after, err := queryInt(r, "after_seq", 0, 0, 1<<53-1)
	if r.URL.Query().Get("after_seq") == "" && r.Header.Get("Last-Event-ID") != "" {
		after, err = strconv.ParseInt(r.Header.Get("Last-Event-ID"), 10, 64)
	}
	if err != nil || after < 0 {
		http.Error(w, "invalid after_seq", 400)
		return
	}
	f, err := queryFilters(r)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	controller := http.NewResponseController(w)
	write := func(callback func() error) error {
		_ = controller.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if err := callback(); err != nil {
			return err
		}
		return controller.Flush()
	}
	if write(func() error { _, err := io.WriteString(w, ": connected\n\n"); return err }) != nil {
		return
	}
	revision := ^uint64(0)
	var breakWake <-chan struct{}
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		var wake <-chan struct{}
		if f.Kind != "breakpoints" {
			wake = a.store.wake()
		}
		if a.control != nil && !f.Metadata && f.FlowID == 0 {
			list, current, changed := a.control.breaks.snapshot()
			breakWake = changed
			if current != revision {
				revision = current
				if write(func() error { return event(w, "breakpoints", after, map[string]int{"pending_count": len(list)}) }) != nil {
					return
				}
			}
		}
		if f.Kind != "breakpoints" {
			updates, high, reset, err := a.store.updates(r.Context(), after, f)
			if err != nil {
				return
			}
			if reset {
				_ = write(func() error { return event(w, "reset", high, map[string]int64{"commit_seq": high}) })
				return
			}
			if high > after {
				if write(func() error {
					var cursor int64
					for _, update := range updates {
						cursor = update.seq
						var payload any = update.payload
						if f.Metadata {
							var summary Summary
							if err := json.Unmarshal(update.payload, &summary); err != nil {
								return err
							}
							payload = safeSummary(summary)
						}
						if err := event(w, update.kind, update.seq, payload); err != nil {
							return err
						}
					}
					if cursor < high && len(updates) < updatePageSize {
						return event(w, "cursor", high, map[string]int64{"commit_seq": high})
					}
					return nil
				}) != nil {
					return
				}
				if len(updates) == updatePageSize {
					after = updates[len(updates)-1].seq
					continue
				}
				after = high
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-wake:
		case <-breakWake:
		case <-ticker.C:
			if write(func() error { _, err := io.WriteString(w, ": heartbeat\n\n"); return err }) != nil {
				return
			}
		}
	}
}
