package tap

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/net/http2"
	"golang.org/x/net/idna"
)

var wsDrainTimeout = 2 * time.Second

type Proxy struct {
	ca          *CA
	control     *controls
	store       *Store
	transport   *http.Transport
	upgrades    *http.Transport
	dialer      net.Dialer
	upstream    *url.URL
	bypass      []string
	mu          sync.Mutex
	closed      bool
	connections map[io.Closer]struct{}
	workers     sync.WaitGroup
}

func NewProxy(ca *CA, store *Store, upstream *url.URL, bypass []string, roots *x509.CertPool) *Proxy {
	p := &Proxy{ca: ca, store: store, upstream: upstream, bypass: bypass, connections: make(map[io.Closer]struct{}), dialer: net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}}
	p.transport = &http.Transport{DialContext: p.dialer.DialContext, ForceAttemptHTTP2: true, DisableCompression: true, MaxIdleConns: 128, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second, ExpectContinueTimeout: time.Second, ResponseHeaderTimeout: 60 * time.Second, TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}, GetProxyConnectHeader: proxyConnectHeader, OnProxyConnectResponse: proxyConnectResponse}
	p.transport.Proxy = p.proxyFor
	p.upgrades = p.transport.Clone()
	p.upgrades.ForceAttemptHTTP2 = false
	p.upgrades.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	p.upgrades.TLSClientConfig.NextProtos = []string{"http/1.1"}
	return p
}

func (p *Proxy) track(c io.Closer) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.connections[c] = struct{}{}
	return true
}

func (p *Proxy) untrack(c io.Closer) { p.mu.Lock(); delete(p.connections, c); p.mu.Unlock() }

func (p *Proxy) Close() {
	p.mu.Lock()
	p.closed = true
	for c := range p.connections {
		c.Close()
	}
	p.mu.Unlock()
	p.transport.CloseIdleConnections()
	p.upgrades.CloseIdleConnections()
	p.workers.Wait()
}

func (p *Proxy) enter() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.workers.Add(1)
	return true
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.enter() {
		http.Error(w, "proxy shutting down", 503)
		return
	}
	defer p.workers.Done()
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	if hostOnly(r.URL.Host) == certDownloadHost {
		if r.URL.Scheme != "http" || r.URL.User != nil || (r.URL.Port() != "" && r.URL.Port() != "80") {
			http.NotFound(w, r)
			return
		}
		p.ca.download(w, r)
		return
	}
	if (r.URL.Scheme != "http" && !(r.URL.Scheme == "ws" && isWebSocketUpgrade(r))) || r.URL.Host == "" || r.URL.User != nil {
		http.Error(w, "use an explicit HTTP proxy request", 400)
		return
	}
	p.forward(w, r, r.URL.Host, "http", nil)
}

func isDomainDot(r rune) bool {
	return r == '.' || r == '\u3002' || r == '\uff0e' || r == '\uff61'
}

func hasNonASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return true
		}
	}
	return false
}

func hostOnly(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.TrimRightFunc(strings.Trim(host, "[]"), isDomainDot)
	lower := strings.ToLower(host)
	if strings.Contains(lower, "xn--") {
		if unicode, err := idna.Punycode.ToUnicode(lower); err == nil {
			host = strings.TrimRightFunc(unicode, isDomainDot)
		}
	}
	if hasNonASCII(host) {
		if ascii, err := idna.Lookup.ToASCII(host); err == nil {
			host = ascii
		}
	}
	return strings.TrimRight(strings.ToLower(host), ".")
}

func (p *Proxy) isBypass(host string) bool {
	patterns := p.bypass
	if p.control != nil {
		patterns = p.control.settings.Load().BypassHosts
	}
	for _, pattern := range patterns {
		pattern = strings.TrimRight(strings.ToLower(strings.TrimSpace(pattern)), ".")
		if suffix, ok := strings.CutPrefix(pattern, "."); ok && (host == suffix || strings.HasSuffix(host, pattern)) {
			return true
		}
		if pattern == host || (strings.HasPrefix(pattern, "*.") && strings.HasSuffix(host, pattern[1:])) {
			return true
		}
	}
	return false
}

type bufferedConn struct {
	net.Conn
	reader io.Reader
}

func (c *bufferedConn) Read(b []byte) (int, error) { return c.reader.Read(b) }
func (c *bufferedConn) CloseWrite() error {
	if writer, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return writer.CloseWrite()
	}
	return c.Conn.Close()
}

// Let crypto/tls parse fragmented ClientHellos without sending its alerts to
// the client. The real TLS endpoint must receive every byte, including read-ahead.
type helloProbe struct{ net.Conn }

