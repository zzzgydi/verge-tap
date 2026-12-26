package tap

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Settings struct {
	UpstreamMode string   `json:"upstream_mode"`
	UpstreamURL  string   `json:"upstream_url"`
	BypassHosts  []string `json:"bypass_hosts"`
	Paused       bool     `json:"paused"`
	MCPEnabled   bool     `json:"mcp_enabled"`
	StorageMB    int64    `json:"storage_mb"`
	Theme        string   `json:"theme"`
}

type settingsState struct {
	Settings
	upstream         *url.URL
	kind, vergeState string
}

type controls struct {
	mu                            sync.Mutex
	dir, configRoot, vergeRuntime string
	addresses                     []string
	settings                      atomic.Pointer[settingsState]
	rules                         atomic.Pointer[ruleSet]
	breaks                        *breakpoints
	tokens                        atomic.Pointer[credentials]
	noRuntimeFile                 bool
	temporaryCapture              bool
}

type credentials struct {
	UI  string `json:"ui"`
	MCP string `json:"mcp"`
}

func loadJSON(path string, into any) error {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, into)
}

func openControls(ctx context.Context, dir, root string, cfg Config, addresses []string) (*controls, error) {
	c := &controls{
		dir:              dir,
		configRoot:       root,
		vergeRuntime:     cfg.VergeRuntime,
		addresses:        addresses,
		noRuntimeFile:    cfg.NoRuntimeFile,
		temporaryCapture: cfg.TemporaryCapture,
		breaks:           newBreakpoints(60 * time.Second),
	}
	if err := os.MkdirAll(filepath.Join(dir, "mock"), 0700); err != nil {
		return nil, err
	}
	s := Settings{UpstreamMode: "auto", BypassHosts: []string{}, MCPEnabled: !cfg.TemporaryCapture, StorageMB: 256, Theme: "light"}
	path := filepath.Join(dir, "settings.json")
	if !cfg.TemporaryCapture {
		if err := loadJSON(path, &s); err != nil {
			return nil, err
		}
	}
	switch cfg.Upstream {
	case "":
	case "auto", "direct":
		s.UpstreamMode = cfg.Upstream
	default:
		s.UpstreamMode, s.UpstreamURL = "explicit", cfg.Upstream
	}
	if cfg.Bypass != nil {
		s.BypassHosts = cfg.Bypass
	}
	state, err := c.resolve(ctx, s)
	if err != nil {
		return nil, err
	}
	if err = writeJSONFile(path, state.Settings); err != nil {
		return nil, err
	}
	c.settings.Store(state)
	data := Rules{Groups: []RuleGroup{}, Values: map[string]string{}, Breakpoints: []Breakpoint{}}
	if !cfg.TemporaryCapture {
		if err := loadJSON(filepath.Join(dir, "rules.json"), &data); err != nil {
			return nil, err
		}
	}
	rules, err := compileRules(data)
	if err != nil {
		return nil, err
	}
	c.rules.Store(rules)
	creds := credentials{UI: token()}
	if !cfg.TemporaryCapture {
		creds.MCP = token()
		// The live session file takes precedence, including after a crash or a CLI run.
		if err := loadJSON(filepath.Join(dir, "mcp-token.json"), &creds); err != nil {
			return nil, err
		}
		if err := loadJSON(filepath.Join(dir, "tokens.json"), &creds); err != nil {
			return nil, err
		}
		creds.UI = token()
	}
	if err := c.saveTokens(creds); err != nil {
		return nil, err
	}
	if c.noRuntimeFile && !c.temporaryCapture {
		if err := os.Remove(filepath.Join(dir, "tokens.json")); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
	}
	return c, nil
}

