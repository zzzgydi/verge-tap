package tap

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	inspectRedactedMarker = "[REDACTED]"
)

var (
	sensitiveQueryKeys = map[string]bool{
		"token":                true,
		"access_token":         true,
		"refresh_token":        true,
		"api_key":              true,
		"apikey":               true,
		"key":                  true,
		"secret":               true,
		"auth":                 true,
		"authorization":        true,
		"sig":                  true,
		"signature":            true,
		"x-amz-signature":      true,
		"x-amz-credential":     true,
		"x-amz-security-token": true,
		"x-goog-signature":     true,
		"cookie":               true,
		"session":              true,
		"sessionid":            true,
		"sid":                  true,
		"password":             true,
		"passwd":               true,
		"pwd":                  true,
		"jwt":                  true,
		"bearer":               true,
		"code":                 true,
		"ticket":               true,
		"credential":           true,
		"private_key":          true,
		"client_secret":        true,
	}

	sensitiveQuerySubstrings = []string{
		"token", "secret", "sig", "auth", "key", "cookie", "session", "passwd", "password", "credential", "jwt", "bearer",
	}

	sensitiveHeaderSubstrings = []string{
		"cookie", "authorization", "token", "secret", "api-key", "apikey",
		"session", "csrf", "xsrf", "passwd", "password", "x-signature",
		"signature", "x-auth", "credential", "private-key", "jwt", "bearer",
	}

	urlBearingHeaders = map[string]bool{
		"referer":          true,
		"referrer":         true,
		"location":         true,
		"origin":           true,
		"x-original-url":   true,
		"x-rewrite-url":    true,
		"content-location": true,
		"link":             true,
	}

	sensitiveJSONKeySubstrings = []string{
		"token", "secret", "password", "passwd", "pwd", "api_key", "apikey", "api-key",
		"cookie", "session", "authorization", "private_key", "private-key", "credential",
		"signature", "jwt", "bearer",
	}

	safeNumericTokenCountKeys = map[string]bool{
		"max_tokens":            true,
		"max_completion_tokens": true,
		"max_output_tokens":     true,
		"prompt_tokens":         true,
		"completion_tokens":     true,
		"total_tokens":          true,
		"input_tokens":          true,
		"output_tokens":         true,
		"cached_tokens":         true,
		"reasoning_tokens":      true,
		"token_count":           true,
		"tokens":                true,
	}

	privateKeyBlockRe  = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?(?:-----END [A-Z0-9 ]*PRIVATE KEY-----|$)`)
	knownSecretTokenRe = regexp.MustCompile(
		`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b` +
			`|\bsk-[A-Za-z0-9_-]{20,}\b` +
			`|\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b` +
			`|\bgithub_pat_[A-Za-z0-9_]{20,}\b` +
			`|\bxox[baprs]-[A-Za-z0-9-]{10,}\b` +
			`|\bAKIA[0-9A-Z]{16}\b`,
	)
	inlineURLRe = regexp.MustCompile(`(?i)\b(?:https?|wss?)://[^\s"'<>\]\)]+`)
)

func isSensitiveQueryKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if sensitiveQueryKeys[lower] {
		return true
	}
	for _, needle := range sensitiveQuerySubstrings {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func isSensitiveHeaderName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, needle := range sensitiveHeaderSubstrings {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func isURLBearingHeader(name string) bool {
	return urlBearingHeaders[strings.ToLower(strings.TrimSpace(name))]
}

func isSensitiveJSONKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	for _, needle := range sensitiveJSONKeySubstrings {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

func isSafeNumericTokenCountKey(key string) bool {
	return safeNumericTokenCountKeys[strings.ToLower(strings.TrimSpace(key))]
}

func safeInspectContentType(raw string) string {
	main, _, err := mime.ParseMediaType(raw)
	if err != nil {
		main, _, _ = strings.Cut(raw, ";")
		main = strings.ToLower(strings.TrimSpace(main))
	}
	if len(main) > 128 {
		main = main[:128]
	}
	if strings.ContainsAny(main, " \t\r\n") {
		return ""
	}
	return main
}

func isTextLikeContentType(raw string) bool {
	main := safeInspectContentType(raw)
	if main == "" {
		return true
	}
	return strings.HasPrefix(main, "text/") ||
		main == "application/json" ||
		strings.HasSuffix(main, "+json") ||
		main == "application/x-ndjson" ||
		main == "application/ndjson" ||
		main == "application/jsonl" ||
		main == "application/json-seq" ||
		main == "application/xml" ||
		strings.HasSuffix(main, "+xml") ||
		main == "application/javascript" ||
		main == "application/x-javascript" ||
		main == "application/x-www-form-urlencoded" ||
		main == "application/graphql" ||
		main == "application/yaml" ||
		main == "application/x-yaml"
}

func splitPathAndQuery(rawPath string) (pathOnly, rawQuery string, hasQuery bool) {
	noFrag, _, _ := strings.Cut(rawPath, "#")
	pathOnly, rawQuery, hasQuery = strings.Cut(noFrag, "?")
	if hasQuery && rawQuery == "" {
		hasQuery = false
	}
	return pathOnly, rawQuery, hasQuery
}

func sanitizeInspectPath(rawPath string) string {
	pathOnly, _, _ := splitPathAndQuery(rawPath)
	return scrubInlineSecrets(pathOnly)
}

func sanitizeQueryString(rawQuery string) string {
	if rawQuery == "" {
		return ""
	}
	parts := strings.Split(rawQuery, "&")
	out := make([]string, 0, len(parts))
	for _, seg := range parts {
		if seg == "" {
			continue
		}
		rawKey, rawVal, hasEq := strings.Cut(seg, "=")
		if !hasEq {
			out = append(out, scrubInlineSecrets(seg))
			continue
		}
		decodedKey, err := url.QueryUnescape(rawKey)
		if err != nil {
			decodedKey = rawKey
		}
		if isSensitiveQueryKey(rawKey) || isSensitiveQueryKey(decodedKey) {
			out = append(out, rawKey+"="+inspectRedactedMarker)
			continue
		}
		scrubbedVal := scrubInlineSecrets(rawVal)
		if unescaped, err := url.QueryUnescape(rawVal); err == nil && unescaped != rawVal {
			if scrubInlineSecrets(unescaped) != unescaped {
				scrubbedVal = inspectRedactedMarker
			}
		}
		out = append(out, rawKey+"="+scrubbedVal)
	}
	return strings.Join(out, "&")
}

func sanitizeInspectQuery(rawPath string) (string, bool) {
	_, rawQuery, hasQuery := splitPathAndQuery(rawPath)
	if !hasQuery {
		return "", false
	}
	return sanitizeQueryString(rawQuery), true
}

func sanitizeURLString(raw string) string {
	trimmed := strings.TrimSpace(raw)
	scheme, rest, ok := strings.Cut(trimmed, "://")
	if !ok {
		pathOnly, rawQuery, hasQuery := splitPathAndQuery(trimmed)
		if !hasQuery {
			return scrubInlineSecrets(pathOnly)
		}
		return scrubInlineSecrets(pathOnly) + "?" + sanitizeQueryString(rawQuery)
	}
	idx := strings.IndexAny(rest, "/?#")
	authority, tail := rest, ""
	if idx >= 0 {
		authority, tail = rest[:idx], rest[idx:]
	}
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		authority = inspectRedactedMarker + "@" + authority[at+1:]
	}
	if tail == "" {
		return scheme + "://" + authority
	}
	pathOnly, rawQuery, hasQuery := splitPathAndQuery(tail)
	safeTail := scrubInlineSecrets(pathOnly)
	if hasQuery {
		safeTail += "?" + sanitizeQueryString(rawQuery)
	}
	return scheme + "://" + authority + safeTail
}

func sanitizeInspectHeaders(h http.Header, maxBytes int) (map[string][]string, int, bool) {
	if len(h) == 0 {
		return nil, 0, false
	}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	result := make(map[string][]string, len(keys))
	used := 0
	truncated := false

	for _, name := range keys {
		values := h[name]
		var safeVals []string
		switch {
		case isSensitiveHeaderName(name):
			safeVals = []string{inspectRedactedMarker}
		case isURLBearingHeader(name):
			safeVals = make([]string, len(values))
			for i, v := range values {
				safeVals[i] = sanitizeURLString(v)
			}
		default:
			safeVals = make([]string, len(values))
			for i, v := range values {
				safeVals[i] = scrubInlineSecrets(v)
			}
		}
		entryBytes := len(name) + 4
		for _, v := range safeVals {
			entryBytes += len(v) + 2
		}
		if maxBytes >= 0 && used+entryBytes > maxBytes {
			truncated = true
			break
		}
		result[name] = safeVals
		used += entryBytes
	}
	if len(result) == 0 {
		return nil, 0, truncated
	}
	return result, used, truncated
}

func scrubAuthSchemeTokens(input string) string {
	schemes := []string{"Bearer ", "Basic ", "Digest "}
	var out strings.Builder
	out.Grow(len(input))
	i := 0
	for i < len(input) {
		b := input[i]
		if (b == 'B' || b == 'b' || b == 'D' || b == 'd') &&
			(i == 0 || (!isASCIIAlphaNum(input[i-1]) && input[i-1] != '_')) {
			matched := ""
			for _, scheme := range schemes {
				if i+len(scheme) <= len(input) && strings.EqualFold(input[i:i+len(scheme)], scheme) {
					matched = input[i : i+len(scheme)]
					break
				}
			}
			if matched != "" {
				out.WriteString(matched)
				start := i + len(matched)
				end := start
				for end < len(input) && !isAuthTokenTerminator(input[end]) {
					end++
				}
				if end > start {
					out.WriteString(inspectRedactedMarker)
				}
				i = end
				continue
			}
		}
		if b < utf8.RuneSelf {
			out.WriteByte(b)
			i++
		} else {
			_, size := utf8.DecodeRuneInString(input[i:])
			out.WriteString(input[i : i+size])
			i += size
		}
	}
	return out.String()
}

func isAuthTokenTerminator(b byte) bool {
	switch b {
	case ' ', '\t', '\r', '\n', '"', '\'', ',', ';', '}', ']', ')', '&', '<', '>':
		return true
	}
	return false
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func scrubJSONLikeSecrets(input string) string {
	var out strings.Builder
	out.Grow(len(input))
	i := 0
	for i < len(input) {
		if input[i] == '"' {
			keyStart := i + 1
			keyEnd := keyStart
			for keyEnd < len(input) && input[keyEnd] != '"' {
				if input[keyEnd] == '\\' && keyEnd+1 < len(input) {
					keyEnd += 2
				} else {
					keyEnd++
				}
			}
			if keyEnd < len(input) && input[keyEnd] == '"' {
				key := input[keyStart:keyEnd]
				cur := keyEnd + 1
				for cur < len(input) && isASCIIWhitespace(input[cur]) {
					cur++
				}
				if cur < len(input) && input[cur] == ':' && isSensitiveJSONKey(key) {
					cur++
					for cur < len(input) && isASCIIWhitespace(input[cur]) {
						cur++
					}
					if cur < len(input) && input[cur] == '"' {
						out.WriteString(input[i : cur+1])
						out.WriteString(inspectRedactedMarker)
						valEnd := cur + 1
						for valEnd < len(input) && input[valEnd] != '"' {
							if input[valEnd] == '\\' && valEnd+1 < len(input) {
								valEnd += 2
							} else {
								valEnd++
							}
						}
						if valEnd < len(input) && input[valEnd] == '"' {
							out.WriteByte('"')
							i = valEnd + 1
						} else {
							out.WriteByte('"')
							i = len(input)
						}
						continue
					}
					if cur < len(input) && input[cur] != '{' && input[cur] != '[' {
						valEnd := cur
						for valEnd < len(input) && !isJSONPrimitiveTerminator(input[valEnd]) {
							valEnd++
						}
						rawPrim := input[cur:valEnd]
						if !(isSafeNumericTokenCountKey(key) && isJSONNumberLiteral(rawPrim)) {
							out.WriteString(input[i:cur])
							out.WriteString(`"` + inspectRedactedMarker + `"`)
							i = valEnd
							continue
						}
					}
				}
			}
		}
		if input[i] < utf8.RuneSelf {
			out.WriteByte(input[i])
			i++
		} else {
			_, size := utf8.DecodeRuneInString(input[i:])
			out.WriteString(input[i : i+size])
			i += size
		}
	}
	return out.String()
}

func isASCIIWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n'
}

func isJSONPrimitiveTerminator(b byte) bool {
	return isASCIIWhitespace(b) || b == ',' || b == '}' || b == ']'
}

func isJSONNumberLiteral(s string) bool {
	if s == "" {
		return false
	}
	i := 0
	if s[i] == '-' {
		i++
	}
	if i >= len(s) {
		return false
	}
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		digits++
		i++
	}
	return digits > 0 && i == len(s)
}

func scrubKVSecrets(input string) string {
	var out strings.Builder
	out.Grow(len(input))
	i := 0
	for i < len(input) {
		atBoundary := i == 0 || isASCIIWhitespace(input[i-1]) ||
			strings.IndexByte("&?;,([\"'/", input[i-1]) >= 0
		if atBoundary && ((input[i] >= 'a' && input[i] <= 'z') || (input[i] >= 'A' && input[i] <= 'Z') || input[i] == '_') {
			keyEnd := i
			for keyEnd < len(input) && (isASCIIAlphaNum(input[keyEnd]) || input[keyEnd] == '_' || input[keyEnd] == '-' || input[keyEnd] == '.') {
				keyEnd++
			}
			if keyEnd < len(input) && input[keyEnd] == '=' {
				key := input[i:keyEnd]
				if isSensitiveQueryKey(key) {
					out.WriteString(key)
					out.WriteByte('=')
					valEnd := keyEnd + 1
					for valEnd < len(input) && !isASCIIWhitespace(input[valEnd]) &&
						strings.IndexByte("&;\"'#)]},", input[valEnd]) < 0 {
						valEnd++
					}
					if valEnd > keyEnd+1 {
						out.WriteString(inspectRedactedMarker)
					}
					i = valEnd
					continue
				}
			}
		}
		if input[i] < utf8.RuneSelf {
			out.WriteByte(input[i])
			i++
		} else {
			_, size := utf8.DecodeRuneInString(input[i:])
			out.WriteString(input[i : i+size])
			i += size
		}
	}
	return out.String()
}

func scrubInlineSecrets(raw string) string {
	if raw == "" {
		return ""
	}
	s := privateKeyBlockRe.ReplaceAllString(raw, inspectRedactedMarker)
	s = inlineURLRe.ReplaceAllStringFunc(s, sanitizeURLString)
	s = scrubAuthSchemeTokens(s)
	s = scrubJSONLikeSecrets(s)
	s = scrubKVSecrets(s)
	s = knownSecretTokenRe.ReplaceAllString(s, inspectRedactedMarker)
	return s
}

func sanitizeJSONValue(v any) any {
	switch node := v.(type) {
	case map[string]any:
		for k, val := range node {
			if isSensitiveJSONKey(k) {
				if _, isNum := val.(json.Number); isNum && isSafeNumericTokenCountKey(k) {
					continue
				}
				node[k] = inspectRedactedMarker
				continue
			}
			node[k] = sanitizeJSONValue(val)
		}
		return node
	case []any:
		for i, item := range node {
			node[i] = sanitizeJSONValue(item)
		}
		return node
	case string:
		return scrubInlineSecrets(node)
	default:
		return v
	}
}

func trySanitizeJSON(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') {
		return "", false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return "", false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return "", false
	}
	sanitized := sanitizeJSONValue(parsed)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(sanitized); err != nil {
		return "", false
	}
	return strings.TrimSuffix(buf.String(), "\n"), true
}

