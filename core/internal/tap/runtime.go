package tap

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type Runtime struct {
	PID          int    `json:"pid"`
	ProxyAddr    string `json:"proxy_addr"`
	APIAddr      string `json:"api_addr"`
	CACertPath   string `json:"ca_cert_path"`
	Upstream     string `json:"upstream"`
	UpstreamKind string `json:"upstream_kind"`
	VergeState   string `json:"verge_state"`
	StartedAt    string `json:"started_at"`
}

type Config struct {
	Dir                string
	ProxyPort, APIPort int
	Upstream           string
	Bypass             []string
	VergeRuntime       string
}

func ConfigDir() (string, error) {
	path, err := os.UserConfigDir()
	return filepath.Join(path, "verge-tap"), err
}

func writeJSONFile(path string, data any) error {
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	return atomicWrite(path, append(encoded, '\n'))
}

func token() string {
	var key [32]byte
	rand.Read(key[:])
	return hex.EncodeToString(key[:])
}

func listen(port int) (net.Listener, error) {
	return net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}

func parseUpstream(ctx context.Context, raw string, addresses ...string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("upstream must be an http:// or https:// proxy URL")
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return nil, errors.New("invalid upstream port")
	}
	u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(n))
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
	if err != nil {
		return nil, fmt.Errorf("resolve upstream hostname: %w", err)
	}
	for _, address := range addresses {
		_, listenPort, _ := net.SplitHostPort(address)
		if listenPort != strconv.Itoa(n) {
			continue
		}
		local, err := net.InterfaceAddrs()
		if err != nil {
			return nil, err
		}
		for _, ip := range ips {
			if ip.IP.IsLoopback() || ip.IP.IsUnspecified() {
				return nil, errors.New("upstream points to a Tap listener")
			}
			for _, addr := range local {
				if network, ok := addr.(*net.IPNet); ok && network.IP.Equal(ip.IP) {
					return nil, errors.New("upstream points to a Tap listener")
				}
			}
		}
	}
	return u, nil
}

var mixedPortLine = regexp.MustCompile(`(?m)^mixed-port:[ \t]*['"]?([0-9]{1,5})['"]?[ \t]*(?:#.*)?$`)

func localMixed(ctx context.Context, port int, addresses []string) string {
	if port < 1 || port > 65535 {
		return ""
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	for _, own := range addresses {
		if addr == own {
			return ""
		}
	}
	dialer := net.Dialer{Timeout: 250 * time.Millisecond}
	conn, err := dialer.DialContext(ctx, "tcp4", addr)
	if err != nil {
		return ""
	}
	conn.Close()
	return "http://" + addr
}

func discoverVerge(ctx context.Context, root, override string, addresses ...string) (string, string) {
	dirs := []string{filepath.Join(root, "Verge"), filepath.Join(root, "verge")}
	if dir := os.Getenv("VERGE_DATA_DIR"); dir != "" {
		dirs = append([]string{dir}, dirs...)
	}
	files := []string{}
	if override != "" {
		files = append(files, override)
	} else {
		for _, dir := range dirs {
			files = append(files, filepath.Join(dir, "runtime.json"))
		}
	}
	for _, path := range files {
		var r struct {
			PID       int `json:"pid"`
			MixedPort int `json:"mixed_port"`
		}
		data, err := os.ReadFile(path)
		if err == nil && json.Unmarshal(data, &r) == nil && processAlive(r.PID) {
			if u := localMixed(ctx, r.MixedPort, addresses); u != "" {
				return u, "runtime"
			}
		}
	}
	if override != "" {
		return "", "unavailable"
	}
	for _, dir := range dirs {
		data, err := os.ReadFile(filepath.Join(dir, "profiles", "runtime-config.yaml"))
		if err != nil {
			continue
		}
		match := mixedPortLine.FindSubmatch(data)
		if match == nil {
			continue
		}
		port, _ := strconv.Atoi(string(match[1]))
		if u := localMixed(ctx, port, addresses); u != "" {
			return u, "profile"
		}
	}
	return "", "unavailable"
}

func Run(ctx context.Context, cfg Config) (runErr error) {
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	lock, err := lockDir(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	proxyListener, err := listen(cfg.ProxyPort)
	if err != nil {
		return err
	}
	defer proxyListener.Close()
	apiListener, err := listen(cfg.APIPort)
	if err != nil {
		return err
	}
	defer apiListener.Close()
	addresses := []string{proxyListener.Addr().String(), apiListener.Addr().String()}
	configRoot, err := os.UserConfigDir()
	if err != nil {
		return err
	}
	vergeURL, vergeState := discoverVerge(ctx, configRoot, cfg.VergeRuntime, addresses...)
	raw, kind := cfg.Upstream, "explicit"
	switch raw {
	case "auto":
		raw, kind = vergeURL, "verge"
		if raw == "" {
			kind = "direct"
		}
	case "direct":
		raw, kind = "", "direct"
	}
	var upstream *url.URL
	var display string
	if raw != "" {
		lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
		upstream, err = parseUpstream(lookup, raw, addresses...)
		cancel()
		if err != nil {
			return err
		}
		display = upstream.Scheme + "://" + upstream.Host
	}
	ca, err := OpenCA(dir)
	if err != nil {
		return err
	}
	store, err := OpenStore(dir)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, store.Close()) }()
	uiToken, mcpToken := token(), token()
	runtime := Runtime{os.Getpid(), addresses[0], addresses[1], ca.Path, display, kind, vergeState, time.Now().UTC().Format(time.RFC3339Nano)}
	runtimePath := filepath.Join(dir, "runtime.json")
	tokensPath := filepath.Join(dir, "tokens.json")
	if err := writeJSONFile(tokensPath, map[string]string{"ui": uiToken, "mcp": mcpToken}); err != nil {
		return err
	}
	defer os.Remove(tokensPath)
	if err := writeJSONFile(runtimePath, runtime); err != nil {
		return err
	}
	defer os.Remove(runtimePath)
	proxy := NewProxy(ca, store, upstream, cfg.Bypass, nil)
	lifetime, cancel := context.WithCancel(context.Background())
	base := func(net.Listener) context.Context { return lifetime }
	proxyServer := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10, BaseContext: base}
	apiServer := &http.Server{Handler: NewAPI(store, runtime, uiToken, mcpToken), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: base}
	failure := make(chan error, 2)
	go func() { failure <- proxyServer.Serve(proxyListener) }()
	go func() { failure <- apiServer.Serve(apiListener) }()
	log.Printf("proxy http://%s | API http://%s | CA %s | upstream %s %s", runtime.ProxyAddr, runtime.APIAddr, runtime.CACertPath, kind, display)
	select {
	case <-ctx.Done():
	case runErr = <-failure:
	}
	cancel()
	_ = proxyServer.Close()
	proxy.Close()
	shutdown, stop := context.WithTimeout(context.Background(), 6*time.Second)
	defer stop()
	if err := apiServer.Shutdown(shutdown); err != nil {
		_ = apiServer.Close()
		runErr = errors.Join(runErr, err)
	}
	return runErr
}

func ParseBypass(value, file string) ([]string, error) {
	domains := strings.Split(value, ",")
	if file == "" {
		return domains, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		domain, _, _ := strings.Cut(line, "#")
		domains = append(domains, strings.TrimSpace(domain))
	}
	return domains, nil
}
