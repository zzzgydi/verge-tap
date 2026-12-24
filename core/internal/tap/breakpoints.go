package tap

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/net/http/httpguts"
)

const editBodyLimit = 128 << 10

var errInterceptAbort = errors.New("request aborted at breakpoint")

type edit struct {
	Method  string      `json:"method,omitempty"`
	URL     string      `json:"url,omitempty"`
	Headers http.Header `json:"headers,omitempty"`
	Body    *string     `json:"body,omitempty"`
	Status  int         `json:"status,omitempty"`
}

type pendingBreak struct {
	ID    string `json:"id"`
	Stage string `json:"stage"`
	edit
	BodyEditable bool      `json:"body_editable"`
	Deadline     time.Time `json:"deadline"`
	result       chan breakResult
}

type breakResult struct {
	edit  edit
	abort bool
}

type breakpoints struct {
	mu       sync.Mutex
	items    map[string]*pendingBreak
	changed  chan struct{}
	revision uint64
	timeout  time.Duration
}

func newBreakpoints(timeout time.Duration) *breakpoints {
	return &breakpoints{items: map[string]*pendingBreak{}, changed: make(chan struct{}), timeout: timeout}
}

func (b *breakpoints) signal() {
	close(b.changed)
	b.changed = make(chan struct{})
	b.revision++
}

func (b *breakpoints) snapshot() ([]pendingBreak, uint64, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	list := make([]pendingBreak, 0, len(b.items))
	for _, p := range b.items {
		list = append(list, *p)
	}
	slices.SortFunc(list, func(a, b pendingBreak) int { return a.Deadline.Compare(b.Deadline) })
	return list, b.revision, b.changed
}

// Register while checking the rule revision so a hot update cannot miss a waiter.
func (c *controls) intercept(ctx context.Context, rules *ruleSet, p pendingBreak) (edit, error) {
	b := c.breaks
	p.ID = token()
	p.result = make(chan breakResult, 1)
	p.Deadline = time.Now().Add(b.timeout)
	timer := time.NewTimer(b.timeout)
	defer timer.Stop()
	b.mu.Lock()
	if c.rules.Load() != rules {
		b.mu.Unlock()
		return edit{}, nil
	}
	b.items[p.ID] = &p
	b.signal()
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if _, ok := b.items[p.ID]; ok {
			delete(b.items, p.ID)
			b.signal()
		}
	}()
	select {
	case <-ctx.Done():
		return edit{}, ctx.Err()
	case <-timer.C:
		return edit{}, nil
	case result := <-p.result:
		if result.abort {
			return edit{}, errInterceptAbort
		}
		return result.edit, nil
	}
}

func (b *breakpoints) previewTimeout() time.Duration {
	if b.timeout > 0 && b.timeout < 5*time.Second {
		return b.timeout
	}
	return 5 * time.Second
}

func (b *breakpoints) releaseAllLocked() {
	if len(b.items) == 0 {
		return
	}
	for id, p := range b.items {
		delete(b.items, id)
		p.result <- breakResult{}
	}
	b.signal()
}

func (b *breakpoints) releaseAll() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.releaseAllLocked()
}

// Publish the new rule set and release waiters from the previous revision atomically.
func (c *controls) publishRules(next *ruleSet) {
	c.breaks.mu.Lock()
	defer c.breaks.mu.Unlock()
	c.rules.Store(next)
	c.breaks.releaseAllLocked()
}

func (b *breakpoints) decide(id string, result breakResult) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	p, ok := b.items[id]
	if !ok {
		return false, nil
	}
	if result.edit.Body != nil && !p.BodyEditable {
		return true, errors.New("this body cannot be edited")
	}
	if p.Stage == "request" && result.edit.Status != 0 || p.Stage == "response" && (result.edit.Method != "" || result.edit.URL != "") {
		return true, errors.New("fields do not match breakpoint stage")
	}
	delete(b.items, id)
	p.result <- result
	b.signal()
	return true, nil
}

func inspectBody(ctx context.Context, body io.ReadCloser, size int64, encoding string, timeout time.Duration, setDeadline func(time.Time) error) (io.ReadCloser, *string, error) {
	if size == 0 || body == nil || body == http.NoBody {
		empty := ""
		return body, &empty, nil
	}
	if size < 0 || size > editBodyLimit || (encoding != "" && !strings.EqualFold(encoding, "identity")) {
		return body, nil, nil
	}
	var data []byte
	var err error
	if setDeadline != nil && timeout > 0 && setDeadline(time.Now().Add(timeout)) == nil {
		data, err = io.ReadAll(io.LimitReader(body, editBodyLimit+1))
		_ = setDeadline(time.Time{})
	} else {
		type readResult struct {
			data []byte
			err  error
		}
		done := make(chan readResult, 1)
		go func() {
			raw, readErr := io.ReadAll(io.LimitReader(body, editBodyLimit+1))
			done <- readResult{raw, readErr}
		}()
		var timerCh <-chan time.Time
		if timeout > 0 {
			timer := time.NewTimer(timeout)
			defer timer.Stop()
			timerCh = timer.C
		}
		select {
		case res := <-done:
			data, err = res.data, res.err
		case <-ctx.Done():
			_ = body.Close()
			select {
			case <-done:
			case <-time.After(time.Second):
			}
			return body, nil, ctx.Err()
		case <-timerCh:
			_ = body.Close()
			select {
			case <-done:
			case <-time.After(time.Second):
			}
			return body, nil, context.DeadlineExceeded
		}
	}
	if err != nil {
		return body, nil, err
	}
	// Preserve the source body and its original close semantics.
	reader := struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(data), body), body}
	if len(data) > editBodyLimit || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return reader, nil, nil
	}
	text := string(data)
	return reader, &text, nil
}

func (e edit) validate() error {
	if e.Method != "" && (!httpguts.ValidHeaderFieldName(e.Method) || strings.EqualFold(e.Method, "CONNECT")) {
		return errors.New("invalid HTTP method")
	}
	if e.URL != "" {
		if _, err := targetURL(e.URL); err != nil {
			return err
		}
	}
	if e.Status != 0 && (e.Status < 200 || e.Status > 599) {
		return errors.New("invalid HTTP status")
	}
	if e.Body != nil && len(*e.Body) > editBodyLimit {
		return errors.New("body exceeds editing limit")
	}
	for name, values := range e.Headers {
		if !httpguts.ValidHeaderFieldName(name) {
			return errors.New("invalid header name")
		}
		for _, value := range values {
			if !httpguts.ValidHeaderFieldValue(value) {
				return errors.New("invalid header value")
			}
		}
	}
	return nil
}

// The forwarding path manages framing independently of edited headers.
func replacementHeaders(edited, original http.Header) http.Header {
	result := make(http.Header, len(edited))
	for name, values := range edited {
		for _, value := range values {
			result.Add(name, value)
		}
	}
	result.Del("Content-Length")
	if length := original.Get("Content-Length"); length != "" {
		result.Set("Content-Length", length)
	}
	return result
}

func replaceBody(h http.Header, old io.ReadCloser, text string) (io.ReadCloser, int64) {
	if old != nil {
		old.Close()
	}
	h.Del("Content-Length")
	h.Del("Content-Encoding")
	h.Del("Content-Range")
	h.Del("ETag")
	if text == "" {
		return http.NoBody, 0
	}
	return io.NopCloser(strings.NewReader(text)), int64(len(text))
}
