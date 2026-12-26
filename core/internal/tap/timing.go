package tap

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	transportModeDirect        = "direct"
	transportModeUpstreamProxy = "upstream_proxy"
	transportModeLocalMock     = "local_mock"

	endReasonCompleted            = "completed"
	endReasonUpstreamError        = "upstream_error"
	endReasonUpstreamReadError    = "upstream_read_error"
	endReasonDownstreamWriteError = "downstream_write_error"
	endReasonTimeout              = "timeout"
	endReasonCanceled             = "canceled"
	endReasonAborted              = "aborted"
	endReasonLocalError           = "local_error"
)

// FlowTiming records visible transport phase durations, local mock/rule markers,
// relative milestone offsets from capture start, and the terminal end reason.
// Optional pointer fields distinguish unmeasured/unobservable/not-reached (nil)
// from a real 0 ms observation.
type FlowTiming struct {
	TransportMode      string `json:"transport_mode,omitempty"`
	ProxyScheme        string `json:"proxy_scheme,omitempty"`
	ConnectionReused   *bool  `json:"connection_reused,omitempty"`
	ProxyConnectUsed   *bool  `json:"proxy_connect_used,omitempty"`
	ProxyConnectStatus int    `json:"proxy_connect_status,omitempty"`

	LocalMock            bool `json:"local_mock,omitempty"`
	LocalResponseEdited  bool `json:"local_response_edited,omitempty"`
	ResponseBodyReplaced bool `json:"response_body_replaced,omitempty"`
	ResponseBodyPreRead  bool `json:"response_body_preread,omitempty"`

	// Phase durations (milliseconds).
	DNSMS           *int64 `json:"dns_ms,omitempty"`
	TCPMS           *int64 `json:"tcp_ms,omitempty"`
	ProxyDNSMS      *int64 `json:"proxy_dns_ms,omitempty"`
	ProxyTCPMS      *int64 `json:"proxy_tcp_ms,omitempty"`
	ProxyTLSMS      *int64 `json:"proxy_tls_ms,omitempty"`
	ProxyConnectMS  *int64 `json:"proxy_connect_ms,omitempty"`
	TLSMS           *int64 `json:"tls_ms,omitempty"`
	RequestRulesMS  *int64 `json:"request_rules_ms,omitempty"`
	ResponseRulesMS *int64 `json:"response_rules_ms,omitempty"`
	RuleDelayMS     *int64 `json:"rule_delay_ms,omitempty"`

	// Relative timestamps from capture start (milliseconds).
	ConnReadyAtMS            *int64 `json:"conn_ready_at_ms,omitempty"`
	RequestSentAtMS          *int64 `json:"request_sent_at_ms,omitempty"`
	FirstResponseByteAtMS    *int64 `json:"first_response_byte_at_ms,omitempty"`
	UpstreamHeadersAtMS      *int64 `json:"upstream_headers_at_ms,omitempty"`
	FirstBodyByteMS          *int64 `json:"first_body_byte_ms,omitempty"`
	FirstDownstreamWriteAtMS *int64 `json:"first_downstream_write_at_ms,omitempty"`
	FirstDownstreamFlushAtMS *int64 `json:"first_downstream_flush_at_ms,omitempty"`
	BodyEndMS                *int64 `json:"body_end_ms,omitempty"`

	EndReason string `json:"end_reason,omitempty"`
}

func (f FlowTiming) clone() FlowTiming {
	f.ConnectionReused = cloneBoolPtr(f.ConnectionReused)
	f.ProxyConnectUsed = cloneBoolPtr(f.ProxyConnectUsed)
	f.DNSMS = cloneInt64Ptr(f.DNSMS)
	f.TCPMS = cloneInt64Ptr(f.TCPMS)
	f.ProxyDNSMS = cloneInt64Ptr(f.ProxyDNSMS)
	f.ProxyTCPMS = cloneInt64Ptr(f.ProxyTCPMS)
	f.ProxyTLSMS = cloneInt64Ptr(f.ProxyTLSMS)
	f.ProxyConnectMS = cloneInt64Ptr(f.ProxyConnectMS)
	f.TLSMS = cloneInt64Ptr(f.TLSMS)
	f.RequestRulesMS = cloneInt64Ptr(f.RequestRulesMS)
	f.ResponseRulesMS = cloneInt64Ptr(f.ResponseRulesMS)
	f.RuleDelayMS = cloneInt64Ptr(f.RuleDelayMS)
	f.ConnReadyAtMS = cloneInt64Ptr(f.ConnReadyAtMS)
	f.RequestSentAtMS = cloneInt64Ptr(f.RequestSentAtMS)
	f.FirstResponseByteAtMS = cloneInt64Ptr(f.FirstResponseByteAtMS)
	f.UpstreamHeadersAtMS = cloneInt64Ptr(f.UpstreamHeadersAtMS)
	f.FirstBodyByteMS = cloneInt64Ptr(f.FirstBodyByteMS)
	f.FirstDownstreamWriteAtMS = cloneInt64Ptr(f.FirstDownstreamWriteAtMS)
	f.FirstDownstreamFlushAtMS = cloneInt64Ptr(f.FirstDownstreamFlushAtMS)
	f.BodyEndMS = cloneInt64Ptr(f.BodyEndMS)
	return f
}