func sanitizeInspectBodyText(raw, contentType string, sourceTruncated bool) (string, string) {
	if raw == "" {
		return "", ""
	}
	if clean, ok := trySanitizeJSON(raw); ok {
		return clean, ""
	}
	mainCT := safeInspectContentType(contentType)
	if mainCT == "application/x-www-form-urlencoded" {
		return scrubInlineSecrets(sanitizeQueryString(raw)), ""
	}
	if mainCT == "application/x-ndjson" || mainCT == "application/ndjson" || mainCT == "application/jsonl" ||
		(strings.Contains(raw, "\n") && strings.HasPrefix(strings.TrimSpace(raw), "{")) {
		lines := strings.Split(raw, "\n")
		parsedAny := false
		allValid := true
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				continue
			}
			if clean, ok := trySanitizeJSON(trimmed); ok {
				lines[i] = clean
				parsedAny = true
			} else {
				lines[i] = inspectRedactedMarker
				allValid = false
			}
		}
		if parsedAny {
			note := ""
			if sourceTruncated && !allValid {
				note = "incomplete JSON lines omitted"
			}
			return strings.Join(lines, "\n"), note
		}
	}
	trimmed := strings.TrimSpace(raw)
	note := ""
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") && trimmed != "[DONE]" {
		return inspectRedactedMarker, "incomplete JSON omitted"
	}
	return scrubInlineSecrets(raw), note
}

func sanitizeInspectEventText(raw string) string {
	if clean, ok := trySanitizeJSON(raw); ok {
		return clean
	}
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") && trimmed != "[DONE]" {
		return inspectRedactedMarker
	}
	return scrubInlineSecrets(raw)
}

func sanitizeInspectError(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	// Transport errors may contain arbitrary server text. Only expose known categories.
	switch {
	case strings.Contains(raw, "deadline exceeded"), strings.Contains(raw, "timeout"):
		return "timeout"
	case strings.Contains(raw, "context canceled"):
		return "canceled"
	case strings.Contains(raw, "connection refused"):
		return "connection refused"
	case strings.Contains(raw, "no such host"):
		return "name resolution failed"
	case raw == "capture finalization failed":
		return raw
	default:
		return "request failed"
	}
}

func truncateUTF8String(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		if s == "" {
			return "", false
		}
		return "", true
	}
	if len(s) <= maxBytes {
		return s, false
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end], true
}
