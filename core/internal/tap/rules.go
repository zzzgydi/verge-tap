package tap

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/net/http/httpguts"
)

type RuleGroup struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Source  string `json:"source"`
}
type Breakpoint struct {
	ID      string `json:"id"`
	Pattern string `json:"pattern"`
	Stage   string `json:"stage"`
	Enabled bool   `json:"enabled"`
}
type Rules struct {
	Groups      []RuleGroup       `json:"groups"`
	Values      map[string]string `json:"values"`
	Breakpoints []Breakpoint      `json:"breakpoints"`
}
type RuleHit struct {
	Group  string `json:"group"`
	Action string `json:"action"`
	Line   int    `json:"line,omitempty"`
}
type operation struct {
	kind, value, rest string
	headers           map[string][]string
	number            int
	target            *url.URL
	hit               RuleHit
}
type rule struct {
	match func(*url.URL) (string, bool)
	ops   []operation
}
type ruleSet struct {
	Rules
	enabled []rule
}

func ruleTokens(line string) ([]string, error) {
	var tokens []string
	start, depth := 0, 0
	var quote rune
	escaped, inside, inRegex, inClass := false, false, false, false
	for i, r := range line {
		if !inside {
			if unicode.IsSpace(r) {
				continue
			}
			if r == '#' {
				break
			}
			start, inside = i, true
			inRegex = r == '/'
		}
		if escaped {
			escaped = false
			continue
		}
		if r == '\\' {
			escaped = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			}
			continue
		}
		if inRegex {
			if inClass {
				if r == ']' {
					inClass = false
				}
				continue
			}
			if r == '[' {
				inClass = true
				continue
			}
		}
		switch r {
		case '\'', '"':
			if !inRegex {
				quote = r
			}
		case '(':
			depth++
		case ')':
			depth--
		default:
			if depth == 0 && unicode.IsSpace(r) {
				tokens = append(tokens, line[start:i])
				inside, inRegex = false, false
			}
		}
		if depth < 0 {
			return nil, errors.New("unmatched parenthesis")
		}
	}
	if quote != 0 || depth != 0 || escaped || inClass {
		return nil, errors.New("unfinished quote, escape or parenthesis")
	}
	if inside {
		tokens = append(tokens, line[start:])
	}
	return tokens, nil
}

func compilePattern(raw string) (func(*url.URL) (string, bool), error) {
	if raw == "" {
		return nil, errors.New("empty pattern")
	}
	if strings.HasPrefix(raw, "/") && len(raw) > 2 {
		if end := strings.LastIndex(raw, "/"); end > 0 && (end < len(raw)-1 && raw[end+1:] == "i" || end == len(raw)-1) {
			expr := raw[1:end]
			// A plain /api/ still denotes a path prefix. Regex metacharacters or
			// the explicit flag distinguish regular expressions from those paths.
			if raw[end+1:] == "" && !strings.ContainsAny(expr, `\^$*+?()[]{}|`) {
				return compilePrefix(raw)
			}
			if raw[end+1:] == "i" {
				expr = "(?i)" + expr
			}
			re, err := regexp.Compile(expr)
			if err != nil {
				return nil, err
			}
			return func(u *url.URL) (string, bool) { return "", re.MatchString(u.String()) }, nil
		}
	}
	return compilePrefix(raw)
}

func compilePrefix(raw string) (func(*url.URL) (string, bool), error) {
	exact := strings.HasPrefix(raw, "$")
	raw = strings.TrimPrefix(raw, "$")
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok {
		rest, scheme = raw, ""
	}
	rest = strings.TrimPrefix(rest, "//")
	host, path := rest, ""
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		host, path = rest[:i], rest[i:]
	}
	// Hosts are case-insensitive. Paths and queries preserve case.
	makeGlob := func(value string) string {
		return strings.ReplaceAll(regexp.QuoteMeta(value), `\*`, ".*")
	}
	if raw == "*" {
		host = ""
	}
	if host == "" && path == "" && raw != "*" {
		return nil, errors.New("invalid pattern")
	}
	hostRe, err := regexp.Compile("(?i)^" + makeGlob(host) + "$")
	if err != nil {
		return nil, err
	}
	suffix := ""
	if exact {
		if path == "" {
			path = "/"
		}
		suffix = "$"
	} else if path != "" && !strings.ContainsAny(path, "?*") && !strings.HasSuffix(path, "/") {
		suffix = `(?:[/?]|$)`
	}
	pathRe, err := regexp.Compile("^(" + makeGlob(path) + ")" + suffix)
	if err != nil {
		return nil, err
	}
	return func(u *url.URL) (string, bool) {
		authority := u.Hostname()
		if strings.Contains(host, ":") {
			authority = u.Host
		}
		if (scheme != "" && !strings.EqualFold(scheme, u.Scheme)) || (host != "" && !hostRe.MatchString(authority)) {
			return "", false
		}
		uri := u.RequestURI()
		if path == "" {
			return uri, true
		}
		loc := pathRe.FindStringSubmatchIndex(uri)
		if loc == nil {
			return "", false
		}
		return uri[loc[3]:], true
	}, nil
}