func int64Ptr(v int64) *int64 { return &v }
func boolPtr(v bool) *bool    { return &v }

func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func nonNegMS(d time.Duration) int64 {
	ms := d.Milliseconds()
	if ms < 0 {
		return 0
	}
	return ms
}

type timingTrackerKey struct{}

func timingFromContext(ctx context.Context) *timingTracker {
	if ctx == nil {
		return nil
	}
	tracker, _ := ctx.Value(timingTrackerKey{}).(*timingTracker)
	return tracker
}

func proxyConnectHeader(ctx context.Context, _ *url.URL, _ string) (http.Header, error) {
	if tracker := timingFromContext(ctx); tracker != nil {
		tracker.onProxyConnectStart()
	}
	return nil, nil
}

func proxyConnectResponse(ctx context.Context, _ *url.URL, _ *http.Request, connectRes *http.Response) error {
	if tracker := timingFromContext(ctx); tracker != nil {
		status := 0
		if connectRes != nil {
			status = connectRes.StatusCode
		}
		tracker.onProxyConnectResponse(status)
	}
	return nil
}

type timingTracker struct {
	start time.Time

	mu     sync.Mutex
	timing FlowTiming

	usingProxy   bool
	proxyScheme  string
	targetScheme string

	roundTripDone     bool
	connDone          bool
	dnsStart          time.Time
	dnsSucceeded      bool
	connectStarts     map[string]time.Time
	tcpSucceeded      bool
	tlsStart          time.Time
	proxyConnectStart time.Time
	proxyConnectDone  bool
}

func newTimingTracker(start time.Time) *timingTracker {
	return &timingTracker{start: start}
}

func (t *timingTracker) sinceStart() int64 {
	return nonNegMS(time.Since(t.start))
}

func (t *timingTracker) snapshot() FlowTiming {
	if t == nil {
		return FlowTiming{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.timing.clone()
}

func (t *timingTracker) markLocalMock() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.timing.TransportMode = transportModeLocalMock
	t.timing.LocalMock = true
}

func (t *timingTracker) setRequestRulesMS(ms int64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.timing.RequestRulesMS = int64Ptr(ms)
}

func (t *timingTracker) setResponseRulesMS(ms int64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.timing.ResponseRulesMS = int64Ptr(ms)
}

func (t *timingTracker) setRuleDelayMS(ms int64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.timing.RuleDelayMS = int64Ptr(ms)
	t.timing.LocalResponseEdited = true
}

func (t *timingTracker) markLocalResponseEdited() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.timing.LocalResponseEdited = true
}

func (t *timingTracker) markResponseBodyReplaced() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.timing.ResponseBodyReplaced = true
	t.timing.LocalResponseEdited = true
}

func (t *timingTracker) markResponseBodyPreRead() {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.timing.ResponseBodyPreRead = true
}

func (t *timingTracker) beginRoundTrip(proxyURL *url.URL, targetScheme string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.roundTripDone = false
	t.targetScheme = strings.ToLower(targetScheme)
	if proxyURL != nil {
		t.usingProxy = true
		scheme := strings.ToLower(proxyURL.Scheme)
		if scheme == "" {
			scheme = "http"
		}
		t.proxyScheme = scheme
		t.timing.TransportMode = transportModeUpstreamProxy
		t.timing.ProxyScheme = scheme
	} else {
		t.usingProxy = false
		t.proxyScheme = ""
		t.timing.TransportMode = transportModeDirect
		t.timing.ProxyScheme = ""
	}
}

