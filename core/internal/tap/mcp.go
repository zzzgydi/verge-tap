package tap

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type safeFlow struct {
	ID           int64  `json:"id"`
	Seq          int64  `json:"commit_seq"`
	Method       string `json:"method"`
	Scheme       string `json:"scheme"`
	Host         string `json:"host"`
	Status       int    `json:"status"`
	Protocol     string `json:"protocol"`
	MediaType    string `json:"content_type"`
	RequestSize  int64  `json:"req_size"`
	ResponseSize int64  `json:"res_size"`
	Duration     int64  `json:"duration_ms"`
	SSECount     int64  `json:"sse_event_count"`
	Created      string `json:"created_at"`
}

func safeMedia(value string) string {
	main, _, err := mime.ParseMediaType(value)
	if err != nil {
		return ""
	}
	switch main {
	case "application/json", "application/xml", "application/octet-stream", "application/x-www-form-urlencoded", "multipart/form-data", "text/plain", "text/html", "text/css", "text/event-stream", "image/png", "image/jpeg", "image/webp", "image/gif":
		return main
	}
	return ""
}

func safeSummary(f Summary) safeFlow {
	host := hostOnly(f.Host)
	if net.ParseIP(host) == nil {
		u, err := url.Parse("http://" + host)
		if err != nil || u.Host != host || u.User != nil {
			host = ""
		}
		labels := strings.Split(host, ".")
		for i, label := range labels {
			if len(label) > 20 {
				labels[i] = "redacted"
			}
		}
		if len(labels) > 2 {
			labels = labels[len(labels)-2:]
		}
		host = strings.Join(labels, ".")
	}
	method := f.Method
	switch method {
	case "GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS", "TRACE":
	default:
		method = "OTHER"
	}
	return safeFlow{f.ID, f.Seq, method, f.Scheme, host, f.Status, f.Protocol, safeMedia(f.ContentType), f.ReqSize, f.ResSize, f.Duration, f.SSECount, f.Created}
}

func mcpTool(name, description string, fields map[string]string, required ...string) map[string]any {
	properties := map[string]any{}
	for k, v := range fields {
		properties[k] = map[string]string{"type": v}
	}
	schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	return map[string]any{"name": name, "description": description, "inputSchema": schema, "annotations": map[string]bool{"readOnlyHint": true, "destructiveHint": false}}
}

func (a *API) mcp(w http.ResponseWriter, r *http.Request) {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		http.Error(w, "expected application/json", 415)
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	var req rpcRequest
	var extra any
	if decoder.Decode(&req) != nil || decoder.Decode(&extra) != io.EOF || req.JSONRPC != "2.0" || req.Method == "" {
		rpcError(w, nil, -32600, "invalid request")
		return
	}
	if len(req.ID) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if req.ID[0] != '"' && req.ID[0] != '-' && (req.ID[0] < '0' || req.ID[0] > '9') {
		rpcError(w, nil, -32600, "invalid request ID")
		return
	}
	var value any
	switch req.Method {
	case "initialize":
		var params struct {
			Protocol string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &params)
		switch params.Protocol {
		case "2025-11-25", "2025-06-18", "2025-03-26":
		default:
			params.Protocol = "2025-11-25"
		}
		value = map[string]any{"protocolVersion": params.Protocol, "capabilities": map[string]any{"tools": struct{}{}}, "serverInfo": map[string]string{"name": "verge-tap", "version": a.version}}
	case "ping":
		value = struct{}{}
	case "tools/list":
		value = map[string]any{"tools": []any{
			mcpTool("tap_status", "Return capture counts and upstream type", nil),
			mcpTool("tap_list_flows", "List redacted capture summaries", map[string]string{"limit": "integer", "cursor": "integer"}),
			mcpTool("tap_get_flow", "Return redacted flow metadata", map[string]string{"id": "integer"}, "id"),
			mcpTool("tap_search_flows", "Search capture hosts, with redacted results", map[string]string{"host": "string", "limit": "integer", "cursor": "integer"}, "host"),
		}}
	case "tools/call":
		var params struct {
			Name      string `json:"name"`
			Arguments struct {
				ID     int64  `json:"id"`
				Host   string `json:"host"`
				Limit  int    `json:"limit"`
				Cursor int64  `json:"cursor"`
			} `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			rpcError(w, req.ID, -32602, "invalid tool arguments")
			return
		}
		args := params.Arguments
		ctx := r.Context()
		switch params.Name {
		case "tap_status":
			var count, seq int64
			if err := a.store.db.QueryRowContext(ctx, "SELECT (SELECT count(*) FROM flows),seq FROM state WHERE singleton=1").Scan(&count, &seq); err != nil {
				rpcError(w, req.ID, -32603, "storage unavailable")
				return
			}
			kind := a.runtime.UpstreamKind
			if a.control != nil {
				kind = a.control.settings.Load().kind
			}
			value = map[string]any{"running": true, "capture_count": count, "commit_seq": seq, "upstream_kind": kind}
		case "tap_get_flow":
			if args.ID < 1 {
				rpcError(w, req.ID, -32602, "invalid flow ID")
				return
			}
			f, _, err := a.store.get(ctx, args.ID)
			if errors.Is(err, sql.ErrNoRows) {
				rpcError(w, req.ID, -32602, "flow not found")
				return
			}
			if err != nil {
				rpcError(w, req.ID, -32603, "storage unavailable")
				return
			}
			safe := safeSummary(f.Summary)
			value = struct {
				safeFlow
				Headers map[string]string `json:"response_headers"`
			}{safe, map[string]string{}}
			if safe.MediaType != "" {
				value = struct {
					safeFlow
					Headers map[string]string `json:"response_headers"`
				}{safe, map[string]string{"Content-Type": safe.MediaType}}
			}
		case "tap_list_flows", "tap_search_flows":
			if args.Limit < 0 || args.Limit > 100 || args.Cursor < 0 || len(args.Host) > 253 || (params.Name == "tap_search_flows" && args.Host == "") {
				rpcError(w, req.ID, -32602, "invalid search or pagination parameters")
				return
			}
			if args.Limit == 0 {
				args.Limit = 50
			}
			p, err := a.store.list(ctx, filters{Host: args.Host, Before: args.Cursor, Limit: args.Limit})
			if err != nil {
				rpcError(w, req.ID, -32603, "storage unavailable")
				return
			}
			items := make([]safeFlow, 0, len(p.Flows))
			for _, f := range p.Flows {
				items = append(items, safeSummary(f))
			}
			value = map[string]any{"flows": items, "next_cursor": p.Next, "commit_seq": p.Seq}
		default:
			rpcError(w, req.ID, -32602, "unknown tool")
			return
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			rpcError(w, req.ID, -32603, "encoding failed")
			return
		}
		value = map[string]any{"structuredContent": value, "content": []map[string]string{{"type": "text", "text": string(encoded)}}}
	default:
		rpcError(w, req.ID, -32601, "method not found")
		return
	}
	writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": value})
}

func rpcError(w http.ResponseWriter, id json.RawMessage, code int, message string) {
	writeJSON(w, map[string]any{"jsonrpc": "2.0", "id": id, "error": map[string]any{"code": code, "message": message}})
}
