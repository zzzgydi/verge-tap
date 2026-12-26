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

var finalCommitBackoffs = []time.Duration{50 * time.Millisecond, 150 * time.Millisecond, 300 * time.Millisecond}

type Summary struct {
	Timing         *FlowTiming     `json:"timing,omitempty"`
	StreamProgress *StreamProgress `json:"stream_progress,omitempty"`
	WSTruncated    bool            `json:"ws_truncated"`
	SSETruncated   bool            `json:"sse_truncated"`
	HeadersMS      *int64          `json:"headers_ms,omitempty"`
	Active         bool            `json:"capture_active"`
	ID             int64           `json:"id"`
	Seq            int64           `json:"commit_seq"`
	Method         string          `json:"method"`
	Scheme         string          `json:"scheme"`
	Host           string          `json:"host"`
	Path           string          `json:"path"`
	Status         int             `json:"status"`
	Protocol       string          `json:"protocol"`
	ContentType    string          `json:"content_type"`
	ReqSize        int64           `json:"req_size"`
	ResSize        int64           `json:"res_size"`
	Duration       int64           `json:"duration_ms"`
	IsWebSocket    bool            `json:"is_websocket"`
	WSFrameCount   int64           `json:"ws_frame_count"`
	IsSSE          bool            `json:"is_sse"`
	SSECount       int64           `json:"sse_event_count"`
	MatchedRules   []RuleHit       `json:"matched_rules,omitempty"`
	Created        string          `json:"created_at"`
}

type SSEEvent struct {
	Truncated bool   `json:"truncated"`
	Offset    int64  `json:"offset_ms"`
	Event     string `json:"event"`
	ID        string `json:"id,omitempty"`
	Data      string `json:"data"`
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
	Error            string      `json:"error,omitempty"`
	Events           []SSEEvent  `json:"sse_events"`
	Request          BodyRef     `json:"request_body"`
	Response         BodyRef     `json:"response_body"`
}

type capture struct {
	timing       atomic.Pointer[FlowTiming]
	lastActivity atomic.Int64
	result       chan captureResult
	flow         Flow
	name         string
	generation   int64
	start        time.Time
	sides        [2]captureSide
	reqStreaming atomic.Bool
	written      [2]int64 // Written and read by the store goroutine.
	failed       [2]bool
	live         *liveCapture
	persisted    Flow // Written and read by the store goroutine.
	streamBytes  int64
	evicted      bool
	streamFailed bool
}

type captureResult struct {
	id  int64
	err error
}

type captureSide struct {
	size   atomic.Int64
	queued int64
	cut    atomic.Bool
}
type writeEvent struct {
	capture *capture
	start   *Flow
	delta   *streamDelta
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
	waiters     chan struct{}
	db          *sql.DB
	dir         string
	queue       chan writeEvent
	clear       chan clearRequest
	chunks      chan struct{}
	liveSlots   chan struct{}
	streamSlots chan struct{}
	liveWorkers sync.WaitGroup
	liveRows    map[string]*capture
	active      chan struct{}
	stop        chan struct{}
	done        chan struct{}
	diskLimit   atomic.Int64
	generation  atomic.Int64
	dropped     atomic.Int64
	errors      atomic.Int64
	metrics     atomic.Pointer[Metrics]
	notifyMu    sync.Mutex
	notify      chan struct{}
}

func sqliteDSN(path, rawQuery string) string {
	slashed := filepath.ToSlash(path)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed, RawQuery: rawQuery}).String()
}

