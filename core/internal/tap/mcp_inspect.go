package tap

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"unicode/utf8"
)

const (
	defaultInspectBodyBytes   = 16 << 10
	maxInspectBodyBytes       = 64 << 10
	maxInspectTotalBytes      = 64 << 10
	maxInspectHeaderBytes     = 16 << 10
	maxInspectPathBytes       = 4 << 10
	maxInspectQueryBytes      = 8 << 10
	defaultInspectSSEEvents   = 20
	maxInspectSSEEvents       = 50
	maxInspectEventBytes      = 4 << 10
	defaultInspectWSFrames    = 20
	maxInspectWSFrames        = 50
	maxInspectFrameBytes      = 4 << 10
	maxInspectBodyRedactBytes = 4 << 20

	rpcErrPermissionDenied = -32003
)

type inspectFlowArgs struct {
	ID                     int64 `json:"id"`
	IncludePath            bool  `json:"include_path"`
	IncludeQuery           bool  `json:"include_query"`
	IncludeRequestHeaders  bool  `json:"include_request_headers"`
	IncludeResponseHeaders bool  `json:"include_response_headers"`
	IncludeRequestBody     bool  `json:"include_request_body"`
	IncludeResponseBody    bool  `json:"include_response_body"`
	IncludeSSE             bool  `json:"include_sse"`
	IncludeWS              bool  `json:"include_ws"`

	MaxBodyBytes       int   `json:"max_body_bytes"`
	RequestBodyOffset  int64 `json:"request_body_offset"`
	ResponseBodyOffset int64 `json:"response_body_offset"`
	SSEOffset          int   `json:"sse_offset"`
	MaxEvents          int   `json:"max_events"`
	WSAfterSeq         int64 `json:"ws_after_seq"`
	MaxFrames          int   `json:"max_frames"`
}

func (a inspectFlowArgs) wantsContent() bool {
	return a.IncludePath || a.IncludeQuery ||
		a.IncludeRequestHeaders || a.IncludeResponseHeaders ||
		a.IncludeRequestBody || a.IncludeResponseBody ||
		a.IncludeSSE || a.IncludeWS
}

func (a *inspectFlowArgs) validate() string {
	if a.ID < 1 {
		return "invalid flow ID"
	}
	if a.MaxBodyBytes < 0 || a.MaxBodyBytes > maxInspectBodyBytes {
		return "max_body_bytes must be between 1 and 65536"
	}
	if a.MaxBodyBytes == 0 {
		a.MaxBodyBytes = defaultInspectBodyBytes
	}
	if a.RequestBodyOffset < 0 || a.ResponseBodyOffset < 0 {
		return "body offset must be non-negative"
	}
	if a.SSEOffset < 0 {
		return "sse_offset must be non-negative"
	}
	if a.MaxEvents < 0 || a.MaxEvents > maxInspectSSEEvents {
		return "max_events must be between 1 and 50"
	}
	if a.MaxEvents == 0 {
		a.MaxEvents = defaultInspectSSEEvents
	}
	if a.WSAfterSeq < 0 {
		return "ws_after_seq must be non-negative"
	}
	if a.MaxFrames < 0 || a.MaxFrames > maxInspectWSFrames {
		return "max_frames must be between 1 and 50"
	}
	if a.MaxFrames == 0 {
		a.MaxFrames = defaultInspectWSFrames
	}
	return ""
}

type inspectAvailable struct {
	Path                  bool  `json:"path"`
	Query                 bool  `json:"query"`
	RequestHeaders        int   `json:"request_headers"`
	ResponseHeaders       int   `json:"response_headers"`
	RequestBodyBytes      int64 `json:"request_body_bytes"`
	RequestBodyTruncated  bool  `json:"request_body_truncated"`
	ResponseBodyBytes     int64 `json:"response_body_bytes"`
	ResponseBodyTruncated bool  `json:"response_body_truncated"`
	IsSSE                 bool  `json:"is_sse"`
	SSEEventCount         int64 `json:"sse_event_count"`
	SSECapturedEvents     int   `json:"sse_captured_events"`
	SSETruncated          bool  `json:"sse_truncated"`
	IsWebSocket           bool  `json:"is_websocket"`
	WSFrameCount          int64 `json:"ws_frame_count"`
	WSTruncated           bool  `json:"ws_truncated"`
}