func operator(raw string) string {
	kind, _, _ := strings.Cut(raw, "://")
	switch kind = strings.ToLower(kind); kind {
	case "file", "resbody", "reqheaders", "resheaders", "resdelay", "statuscode", "proxy", "http", "https", "break":
		if strings.Contains(raw, "://") {
			return kind
		}
	}
	return ""
}

func targetURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("expected an HTTP(S) URL without credentials or fragment")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("invalid URL port")
		}
		u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(n))
	}
	return u, nil
}

func headerChanges(raw string) (map[string][]string, error) {
	result := map[string][]string{}
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "{") {
		var values map[string]any
		if err := json.Unmarshal([]byte(raw), &values); err != nil {
			return nil, err
		}
		for k, v := range values {
			switch value := v.(type) {
			case nil:
				result[k] = nil
			case string, bool, float64:
				result[k] = []string{fmt.Sprint(value)}
			case []any:
				for _, element := range value {
					entry, ok := element.(string)
					if !ok {
						return nil, errors.New("header arrays require strings")
					}
					result[k] = append(result[k], entry)
				}
			default:
				return nil, errors.New("expected scalar header value")
			}
		}
	} else if eq, col := strings.IndexByte(raw, '='), strings.IndexByte(raw, ':'); !strings.Contains(raw, "\n") && eq > 0 && (col < 0 || eq < col) {
		params, err := url.ParseQuery(raw)
		if err != nil {
			return nil, err
		}
		result = map[string][]string(params)
	} else {
		for _, line := range strings.Split(raw, "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			if name, value, ok := strings.Cut(line, ":"); ok {
				result[name] = append(result[name], strings.TrimSpace(value))
				continue
			}
			if name, value, ok := strings.Cut(line, "="); ok {
				result[name] = append(result[name], strings.TrimSpace(value))
				continue
			}
			if strings.HasPrefix(line, "-") {
				result[line[1:]] = nil
				continue
			}
			return nil, fmt.Errorf("invalid header line %q", line)
		}
	}
	for name, values := range result {
		if !httpguts.ValidHeaderFieldName(name) {
			return nil, fmt.Errorf("invalid header name %q", name)
		}
		switch http.CanonicalHeaderKey(name) {
		case "Content-Length", "Transfer-Encoding", "Connection", "Trailer", "Host", "Upgrade", "Proxy-Authorization":
			return nil, fmt.Errorf("cannot edit %s", name)
		}
		for _, value := range values {
			if !httpguts.ValidHeaderFieldValue(value) {
				return nil, fmt.Errorf("invalid header value for %s", name)
			}
		}
	}
	return result, nil
}

func applyHeaders(h http.Header, changes map[string][]string) {
	for name, values := range changes {
		h.Del(name)
		for _, value := range values {
			h.Add(name, value)
		}
	}
}

