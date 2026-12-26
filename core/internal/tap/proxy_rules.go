package tap

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type appliedRules struct {
	rules                                                                                                      *ruleSet
	hits                                                                                                       []RuleHit
	requestHeaders, responseHeaders, body, delay, status, forward, file, upstream, requestBreak, responseBreak *operation
}

func (p *Proxy) makePlan(target *url.URL) appliedRules {
	plan := appliedRules{rules: p.control.rules.Load()}
	ops := plan.rules.match(target)
	for i := range ops {
		op := &ops[i]
		plan.hits = append(plan.hits, op.hit)
		switch op.kind {
		case "reqheaders":
			plan.requestHeaders = op
		case "resheaders":
			plan.responseHeaders = op
		case "resbody":
			plan.body = op
		case "resdelay":
			plan.delay = op
		case "statuscode":
			plan.status = op
		case "http", "https":
			plan.forward = op
		case "file":
			plan.file = op
		case "proxy":
			plan.upstream = op
		case "break":
			if op.value == "request" {
				plan.requestBreak = op
			} else {
				plan.responseBreak = op
			}
		}
	}
	return plan
}

type upstreamKey struct{}

func (p *Proxy) currentUpstream() *url.URL {
	if p.control != nil {
		return p.control.settings.Load().upstream
	}
	return p.upstream
}

func (p *Proxy) proxyFor(r *http.Request) (*url.URL, error) {
	if upstream, ok := r.Context().Value(upstreamKey{}).(*url.URL); ok {
		return upstream, nil
	}
	return p.currentUpstream(), nil
}

func mergeForwardURL(remote *url.URL, rest string) {
	if rest == "" {
		return
	}
	var tail, rawQuery string
	var hasQuery bool
	if strings.HasPrefix(rest, "&") {
		rawQuery = rest[1:]
	} else {
		tail, rawQuery, hasQuery = strings.Cut(rest, "?")
	}
	if tail != "" && tail != "/" {
		base := remote.EscapedPath()
		joined := strings.TrimRight(base, "/") + "/" + strings.TrimLeft(tail, "/")
		if decoded, err := url.PathUnescape(joined); err == nil {
			remote.Path = decoded
			if remote.EscapedPath() != joined {
				remote.RawPath = joined
			} else {
				remote.RawPath = ""
			}
		} else {
			remote.Path = strings.TrimRight(remote.Path, "/") + "/" + strings.TrimLeft(tail, "/")
			remote.RawPath = ""
		}
	}
	if rawQuery != "" {
		if remote.RawQuery != "" {
			remote.RawQuery += "&" + rawQuery
		} else {
			remote.RawQuery = rawQuery
		}
	} else if hasQuery && remote.RawQuery == "" {
		remote.ForceQuery = true
	}
}

func (p *Proxy) applyRequest(r *http.Request, plan appliedRules, flow *Flow, setReadDeadline func(time.Time) error, tracker *timingTracker) error {
	if tracker != nil && (plan.requestHeaders != nil || plan.requestBreak != nil || plan.forward != nil || plan.upstream != nil) {
		ruleStart := time.Now()
		defer func() {
			tracker.setRequestRulesMS(nonNegMS(time.Since(ruleStart)))
		}()
	}
	if plan.requestHeaders != nil {
		applyHeaders(r.Header, plan.requestHeaders.headers)
	}
	if plan.requestBreak != nil {
		body, preview, err := inspectBody(r.Context(), r.Body, r.ContentLength, r.Header.Get("Content-Encoding"), p.control.breaks.previewTimeout(), setReadDeadline)
		if err != nil {
			return err
		}
		r.Body = body
		edit, err := p.control.intercept(r.Context(), plan.rules, pendingBreak{Stage: "request", BodyEditable: preview != nil, edit: edit{Method: r.Method, URL: r.URL.String(), Headers: r.Header.Clone(), Body: preview}})
		if err != nil {
			return err
		}
		if edit.Method != "" {
			r.Method = edit.Method
		}
		if edit.URL != "" {
			u, _ := targetURL(edit.URL)
			r.URL, r.Host = u, u.Host
		}
		if edit.Headers != nil {
			r.Header = replacementHeaders(edit.Headers, r.Header)
		}
		if edit.Body != nil {
			r.Body, r.ContentLength = replaceBody(r.Header, r.Body, *edit.Body)
			r.Trailer = nil
			r.TransferEncoding = nil
		}
		if flow != nil {
			flow.Method = r.Method
			flow.Scheme = r.URL.Scheme
			flow.Host = r.Host
			flow.Path = r.URL.RequestURI()
		}
	}
	if plan.forward != nil {
		remote := *plan.forward.target
		if remote.Path == "" && !remote.ForceQuery && remote.RawQuery == "" {
			remote.Path, remote.RawPath, remote.RawQuery, remote.ForceQuery = r.URL.Path, r.URL.RawPath, r.URL.RawQuery, r.URL.ForceQuery
		} else {
			mergeForwardURL(&remote, plan.forward.rest)
		}
		r.URL, r.Host = &remote, remote.Host
	}
	if hostOnly(r.URL.Host) == certDownloadHost {
		return errors.New("tap.local is reserved for certificate downloads over the HTTP proxy")
	}
	if plan.rules != nil {
		if err := isOwnListener(r.Context(), r.URL, p.control.addresses); err != nil {
			return err
		}
	}
	if plan.upstream != nil {
		upstream, err := parseUpstream(r.Context(), plan.upstream.target.String(), p.control.addresses...)
		if err != nil {
			return err
		}
		*r = *r.WithContext(context.WithValue(r.Context(), upstreamKey{}, upstream))
	}
	return nil
}

