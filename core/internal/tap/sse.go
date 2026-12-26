package tap

import (
	"io"
	"strings"
	"unicode/utf8"
)

const (
	sseLineLimit  = 4096
	sseDataLimit  = 1024
	sseFieldLimit = 256
	sseEventLimit = 128
)

type sseParser struct {
	line                                  []byte
	over, cr, started, hasData, truncated bool
	event, id                             string
	idTruncated                           bool
	data                                  strings.Builder
	count                                 int64
	offset                                int64
	records                               chan<- streamRecord
}

func parseSSE(input *streamInput, coding string, records chan<- streamRecord) {
	reader, cleanup, err := decoded(input, coding)
	defer cleanup()
	parser := sseParser{records: records}
	buf := make([]byte, chunkSize)
	for err == nil {
		var n int
		n, err = reader.Read(buf)
		parser.offset = input.pending.offset
		parser.add(buf[:n])
	}
	if err != io.EOF {
		input.owner.cut.Store(true)
	}
}

func (p *sseParser) add(src []byte) {
	for _, b := range src {
		if b == '\n' && p.cr {
			p.cr = false
			continue
		}
		p.cr = b == '\r'
		if b == '\n' || b == '\r' {
			p.end()
			continue
		}
		if len(p.line) < sseLineLimit {
			p.line = append(p.line, b)
		} else {
			p.over = true
		}
	}
}

func (p *sseParser) end() {
	line := string(p.line)
	p.line = p.line[:0]
	over := p.over
	p.over = false
	if !p.started {
		line = strings.TrimPrefix(line, "\uFEFF")
		p.started = true
	}
	if line == "" {
		if p.hasData {
			p.count++
			var record streamRecord
			p.truncated = p.truncated || p.idTruncated
			if p.count <= sseEventLimit {
				event := p.event
				if event == "" {
					event = "message"
				}
				data, cut := ssePrefix(p.data.String(), sseDataLimit)
				p.truncated = p.truncated || cut
				record.event = &SSEEvent{Offset: p.offset, Event: event, ID: p.id, Data: data, Truncated: p.truncated}
			}
			record.truncated = p.truncated || p.count > sseEventLimit
			p.records <- record
		}
		p.hasData, p.truncated = false, false
		p.event = ""
		p.data.Reset()
		return
	}
	if strings.HasPrefix(line, ":") {
		offset := p.offset
		p.records <- streamRecord{comment: &offset}
		return
	}
	key, value, _ := strings.Cut(line, ":")
	value = strings.TrimPrefix(value, " ")
	switch key {
	case "event":
		clean, cut := ssePrefix(value, sseFieldLimit)
		p.event = clean
		p.truncated = p.truncated || cut || over
	case "id":
		if !strings.ContainsRune(value, 0) {
			p.id, p.idTruncated = ssePrefix(value, sseFieldLimit)
			p.idTruncated = p.idTruncated || over
		}
	case "data":
		if p.hasData && p.data.Len() < sseDataLimit {
			p.data.WriteByte('\n')
		} else if p.hasData {
			p.truncated = true
		}
		p.hasData = true
		keep := min(len(value), sseDataLimit-p.data.Len())
		p.data.WriteString(value[:keep])
		p.truncated = p.truncated || over || keep < len(value)
	}
}

func ssePrefix(value string, limit int) (string, bool) {
	value = strings.ToValidUTF8(value, "�")
	if len(value) <= limit {
		return value, false
	}
	for !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit], true
}
