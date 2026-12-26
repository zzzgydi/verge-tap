package tap

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	LANAddr      string `json:"lan_addr,omitempty"`
	StartedAt    string `json:"started_at"`
}

type readyMessage struct {
	Type             string `json:"type"`
	Version          string `json:"version"`
	PID              int    `json:"pid"`
	ProxyAddr        string `json:"proxy_addr"`
	APIAddr          string `json:"api_addr"`
	CACertPath       string `json:"ca_cert_path"`
	UIToken          string `json:"ui_token"`
	MCPToken         string `json:"mcp_token"`
	Upstream         string `json:"upstream"`
	TemporaryCapture bool   `json:"temporary_capture,omitempty"`
}

type Config struct {
	Dir                string
	ProxyPort, APIPort int
	ProxyAddr, APIAddr string
	Upstream           string
	Bypass             []string
	VergeRuntime       string
	LANHost            string
	AppManaged         bool
	NoRuntimeFile      bool
	TemporaryCapture   bool
	ParentPID          int
	ExitOnEOF          io.ReadCloser
	ReadyJSON          io.Writer
	Version            string
	MCPAllowContent    bool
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

func listen(address string, port int) (net.Listener, error) {
	if address == "" {
		address = net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	}
	host, rawPort, err := net.SplitHostPort(address)
	n, portErr := strconv.Atoi(rawPort)
	if err != nil || portErr != nil || n < 0 || n > 65535 {
		return nil, errors.New("listener address must be a loopback host and numeric port (0–65535)")
	}
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, errors.New("listener address must use a loopback host")
	}
	return net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(n)))
}