func (t *timingTracker) withContext(ctx context.Context) context.Context {
	if t == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, timingTrackerKey{}, t)
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn:              t.onGetConn,
		GotConn:              t.onGotConn,
		DNSStart:             t.onDNSStart,
		DNSDone:              t.onDNSDone,
		ConnectStart:         t.onConnectStart,
		ConnectDone:          t.onConnectDone,
		TLSHandshakeStart:    t.onTLSHandshakeStart,
		TLSHandshakeDone:     t.onTLSHandshakeDone,
		WroteRequest:         t.onWroteRequest,
		GotFirstResponseByte: t.onGotFirstResponseByte,
	})
}

func (t *timingTracker) finishRoundTrip(err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.roundTripDone = true
	if err == nil {
		t.timing.UpstreamHeadersAtMS = int64Ptr(t.sinceStart())
	}
}

func (t *timingTracker) clearDialFieldsLocked() {
	t.timing.DNSMS = nil
	t.timing.TCPMS = nil
	t.timing.ProxyDNSMS = nil
	t.timing.ProxyTCPMS = nil
	t.timing.ProxyTLSMS = nil
	t.timing.ProxyConnectMS = nil
	t.timing.ProxyConnectUsed = nil
	t.timing.ProxyConnectStatus = 0
	t.timing.TLSMS = nil
}

func (t *timingTracker) onGetConn(_ string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.roundTripDone {
		return
	}
	// Reset per-attempt connection state so automatic retries on stale idle
	// connections record the actual winning attempt.
	t.connDone = false
	t.dnsStart = time.Time{}
	t.dnsSucceeded = false
	clear(t.connectStarts)
	t.tcpSucceeded = false
	t.tlsStart = time.Time{}
	t.proxyConnectStart = time.Time{}
	t.proxyConnectDone = false
	t.clearDialFieldsLocked()
	t.timing.ConnectionReused = nil
	t.timing.ConnReadyAtMS = nil
	t.timing.RequestSentAtMS = nil
	t.timing.FirstResponseByteAtMS = nil
}

func (t *timingTracker) onGotConn(info httptrace.GotConnInfo) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.roundTripDone {
		return
	}
	t.connDone = true
	t.timing.ConnectionReused = boolPtr(info.Reused)
	t.timing.ConnReadyAtMS = int64Ptr(t.sinceStart())
	if info.Reused {
		// Discard any speculative dial that lost the race to an idle connection.
		t.clearDialFieldsLocked()
	}
}

func (t *timingTracker) onDNSStart(_ httptrace.DNSStartInfo) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connDone || t.roundTripDone {
		return
	}
	t.dnsStart = time.Now()
}

func (t *timingTracker) onDNSDone(info httptrace.DNSDoneInfo) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connDone || t.roundTripDone || t.dnsStart.IsZero() {
		return
	}
	dur := nonNegMS(time.Since(t.dnsStart))
	t.dnsStart = time.Time{}
	if info.Err != nil && t.dnsSucceeded {
		return
	}
	if info.Err == nil {
		t.dnsSucceeded = true
	}
	if t.usingProxy {
		t.timing.ProxyDNSMS = int64Ptr(dur)
	} else {
		t.timing.DNSMS = int64Ptr(dur)
	}
}

func (t *timingTracker) onConnectStart(network, addr string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connDone || t.roundTripDone {
		return
	}
	if t.connectStarts == nil {
		t.connectStarts = make(map[string]time.Time, 2)
	}
	t.connectStarts[network+"\x00"+addr] = time.Now()
}

func (t *timingTracker) onConnectDone(network, addr string, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connDone || t.roundTripDone {
		return
	}
	key := network + "\x00" + addr
	started, ok := t.connectStarts[key]
	delete(t.connectStarts, key)
	if !ok {
		return
	}
	dur := nonNegMS(time.Since(started))
	if err != nil && t.tcpSucceeded {
		return
	}
	if err == nil {
		t.tcpSucceeded = true
	}
	if t.usingProxy {
		t.timing.ProxyTCPMS = int64Ptr(dur)
	} else {
		t.timing.TCPMS = int64Ptr(dur)
	}
}

func (t *timingTracker) onProxyConnectStart() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connDone || t.roundTripDone {
		return
	}
	t.proxyConnectStart = time.Now()
}

func (t *timingTracker) onProxyConnectResponse(status int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connDone || t.roundTripDone {
		return
	}
	t.proxyConnectDone = true
	t.timing.ProxyConnectUsed = boolPtr(true)
	t.timing.ProxyConnectStatus = status
	if !t.proxyConnectStart.IsZero() {
		t.timing.ProxyConnectMS = int64Ptr(nonNegMS(time.Since(t.proxyConnectStart)))
		t.proxyConnectStart = time.Time{}
	}
}

func (t *timingTracker) onTLSHandshakeStart() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connDone || t.roundTripDone {
		return
	}
	t.tlsStart = time.Now()
}

