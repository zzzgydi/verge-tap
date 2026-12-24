package tap

import (
	"strings"
	"time"
)

const lineLimit = 4096

type sseParser struct {
	flow                       *Flow
	start                      time.Time
	line                       []byte
	over, cr, started, hasData bool
	event, id                  string
	data                       strings.Builder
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
		if len(p.line) < lineLimit {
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
			p.flow.SSECount++
			if len(p.flow.Events) < 128 {
				event := p.event
				if event == "" {
					event = "message"
				}
				p.flow.Events = append(p.flow.Events, SSEEvent{time.Since(p.start).Milliseconds(), event, p.id, strings.TrimSuffix(p.data.String(), "\n")})
			}
		}
		p.hasData = false
		p.event = ""
		p.data.Reset()
		return
	}
	key, value, _ := strings.Cut(line, ":")
	value = strings.TrimPrefix(value, " ")
	switch key {
	case "event":
		if !over {
			p.event = value
		}
	case "id":
		if !over && !strings.ContainsRune(value, 0) {
			p.id = value
		}
	case "data":
		p.hasData = true
		if remaining := 1024 - p.data.Len(); remaining > 0 {
			p.data.WriteString(value[:min(len(value), remaining-1)])
			p.data.WriteByte('\n')
		}
	}
}