func parseUpstream(ctx context.Context, raw string, addresses ...string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("upstream must be an http:// or https:// proxy URL")
	}
	if hostOnly(u.Host) == certDownloadHost {
		return nil, errors.New("tap.local cannot be an upstream proxy")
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

var mixedPortLine = regexp.MustCompile(`(?m)^mixed-port:[ \t]*['"]?([0-9]{1,5})['"]?[ \t]*(?:#.*)?\r?$`)

func localMixed(ctx context.Context, port int, addresses []string) string {
	if port < 1 || port > 65535 {
		return ""
	}
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	for _, own := range addresses {
		_, ownPort, _ := net.SplitHostPort(own)
		if ownPort == strconv.Itoa(port) {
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
	var dirs []string
	if dir := os.Getenv("VERGE_DATA_DIR"); dir != "" {
		dirs = append(dirs, dir)
	}
	if root != "" {
		dirs = append(dirs, filepath.Join(root, "Verge"), filepath.Join(root, "verge"))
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

const temporaryPrefix = ".temporary-capture-"
const temporaryMarker = ".verge-tapd-session"

// Called only with daemon.lock held. A matching name alone never authorizes removal.
func cleanupTemporaryCaptures(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), temporaryPrefix) {
			continue
		}
		session := filepath.Join(dir, entry.Name())
		marker, err := os.Lstat(filepath.Join(session, temporaryMarker))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if marker.Mode().IsRegular() {
			if err := os.RemoveAll(session); err != nil {
				return err
			}
		}
	}
	return nil
}

func Run(ctx context.Context, cfg Config) (runErr error) {
	if cfg.TemporaryCapture && cfg.LANHost != "" {
		return errors.New("--lan-host cannot be used with --temporary-capture")
	}
	ctx, cancelHost := context.WithCancel(ctx)
	defer cancelHost()
	if cfg.ParentPID != 0 {
		check, release, err := watchParent(cfg.ParentPID)
		if err != nil {
			return err
		}
		defer release()
		if !check() {
			return errors.New("parent process is not running")
		}
		parentDone := make(chan struct{})
		defer func() { cancelHost(); <-parentDone }()
		go func() {
			defer close(parentDone)
			ticker := time.NewTicker(250 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					if !check() {
						cancelHost()
						return
					}
				}
			}
		}()
	}
	if cfg.ExitOnEOF != nil {
		defer cfg.ExitOnEOF.Close()
		go func() { _, _ = io.Copy(io.Discard, cfg.ExitOnEOF); cancelHost() }()
	}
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
	if err := cleanupTemporaryCaptures(dir); err != nil {
		return fmt.Errorf("clean up interrupted capture: %w", err)
	}
	proxyListener, err := listen(cfg.ProxyAddr, cfg.ProxyPort)
	if err != nil {
		return err
	}
	defer proxyListener.Close()
	apiListener, err := listen(cfg.APIAddr, cfg.APIPort)
	if err != nil {
		return err
	}
	defer apiListener.Close()
	addresses := []string{proxyListener.Addr().String(), apiListener.Addr().String()}
	var lan net.Listener
	var lanAddr string
	if cfg.LANHost != "" {
		ip := net.ParseIP(cfg.LANHost)
		if ip == nil || ip.To4() == nil || !ip.IsPrivate() {
			return errors.New("LAN host must be a private IPv4 address assigned to this machine")
		}
		_, port, _ := net.SplitHostPort(addresses[0])
		lan, err = net.Listen("tcp4", net.JoinHostPort(ip.String(), port))
		if err != nil {
			return err
		}
		defer lan.Close()
		lanAddr = lan.Addr().String()
		addresses = append(addresses, lanAddr)
	}
	configRoot, err := os.UserConfigDir()
	if err != nil {
		// An explicit data directory still works without a user profile.
		log.Printf("skipping default Verge directory discovery: %v", err)
	}
	workDir := dir
	if cfg.TemporaryCapture {
		sessionDir, err := os.MkdirTemp(dir, temporaryPrefix+"*")
		if err != nil {
			return err
		}
		workDir = sessionDir
		defer func() {
			if err := os.RemoveAll(sessionDir); err != nil {
				runErr = errors.Join(runErr, err)
			}
		}()
		if err := os.WriteFile(filepath.Join(sessionDir, temporaryMarker), nil, 0600); err != nil {
			return err
		}
	}
	control, err := openControls(ctx, workDir, configRoot, cfg, addresses)
	if err != nil {
		return err
	}
	if !cfg.NoRuntimeFile && (cfg.AppManaged || cfg.ExitOnEOF != nil || cfg.ParentPID != 0) {
		defer func() { runErr = errors.Join(runErr, control.clearSessionTokens()) }()
	}
	ca, err := OpenCA(dir)
	if err != nil {
		return err
	}
	store, err := OpenStore(workDir)
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, store.Close()) }()
	runtime := control.runtime(Runtime{PID: os.Getpid(), ProxyAddr: addresses[0], APIAddr: addresses[1], CACertPath: ca.Path, LANAddr: lanAddr, StartedAt: time.Now().UTC().Format(time.RFC3339Nano)})
	runtimePath := filepath.Join(workDir, "runtime.json")
	if cfg.NoRuntimeFile {
		if !cfg.TemporaryCapture {
			if err := os.Remove(runtimePath); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	} else {
		if err := writeJSONFile(runtimePath, runtime); err != nil {
			return err
		}
		defer func() {
			if err := os.Remove(runtimePath); err != nil && !os.IsNotExist(err) {
				runErr = errors.Join(runErr, err)
			}
		}()
	}
	if ctx.Err() != nil {
		return nil
	}
	proxy := NewProxy(ca, store, nil, nil, nil)
	proxy.control = control
	store.diskLimit.Store(control.settings.Load().StorageMB << 20)
	api := NewAPI(store, runtime, "", "")
	api.control, api.proxy, api.version, api.mcpAllowContent = control, proxy, cfg.Version, cfg.MCPAllowContent && !cfg.TemporaryCapture
	api.registerControls()
	lifetime, cancel := context.WithCancel(context.Background())
	base := func(net.Listener) context.Context { return lifetime }
	proxyServer := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10, BaseContext: base}
	apiServer := &http.Server{Handler: api, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10, BaseContext: base}
	failure := make(chan error, 3)
	go func() { failure <- proxyServer.Serve(proxyListener) }()
	go func() { failure <- apiServer.Serve(apiListener) }()
	var lanServer *http.Server
	if lan != nil {
		lanHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			if ip := net.ParseIP(host); ip == nil || !ip.IsPrivate() {
				http.Error(w, "LAN client required", 403)
				return
			}
			if r.Method == http.MethodGet && !r.URL.IsAbs() && r.Host == lanAddr && r.URL.Path == "/ca-cert.pem" {
				api.certificatePEM(w, r)
				return
			}
			proxy.ServeHTTP(w, r)
		})
		lanServer = &http.Server{Handler: lanHandler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10, BaseContext: base}
		go func() { failure <- lanServer.Serve(lan) }()
	}
	log.Printf("proxy http://%s | API http://%s | CA %s | upstream %s %s", runtime.ProxyAddr, runtime.APIAddr, runtime.CACertPath, runtime.UpstreamKind, runtime.Upstream)
	if cfg.ReadyJSON != nil {
		creds := control.tokens.Load()
		runErr = json.NewEncoder(cfg.ReadyJSON).Encode(readyMessage{
			Type: "ready", Version: cfg.Version, PID: runtime.PID, ProxyAddr: runtime.ProxyAddr,
			APIAddr: runtime.APIAddr, CACertPath: runtime.CACertPath, UIToken: creds.UI,
			MCPToken: creds.MCP, Upstream: runtime.Upstream, TemporaryCapture: cfg.TemporaryCapture,
		})
	}
	if runErr == nil {
		select {
		case <-ctx.Done():
		case runErr = <-failure:
		}
	}
	cancel()
	_ = proxyServer.Close()
	if lanServer != nil {
		_ = lanServer.Close()
	}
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