func compileOperation(raw, group string, line int, values map[string]string) (operation, error) {
	kind := operator(raw)
	_, value, _ := strings.Cut(raw, "://")
	op := operation{kind: kind, value: value, hit: RuleHit{Group: group, Action: kind + "://", Line: line}}
	var err error
	if strings.HasPrefix(value, "{") && strings.HasSuffix(value, "}") {
		var found bool
		value, found = values[value[1:len(value)-1]]
		if !found {
			return op, errors.New("undefined Values reference")
		}
	} else if strings.HasPrefix(value, "(") && strings.HasSuffix(value, ")") || strings.HasPrefix(value, "'") && strings.HasSuffix(value, "'") && len(value) > 1 {
		value = value[1 : len(value)-1]
	} else if strings.HasPrefix(value, "\"") {
		value, err = strconv.Unquote(value)
		if err != nil {
			return op, err
		}
	}
	op.value = value
	switch kind {
	case "reqheaders", "resheaders":
		op.headers, err = headerChanges(value)
	case "resdelay", "statuscode":
		op.number, err = strconv.Atoi(value)
		if err == nil && (kind == "resdelay" && (op.number < 0 || op.number > 999999) || kind == "statuscode" && (op.number < 200 || op.number > 599)) {
			err = errors.New("number out of range")
		}
	case "http", "https":
		op.target, err = targetURL(kind + "://" + value)
	case "proxy":
		op.target, err = url.Parse("http://" + value)
		if err == nil && (op.target.Hostname() == "" || op.target.Port() == "" || op.target.Path != "" || op.target.RawQuery != "" || op.target.Fragment != "") {
			err = errors.New("proxy requires host:port")
		}
	case "file":
		// /mock/ is a virtual prefix even on Windows, where it has no drive letter.
		name, virtual := strings.CutPrefix(value, "/mock/")
		switch {
		case value == "" || strings.ContainsRune(value, 0):
			err = errors.New("file path is required")
		case virtual:
			op.value = filepath.FromSlash(name)
			if !filepath.IsLocal(op.value) {
				err = errors.New("file must be under the mock directory")
			}
		case !filepath.IsAbs(value) && !filepath.IsLocal(value):
			err = errors.New("file must be under the mock directory")
		}
	case "break":
		if value == "" {
			op.value = "response"
		}
		if op.value != "request" && op.value != "response" {
			err = errors.New("break stage must be request or response")
		}
	case "resbody":
	default:
		err = fmt.Errorf("unsupported action %q", raw)
	}
	return op, err
}

func compileRules(data Rules) (*ruleSet, error) {
	result := &ruleSet{Rules: data}
	seen := map[string]bool{}
	for _, g := range data.Groups {
		if g.ID == "" || strings.TrimSpace(g.Name) == "" || seen[g.ID] || len(g.Source) > 32000 {
			return nil, errors.New("invalid rule group")
		}
		seen[g.ID] = true
		for index, line := range strings.Split(g.Source, "\n") {
			lineErr := func(err error) error { return fmt.Errorf("%s, line %d: %w", g.Name, index+1, err) }
			fields, err := ruleTokens(line)
			if err != nil {
				return nil, lineErr(err)
			}
			if len(fields) == 0 {
				continue
			}
			if len(fields) < 2 {
				return nil, lineErr(errors.New("expected pattern and action"))
			}
			pattern, actions := fields[0], fields[1:]
			first, last := operator(fields[0]), operator(fields[len(fields)-1])
			if first != "" && (last == "" || first != "http" && first != "https" && (last == "http" || last == "https")) {
				pattern, actions = fields[len(fields)-1], fields[:len(fields)-1]
			}
			match, err := compilePattern(pattern)
			if err != nil {
				return nil, lineErr(err)
			}
			entry := rule{match: match}
			for _, raw := range actions {
				action, err := compileOperation(raw, g.Name, index+1, data.Values)
				if err != nil {
					return nil, lineErr(err)
				}
				entry.ops = append(entry.ops, action)
			}
			if g.Enabled {
				result.enabled = append(result.enabled, entry)
			}
		}
	}
	seen = map[string]bool{}
	for _, b := range data.Breakpoints {
		if b.ID == "" || b.Pattern == "" || seen[b.ID] {
			return nil, errors.New("invalid breakpoint")
		}
		seen[b.ID] = true
		match, err := compilePattern(b.Pattern)
		if err != nil {
			return nil, err
		}
		op, err := compileOperation("break://"+b.Stage, "断点", 0, data.Values)
		if err != nil {
			return nil, err
		}
		if b.Enabled {
			result.enabled = append(result.enabled, rule{match, []operation{op}})
		}
	}
	return result, nil
}

func (r *ruleSet) match(u *url.URL) []operation {
	var ops []operation
	used := map[string]bool{}
	for _, entry := range r.enabled {
		rest, ok := entry.match(u)
		if !ok {
			continue
		}
		for _, op := range entry.ops {
			key := op.kind
			switch key {
			case "file", "http", "https":
				key = "forward"
			case "break":
				key += op.value
			}
			if !used[key] {
				used[key] = true
				op.rest = rest
				ops = append(ops, op)
			}
		}
	}
	return ops
}
