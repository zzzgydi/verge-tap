package tap

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

const (
	flowSlots  = 32
	chunkSlots = 128
	chunkSize  = 32 << 10
	bodyLimit  = 4 << 20
	diskLimit  = 256 << 20
	flowLimit  = 10000
)

type Summary struct {
	ID           int64     `json:"id"`
	Seq          int64     `json:"commit_seq"`
	Method       string    `json:"method"`
	Scheme       string    `json:"scheme"`
	Host         string    `json:"host"`
	Path         string    `json:"path"`
	Status       int       `json:"status"`
	Protocol     string    `json:"protocol"`
	ContentType  string    `json:"content_type"`
	ReqSize      int64     `json:"req_size"`
	ResSize      int64     `json:"res_size"`
	Duration     int64     `json:"duration_ms"`
	IsSSE        bool      `json:"is_sse"`
	SSECount     int64     `json:"sse_event_count"`
	MatchedRules []RuleHit `json:"matched_rules,omitempty"`
	Created      string    `json:"created_at"`
}

type SSEEvent struct {
	Offset int64  `json:"offset_ms"`
	Event  string `json:"event"`
	ID     string `json:"id,omitempty"`
	Data   string `json:"data"`
}

type BodyRef struct {
	Size      int64 `json:"captured_size"`
	Truncated bool  `json:"truncated"`
}

type Flow struct {
	Summary
	RequestHeaders   http.Header `json:"request_headers"`
	ResponseHeaders  http.Header `json:"response_headers"`
	RequestTrailers  http.Header `json:"request_trailers"`
	ResponseTrailers http.Header `json:"response_trailers"`
	UpstreamProtocol string      `json:"upstream_protocol,omitempty"`
	HeadersMS        int64       `json:"headers_ms"`
	Error            string      `json:"error,omitempty"`
	Events           []SSEEvent  `json:"sse_events"`
	Request          BodyRef     `json:"request_body"`
	Response         BodyRef     `json:"response_body"`
}

type capture struct {
	result     chan captureResult
	flow       Flow
	name       string
	generation int64
	start      time.Time
	sides      [2]captureSide
	written    [2]int64 // Written and read by the store goroutine.
	failed     [2]bool
}

type captureResult struct {
	id  int64
	err error
}

type captureSide struct {
	size   int64
	queued int64
	cut    bool
}
type writeEvent struct {
	capture *capture
	side    int
	data    []byte
}
type clearRequest struct{ done chan error }

type Metrics struct {
	CheckpointBusy    int    `json:"checkpoint_busy"`
	WALPages          int    `json:"wal_pages"`
	CheckpointedPages int    `json:"checkpointed_pages"`
	CheckpointAt      string `json:"checkpoint_at"`
	CheckpointError   string `json:"checkpoint_error,omitempty"`
}

type Store struct {
	db         *sql.DB
	dir        string
	queue      chan writeEvent
	clear      chan clearRequest
	chunks     chan struct{}
	active     chan struct{}
	stop       chan struct{}
	done       chan struct{}
	diskLimit  atomic.Int64
	generation atomic.Int64
	dropped    atomic.Int64
	errors     atomic.Int64
	metrics    atomic.Pointer[Metrics]
	notifyMu   sync.Mutex
	notify     chan struct{}
}

func OpenStore(dir string) (*Store, error) {
	bodyDir := filepath.Join(dir, "bodies")
	if err := os.MkdirAll(bodyDir, 0700); err != nil {
		return nil, err
	}
	dsn := (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(dir, "flows.sqlite")), RawQuery: "_pragma=busy_timeout(3000)&_pragma=synchronous(NORMAL)"}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(5)
	var mode string
	err = db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode)
	if err == nil && mode != "wal" {
		err = fmt.Errorf("SQLite returned journal mode %q", mode)
	}
	if err == nil {
		_, err = db.Exec(`CREATE TABLE IF NOT EXISTS state (singleton INTEGER PRIMARY KEY CHECK(singleton=1), seq INTEGER NOT NULL, cleared INTEGER NOT NULL);
 INSERT OR IGNORE INTO state VALUES (1,0,0);
 CREATE TABLE IF NOT EXISTS flows (
  seq INTEGER PRIMARY KEY, host TEXT NOT NULL, path TEXT NOT NULL, method TEXT NOT NULL,
  status INTEGER NOT NULL, summary BLOB NOT NULL, detail BLOB NOT NULL, name TEXT NOT NULL UNIQUE,
  body_bytes INTEGER NOT NULL
 );`)
	}
	if err == nil {
		err = cleanOrphans(db, bodyDir)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{db: db, dir: bodyDir, queue: make(chan writeEvent, flowSlots+chunkSlots), clear: make(chan clearRequest), chunks: make(chan struct{}, chunkSlots), active: make(chan struct{}, flowSlots), stop: make(chan struct{}), done: make(chan struct{}), notify: make(chan struct{})}
	s.metrics.Store(&Metrics{})
	s.diskLimit.Store(diskLimit)
	go s.run()
	return s, nil
}