func (helloProbe) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func (c *bufferedConn) hasServerName(ctx context.Context) (bool, error) {
	if err := c.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return false, err
	}
	var prefix bytes.Buffer
	probe := helloProbe{&bufferedConn{c.Conn, io.TeeReader(c.reader, &prefix)}}
	done := errors.New("ClientHello received")
	var named bool
	server := tls.Server(probe, &tls.Config{
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			named = hello.ServerName != ""
			return nil, done
		},
	})
	if err := server.HandshakeContext(ctx); !errors.Is(err, done) {
		return false, err
	}
	c.reader = io.MultiReader(&prefix, c.reader)
	return named, c.SetReadDeadline(time.Time{})
}

func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	host, port, err := net.SplitHostPort(target)
	number, portErr := strconv.Atoi(port)
	if err != nil || host == "" || portErr != nil || number < 1 || number > 65535 || strings.ContainsAny(host, " /?#@") {
		http.Error(w, "invalid CONNECT authority", 400)
		return
	}
	host = hostOnly(host)
	if host == "" {
		http.Error(w, "missing CONNECT host", 400)
		return
	}
	if host == certDownloadHost {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if p.control != nil {
		if err := isOwnListener(r.Context(), &url.URL{Scheme: "https", Host: target}, p.control.addresses); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
	}
	bypass := p.isBypass(host)
	_, ipErr := netip.ParseAddr(host)
	ipTarget := ipErr == nil
	var remote net.Conn
	var cert *tls.Certificate
	if bypass {
		remote, err = p.openTunnel(r.Context(), target)
		if err == nil {
			defer remote.Close()
		}
	} else if !ipTarget {
		cert, err = p.ca.certificate(host)
	}
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	conn, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer conn.Close()
	if !p.track(conn) {
		return
	}
	defer p.untrack(conn)
	if _, err = buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		return
	}
	if err = buf.Flush(); err != nil {
		return
	}
	// After hijacking, retain only the bytes already buffered by net/http.
	// Its request reader can cancel the outer CONNECT context on a read
	// deadline during HTTP/1 keep-alive, aborting the next inner request.
	var prefix io.Reader = conn
	if n := buf.Reader.Buffered(); n > 0 {
		pre := make([]byte, n)
		if _, err := io.ReadFull(buf.Reader, pre); err != nil {
			return
		}
		prefix = io.MultiReader(bytes.NewReader(pre), conn)
	}
	client := &bufferedConn{conn, prefix}
	if !bypass && ipTarget {
		// A CONNECT IP cannot establish a domain identity. Preserve the
		// original TLS session and destination without resolving the SNI.
		named, err := client.hasServerName(r.Context())
		if err != nil {
			return
		}
		if named {
			remote, err = p.openTunnel(r.Context(), target)
			if err != nil {
				return
			}
			defer remote.Close()
		} else {
			cert, err = p.ca.certificate(host)
			if err != nil {
				return
			}
		}
	}
	if remote != nil {
		if !p.track(remote) {
			return
		}
		defer p.untrack(remote)
		tunnel(client, remote)
		return
	}
	tlsConn := tls.Server(client, &tls.Config{Certificates: []tls.Certificate{*cert}, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12})
	tlsConn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := tlsConn.HandshakeContext(r.Context()); err != nil {
		return
	}
	tlsConn.SetDeadline(time.Time{})
	state := tlsConn.ConnectionState()
	handler := http.HandlerFunc(func(w http.ResponseWriter, inner *http.Request) {
		if !p.enter() {
			http.Error(w, "proxy shutting down", http.StatusServiceUnavailable)
			return
		}
		defer p.workers.Done()
		expected := target
		supplied := inner.Host
		if _, _, err := net.SplitHostPort(supplied); err != nil {
			supplied = net.JoinHostPort(hostOnly(supplied), "443")
		}
		if !strings.EqualFold(supplied, expected) || inner.Method == http.MethodConnect || inner.URL.IsAbs() {
			http.Error(w, "request does not match CONNECT authority", http.StatusMisdirectedRequest)
			return
		}
		p.forward(w, inner, target, "https", nil)
	})
	if state.NegotiatedProtocol == "h2" {
		(&http2.Server{IdleTimeout: 90 * time.Second}).ServeConn(tlsConn, &http2.ServeConnOpts{Context: r.Context(), Handler: handler})
		return
	}
	listener := &connListener{conn: tlsConn, done: make(chan struct{})}
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10, BaseContext: func(net.Listener) context.Context { return r.Context() }}
	_ = server.Serve(listener)
}

