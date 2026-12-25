package tap

import (
	"io"
	"sync"
	"sync/atomic"
	"time"
)

const (
	liveQueueSlots      = 64
	streamChunkSlots    = 128
	streamBatchInterval = 100 * time.Millisecond
	sseBatchSize        = 16
	wsBatchSize         = 64
)

type streamDelta struct {
	kind         string
	frames       []WSFrame
	FlowID       int64      `json:"flow_id"`
	Seq          int64      `json:"commit_seq"`
	Count        int64      `json:"count"`
	Total        int64      `json:"total"`
	Truncated    bool       `json:"truncated"`
	Events       []SSEEvent `json:"events,omitempty"`
	LastFrameSeq int64      `json:"last_frame_seq,omitempty"`
}

type streamRecord struct {
	event     *SSEEvent
	frame     *WSFrame
	truncated bool
}

type streamChunk struct {
	data   []byte
	offset int64
}

// The producer submits only bytes that were forwarded. After a gap, stop
// observing the stream because the parser can no longer trust its position.
type streamInput struct {
	owner   *liveCapture
	slots   chan struct{}
	queue   chan streamChunk
	pending streamChunk // Reader goroutine only.
}

func (in *streamInput) observe(p []byte) {
	if len(p) == 0 || in.owner.cut.Load() {
		return
	}
	select {
	case in.slots <- struct{}{}:
	default:
		in.owner.cut.Store(true)
		return
	}
	select {
	case in.queue <- streamChunk{append([]byte(nil), p...), time.Since(in.owner.capture.start).Milliseconds()}:
	default:
		<-in.slots
		in.owner.cut.Store(true)
	}
}

func (in *streamInput) Read(p []byte) (int, error) {
	if len(in.pending.data) == 0 {
		chunk, ok := <-in.queue
		if !ok {
			return 0, io.EOF
		}
		<-in.slots
		in.pending = chunk
	}
	n := copy(p, in.pending.data)
	in.pending.data = in.pending.data[n:]
	return n, nil
}

func (in *streamInput) drain() {
	for range in.queue {
		<-in.slots
	}
}

type liveCapture struct {
	capture *capture
	cut     atomic.Bool
	input   [2]*streamInput
}

func (s *Store) startLive(c *capture, coding string) *liveCapture {
	live := &liveCapture{capture: c}
	c.live = live
	initial := c.flow
	initial.Active = true
	s.queue <- writeEvent{capture: c, start: &initial}
	kind := "sse"
	directions := 1
	if initial.IsWebSocket {
		kind, directions = "ws", 2
	}
	records := make(chan streamRecord)
	for side := range directions {
		live.input[side] = &streamInput{owner: live, slots: s.streamSlots, queue: make(chan streamChunk, 32)}
	}
	s.liveWorkers.Go(func() {
		var parsers sync.WaitGroup
		for side := range directions {
			input := live.input[side]
			parsers.Go(func() {
				defer input.drain()
				if kind == "ws" {
					parseWS(input, side == 0, records)
				} else {
					parseSSE(input, coding, records)
				}
			})
		}
		go func() { parsers.Wait(); close(records) }()
		s.commitLive(live, kind, records)
	})
	return live
}

func (live *liveCapture) finish() {
	for _, input := range live.input {
		if input != nil {
			close(input.queue)
		}
	}
}

func (s *Store) commitLive(live *liveCapture, kind string, records <-chan streamRecord) {
	ticker := time.NewTicker(streamBatchInterval)
	defer ticker.Stop()
	c := live.capture
	batch := streamDelta{kind: kind}
	var seq, total int64
	batchSize := sseBatchSize
	if kind == "ws" {
		batchSize = wsBatchSize
	}
	cutReported := false
	flush := func() {
		if !cutReported && live.cut.Load() {
			batch.Truncated = true
			cutReported = true
		}
		if batch.Count != 0 || batch.Truncated {
			// Only the capture worker waits for SQLite. The forwarding goroutines
			// drop capture when their bounded input queues fill.
			s.liveSlots <- struct{}{}
			delta := batch
			delta.Total = total
			s.queue <- writeEvent{capture: c, delta: &delta}
			batch = streamDelta{kind: kind}
		}
	}
	for {
		select {
		case <-ticker.C:
			flush()
		case record, ok := <-records:
			if !ok {
				flush()
				s.queue <- writeEvent{capture: c}
				return
			}
			batch.Count++
			total++
			batch.Truncated = batch.Truncated || record.truncated
			if record.event != nil {
				batch.Events = append(batch.Events, *record.event)
			}
			if record.frame != nil {
				seq++
				record.frame.Seq = seq
				batch.LastFrameSeq = seq
				batch.frames = append(batch.frames, *record.frame)
			}
			if batch.Count >= int64(batchSize) {
				flush()
			}
		}
	}
}