func cleanOrphans(db *sql.DB, dir string) error {
	rows, err := db.Query("SELECT name FROM flows")
	if err != nil {
		return err
	}
	defer rows.Close()
	known := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		known[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if name, _, ok := strings.Cut(e.Name(), "."); ok && !known[name] && len(name) == 32 {
			if _, err := hex.DecodeString(name); err == nil {
				if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *Store) Begin(flow Flow) *capture {
	select {
	case s.active <- struct{}{}:
		start := time.Now()
		var id [16]byte
		rand.Read(id[:])
		flow.Created = start.UTC().Format(time.RFC3339Nano)
		return &capture{flow: flow, name: hex.EncodeToString(id[:]), generation: s.generation.Load(), start: start}
	default:
		s.dropped.Add(1)
		return nil
	}
}

func (s *Store) Add(c *capture, side int, p []byte) {
	if c == nil {
		return
	}
	state := &c.sides[side]
	state.size += int64(len(p))
	for len(p) > 0 && !state.cut {
		count := min(len(p), chunkSize, int(bodyLimit-state.queued))
		if count == 0 {
			state.cut = true
			return
		}
		select {
		case s.chunks <- struct{}{}:
			s.queue <- writeEvent{capture: c, side: side, data: append([]byte(nil), p[:count]...)}
			state.queued += int64(count)
			p = p[count:]
		default:
			state.cut = true
		}
	}
}

func (s *Store) Finish(c *capture) {
	if c == nil {
		return
	}
	c.flow.ReqSize = c.sides[0].size
	c.flow.ResSize = c.sides[1].size
	c.flow.Duration = time.Since(c.start).Milliseconds()
	// Each admitted flow reserves room for its completion message.
	s.queue <- writeEvent{capture: c}
}

func (s *Store) signal() {
	s.notifyMu.Lock()
	defer s.notifyMu.Unlock()
	close(s.notify)
	s.notify = make(chan struct{})
}

func (s *Store) wake() <-chan struct{} { s.notifyMu.Lock(); defer s.notifyMu.Unlock(); return s.notify }

func (s *Store) run() {
	defer close(s.done)
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case e := <-s.queue:
			s.write(e)
		case req := <-s.clear:
			req.done <- s.clearFlows()
		case <-ticker.C:
			s.checkpoint()
		case <-s.stop:
			for {
				select {
				case e := <-s.queue:
					s.write(e)
				default:
					return
				}
			}
		}
	}
}

func (s *Store) Close() error { close(s.stop); <-s.done; return s.db.Close() }

func (s *Store) bodyPath(name string, side int) string {
	return filepath.Join(s.dir, name+[]string{".request", ".response"}[side])
}

func (s *Store) discard(name string) {
	for side := range 2 {
		if err := os.Remove(s.bodyPath(name, side)); err != nil && !os.IsNotExist(err) {
			s.logError(err)
		}
	}
}

func (s *Store) logError(err error) { s.errors.Add(1); log.Printf("capture storage: %v", err) }

func (s *Store) write(e writeEvent) {
	c := e.capture
	stale := c.generation != s.generation.Load()
	if e.data == nil {
		defer func() { <-s.active }()
		var err error
		if stale {
			err = errors.New("capture cleared before completion")
		} else {
			err = s.commit(c)
		}
		if err != nil {
			if !stale {
				s.logError(err)
			}
			s.discard(c.name)
		} else {
			s.signal()
		}
		if c.result != nil {
			c.result <- captureResult{c.flow.ID, err}
		}
		return
	}
	defer func() { <-s.chunks }()
	if stale || c.failed[e.side] {
		return
	}
	f, err := os.OpenFile(s.bodyPath(c.name, e.side), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err == nil {
		n, writeErr := f.Write(e.data)
		c.written[e.side] += int64(n)
		err = errors.Join(writeErr, f.Close())
	}
	if err != nil {
		c.failed[e.side] = true
		s.logError(err)
	}
}

func (s *Store) commit(c *capture) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	f := &c.flow
	if err := tx.QueryRow("UPDATE state SET seq=seq+1 WHERE singleton=1 RETURNING seq").Scan(&f.Seq); err != nil {
		return err
	}
	f.ID = f.Seq
	f.Request = BodyRef{c.written[0], c.written[0] < f.ReqSize || c.failed[0]}
	f.Response = BodyRef{c.written[1], c.written[1] < f.ResSize || c.failed[1]}
	summary, err := json.Marshal(f.Summary)
	if err != nil {
		return err
	}
	detail, err := json.Marshal(f)
	if err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO flows VALUES (?,?,?,?,?,?,?,?,?)", f.Seq, f.Host, f.Path, f.Method, f.Status, summary, detail, c.name, c.written[0]+c.written[1]); err != nil {
		return err
	}
	var count int
	var size int64
	if err := tx.QueryRow("SELECT count(*), coalesce(sum(body_bytes),0) FROM flows").Scan(&count, &size); err != nil {
		return err
	}
	var removed []string
	for count > flowLimit || size > s.diskLimit.Load() {
		var name string
		var reclaimed int64
		if err := tx.QueryRow("DELETE FROM flows WHERE seq=(SELECT min(seq) FROM flows) RETURNING name,body_bytes").Scan(&name, &reclaimed); err != nil {
			return err
		}
		removed = append(removed, name)
		count--
		size -= reclaimed
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	for _, name := range removed {
		s.discard(name)
	}
	return nil
}

func (s *Store) Clear(ctx context.Context) error {
	req := clearRequest{done: make(chan error, 1)}
	select {
	case s.clear <- req:
	case <-ctx.Done():
		return ctx.Err()
	}
	return <-req.done
}

func (s *Store) clearFlows() error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	rows, err := tx.Query("DELETE FROM flows RETURNING name")
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE state SET seq=seq+1, cleared=seq+1 WHERE singleton=1"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.generation.Add(1)
	s.signal()
	for _, name := range names {
		s.discard(name)
	}
	return nil
}