func (p *Proxy) applyResponse(r *http.Request, res *http.Response, plan appliedRules, tracker *timingTracker, upstreamBody *upstreamBodyTracker) error {
	if tracker != nil && ((plan.delay != nil && plan.delay.number != 0) || plan.body != nil || plan.responseHeaders != nil || plan.status != nil || plan.responseBreak != nil) {
		ruleStart := time.Now()
		defer func() {
			tracker.setResponseRulesMS(nonNegMS(time.Since(ruleStart)))
		}()
	}
	if plan.delay != nil && plan.delay.number != 0 {
		delayStart := time.Now()
		timer := time.NewTimer(time.Duration(plan.delay.number) * time.Millisecond)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			tracker.setRuleDelayMS(nonNegMS(time.Since(delayStart)))
			return r.Context().Err()
		case <-timer.C:
		}
		tracker.setRuleDelayMS(nonNegMS(time.Since(delayStart)))
	}
	if plan.body != nil {
		res.Body, res.ContentLength = replaceBody(res.Header, res.Body, plan.body.value)
		res.Trailer = nil
		tracker.markResponseBodyReplaced()
	}
	if plan.responseHeaders != nil {
		applyHeaders(res.Header, plan.responseHeaders.headers)
		tracker.markLocalResponseEdited()
	}
	if plan.status != nil {
		res.StatusCode = plan.status.number
		tracker.markLocalResponseEdited()
	}
	if plan.responseBreak == nil {
		return nil
	}
	body, preview, err := inspectBody(r.Context(), res.Body, res.ContentLength, res.Header.Get("Content-Encoding"), p.control.breaks.previewTimeout(), nil)
	if upstreamBody.didRead() {
		tracker.markResponseBodyPreRead()
	}
	if err != nil {
		if upstreamBody.didRead() {
			return &upstreamReadError{err: err}
		}
		return err
	}
	res.Body = body
	edit, err := p.control.intercept(r.Context(), plan.rules, pendingBreak{Stage: "response", BodyEditable: preview != nil, edit: edit{URL: r.URL.String(), Status: res.StatusCode, Headers: res.Header.Clone(), Body: preview}})
	if err != nil {
		return err
	}
	if edit.Headers != nil {
		res.Header = replacementHeaders(edit.Headers, res.Header)
		tracker.markLocalResponseEdited()
	}
	if edit.Status != 0 {
		res.StatusCode = edit.Status
		tracker.markLocalResponseEdited()
	}
	if edit.Body != nil {
		res.Body, res.ContentLength = replaceBody(res.Header, res.Body, *edit.Body)
		res.Trailer = nil
		tracker.markResponseBodyReplaced()
	}
	return nil
}

func (p *Proxy) mockFile(op operation) (*http.Response, error) {
	base := filepath.Join(p.control.dir, "mock")
	path := op.value
	if filepath.IsAbs(path) {
		var err error
		path, err = filepath.Rel(base, path)
		if err != nil {
			return nil, err
		}
		if !filepath.IsLocal(path) {
			return nil, errors.New("file must be under the mock directory")
		}
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("mock path is not a regular file")
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	headers := http.Header{}
	if kind := mime.TypeByExtension(filepath.Ext(op.value)); kind != "" {
		headers.Set("Content-Type", kind)
	}
	return &http.Response{StatusCode: 200, Header: headers, Body: f, ContentLength: info.Size(), Proto: "HTTP/1.1"}, nil
}

func forwardError(w http.ResponseWriter, flow *Flow, err error) {
	status := http.StatusBadGateway
	if errors.Is(err, errInterceptAbort) {
		status = http.StatusForbidden
	}
	if flow != nil {
		flow.Status, flow.Error = status, err.Error()
	}
	http.Error(w, err.Error(), status)
}

type discardResponse struct{ header http.Header }

func (w discardResponse) Header() http.Header            { return w.header }
func (w discardResponse) WriteHeader(int)                {}
func (w discardResponse) Write(data []byte) (int, error) { return len(data), nil }
func (w discardResponse) Flush()                         {}

func (p *Proxy) compose(ctx context.Context, target *url.URL, draft edit) (int64, error) {
	if !p.enter() {
		return 0, errors.New("proxy shutting down")
	}
	defer p.workers.Done()
	method := draft.Method
	if method == "" {
		method = http.MethodGet
	}
	var body io.Reader
	if draft.Body != nil {
		body = strings.NewReader(*draft.Body)
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return 0, err
	}
	for name, values := range draft.Headers {
		for _, value := range values {
			r.Header.Add(name, value)
		}
	}
	cleanHeaders(r.Header)
	r.Header.Del("Content-Length")
	result := make(chan captureResult, 1)
	// The same forwarding path handles request/response rules, upstream, and capture.
	p.forward(discardResponse{http.Header{}}, r, target.Host, target.Scheme, result)
	select {
	case captured := <-result:
		return captured.id, captured.err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}