func OpenStore(dir string) (*Store, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	bodyDir := filepath.Join(absDir, "bodies")
	if err := os.MkdirAll(bodyDir, 0700); err != nil {
		return nil, err
	}
	dsn := sqliteDSN(filepath.Join(absDir, "flows.sqlite"), "_pragma=busy_timeout(3000)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)")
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
 );
 CREATE TABLE IF NOT EXISTS flow_updates (
  seq INTEGER PRIMARY KEY, flow_id INTEGER NOT NULL REFERENCES flows(seq) ON DELETE CASCADE,
  kind TEXT NOT NULL, payload BLOB NOT NULL
 );
 CREATE INDEX IF NOT EXISTS updates_flow_id ON flow_updates(flow_id);
 CREATE TABLE IF NOT EXISTS ws_frames (
  flow_id INTEGER NOT NULL REFERENCES flows(seq) ON DELETE CASCADE, seq INTEGER NOT NULL,
  frame BLOB NOT NULL, PRIMARY KEY(flow_id, seq)
 );
 BEGIN;
 UPDATE state SET seq=seq+1, cleared=seq+1 WHERE EXISTS(
 SELECT 1 FROM flows WHERE json_extract(detail,'$.capture_active')=1 OR json_extract(summary,'$.capture_active')=1);
 UPDATE flows SET summary=json_set(CAST(summary AS TEXT),'$.capture_active',json('false')), detail=json_set(CAST(detail AS TEXT),'$.capture_active',json('false'))
 WHERE json_extract(detail,'$.capture_active')=1 OR json_extract(summary,'$.capture_active')=1;
 COMMIT;
 UPDATE flows SET detail=json_set(CAST(detail AS TEXT),'$.is_websocket',json('true')),
  summary=json_set(CAST(summary AS TEXT),'$.is_websocket',json('true'))
 WHERE json_extract(summary,'$.is_websocket') IS NULL AND json_extract(summary,'$.protocol') LIKE '% / WebSocket';
 INSERT OR IGNORE INTO flow_updates
 SELECT seq, seq, 'flow', summary FROM flows WHERE seq > (SELECT seq-1000 FROM state);`)
	}
	if err == nil {
		err = cleanOrphans(db, bodyDir)
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	s := &Store{waiters: make(chan struct{}, 8), db: db, dir: bodyDir, queue: make(chan writeEvent, 2*flowSlots+chunkSlots+liveQueueSlots), liveSlots: make(chan struct{}, liveQueueSlots), streamSlots: make(chan struct{}, streamChunkSlots), clear: make(chan clearRequest), chunks: make(chan struct{}, chunkSlots), active: make(chan struct{}, flowSlots), stop: make(chan struct{}), done: make(chan struct{}), notify: make(chan struct{}), liveRows: make(map[string]*capture)}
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
	if side == 1 && len(p) > 0 {
		c.lastActivity.Store(time.Since(c.start).Milliseconds() + 1)
	}
	state := &c.sides[side]
	state.size.Add(int64(len(p)))
	for len(p) > 0 && !state.cut.Load() {
		count := min(len(p), chunkSize, int(bodyLimit-state.queued))
		if count == 0 {
			state.cut.Store(true)
			return
		}
		select {
		case s.chunks <- struct{}{}:
			s.queue <- writeEvent{capture: c, side: side, data: append([]byte(nil), p[:count]...)}
			state.queued += int64(count)
			p = p[count:]
		default:
			state.cut.Store(true)
		}
	}
}

func (s *Store) Finish(c *capture) {
	if c == nil {
		return
	}
	c.flow.ReqSize = c.sides[0].size.Load()
	c.flow.ResSize = c.sides[1].size.Load()
	c.flow.Timing = c.timing.Load()
	c.flow.Duration = time.Since(c.start).Milliseconds()
	// Each admitted flow reserves room for a start and a completion message.
	if c.live != nil {
		c.live.finish()
		return
	}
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

func (s *Store) Close() error {
	s.liveWorkers.Wait()
	close(s.stop)
	<-s.done
	return s.db.Close()
}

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

func isSQLiteBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "SQLITE_LOCKED") || strings.Contains(msg, "database is locked") || strings.Contains(msg, "database table is locked")
}

func (s *Store) commitFinal(c *capture) error {
	err := s.commit(c, nil, nil)
	for _, wait := range finalCommitBackoffs {
		if !isSQLiteBusy(err) {
			break
		}
		time.Sleep(wait)
		err = s.commit(c, nil, nil)
	}
	return err
}

func (s *Store) cleanupFailedLive(c *capture) {
	delete(s.liveRows, c.name)
	if c.persisted.ID == 0 {
		return
	}
	// The insert into flow_updates itself may have failed. Invalidate cursors
	// atomically with recovery, so clients re-read the authoritative snapshot.
	const finalize = `UPDATE flows SET summary=json_set(CAST(summary AS TEXT),'$.capture_active',json('false')), detail=json_set(CAST(detail AS TEXT),'$.capture_active',json('false'),'$.error',CASE WHEN coalesce(json_extract(detail,'$.error'),'')='' THEN 'capture finalization failed' ELSE json_extract(detail,'$.error') END) WHERE seq=?`
	recoverRow := func(stmt string) error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(stmt, c.persisted.ID); err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE state SET seq=seq+1,cleared=seq+1 WHERE singleton=1"); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err := recoverRow(finalize); err != nil {
		s.logError(err)
		if err := recoverRow("DELETE FROM flows WHERE seq=?"); err != nil {
			s.logError(err)
			return
		}
		s.discard(c.name)
	}
	s.signal()
}

func (s *Store) write(e writeEvent) {
	c := e.capture
	stale := c.generation != s.generation.Load()
	if e.start != nil || e.delta != nil {
		if e.delta != nil {
			defer func() { <-s.liveSlots }()
		}
		if !stale && !c.evicted && (e.start != nil || c.persisted.ID != 0) {
			if err := s.commit(c, e.start, e.delta); err != nil {
				c.streamFailed = true
				s.logError(err)
			} else {
				s.signal()
			}
		}
		return
	}
	if e.data == nil {
		defer func() { <-s.active }()
		var err error
		if stale {
			err = errors.New("capture cleared before completion")
		} else if c.evicted {
			err = sql.ErrNoRows
		} else {
			err = s.commitFinal(c)
		}
		if err != nil {
			if !stale && !errors.Is(err, sql.ErrNoRows) {
				s.logError(err)
				s.cleanupFailedLive(c)
			}
			if c.persisted.ID == 0 || stale || errors.Is(err, sql.ErrNoRows) {
				s.discard(c.name)
			}
		} else {
			s.signal()
		}
		if c.result != nil {
			c.result <- captureResult{c.persisted.ID, err}
		}
		return
	}
	defer func() { <-s.chunks }()
	if stale || c.evicted || c.failed[e.side] {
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

func (s *Store) commit(c *capture, start *Flow, delta *streamDelta) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	f := c.persisted
	streamBytes := c.streamBytes
	kind := "flow"
	switch {
	case start != nil:
		f = *start
	case delta != nil:
		kind = delta.kind
		f.Timing, f.StreamProgress = delta.Timing, delta.StreamProgress
		if delta.kind == "sse" {
			f.Events = append(f.Events, delta.Events...)
			delta.Count = delta.Total - f.SSECount
			f.SSECount = delta.Total
			f.SSETruncated = f.SSETruncated || delta.Truncated
		} else if delta.kind == "ws" {
			delta.Count = delta.Total - f.WSFrameCount
			f.WSFrameCount = delta.Total
			f.WSTruncated = f.WSTruncated || delta.Truncated
			for _, frame := range delta.frames {
				encoded, err := json.Marshal(frame)
				if err != nil {
					return err
				}
				if _, err := tx.Exec("INSERT INTO ws_frames VALUES (?,?,?)", f.ID, frame.Seq, encoded); err != nil {
					return err
				}
				streamBytes += int64(len(encoded))
			}
		}
	case f.ID != 0:
		final := c.flow
		final.ID = f.ID

		final.Events, final.SSECount, final.SSETruncated = f.Events, f.SSECount, f.SSETruncated
		final.WSFrameCount, final.WSTruncated = f.WSFrameCount, f.WSTruncated
		f = final
	default:
		f = c.flow
	}
	if c.streamFailed {
		f.SSETruncated = f.SSETruncated || f.IsSSE
		f.WSTruncated = f.WSTruncated || f.IsWebSocket
	}
	if err := tx.QueryRow("UPDATE state SET seq=seq+1 WHERE singleton=1 RETURNING seq").Scan(&f.Seq); err != nil {
		return err
	}
	fresh := f.ID == 0
	if fresh {
		f.ID = f.Seq
	}
	reqStreaming := c.reqStreaming.Load()
	if f.Active {
		f.ReqSize = max(c.written[0], c.sides[0].size.Load())
		f.ResSize = max(c.written[1], c.sides[1].size.Load())
	}
	f.Request = BodyRef{c.written[0], c.written[0] < f.ReqSize || c.sides[0].cut.Load() || c.failed[0] || (f.Active && reqStreaming)}
	f.Response = BodyRef{c.written[1], c.written[1] < f.ResSize || c.sides[1].cut.Load() || c.failed[1]}
	summary, err := json.Marshal(f.Summary)
	if err != nil {
		return err
	}
	detail, err := json.Marshal(f)
	if err != nil {
		return err
	}
	size := c.written[0] + c.written[1] + streamBytes + int64(len(summary)+len(detail))
	if fresh {
		_, err = tx.Exec("INSERT INTO flows VALUES (?,?,?,?,?,?,?,?,?)", f.ID, f.Host, f.Path, f.Method, f.Status, summary, detail, c.name, size)
	} else {
		var result sql.Result
		result, err = tx.Exec("UPDATE flows SET summary=?,detail=?,body_bytes=? WHERE seq=?", summary, detail, size, f.ID)
		if err == nil {
			var affected int64
			affected, err = result.RowsAffected()
			if err == nil && affected == 0 {
				return sql.ErrNoRows
			}
		}
	}
	if err != nil {
		return err
	}
	payload := summary
	if delta != nil && kind != "flow" {
		delta.ResSize = f.ResSize
		delta.FlowID, delta.Seq = f.ID, f.Seq
		delta.Total = f.SSECount
		delta.Truncated = f.SSETruncated
		if kind == "ws" {
			delta.Total, delta.Truncated = f.WSFrameCount, f.WSTruncated
		}
		payload, err = json.Marshal(delta)
		if err != nil {
			return err
		}
	}
	if _, err := tx.Exec("INSERT INTO flow_updates VALUES (?,?,?,?)", f.Seq, f.ID, kind, payload); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM flow_updates WHERE seq<=?", f.Seq-1000); err != nil {
		return err
	}
	var count int
	if err := tx.QueryRow("SELECT count(*), coalesce(sum(body_bytes),0) FROM flows").Scan(&count, &size); err != nil {
		return err
	}
	var removed []string
	for count > flowLimit || size > s.diskLimit.Load() {
		var name string
		var reclaimed int64
		if _, err := tx.Exec("UPDATE state SET cleared=max(cleared, coalesce((SELECT max(seq) FROM flow_updates WHERE flow_id=(SELECT min(seq) FROM flows)),0)) WHERE singleton=1"); err != nil {
			return err
		}
		if err := tx.QueryRow("DELETE FROM flows WHERE seq=(SELECT min(seq) FROM flows) RETURNING name,body_bytes").Scan(&name, &reclaimed); err != nil {
			return err
		}
		removed = append(removed, name)
		count--
		size -= reclaimed
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	c.persisted, c.streamBytes = f, streamBytes
	if f.Active {
		s.liveRows[c.name] = c
	} else {
		delete(s.liveRows, c.name)
	}
	for _, name := range removed {
		if live := s.liveRows[name]; live != nil {
			live.evicted = true
			delete(s.liveRows, name)
		}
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
	clear(s.liveRows)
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
	FlowID                            int64
	Metadata                          bool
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

const filterSQL = ` AND (?=0 OR f.seq=?) AND (?='' OR instr(lower(host),lower(?))>0)
 AND (?='' OR instr(lower(path),lower(?))>0)
 AND (?='' OR method=?) AND (?=0 OR status=?)
 AND (?='' OR instr(lower(host || path),lower(?))>0 OR CAST(status AS TEXT)=?)
 AND CASE ? WHEN 'errors' THEN status>=400
  WHEN 'matched' THEN json_array_length(summary,'$.matched_rules')>0
  WHEN 'sse' THEN json_extract(summary,'$.is_sse')=1
  WHEN 'api' THEN (json_extract(summary,'$.content_type') LIKE '%json%' OR json_extract(summary,'$.is_sse')=1 OR path LIKE '/api/%')
  ELSE 1 END`

func (f filters) args() []any {
	return []any{f.FlowID, f.FlowID, f.Host, f.Host, f.Path, f.Path, f.Method, f.Method, f.Status, f.Status, f.Keyword, f.Keyword, f.Keyword, f.Kind}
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
	rows, err := tx.QueryContext(ctx, "SELECT summary FROM flows f WHERE (?=0 OR seq<?)"+filterSQL+" ORDER BY seq DESC LIMIT ?", append(args, f.Limit+1)...)
	if err != nil {
		return p, err
	}
	p.Flows, err = readSummaries(rows)
	if err == nil && len(p.Flows) > f.Limit {
		p.Flows = p.Flows[:f.Limit]
		p.Next = p.Flows[f.Limit-1].ID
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

const updatePageSize = 64

type flowUpdate struct {
	seq     int64
	kind    string
	payload json.RawMessage
}

func (s *Store) updates(ctx context.Context, after int64, f filters) ([]flowUpdate, int64, bool, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, false, err
	}
	defer tx.Rollback()
	var high, cleared int64
	if err := tx.QueryRowContext(ctx, "SELECT seq,cleared FROM state WHERE singleton=1").Scan(&high, &cleared); err != nil {
		return nil, 0, false, err
	}
	if after > high || after < cleared || high-after > 1000 {
		return nil, high, true, nil
	}
	// Metadata subscribers only need the last snapshot of each updated flow.
	query := "SELECT u.seq,u.kind,u.payload FROM flow_updates u JOIN flows f ON f.seq=u.flow_id WHERE u.seq>?"
	if f.Metadata {
		query = "SELECT u.seq,'flow',f.summary FROM flow_updates u JOIN flows f ON f.seq=u.flow_id WHERE u.seq>? AND u.seq=json_extract(f.summary,'$.commit_seq')"
	}
	rows, err := tx.QueryContext(ctx, query+filterSQL+" ORDER BY u.seq LIMIT ?", append(append([]any{after}, f.args()...), updatePageSize)...)
	if err != nil {
		return nil, 0, false, err
	}
	defer rows.Close()
	var result []flowUpdate
	for rows.Next() {
		var update flowUpdate
		var payload []byte
		if err := rows.Scan(&update.seq, &update.kind, &payload); err != nil {
			return nil, 0, false, err
		}
		update.payload = payload
		result = append(result, update)
	}
	return result, high, false, rows.Err()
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