type inspectTextSection struct {
	Status          string `json:"status"`
	Value           string `json:"value,omitempty"`
	Truncated       bool   `json:"truncated,omitempty"`
	BudgetExhausted bool   `json:"budget_exhausted,omitempty"`
}

type inspectHeadersSection struct {
	Status          string              `json:"status"`
	Headers         map[string][]string `json:"headers,omitempty"`
	Trailers        map[string][]string `json:"trailers,omitempty"`
	Truncated       bool                `json:"truncated,omitempty"`
	BudgetExhausted bool                `json:"budget_exhausted,omitempty"`
}

type inspectBodySection struct {
	Status          string  `json:"status"`
	ContentType     string  `json:"content_type,omitempty"`
	Binary          bool    `json:"binary,omitempty"`
	WireSize        int64   `json:"wire_size"`
	CapturedSize    int64   `json:"captured_size"`
	Offset          int64   `json:"offset,omitempty"`
	NextOffset      *int64  `json:"next_offset,omitempty"`
	HasMore         bool    `json:"has_more,omitempty"`
	Truncated       bool    `json:"truncated,omitempty"`
	BudgetExhausted bool    `json:"budget_exhausted,omitempty"`
	Text            *string `json:"text,omitempty"`
	Reason          string  `json:"reason,omitempty"`
	Error           string  `json:"error,omitempty"`
}

type inspectSSEEvent struct {
	Index     int    `json:"index"`
	OffsetMS  int64  `json:"offset_ms"`
	Event     string `json:"event"`
	ID        string `json:"id,omitempty"`
	Data      string `json:"data"`
	Truncated bool   `json:"truncated"`
}

type inspectSSESection struct {
	Status          string            `json:"status"`
	TotalEvents     int64             `json:"total_events"`
	CapturedEvents  int               `json:"captured_events"`
	Offset          int               `json:"offset"`
	NextOffset      *int              `json:"next_sse_offset,omitempty"`
	HasMore         bool              `json:"has_more,omitempty"`
	Truncated       bool              `json:"truncated,omitempty"`
	BudgetExhausted bool              `json:"budget_exhausted,omitempty"`
	Events          []inspectSSEEvent `json:"events"`
	Reason          string            `json:"reason,omitempty"`
}

type inspectWSFrame struct {
	Seq            int64   `json:"seq"`
	Direction      string  `json:"direction"`
	Opcode         string  `json:"opcode"`
	Size           int64   `json:"size"`
	OffsetMS       int64   `json:"offset_ms"`
	Binary         bool    `json:"binary"`
	PayloadPreview *string `json:"payload_preview,omitempty"`
	Truncated      bool    `json:"truncated"`
}

type inspectWSSection struct {
	Status          string           `json:"status"`
	TotalFrames     int64            `json:"total_frames"`
	AfterSeq        int64            `json:"after_seq"`
	NextAfterSeq    *int64           `json:"next_ws_after_seq,omitempty"`
	HasMore         bool             `json:"has_more,omitempty"`
	Truncated       bool             `json:"truncated,omitempty"`
	BudgetExhausted bool             `json:"budget_exhausted,omitempty"`
	Frames          []inspectWSFrame `json:"frames"`
	Reason          string           `json:"reason,omitempty"`
	Error           string           `json:"error,omitempty"`
}