// The listener delegates HTTP/1 parsing, keep-alive and trailers to net/http.
type connListener struct {
	conn net.Conn
	used bool
	done chan struct{}
}

func (l *connListener) Accept() (net.Conn, error) {
	if l.used {
		<-l.done
		return nil, net.ErrClosed
	}
	l.used = true
	return &oneConn{Conn: l.conn, done: l.done}, nil
}
func (l *connListener) Close() error   { return nil }
func (l *connListener) Addr() net.Addr { return l.conn.LocalAddr() }

type oneConn struct {
	net.Conn
	done chan struct{}
	once sync.Once
}

func (c *oneConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.done) })
	return err
}

func tunnel(a, b net.Conn) {
	done := make(chan struct{})
	copyHalf := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if writer, ok := dst.(interface{ CloseWrite() error }); err == nil && ok {
			writer.CloseWrite()
		} else {
			a.Close()
			b.Close()
		}
	}
	go func() { copyHalf(a, b); close(done) }()
	copyHalf(b, a)
	<-done
}

func (p *Proxy) openTunnel(ctx context.Context, target string) (net.Conn, error) {
	u := p.currentUpstream()
	if u == nil {
		return p.dialer.DialContext(ctx, "tcp", target)
	}
	conn, err := p.dialer.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return nil, err
	}
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	if u.Scheme == "https" {
		secure := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12, RootCAs: p.transport.TLSClientConfig.RootCAs})
		if err := secure.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, err
		}
		conn = secure
	}
	req := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: target}, Host: target, Header: make(http.Header)}
	if u.User != nil {
		user, password := u.User.Username(), ""
		password, _ = u.User.Password()
		req.SetBasicAuth(user, password)
		req.Header.Set("Proxy-Authorization", req.Header.Get("Authorization"))
		req.Header.Del("Authorization")
	}
	if err = req.Write(conn); err != nil {
		conn.Close()
		return nil, err
	}
	reader := bufio.NewReader(conn)
	res, err := http.ReadResponse(reader, req)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if res.StatusCode != 200 {
		conn.Close()
		return nil, fmt.Errorf("upstream CONNECT returned %s", res.Status)
	}
	conn.SetDeadline(time.Time{})
	return &bufferedConn{conn, reader}, nil
}

