package tap

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
)

const maxPreview = 128 << 10
const maxDecoded = 16 << 20

type preview struct {
	Data        string `json:"data"`
	Encoding    string `json:"encoding"`
	Offset      int64  `json:"offset"`
	Next        int64  `json:"next_offset"`
	More        bool   `json:"has_more"`
	Truncated   bool   `json:"truncated"`
	DecodeError string `json:"decode_error,omitempty"`
}

func decoded(reader io.Reader, encodings string) (io.Reader, func(), error) {
	var closes []func()
	cleanup := func() {
		for i := len(closes) - 1; i >= 0; i-- {
			closes[i]()
		}
	}
	names := strings.Split(encodings, ",")
	if len(names) > 4 {
		return nil, cleanup, fmt.Errorf("too many content encodings")
	}
	for i := len(names) - 1; i >= 0; i-- {
		var next io.ReadCloser
		var err error
		switch strings.ToLower(strings.TrimSpace(names[i])) {
		case "", "identity":
			continue
		case "gzip", "x-gzip":
			next, err = gzip.NewReader(reader)
		case "deflate":
			buffered := bufio.NewReader(reader)
			h, _ := buffered.Peek(2)
			if len(h) == 2 && h[0]&15 == 8 && (int(h[0])*256+int(h[1]))%31 == 0 {
				next, err = zlib.NewReader(buffered)
			} else {
				next = flate.NewReader(buffered)
			}
		case "br":
			reader = brotli.NewReader(reader)
			continue
		case "zstd":
			var decoder *zstd.Decoder
			decoder, err = zstd.NewReader(reader, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(32<<20))
			if err == nil {
				reader = decoder
				closes = append(closes, decoder.Close)
				continue
			}
		default:
			err = fmt.Errorf("unsupported content encoding %q", names[i])
		}
		if err != nil {
			return nil, cleanup, err
		}
		reader = next
		closes = append(closes, func() { next.Close() })
	}
	return reader, cleanup, nil
}

func (s *Store) body(ctx context.Context, f Flow, name string, side int, offset int64, limit int, decode bool) (preview, error) {
	result := preview{Encoding: "utf-8", Offset: offset, Next: offset}
	ref, headers := f.Request, f.RequestHeaders
	if side == 1 {
		ref, headers = f.Response, f.ResponseHeaders
	}
	result.Truncated = ref.Truncated
	if ref.Size == 0 {
		return result, nil
	}
	file, err := os.Open(s.bodyPath(name, side))
	if err != nil {
		return result, err
	}
	defer file.Close()
	var reader io.Reader = file
	encoding := strings.Join(headers.Values("Content-Encoding"), ",")
	compressed := decode && encoding != "" && !strings.EqualFold(encoding, "identity")
	if compressed {
		data, closeDecoder, err := decoded(file, encoding)
		defer closeDecoder()
		if err != nil {
			return result, err
		}
		reader = io.LimitReader(data, maxDecoded+1)
		if offset > 0 {
			if _, err := io.CopyN(io.Discard, reader, offset); err != nil && !errors.Is(err, io.EOF) {
				return result, err
			}
		}
	} else if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	payload, err := io.ReadAll(io.LimitReader(reader, int64(limit+1)))
	if err != nil {
		if !compressed || !ref.Truncated {
			return result, err
		}
		result.DecodeError = err.Error()
	}
	consumed := min(len(payload), limit)
	if compressed {
		consumed = min(consumed, int(maxDecoded-offset))
	}
	result.More = len(payload) > consumed
	if result.More && consumed > 3 {
		// Keep complete UTF-8 code points at ordinary text page boundaries.
		end := consumed
		for end > consumed-3 && !utf8.RuneStart(payload[end]) {
			end--
		}
		if end < consumed && utf8.Valid(payload[:end]) {
			consumed = end
		}
	}
	chunk := payload[:consumed]
	result.Next = offset + int64(consumed)
	if compressed && result.Next >= maxDecoded {
		result.Truncated = result.Truncated || result.More
		result.More = false
	}
	media := headers.Get("Content-Type")
	if utf8.Valid(chunk) && !strings.ContainsRune(string(chunk), 0) && (media == "" || !strings.HasPrefix(media, "image/")) {
		result.Data = string(chunk)
	} else {
		result.Data = base64.StdEncoding.EncodeToString(chunk)
		result.Encoding = "base64"
	}
	return result, nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func exportCurl(f Flow, body []byte) string {
	cmd := "curl --request " + shellQuote(f.Method)
	if f.Request.Size > 0 {
		// Feeding base64 through stdin preserves binary data and trailing newlines.
		cmd = "printf '%s' " + shellQuote(base64.StdEncoding.EncodeToString(body)) + " | base64 -d | " + cmd + " --data-binary @-"
	}
	headers := f.RequestHeaders.Clone()
	cleanHeaders(headers)
	headers.Del("Content-Length")
	if f.Request.Size > 0 && headers.Get("Content-Type") == "" {
		headers.Set("Content-Type", "")
	}
	var lines strings.Builder
	_ = headers.Write(&lines)
	for _, line := range strings.Split(strings.TrimRight(lines.String(), "\r\n"), "\r\n") {
		if line != "" {
			cmd += " --header " + shellQuote(line)
		}
	}
	if f.IsSSE {
		cmd += " --no-buffer"
	}
	return cmd + " -- " + shellQuote(f.Scheme+"://"+f.Host+f.Path)
}

func renderBodyError(w http.ResponseWriter, err error) {
	if os.IsNotExist(err) {
		http.Error(w, "body no longer available", http.StatusNotFound)
		return
	}
	http.Error(w, err.Error(), http.StatusUnprocessableEntity)
}
