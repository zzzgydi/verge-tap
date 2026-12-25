package tap

import (
	"encoding/base64"
	"encoding/binary"
	"io"
	"unicode/utf8"
)

const (
	wsPreviewLimit    = 1024
	wsCaptureMaxFrame = 16 << 20
	wsFrameLimit      = 4096
)

type WSFrame struct {
	Seq       int64  `json:"seq"`
	Direction string `json:"direction"`
	Opcode    string `json:"opcode"`
	Size      int64  `json:"size"`
	Offset    int64  `json:"offset_ms"`
	Preview   string `json:"payload_preview"`
	Encoding  string `json:"encoding"`
	Truncated bool   `json:"truncated"`
}

// Write the wire bytes first. Observation uses a copy and cannot mutate the
// bytes written by either direction of the tunnel.
type observedWriter struct {
	io.Writer
	input *streamInput
}

func (w observedWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.input.observe(p[:n])
	return n, err
}

func parseWS(input *streamInput, masked bool, records chan<- streamRecord) {
	direction := "recv"
	if masked {
		direction = "send"
	}
	var fragmented byte
	var count int
	for {
		frame, err := readWSFrame(input, masked, &fragmented)
		if err != nil {
			if err != io.EOF {
				input.owner.cut.Store(true)
			}
			return
		}
		if frame == nil {
			input.owner.cut.Store(true)
			return
		}
		count++
		frame.Direction = direction
		frame.Offset = input.pending.offset
		record := streamRecord{frame: frame}
		if count > wsFrameLimit {
			record.frame, record.truncated = nil, true
		}
		records <- record
	}
}

// A nil frame with no error denotes a wire feature this parser cannot capture.
func readWSFrame(r io.Reader, expectMask bool, fragmented *byte) (*WSFrame, error) {
	var header [8]byte
	if _, err := io.ReadFull(r, header[:2]); err != nil {
		return nil, err
	}
	first, second := header[0], header[1]
	fin, masked := first&0x80 != 0, second&0x80 != 0
	opcode := first & 15
	if first&0x70 != 0 || masked != expectMask {
		return nil, nil
	}
	var name string
	text := false
	switch opcode {
	case 0:
		if *fragmented == 0 {
			return nil, nil
		}
		name, text = "continuation", *fragmented == 1
		if fin {
			*fragmented = 0
		}
	case 1, 2:
		if *fragmented != 0 {
			return nil, nil
		}
		name, text = "binary", opcode == 1
		if text {
			name = "text"
		}
		if !fin {
			*fragmented = opcode
		}
	case 8:
		name = "close"
	case 9:
		name = "ping"
	case 10:
		name = "pong"
	default:
		return nil, nil
	}
	size := uint64(second & 127)
	if opcode >= 8 && (!fin || size > 125 || opcode == 8 && size == 1) {
		return nil, nil
	}
	switch size {
	case 126:
		if _, err := io.ReadFull(r, header[:2]); err != nil {
			return nil, io.ErrUnexpectedEOF
		}
		size = uint64(binary.BigEndian.Uint16(header[:2]))
		if size < 126 {
			return nil, nil
		}
	case 127:
		if _, err := io.ReadFull(r, header[:]); err != nil {
			return nil, io.ErrUnexpectedEOF
		}
		size = binary.BigEndian.Uint64(header[:])
		if size < 65536 {
			return nil, nil
		}
	}
	if size > wsCaptureMaxFrame {
		return nil, nil
	}
	var mask [4]byte
	if masked {
		if _, err := io.ReadFull(r, mask[:]); err != nil {
			return nil, io.ErrUnexpectedEOF
		}
	}
	var preview [wsPreviewLimit]byte
	payload := preview[:min(size, wsPreviewLimit)]
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, io.ErrUnexpectedEOF
	}
	if masked {
		for i := range payload {
			payload[i] ^= mask[i%len(mask)]
		}
	}
	if rest := int64(size) - int64(len(payload)); rest > 0 {
		if _, err := io.CopyN(io.Discard, r, rest); err != nil {
			return nil, io.ErrUnexpectedEOF
		}
	}
	frame := &WSFrame{Opcode: name, Size: int64(size), Truncated: size > wsPreviewLimit}
	if text && utf8.Valid(payload) {
		frame.Preview, frame.Encoding = string(payload), "utf8"
	} else {
		frame.Preview, frame.Encoding = base64.StdEncoding.EncodeToString(payload), "base64"
	}
	return frame, nil
}