func (c *controls) saveTokens(creds credentials) error {
	if c.temporaryCapture {
		creds.MCP = ""
		if !c.noRuntimeFile {
			if err := writeJSONFile(filepath.Join(c.dir, "tokens.json"), creds); err != nil {
				return err
			}
		}
		c.tokens.Store(&creds)
		return nil
	}
	var err error
	if c.noRuntimeFile {
		err = c.persistMCP(creds.MCP)
	} else {
		err = writeJSONFile(filepath.Join(c.dir, "tokens.json"), creds)
	}
	if err != nil {
		return err
	}
	c.tokens.Store(&creds)
	return nil
}

func (c *controls) clearSessionTokens() error {
	// Preserve the MCP credential independently of the desktop session.
	if !c.temporaryCapture {
		if err := c.persistMCP(c.tokens.Load().MCP); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(c.dir, "tokens.json")); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (c *controls) persistMCP(value string) error {
	return writeJSONFile(filepath.Join(c.dir, "mcp-token.json"), map[string]string{"mcp": value})
}

var domainLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func normalizeBypass(values []string) ([]string, error) {
	result := []string{}
	for _, raw := range values {
		host := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
		if host == "" {
			continue
		}
		name, wildcard := strings.CutPrefix(host, "*.")
		if !wildcard {
			name = strings.TrimPrefix(host, ".")
		}
		if len(name) > 253 {
			return nil, fmt.Errorf("invalid bypass domain %q", raw)
		}
		if net.ParseIP(name) == nil {
			for _, label := range strings.Split(name, ".") {
				if !domainLabel.MatchString(label) {
					return nil, fmt.Errorf("invalid bypass domain %q", raw)
				}
			}
		}
		if !slices.Contains(result, host) {
			result = append(result, host)
		}
	}
	return result, nil
}

func (c *controls) resolve(ctx context.Context, s Settings) (*settingsState, error) {
	if c.temporaryCapture && s.MCPEnabled {
		return nil, errors.New("standalone MCP is disabled in temporary capture mode")
	}
	if s.StorageMB < 16 || s.StorageMB > 10240 {
		return nil, errors.New("storage limit must be 16–10240 MB")
	}
	if s.Theme != "dark" && s.Theme != "light" {
		return nil, errors.New("invalid theme")
	}
	var err error
	s.BypassHosts, err = normalizeBypass(s.BypassHosts)
	if err != nil {
		return nil, err
	}
	state := &settingsState{Settings: s, kind: "direct", vergeState: "unavailable"}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var raw string
	switch s.UpstreamMode {
	case "direct":
	case "auto":
		raw, state.vergeState = discoverVerge(ctx, c.configRoot, c.vergeRuntime, c.addresses...)
		if raw != "" {
			state.kind = "verge"
		}
	case "explicit":
		raw, state.kind = s.UpstreamURL, "explicit"
	default:
		return nil, errors.New("invalid upstream mode")
	}
	if raw != "" || s.UpstreamMode == "explicit" {
		state.upstream, err = parseUpstream(ctx, raw, c.addresses...)
		if err != nil {
			return nil, err
		}
	}
	return state, nil
}

func (c *controls) runtime(r Runtime) Runtime {
	state := c.settings.Load()
	r.UpstreamKind, r.VergeState, r.Upstream = state.kind, state.vergeState, ""
	if state.upstream != nil {
		r.Upstream = state.upstream.Scheme + "://" + state.upstream.Host
	}
	return r
}

func isOwnListener(ctx context.Context, target *url.URL, addresses []string) error {
	port := target.Port()
	var n int
	if port == "" {
		n = 80
		if target.Scheme == "https" {
			n = 443
		}
	} else {
		var err error
		n, err = strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return errors.New("invalid URL port")
		}
	}
	normalized := strconv.Itoa(n)
	for _, addr := range addresses {
		_, ownPort, _ := net.SplitHostPort(addr)
		if ownPort == normalized {
			_, err := parseUpstream(ctx, target.Scheme+"://"+net.JoinHostPort(target.Hostname(), normalized), addresses...)
			return err
		}
	}
	return nil
}