func (t *timingTracker) onTLSHandshakeDone(_ tls.ConnectionState, _ error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.connDone || t.roundTripDone || t.tlsStart.IsZero() {
		return
	}
	dur := nonNegMS(time.Since(t.tlsStart))
	t.tlsStart = time.Time{}
	if t.usingProxy && t.proxyScheme == "https" && !t.proxyConnectDone {
		t.timing.ProxyTLSMS = int64Ptr(dur)
	} else {
		t.timing.TLSMS = int64Ptr(dur)
	}
}

func (t *timingTracker) onWroteRequest(info httptrace.WroteRequestInfo) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.roundTripDone || info.Err != nil {
		return
	}
	t.timing.RequestSentAtMS = int64Ptr(t.sinceStart())
}

func (t *timingTracker) onGotFirstResponseByte() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.roundTripDone {
		return
	}
	if t.timing.FirstResponseByteAtMS == nil {
		t.timing.FirstResponseByteAtMS = int64Ptr(t.sinceStart())
	}
}

func (t *timingTracker) markFirstBodyByte() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timing.FirstBodyByteMS != nil {
		return false
	}
	t.timing.FirstBodyByteMS = int64Ptr(t.sinceStart())
	return true
}

func (t *timingTracker) markFirstDownstreamWrite() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timing.FirstDownstreamWriteAtMS != nil {
		return false
	}
	t.timing.FirstDownstreamWriteAtMS = int64Ptr(t.sinceStart())
	return true
}

func (t *timingTracker) markFirstDownstreamFlush() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timing.FirstDownstreamFlushAtMS != nil {
		return false
	}
	t.timing.FirstDownstreamFlushAtMS = int64Ptr(t.sinceStart())
	return true
}

func (t *timingTracker) markEnd(reason string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timing.EndReason == "" {
		t.timing.EndReason = reason
	}
}

func (t *timingTracker) markBodyEnd(reason string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timing.BodyEndMS == nil {
		t.timing.BodyEndMS = int64Ptr(t.sinceStart())
	}
	if t.timing.EndReason == "" {
		t.timing.EndReason = reason
	}
}

type upstreamBodyTracker struct {
	io.ReadCloser
	readSeen    atomic.Bool
	firstOnce   sync.Once
	onFirstByte func()
}

func (b *upstreamBodyTracker) Read(p []byte) (int, error) {
	b.readSeen.Store(true)
	n, err := b.ReadCloser.Read(p)
	if n > 0 {
		b.firstOnce.Do(func() {
			if b.onFirstByte != nil {
				b.onFirstByte()
			}
		})
	}
	return n, err
}

func (b *upstreamBodyTracker) didRead() bool {
	return b != nil && b.readSeen.Load()
}

type upstreamReadError struct {
	err error
}

func (e *upstreamReadError) Error() string { return e.err.Error() }
func (e *upstreamReadError) Unwrap() error { return e.err }

func isTimeoutError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func classifyRequestError(err error, ctx context.Context) string {
	return classifyError(err, ctx, endReasonLocalError)
}

func classifyRoundTripError(err error, ctx context.Context) string {
	return classifyError(err, ctx, endReasonUpstreamError)
}

func classifyResponseRuleError(err error, ctx context.Context) string {
	var readErr *upstreamReadError
	if errors.As(err, &readErr) {
		return classifyUpstreamReadError(readErr.err, ctx)
	}
	return classifyError(err, ctx, endReasonLocalError)
}

func classifyUpstreamReadError(err error, ctx context.Context) string {
	return classifyError(err, ctx, endReasonUpstreamReadError)
}

func classifyDownstreamWriteError(err error) string {
	if err == nil {
		return endReasonCompleted
	}
	if errors.Is(err, context.DeadlineExceeded) || isTimeoutError(err) {
		return endReasonTimeout
	}
	return endReasonDownstreamWriteError
}

func classifyError(err error, ctx context.Context, fallback string) string {
	if err == nil {
		return endReasonCompleted
	}
	if errors.Is(err, errInterceptAbort) {
		return endReasonAborted
	}
	if errors.Is(err, context.DeadlineExceeded) || isTimeoutError(err) {
		return endReasonTimeout
	}
	if errors.Is(err, context.Canceled) {
		return endReasonCanceled
	}
	if ctx != nil {
		switch ctx.Err() {
		case context.DeadlineExceeded:
			return endReasonTimeout
		case context.Canceled:
			return endReasonCanceled
		}
	}
	return fallback
}