type inspectFlowResult struct {
	Flow             safeFlow               `json:"flow"`
	ContentAllowed   bool                   `json:"content_allowed"`
	UpstreamProtocol string                 `json:"upstream_protocol,omitempty"`
	Error            string                 `json:"error,omitempty"`
	BudgetExhausted  bool                   `json:"budget_exhausted,omitempty"`
	Available        inspectAvailable       `json:"available"`
	Path             *inspectTextSection    `json:"path,omitempty"`
	Query            *inspectTextSection    `json:"query,omitempty"`
	RequestHeaders   *inspectHeadersSection `json:"request_headers,omitempty"`
	ResponseHeaders  *inspectHeadersSection `json:"response_headers,omitempty"`
	RequestBody      *inspectBodySection    `json:"request_body,omitempty"`
	ResponseBody     *inspectBodySection    `json:"response_body,omitempty"`
	SSE              *inspectSSESection     `json:"sse,omitempty"`
	WS               *inspectWSSection      `json:"ws,omitempty"`
}

func mcpInspectTool() map[string]any {
	return mcpTool(
		"tap_inspect_flow",
		"Inspect one flow by ID. Returns only redacted summary and available content metadata by default. Explicit include_* flags opt in to redacted path, query, headers, bodies, SSE events, or WebSocket frames when --mcp-allow-content is enabled.",
		map[string]string{
			"id":                       "integer",
			"include_path":             "boolean",
			"include_query":            "boolean",
			"include_request_headers":  "boolean",
			"include_response_headers": "boolean",
			"include_request_body":     "boolean",
			"include_response_body":    "boolean",
			"include_sse":              "boolean",
			"include_ws":               "boolean",
			"max_body_bytes":           "integer",
			"request_body_offset":      "integer",
			"response_body_offset":     "integer",
			"sse_offset":               "integer",
			"max_events":               "integer",
			"ws_after_seq":             "integer",
			"max_frames":               "integer",
		},
		"id",
	)
}

func decodeInspectArgs(params json.RawMessage) (inspectFlowArgs, error) {
	var envelope struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(params, &envelope); err != nil {
		return inspectFlowArgs{}, err
	}
	var args inspectFlowArgs
	if len(envelope.Arguments) == 0 || string(bytes.TrimSpace(envelope.Arguments)) == "null" {
		return args, nil
	}
	dec := json.NewDecoder(bytes.NewReader(envelope.Arguments))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return inspectFlowArgs{}, err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return inspectFlowArgs{}, errors.New("unexpected trailing arguments")
	}
	return args, nil
}

func (a *API) mcpInspect(w http.ResponseWriter, r *http.Request, id, params json.RawMessage) {
	args, err := decodeInspectArgs(params)
	if err != nil {
		rpcError(w, id, -32602, "invalid tool arguments")
		return
	}
	if msg := args.validate(); msg != "" {
		rpcError(w, id, -32602, msg)
		return
	}
	if args.wantsContent() && !a.mcpAllowContent {
		rpcError(w, id, rpcErrPermissionDenied, "content inspection disabled; start verge-tapd with --mcp-allow-content")
		return
	}

	out, err := a.inspectFlow(r.Context(), args, a.mcpAllowContent)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			rpcError(w, id, -32602, "flow not found")
		} else if errors.Is(err, errInspectStorage) {
			rpcError(w, id, -32603, "storage unavailable")
		} else {
			rpcError(w, id, -32602, err.Error())
		}
		return
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		rpcError(w, id, -32603, "encoding failed")
		return
	}
	writeJSON(w, map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result": map[string]any{
			"structuredContent": out,
			"content":           []map[string]string{{"type": "text", "text": string(encoded)}},
		},
	})
}

var errInspectStorage = errors.New("storage unavailable")

// UI-token holders already have access to raw flows. Let hosts request the same
// bounded, sanitized sections as MCP without enabling the standalone MCP server.
func (a *API) inspectHTTP(w http.ResponseWriter, r *http.Request) {
	var args inspectFlowArgs
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	d.DisallowUnknownFields()
	if d.Decode(&args) != nil || d.Decode(new(any)) != io.EOF || args.validate() != "" {
		http.Error(w, "invalid inspection arguments", 400)
		return
	}
	out, err := a.inspectFlow(r.Context(), args, true)
	switch {
	case err == nil:
		writeJSON(w, out)
	case errors.Is(err, sql.ErrNoRows):
		http.Error(w, "flow not found", 404)
	case errors.Is(err, errInspectStorage):
		http.Error(w, "storage unavailable", 500)
	default:
		http.Error(w, err.Error(), 400)
	}
}