func (s *Store) checkpoint() {
	m := &Metrics{CheckpointAt: time.Now().UTC().Format(time.RFC3339)}
	if err := s.db.QueryRow("PRAGMA wal_checkpoint(PASSIVE)").Scan(&m.CheckpointBusy, &m.WALPages, &m.CheckpointedPages); err != nil {
		m.CheckpointError = err.Error()
	}
	s.metrics.Store(m)
}

type filters struct {
	Host, Path, Method, Keyword, Kind string
	Status                            int
	Before                            int64
	Limit                             int
}
type page struct {
	Flows []Summary `json:"flows"`
	Next  int64     `json:"next_cursor,omitempty"`
	Seq   int64     `json:"commit_seq"`
}

const filterSQL = ` AND (?='' OR instr(lower(host),lower(?))>0)
 AND (?='' OR instr(lower(path),lower(?))>0)
 AND (?='' OR method=?) AND (?=0 OR status=?)
 AND (?='' OR instr(lower(host || path),lower(?))>0 OR CAST(status AS TEXT)=?)
 AND CASE ? WHEN 'errors' THEN status>=400
  WHEN 'matched' THEN json_array_length(summary,'$.matched_rules')>0
  WHEN 'sse' THEN json_extract(summary,'$.is_sse')=1
  WHEN 'api' THEN (json_extract(summary,'$.content_type') LIKE '%json%' OR json_extract(summary,'$.is_sse')=1 OR path LIKE '/api/%')
  ELSE 1 END`

func (f filters) args() []any {
	return []any{f.Host, f.Host, f.Path, f.Path, f.Method, f.Method, f.Status, f.Status, f.Keyword, f.Keyword, f.Keyword, f.Kind}
}

func (s *Store) list(ctx context.Context, f filters) (page, error) {
	p := page{Flows: []Summary{}}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	if err := tx.QueryRowContext(ctx, "SELECT seq FROM state WHERE singleton=1").Scan(&p.Seq); err != nil {
		return p, err
	}
	args := append([]any{f.Before, f.Before}, f.args()...)
	rows, err := tx.QueryContext(ctx, "SELECT summary FROM flows WHERE (?=0 OR seq<?)"+filterSQL+" ORDER BY seq DESC LIMIT ?", append(args, f.Limit+1)...)
	if err != nil {
		return p, err
	}
	p.Flows, err = readSummaries(rows)
	if err == nil && len(p.Flows) > f.Limit {
		p.Flows = p.Flows[:f.Limit]
		p.Next = p.Flows[f.Limit-1].Seq
	}
	return p, err
}

func readSummaries(rows *sql.Rows) ([]Summary, error) {
	defer rows.Close()
	result := []Summary{}
	for rows.Next() {
		var data []byte
		var row Summary
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(data, &row); err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *Store) updates(ctx context.Context, after int64, f filters) ([]Summary, int64, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, false, err
	}
	defer tx.Rollback()
	var high, cleared, oldest int64
	if err := tx.QueryRowContext(ctx, "SELECT seq,cleared,coalesce((SELECT min(seq) FROM flows),seq+1) FROM state WHERE singleton=1").Scan(&high, &cleared, &oldest); err != nil {
		return nil, 0, false, err
	}
	if after > high || after < cleared || after < oldest-1 || high-after > 1000 {
		return nil, high, true, nil
	}
	rows, err := tx.QueryContext(ctx, "SELECT summary FROM flows WHERE seq>?"+filterSQL+" ORDER BY seq", append([]any{after}, f.args()...)...)
	if err != nil {
		return nil, 0, false, err
	}
	result, err := readSummaries(rows)
	return result, high, false, err
}

func (s *Store) get(ctx context.Context, id int64) (Flow, string, error) {
	var f Flow
	var name string
	var data []byte
	err := s.db.QueryRowContext(ctx, "SELECT detail,name FROM flows WHERE seq=?", id).Scan(&data, &name)
	if err == nil {
		err = json.Unmarshal(data, &f)
	}
	return f, name, err
}
