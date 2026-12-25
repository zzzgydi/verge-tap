package tap

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestInvalidWebSocketFramesStopParsing(t *testing.T) {
	tests := map[string][]byte{
		"reserved bit":            {0xc1, 0},
		"unknown opcode":          {0x83, 0},
		"unexpected continuation": {0x80, 0},
		"fragmented ping":         {0x09, 0},
		"invalid close length":    {0x88, 1, 'x'},
		"wrong mask":              wireFrame(0x81, true, []byte("hello")),
		"noncanonical length":     {0x82, 126, 0, 1, 'x'},
		"oversized length":        binary.BigEndian.AppendUint64([]byte{0x82, 127}, wsCaptureMaxFrame+1),
	}
	for name, wire := range tests {
		t.Run(name, func(t *testing.T) {
			var fragmented byte
			frame, err := readWSFrame(bytes.NewReader(wire), false, &fragmented)
			if frame != nil || err != nil {
				t.Fatalf("expected unsupported frame, got %v %v", frame, err)
			}
		})
	}
}