func (a *API) inspectFlow(ctx context.Context, args inspectFlowArgs, allowContent bool) (inspectFlowResult, error) {
	f, name, err := a.store.get(ctx, args.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return inspectFlowResult{}, err
	}
	if err != nil {
		return inspectFlowResult{}, errInspectStorage
	}
	pathOnly, _, hasQuery := splitPathAndQuery(f.Path)
	out := inspectFlowResult{
		Flow:             safeSummary(f.Summary),
		ContentAllowed:   allowContent,
		UpstreamProtocol: strings.TrimSpace(f.UpstreamProtocol),
		Error:            sanitizeInspectError(f.Error),
		Available: inspectAvailable{
			Path:                  pathOnly != "",
			Query:                 hasQuery,
			RequestHeaders:        len(f.RequestHeaders),
			ResponseHeaders:       len(f.ResponseHeaders),
			RequestBodyBytes:      f.Request.Size,
			RequestBodyTruncated:  f.Request.Truncated,
			ResponseBodyBytes:     f.Response.Size,
			ResponseBodyTruncated: f.Response.Truncated,
			IsSSE:                 f.IsSSE,
			SSEEventCount:         f.SSECount,
			SSECapturedEvents:     len(f.Events),
			SSETruncated:          f.SSETruncated,
			IsWebSocket:           f.IsWebSocket,
			WSFrameCount:          f.WSFrameCount,
			WSTruncated:           f.WSTruncated,
		},
	}

	budget := maxInspectTotalBytes
	if args.IncludePath {
		out.Path = inspectPathSection(f.Path, &budget)
		if out.Path.BudgetExhausted {
			out.BudgetExhausted = true
		}
	}
	if args.IncludeQuery {
		out.Query = inspectQuerySection(f.Path, &budget)
		if out.Query.BudgetExhausted {
			out.BudgetExhausted = true
		}
	}
	if args.IncludeRequestHeaders {
		out.RequestHeaders = inspectHeaderSection(f.RequestHeaders, f.RequestTrailers, &budget)
		if out.RequestHeaders.BudgetExhausted {
			out.BudgetExhausted = true
		}
	}
	if args.IncludeResponseHeaders {
		out.ResponseHeaders = inspectHeaderSection(f.ResponseHeaders, f.ResponseTrailers, &budget)
		if out.ResponseHeaders.BudgetExhausted {
			out.BudgetExhausted = true
		}
	}
	if args.IncludeRequestBody {
		sec, invalidMsg := a.inspectBodySection(ctx, f, name, 0, args.RequestBodyOffset, args.MaxBodyBytes, &budget)
		if invalidMsg != "" {
			return out, errors.New(invalidMsg)
		}
		out.RequestBody = sec
		if sec.BudgetExhausted {
			out.BudgetExhausted = true
		}
	}
	if args.IncludeResponseBody {
		sec, invalidMsg := a.inspectBodySection(ctx, f, name, 1, args.ResponseBodyOffset, args.MaxBodyBytes, &budget)
		if invalidMsg != "" {
			return out, errors.New(invalidMsg)
		}
		out.ResponseBody = sec
		if sec.BudgetExhausted {
			out.BudgetExhausted = true
		}
	}
	if args.IncludeSSE {
		sec, invalidMsg := inspectSSESectionData(f, args.SSEOffset, args.MaxEvents, args.MaxBodyBytes, &budget)
		if invalidMsg != "" {
			return out, errors.New(invalidMsg)
		}
		out.SSE = sec
		if sec.BudgetExhausted {
			out.BudgetExhausted = true
		}
	}
	if args.IncludeWS {
		sec, missing := a.inspectWSSectionData(ctx, f, args.WSAfterSeq, args.MaxFrames, args.MaxBodyBytes, &budget)
		if missing {
			return out, sql.ErrNoRows
		}
		out.WS = sec
		if sec.BudgetExhausted {
			out.BudgetExhausted = true
		}
	}

	return out, nil
}

