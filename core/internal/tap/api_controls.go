package tap

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
)

func (a *API) registerControls() {
	a.mux.HandleFunc("GET /api/settings", a.getSettings)
	a.mux.HandleFunc("PATCH /api/settings", a.updateSettings)
	a.mux.HandleFunc("POST /api/settings/mcp/rotate-token", a.rotateToken)
	a.mux.HandleFunc("GET /api/settings/certificate", a.certificate)
	a.mux.HandleFunc("GET /api/settings/certificate/pem", a.certificatePEM)
	a.mux.HandleFunc("GET /api/rules", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, a.control.rules.Load().Rules) })
	a.mux.HandleFunc("PUT /api/rules", a.updateRules)
	a.mux.HandleFunc("GET /api/breakpoints/pending", func(w http.ResponseWriter, r *http.Request) {
		list, _, _ := a.control.breaks.snapshot()
		writeJSON(w, list)
	})
	a.mux.HandleFunc("POST /api/breakpoints/pending/{id}/resume", a.decideBreakpoint)
	a.mux.HandleFunc("POST /api/breakpoints/pending/{id}/abort", a.decideBreakpoint)
	a.mux.HandleFunc("POST /api/compose", a.compose)
}

func readControl(w http.ResponseWriter, r *http.Request, data any) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	d.DisallowUnknownFields()
	var extra any
	if err := d.Decode(data); err != nil {
		http.Error(w, err.Error(), 400)
		return false
	}
	if d.Decode(&extra) != io.EOF {
		http.Error(w, "expected one JSON value", 400)
		return false
	}
	return true
}

func (a *API) getSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, struct {
		Settings
		Token   string  `json:"mcp_token"`
		Runtime Runtime `json:"runtime"`
	}{a.control.settings.Load().Settings, a.control.tokens.Load().MCP, a.control.runtime(a.runtime)})
}

func (a *API) updateSettings(w http.ResponseWriter, r *http.Request) {
	c := a.control
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.settings.Load()
	settings := old.Settings
	// Slices must not share the atomic snapshot's backing array during JSON decoding.
	settings.BypassHosts = append([]string(nil), settings.BypassHosts...)
	if !readControl(w, r, &settings) {
		return
	}
	next, err := c.resolve(r.Context(), settings)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if err := writeJSONFile(filepath.Join(c.dir, "settings.json"), next.Settings); err != nil {
		http.Error(w, "could not persist settings", 500)
		return
	}
	c.settings.Store(next)
	a.store.diskLimit.Store(next.StorageMB << 20)
	a.getSettings(w, r)
}

func (a *API) rotateToken(w http.ResponseWriter, r *http.Request) {
	c := a.control
	if c.temporaryCapture {
		http.Error(w, "standalone MCP is disabled in temporary capture mode", http.StatusForbidden)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	creds := *c.tokens.Load()
	creds.MCP = token()
	if err := c.saveTokens(creds); err != nil {
		http.Error(w, "could not persist MCP token", 500)
		return
	}
	a.getSettings(w, r)
}

func (a *API) certificate(w http.ResponseWriter, r *http.Request) {
	var addresses []string
	if a.control != nil && a.control.temporaryCapture {
		addresses = []string{}
	} else {
		_, port, _ := net.SplitHostPort(a.runtime.ProxyAddr)
		nets, _ := net.InterfaceAddrs()
		for _, addr := range nets {
			network, ok := addr.(*net.IPNet)
			if ok && network.IP.To4() != nil && network.IP.IsPrivate() && !network.IP.IsLoopback() {
				addresses = append(addresses, net.JoinHostPort(network.IP.String(), port))
			}
		}
	}
	writeJSON(w, map[string]any{"path": a.runtime.CACertPath, "proxy_addr": a.runtime.ProxyAddr, "lan_addrs": addresses, "lan_enabled": a.runtime.LANAddr != "", "lan_addr": a.runtime.LANAddr, "cert_download_url": certDownloadURL})
}

func (a *API) certificatePEM(w http.ResponseWriter, r *http.Request) {
	cert, err := os.ReadFile(a.runtime.CACertPath)
	if err != nil {
		http.Error(w, "could not read certificate", 500)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	w.Header().Set("Content-Disposition", `attachment; filename="ca-cert.pem"`)
	_, _ = w.Write(cert)
}

func (a *API) updateRules(w http.ResponseWriter, r *http.Request) {
	var input Rules
	if !readControl(w, r, &input) {
		return
	}
	if input.Groups == nil {
		input.Groups = []RuleGroup{}
	}
	if input.Values == nil {
		input.Values = map[string]string{}
	}
	if input.Breakpoints == nil {
		input.Breakpoints = []Breakpoint{}
	}
	next, err := compileRules(input)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	c := a.control
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := writeJSONFile(filepath.Join(c.dir, "rules.json"), input); err != nil {
		http.Error(w, "could not persist rules", 500)
		return
	}
	c.publishRules(next)
	writeJSON(w, input)
}

func (a *API) decideBreakpoint(w http.ResponseWriter, r *http.Request) {
	result := breakResult{abort: r.Pattern == "POST /api/breakpoints/pending/{id}/abort"}
	if !result.abort {
		if !readControl(w, r, &result.edit) {
			return
		}
		if err := result.edit.validate(); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if result.edit.URL != "" {
			target, _ := targetURL(result.edit.URL)
			if err := isOwnListener(r.Context(), target, a.control.addresses); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
		}
	}
	ok, err := a.control.breaks.decide(r.PathValue("id"), result)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *API) compose(w http.ResponseWriter, r *http.Request) {
	var draft edit
	if !readControl(w, r, &draft) {
		return
	}
	if err := draft.validate(); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	if draft.URL == "" || draft.Status != 0 {
		http.Error(w, "URL is required and status is not allowed", 400)
		return
	}
	target, _ := targetURL(draft.URL)
	if err := isOwnListener(r.Context(), target, a.control.addresses); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	id, err := a.proxy.compose(r.Context(), target, draft)
	if err != nil {
		code := http.StatusServiceUnavailable
		if errors.Is(err, r.Context().Err()) {
			return
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, map[string]int64{"flow_id": id})
}