func cleanHeaders(h http.Header) {
	for _, value := range h.Values("Connection") {
		for _, name := range strings.Split(value, ",") {
			h.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
		h.Del(name)
	}
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && hasToken(r.Header.Values("Connection"), "upgrade")
}

func hasToken(values []string, token string) bool {
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

type requestCapture struct {
	io.ReadCloser
	mu           sync.Mutex
	active       *capture
	store        *Store
	source, dest http.Header
	trailers     http.Header
}

func (c *requestCapture) Read(b []byte) (int, error) {
	n, err := c.ReadCloser.Read(b)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.store.Add(c.active, 0, b[:n])
	if errors.Is(err, io.EOF) {
		if c.active != nil {
			c.active.reqStreaming.Store(false)
		}
		for k := range c.dest {
			c.dest[k] = c.source[k]
		}
		c.trailers = c.dest.Clone()
	}
	return n, err
}
func (c *requestCapture) detach() http.Header {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.active != nil {
		c.active.reqStreaming.Store(false)
	}
	c.active = nil
	return c.trailers
}

func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, target, scheme string, result chan captureResult) {
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host = scheme, target
	out.RequestURI = ""
	if hostOnly(out.URL.Host) == certDownloadHost {
		err := errors.New("tap.local is reserved for certificate downloads over the HTTP proxy")
		if result != nil {
			result <- captureResult{err: err}
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	started := time.Now()
	var plan appliedRules
	capturing := true
	if p.control != nil {
		state := p.control.settings.Load()
		bypassed := p.isBypass(hostOnly(out.URL.Host))
		capturing = !state.Paused && (!bypassed || result != nil)
		if err := isOwnListener(r.Context(), out.URL, p.control.addresses); err != nil {
			if result != nil {
				result <- captureResult{err: err}
			}
			http.Error(w, err.Error(), 400)
			return
		}
		if !bypassed {
			plan = p.makePlan(out.URL)
		}
	}
	original := Flow{Summary: Summary{Method: r.Method, Scheme: scheme, Host: r.Host, Path: r.URL.RequestURI(), Protocol: r.Proto, MatchedRules: plan.hits}}
	var c *capture
	if capturing {
		c = p.store.Begin(original)
	}
	if result != nil {
		if c == nil {
			result <- captureResult{err: errors.New("capture paused or busy")}
			return
		}
		c.result = result
	}
	var flow *Flow
	var tracker *timingTracker
	if c != nil {
		started = c.start
		flow = &c.flow
		tracker = newTimingTracker(c.start)
	}
	var body *requestCapture
	finish := func() {
		if body != nil {
			trailers := body.detach()
			if c != nil {
				flow.RequestTrailers = trailers
			}
		}
		if tracker != nil {
			c.setTiming(tracker.snapshot())
		}
		p.store.Finish(c)
		c = nil
	}
	defer finish()
	if err := p.applyRequest(out, plan, flow, http.NewResponseController(w).SetReadDeadline, tracker); err != nil {
		tracker.markEnd(classifyRequestError(err, r.Context()))
		forwardError(w, flow, err)
		return
	}
	if flow != nil {
		flow.RequestHeaders = out.Header.Clone()
	}
	if out.Body != nil && out.Body != http.NoBody {
		out.Trailer = out.Trailer.Clone()
		cleanHeaders(out.Trailer)
		if c != nil {
			c.reqStreaming.Store(true)
		}
		body = &requestCapture{ReadCloser: out.Body, active: c, store: p.store, source: r.Trailer, dest: out.Trailer}
		out.Body = body
	}
	upgrade := isWebSocketUpgrade(r)
	teTrailers := hasToken(r.Header.Values("TE"), "trailers")
	cleanHeaders(out.Header)
	if teTrailers {
		out.Header.Set("TE", "trailers")
	}
	transport := p.transport
	if upgrade {
		out.Header.Set("Connection", "Upgrade")
		out.Header.Set("Upgrade", "websocket")
		transport = p.upgrades
	}
	var res *http.Response
	var err error
	if plan.file != nil {
		tracker.markLocalMock()
		res, err = p.mockFile(*plan.file)
		if err != nil {
			tracker.markEnd(endReasonLocalError)
			forwardError(w, flow, err)
			return
		}
	} else {
		if tracker != nil {
			proxyURL, _ := p.proxyFor(out)
			tracker.beginRoundTrip(proxyURL, out.URL.Scheme)
			out = out.WithContext(tracker.withContext(out.Context()))
		}
		res, err = transport.RoundTrip(out)
		tracker.finishRoundTrip(err)
		if err != nil {
			tracker.markEnd(classifyRoundTripError(err, r.Context()))
			forwardError(w, flow, err)
			return
		}
	}
	defer func() { res.Body.Close() }()
	if !upgrade || res.StatusCode != http.StatusSwitchingProtocols {
		var upstreamBody *upstreamBodyTracker
		if tracker != nil && plan.file == nil && res.Body != nil && res.Body != http.NoBody {
			upstreamBody = &upstreamBodyTracker{
				ReadCloser: res.Body,
				onFirstByte: func() {
					if tracker.markFirstBodyByte() {
						c.setTiming(tracker.snapshot())
					}
				},
			}
			res.Body = upstreamBody
		}
		if err := p.applyResponse(out, res, plan, tracker, upstreamBody); err != nil {
			if upstreamBody.didRead() {
				tracker.markBodyEnd(classifyResponseRuleError(err, r.Context()))
			} else {
				tracker.markEnd(classifyResponseRuleError(err, r.Context()))
			}
			forwardError(w, flow, err)
			return
		}
	}
	isSSE := strings.EqualFold(strings.TrimSpace(strings.SplitN(res.Header.Get("Content-Type"), ";", 2)[0]), "text/event-stream")
	if flow != nil {
		flow.Status = res.StatusCode
		flow.UpstreamProtocol = res.Proto
		flow.ContentType = res.Header.Get("Content-Type")
		headersMS := time.Since(started).Milliseconds()
		flow.HeadersMS = &headersMS
		flow.IsSSE = isSSE
		flow.ResponseHeaders = res.Header.Clone()
	}
	if upgrade && res.StatusCode == http.StatusSwitchingProtocols {
		p.websocket(w, res, c, tracker)
		return
	}
	cleanHeaders(res.Header)
	if out.Method == http.MethodHead && r.Method != http.MethodHead {
		res.Header.Del("Content-Length")
	}
	for k, values := range res.Header {
		w.Header()[k] = values
	}
	for k := range res.Trailer {
		w.Header().Add("Trailer", k)
	}
	w.WriteHeader(res.StatusCode)
	if r.Method == http.MethodHead || out.Method == http.MethodHead || res.StatusCode == http.StatusNoContent || res.StatusCode == http.StatusNotModified {
		tracker.markEnd(endReasonCompleted)
		if tracker != nil {
			c.setTiming(tracker.snapshot())
		}
		return
	}
	controller := http.NewResponseController(w)
	streaming := isSSE || isStreamingResponse(res)
	if streaming {
		_ = controller.Flush()
	}
	if tracker != nil {
		c.setTiming(tracker.snapshot())
	}
	var live *liveCapture
	if c != nil && streaming {
		live = p.store.startLive(c, strings.Join(res.Header.Values("Content-Encoding"), ","))
	}
	buf := make([]byte, chunkSize)

	for {
		n, readErr := res.Body.Read(buf)
		if n > 0 {
			sent, writeErr := w.Write(buf[:n])
			if writeErr == nil && sent > 0 {
				if tracker.markFirstDownstreamWrite() {
					c.setTiming(tracker.snapshot())
				}
				if streaming {
					flushErr := controller.Flush()
					if flushErr == nil {
						if tracker.markFirstDownstreamFlush() {
							c.setTiming(tracker.snapshot())
						}
					} else if !errors.Is(flushErr, http.ErrNotSupported) {
						writeErr = flushErr
					}
				}
			}
			p.store.Add(c, 1, buf[:sent])
			if live != nil && isSSE {
				live.input[0].observe(buf[:sent])
			}
			if writeErr != nil {
				if flow != nil {
					flow.Error = writeErr.Error()
				}
				tracker.markBodyEnd(classifyDownstreamWriteError(writeErr))
				if tracker != nil {
					c.setTiming(tracker.snapshot())
				}
				break
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) {
				if flow != nil {
					flow.Error = readErr.Error()
				}
				tracker.markBodyEnd(classifyUpstreamReadError(readErr, r.Context()))
				if tracker != nil {
					c.setTiming(tracker.snapshot())
				}
				if result != nil {
					return
				}
				panic(http.ErrAbortHandler)
			}
			for k, values := range res.Trailer {
				w.Header()[http.TrailerPrefix+k] = values
			}
			if flow != nil {
				flow.ResponseTrailers = res.Trailer.Clone()
			}
			tracker.markBodyEnd(endReasonCompleted)
			if tracker != nil {
				c.setTiming(tracker.snapshot())
			}
			break
		}
	}
}

func (p *Proxy) websocket(w http.ResponseWriter, res *http.Response, c *capture, tracker *timingTracker) {
	upstream, ok := res.Body.(io.ReadWriteCloser)
	if !ok || !strings.EqualFold(res.Header.Get("Upgrade"), "websocket") || !hasToken(res.Header.Values("Connection"), "upgrade") {
		tracker.markEnd(endReasonUpstreamError)
		http.Error(w, "invalid WebSocket upgrade", 502)
		return
	}
	if !p.track(upstream) {
		tracker.markEnd(endReasonCanceled)
		http.Error(w, "proxy shutting down", http.StatusServiceUnavailable)
		return
	}
	defer p.untrack(upstream)
	client, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		tracker.markEnd(endReasonDownstreamWriteError)
		http.Error(w, "WebSocket upgrade requires HTTP/1.1", 502)
		return
	}
	defer client.Close()
	if !p.track(client) {
		tracker.markEnd(endReasonCanceled)
		return
	}
	defer p.untrack(client)
	// A WebSocket connection has no HTTP body framing after the handshake.
	cleanHeaders(res.Header)
	res.Header.Set("Connection", "Upgrade")
	res.Header.Set("Upgrade", "websocket")
	if _, err := buf.WriteString("HTTP/1.1 101 Switching Protocols\r\n"); err != nil {
		tracker.markEnd(classifyDownstreamWriteError(err))
		return
	}
	if err := res.Header.Write(buf); err != nil {
		tracker.markEnd(classifyDownstreamWriteError(err))
		return
	}
	if _, err := buf.WriteString("\r\n"); err != nil {
		tracker.markEnd(classifyDownstreamWriteError(err))
		return
	}
	if err := buf.Flush(); err != nil {
		tracker.markEnd(classifyDownstreamWriteError(err))
		return
	}
	var send, recv io.Writer = upstream, client
	if c != nil {
		c.flow.Protocol += " / WebSocket"
		c.flow.IsWebSocket = true
		if tracker != nil {
			c.setTiming(tracker.snapshot())
		}
		live := p.store.startLive(c, "")
		send, recv = observedWriter{send, live.input[0]}, observedWriter{recv, live.input[1]}
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(send, buf.Reader)
		upstream.Close()
		_ = client.SetWriteDeadline(time.Now().Add(wsDrainTimeout))
		close(done)
	}()
	_, _ = io.Copy(recv, upstream)
	client.Close()
	upstream.Close()
	<-done
	tracker.markBodyEnd(endReasonCompleted)
}