func inspectPathSection(rawPath string, budget *int) *inspectTextSection {
	clean := sanitizeInspectPath(rawPath)
	if clean == "" {
		return &inspectTextSection{Status: "empty"}
	}
	limit := min(maxInspectPathBytes, *budget)
	if limit <= 0 {
		return &inspectTextSection{Status: "truncated", Truncated: true, BudgetExhausted: true}
	}
	val, cut := truncateUTF8String(clean, limit)
	*budget -= len(val)
	if cut {
		return &inspectTextSection{Status: "truncated", Value: val, Truncated: true, BudgetExhausted: limit < maxInspectPathBytes}
	}
	return &inspectTextSection{Status: "ok", Value: val}
}

func inspectQuerySection(rawPath string, budget *int) *inspectTextSection {
	clean, ok := sanitizeInspectQuery(rawPath)
	if !ok || clean == "" {
		return &inspectTextSection{Status: "empty"}
	}
	limit := min(maxInspectQueryBytes, *budget)
	if limit <= 0 {
		return &inspectTextSection{Status: "truncated", Truncated: true, BudgetExhausted: true}
	}
	val, cut := truncateUTF8String(clean, limit)
	*budget -= len(val)
	if cut {
		return &inspectTextSection{Status: "truncated", Value: val, Truncated: true, BudgetExhausted: limit < maxInspectQueryBytes}
	}
	return &inspectTextSection{Status: "ok", Value: val}
}

func inspectHeaderSection(headers, trailers http.Header, budget *int) *inspectHeadersSection {
	if len(headers) == 0 && len(trailers) == 0 {
		return &inspectHeadersSection{Status: "empty"}
	}
	capBytes := min(maxInspectHeaderBytes, *budget)
	if capBytes <= 0 {
		return &inspectHeadersSection{Status: "truncated", Truncated: true, BudgetExhausted: true}
	}
	safeHeaders, usedH, truncH := sanitizeInspectHeaders(headers, capBytes)
	*budget -= usedH
	remForTrailers := max(0, min(maxInspectHeaderBytes-usedH, *budget))
	safeTrailers, usedT, truncT := sanitizeInspectHeaders(trailers, remForTrailers)
	*budget -= usedT
	if truncH || truncT {
		return &inspectHeadersSection{
			Status:          "truncated",
			Headers:         safeHeaders,
			Trailers:        safeTrailers,
			Truncated:       true,
			BudgetExhausted: *budget <= 0 || capBytes < maxInspectHeaderBytes,
		}
	}
	return &inspectHeadersSection{
		Status:   "ok",
		Headers:  safeHeaders,
		Trailers: safeTrailers,
	}
}

func classifyBodyReadError(err error) (status, msg string) {
	if errors.Is(err, context.Canceled) {
		return "read_error", "request canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "read_error", "body read timed out"
	}
	if os.IsNotExist(err) {
		return "read_error", "body file no longer available"
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "unsupported content encoding") {
		return "unsupported", "unsupported content encoding"
	}
	if strings.Contains(lower, "too many content encodings") {
		return "unsupported", "too many content encodings"
	}
	if strings.Contains(lower, "gzip") || strings.Contains(lower, "zlib") ||
		strings.Contains(lower, "flate") || strings.Contains(lower, "brotli") ||
		strings.Contains(lower, "zstd") || strings.Contains(lower, "eof") {
		return "read_error", "body decompression failed"
	}
	return "read_error", "body read failed"
}

func (a *API) inspectBodySection(ctx context.Context, f Flow, name string, side int, reqOffset int64, maxBodyBytes int, budget *int) (*inspectBodySection, string) {
	ref, headers, wireSize := f.Request, f.RequestHeaders, f.ReqSize
	fallbackCT := ""
	if side == 1 {
		ref, headers, wireSize = f.Response, f.ResponseHeaders, f.ResSize
		fallbackCT = f.ContentType
	}
	rawCT := headers.Get("Content-Type")
	if rawCT == "" {
		rawCT = fallbackCT
	}
	safeCT := safeInspectContentType(rawCT)

	sec := &inspectBodySection{
		ContentType:  safeCT,
		WireSize:     wireSize,
		CapturedSize: ref.Size,
		Truncated:    ref.Truncated,
	}

	if ref.Size == 0 {
		if reqOffset > 0 {
			return nil, "body offset exceeds available content"
		}
		if f.Active {
			sec.Status = "pending"
			sec.Reason = "flow is still active and no body bytes have been written yet"
			return sec, ""
		}
		if wireSize > 0 && ref.Truncated {
			sec.Status = "truncated"
			sec.Reason = "body capture was truncated before any bytes were saved"
			return sec, ""
		}
		sec.Status = "empty"
		return sec, ""
	}

	if !isTextLikeContentType(rawCT) {
		sec.Status = "unsupported"
		sec.Binary = true
		sec.Reason = "binary content omitted"
		return sec, ""
	}

	// Reuse existing control-plane body reader to decode the full captured body
	// up to maxInspectBodyRedactBytes, then redact BEFORE paginating so secrets
	// cannot be split across page boundaries.
	p, err := a.store.body(ctx, f, name, side, 0, maxInspectBodyRedactBytes, true)
	if err != nil {
		status, msg := classifyBodyReadError(err)
		sec.Status = status
		if status == "unsupported" {
			sec.Reason = msg
		} else {
			sec.Error = msg
		}
		return sec, ""
	}
	if p.Encoding != "utf-8" {
		sec.Status = "unsupported"
		sec.Binary = true
		sec.Reason = "binary content omitted"
		return sec, ""
	}
	decodeHadError := p.DecodeError != ""
	hitRedactCap := p.More
	sourceTruncated := p.Truncated || decodeHadError || hitRedactCap
	if len(p.Data) == 0 && decodeHadError {
		sec.Status = "read_error"
		sec.Error = "body decompression failed"
		return sec, ""
	}
	sanitized, redactNote := sanitizeInspectBodyText(p.Data, rawCT, sourceTruncated)
	totalLen := int64(len(sanitized))
	if reqOffset > totalLen {
		return nil, "body offset exceeds available sanitized content"
	}
	if reqOffset > 0 && reqOffset < totalLen && !utf8.RuneStart(sanitized[reqOffset]) {
		return nil, "body offset is not on a UTF-8 character boundary"
	}

	sec.Offset = reqOffset
	sec.Truncated = sourceTruncated

	var reasons []string
	if decodeHadError {
		reasons = append(reasons, "captured compressed body was truncated during decompression")
	}
	if hitRedactCap {
		reasons = append(reasons, "decoded body exceeded inspection redaction limit")
	}
	if redactNote != "" {
		reasons = append(reasons, redactNote)
	}

	if reqOffset == totalLen {
		empty := ""
		sec.Text = &empty
		if sourceTruncated {
			sec.Status = "truncated"
			if len(reasons) == 0 {
				reasons = append(reasons, "captured body was truncated")
			}
		} else if totalLen == 0 {
			sec.Status = "empty"
		} else {
			sec.Status = "ok"
		}
		sec.Reason = strings.Join(reasons, "; ")
		return sec, ""
	}

	if *budget <= 0 {
		next := reqOffset
		sec.Status = "more"
		sec.HasMore = true
		sec.NextOffset = &next
		sec.BudgetExhausted = true
		reasons = append(reasons, "response budget exhausted; continue with next_offset")
		sec.Reason = strings.Join(reasons, "; ")
		return sec, ""
	}

	pageLimit := min(maxBodyBytes, *budget)
	cappedByBudget := *budget < maxBodyBytes
	end := min(reqOffset+int64(pageLimit), totalLen)
	if end < totalLen && !utf8.RuneStart(sanitized[end]) {
		for end > reqOffset && !utf8.RuneStart(sanitized[end]) {
			end--
		}
		// Guarantee forward progress if the next rune is wider than pageLimit.
		if end == reqOffset {
			_, size := utf8.DecodeRuneInString(sanitized[reqOffset:])
			if size > *budget {
				next := reqOffset
				sec.Status = "more"
				sec.NextOffset = &next
				sec.HasMore = true
				sec.BudgetExhausted = true
				return sec, ""
			}
			if size > maxBodyBytes {
				return nil, "max_body_bytes is too small for the next UTF-8 character"
			}
			if reqOffset+int64(size) <= totalLen {
				end = reqOffset + int64(size)
			}
		}
	}

	slice := sanitized[reqOffset:end]
	*budget -= len(slice)
	if *budget < 0 {
		*budget = 0
	}
	sec.Text = &slice

	if end < totalLen {
		next := end
		sec.Status = "more"
		sec.HasMore = true
		sec.NextOffset = &next
		if cappedByBudget {
			sec.BudgetExhausted = true
			reasons = append(reasons, "response budget exhausted; continue with next_offset")
		}
	} else if sourceTruncated {
		sec.Status = "truncated"
		if len(reasons) == 0 {
			reasons = append(reasons, "captured body was truncated")
		}
	} else {
		sec.Status = "ok"
	}
	sec.Reason = strings.Join(reasons, "; ")
	return sec, ""
}

func inspectSSESectionData(f Flow, offset, maxEvents, maxBodyBytes int, budget *int) (*inspectSSESection, string) {
	sec := &inspectSSESection{
		TotalEvents:    f.SSECount,
		CapturedEvents: len(f.Events),
		Offset:         offset,
		Truncated:      f.SSETruncated || f.SSECount > int64(len(f.Events)),
		Events:         []inspectSSEEvent{},
	}

	if offset > len(f.Events) {
		return nil, "sse_offset exceeds captured events"
	}
	if len(f.Events) == 0 {
		if f.Active && f.IsSSE {
			sec.Status = "pending"
			sec.Reason = "SSE stream is active and no events have been captured yet"
			return sec, ""
		}
		if f.SSECount > 0 || f.SSETruncated {
			sec.Status = "truncated"
			sec.Truncated = true
			sec.Reason = "SSE preview events were truncated"
			return sec, ""
		}
		sec.Status = "empty"
		return sec, ""
	}
	if offset == len(f.Events) {
		if sec.Truncated {
			sec.Status = "truncated"
			sec.Reason = "no further captured SSE preview events available"
		} else {
			sec.Status = "ok"
		}
		return sec, ""
	}

	perEventCap := min(maxBodyBytes, maxInspectEventBytes)
	nextIdx := offset
	budgetHit := false

	for nextIdx < len(f.Events) && len(sec.Events) < maxEvents {
		if *budget <= 0 {
			budgetHit = true
			break
		}
		ev := f.Events[nextIdx]
		cleanData := inspectRedactedMarker
		if !ev.Truncated {
			cleanData = sanitizeInspectEventText(ev.Data)
		}
		cleanEvent := scrubInlineSecrets(ev.Event)
		cleanID := scrubInlineSecrets(ev.ID)

		data, cut := truncateUTF8String(cleanData, perEventCap)
		cost := len(data) + len(cleanEvent) + len(cleanID) + 16
		if *budget < cost {
			budgetHit = true
			break
		}
		*budget -= cost
		sec.Events = append(sec.Events, inspectSSEEvent{
			Index:     nextIdx,
			OffsetMS:  ev.Offset,
			Event:     cleanEvent,
			ID:        cleanID,
			Data:      data,
			Truncated: ev.Truncated || cut,
		})
		nextIdx++
	}

	if nextIdx < len(f.Events) {
		next := nextIdx
		sec.Status = "more"
		sec.HasMore = true
		sec.NextOffset = &next
		if budgetHit {
			sec.BudgetExhausted = true
			sec.Reason = "response budget exhausted; continue with sse_offset"
		}
	} else if sec.Truncated {
		sec.Status = "truncated"
		sec.Reason = "SSE capture was truncated"
	} else {
		sec.Status = "ok"
	}
	return sec, ""
}

func (a *API) inspectWSSectionData(ctx context.Context, f Flow, afterSeq int64, maxFrames, maxBodyBytes int, budget *int) (*inspectWSSection, bool) {
	sec := &inspectWSSection{
		TotalFrames: f.WSFrameCount,
		AfterSeq:    afterSeq,
		Truncated:   f.WSTruncated,
		Frames:      []inspectWSFrame{},
	}

	p, err := a.store.wsFrames(ctx, f.ID, afterSeq, maxFrames)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, true
	}
	if err != nil {
		sec.Status = "read_error"
		sec.Error = "storage unavailable"
		return sec, false
	}

	if len(p.Frames) == 0 {
		if f.Active && f.IsWebSocket && f.WSFrameCount == 0 {
			sec.Status = "pending"
			sec.Reason = "WebSocket is active and no frames have been captured yet"
			return sec, false
		}
		if afterSeq == 0 && f.WSFrameCount == 0 {
			sec.Status = "empty"
			return sec, false
		}
		if f.WSTruncated {
			sec.Status = "truncated"
			sec.Reason = "WebSocket frame capture was truncated"
			return sec, false
		}
		sec.Status = "ok"
		return sec, false
	}

	perFrameCap := min(maxBodyBytes, maxInspectFrameBytes)
	emitted := 0
	var lastSeq int64

	for _, fr := range p.Frames {
		if *budget <= 0 {
			break
		}
		// Core stores text frames with encoding "utf8"; accept both "utf8" and "utf-8".
		isText := !strings.EqualFold(fr.Opcode, "binary") &&
			(strings.EqualFold(fr.Encoding, "utf8") || strings.EqualFold(fr.Encoding, "utf-8")) &&
			!strings.ContainsRune(fr.Preview, 0)

		if !isText {
			cost := 32
			if *budget < cost {
				break
			}
			*budget -= cost
			sec.Frames = append(sec.Frames, inspectWSFrame{
				Seq:       fr.Seq,
				Direction: fr.Direction,
				Opcode:    fr.Opcode,
				Size:      fr.Size,
				OffsetMS:  fr.Offset,
				Binary:    true,
				Truncated: fr.Truncated,
			})
			lastSeq = fr.Seq
			emitted++
			continue
		}

		clean := inspectRedactedMarker
		if !fr.Truncated {
			clean = sanitizeInspectEventText(fr.Preview)
		}
		preview, cut := truncateUTF8String(clean, perFrameCap)
		cost := len(preview) + 32
		if *budget < cost {
			break
		}
		*budget -= cost
		sec.Frames = append(sec.Frames, inspectWSFrame{
			Seq:            fr.Seq,
			Direction:      fr.Direction,
			Opcode:         fr.Opcode,
			Size:           fr.Size,
			OffsetMS:       fr.Offset,
			Binary:         false,
			PayloadPreview: &preview,
			Truncated:      fr.Truncated || cut,
		})
		lastSeq = fr.Seq
		emitted++
	}

	if emitted < len(p.Frames) {
		next := afterSeq
		if emitted > 0 {
			next = lastSeq
		}
		sec.Status = "more"
		sec.HasMore = true
		sec.NextAfterSeq = &next
		sec.BudgetExhausted = true
		sec.Reason = "response budget exhausted; continue with ws_after_seq"
		return sec, false
	}

	if p.Next > 0 {
		next := p.Next
		sec.Status = "more"
		sec.HasMore = true
		sec.NextAfterSeq = &next
	} else if f.WSTruncated {
		sec.Status = "truncated"
		sec.Reason = "WebSocket frame capture was truncated"
	} else {
		sec.Status = "ok"
	}
	return sec, false
}
