package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSidecarHelper(t *testing.T) {
	args := os.Args[1:]
	for i, arg := range args {
		if arg != "--" {
			continue
		}
		args = args[i+1:]
		if len(args) == 1 && args[0] == "hold-parent" {
			_, _ = io.Copy(io.Discard, os.Stdin)
			os.Exit(0)
		}
		flag.CommandLine = flag.NewFlagSet("verge-tapd", flag.ExitOnError)
		os.Args = append(os.Args[:1], args...)
		main()
		os.Exit(0)
	}
}

func helper(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestSidecarHelper$", "--"}, args...)...)
}

func TestSidecarLifecycle(t *testing.T) {
	for _, mode := range []string{"stdin", "parent", "no runtime files"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
			defer cancel()
			dir := t.TempDir()
			args := []string{"--data-dir", dir, "--ready-json", "--proxy-addr", "127.0.0.1:0", "--api-addr", "127.0.0.1:0", "--upstream", "direct"}
			var stopParent func()
			if mode == "parent" {
				parent := helper(ctx, "hold-parent")
				keep, err := parent.StdinPipe()
				if err != nil {
					t.Fatal(err)
				}
				defer keep.Close()
				if err := parent.Start(); err != nil {
					t.Fatal(err)
				}
				defer parent.Wait()
				defer parent.Process.Kill()
				stopParent = func() {
					if err := parent.Process.Kill(); err != nil {
						t.Fatal(err)
					}
					_ = parent.Wait()
				}
				args = append(args, "--parent-pid", fmt.Sprint(parent.Process.Pid))
			} else {
				args = append(args, "--exit-on-stdin-eof")
			}
			if mode == "no runtime files" {
				args = append(args, "--no-runtime-file")
				for _, file := range []string{"tokens.json", "runtime.json"} {
					if err := os.WriteFile(filepath.Join(dir, file), []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			cmd := helper(ctx, args...)
			var logs bytes.Buffer
			cmd.Stderr = &logs
			stdin, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
			reader := bufio.NewReader(stdout)
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("ready line: %v", err)
			}
			var ready struct {
				Type       string
				Version    string
				PID        int
				ProxyAddr  string `json:"proxy_addr"`
				APIAddr    string `json:"api_addr"`
				CACertPath string `json:"ca_cert_path"`
				UIToken    string `json:"ui_token"`
				MCPToken   string `json:"mcp_token"`
				Upstream   string
			}
			if err := json.Unmarshal(line, &ready); err != nil {
				t.Fatal(err)
			}
			if ready.Type != "ready" || ready.Version != version || ready.PID != cmd.Process.Pid || ready.ProxyAddr == ready.APIAddr || ready.Upstream != "" || len(ready.UIToken) != 64 || len(ready.MCPToken) != 64 {
				t.Fatalf("invalid ready fields: type=%q version=%q pid=%d", ready.Type, ready.Version, ready.PID)
			}
			for _, file := range []string{ready.CACertPath, filepath.Join(dir, "daemon.lock")} {
				if _, err := os.Stat(file); err != nil {
					t.Fatal(err)
				}
			}
			for _, file := range []string{"tokens.json", "runtime.json"} {
				_, err := os.Stat(filepath.Join(dir, file))
				if mode == "no runtime files" && !os.IsNotExist(err) || mode != "no runtime files" && err != nil {
					t.Fatalf("%s: %v", file, err)
				}
			}
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ready.APIAddr+"/api/status", nil)
			req.Header.Set("X-Tap-Token", ready.UIToken)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Fatalf("control plane unavailable: %s", res.Status)
			}
			if stopParent != nil {
				stopParent()
			} else if err := stdin.Close(); err != nil {
				t.Fatal(err)
			}
			tail, err := io.ReadAll(reader)
			if err != nil || len(tail) != 0 {
				t.Fatalf("extra stdout: %d bytes, %v", len(tail), err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("sidecar exit: %v, %s", err, logs.String())
			}
			if !strings.Contains(logs.String(), "proxy http://") || strings.Contains(logs.String(), ready.UIToken) || strings.Contains(logs.String(), ready.MCPToken) {
				t.Fatal("unexpected stderr or leaked credentials")
			}
			for _, file := range []string{"tokens.json", "runtime.json"} {
				if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
					t.Fatalf("%s was left behind: %v", file, err)
				}
			}
		})
	}
}

func expectStartupFailure(t *testing.T, cmd *exec.Cmd, code int) {
	t.Helper()
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != code {
		t.Fatalf("expected exit code %d, got %v", code, err)
	}
	if len(out) != 0 || len(exitErr.Stderr) == 0 {
		t.Fatalf("expected only a diagnostic on stderr, got %d stdout bytes and %d stderr bytes", len(out), len(exitErr.Stderr))
	}
}

func TestSidecarStartupErrorsAndRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	t.Run("version flag", func(t *testing.T) {
		cmd := helper(ctx, "--version")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("--version failed: %v", err)
		}
		if got := strings.TrimSpace(string(out)); got != "verge-tapd "+version {
			t.Fatalf("--version = %q, want %q", got, "verge-tapd "+version)
		}
	})

	t.Run("invalid parent pid exits 2 with empty stdout", func(t *testing.T) {
		cmd := helper(ctx, "--data-dir", t.TempDir(), "--ready-json", "--parent-pid", "0")
		expectStartupFailure(t, cmd, 2)
	})

	t.Run("port conflict leaves no runtime file and empty stdout", func(t *testing.T) {
		occupied, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer occupied.Close()
		dir := t.TempDir()
		cmd := helper(ctx, "--data-dir", dir, "--ready-json", "--proxy-addr", occupied.Addr().String(), "--api-addr", "127.0.0.1:0", "--upstream", "direct")
		expectStartupFailure(t, cmd, 1)
		if _, err := os.Stat(filepath.Join(dir, "runtime.json")); !os.IsNotExist(err) {
			t.Fatalf("runtime.json created despite bind failure: %v", err)
		}
	})

	t.Run("locked data dir fails cleanly without clobbering active files", func(t *testing.T) {
		dir := t.TempDir()
		first := helper(ctx, "--dir", t.TempDir(), "--data-dir", dir, "--ready-json", "--proxy-addr", "127.0.0.1:0", "--api-addr", "127.0.0.1:0", "--upstream", "direct", "--exit-on-stdin-eof")
		stdin, err := first.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := first.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := first.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = first.Process.Kill(); _ = first.Wait() }()
		if _, err := bufio.NewReader(stdout).ReadBytes('\n'); err != nil {
			t.Fatalf("first ready line: %v", err)
		}
		origRuntime, err := os.ReadFile(filepath.Join(dir, "runtime.json"))
		if err != nil {
			t.Fatalf("expected --data-dir to override --dir: %v", err)
		}

		second := helper(ctx, "--data-dir", dir, "--ready-json", "--no-runtime-file", "--proxy-addr", "127.0.0.1:0", "--api-addr", "127.0.0.1:0", "--upstream", "direct")
		expectStartupFailure(t, second, 1)
		afterRuntime, err := os.ReadFile(filepath.Join(dir, "runtime.json"))
		if err != nil || !bytes.Equal(origRuntime, afterRuntime) {
			t.Fatalf("second instance modified active runtime.json: %v", err)
		}
		if err := stdin.Close(); err != nil {
			t.Fatal(err)
		}
		if err := first.Wait(); err != nil {
			t.Fatalf("first exit: %v", err)
		}
	})

	t.Run("stale crash files recover and preserve mcp token", func(t *testing.T) {
		dir := t.TempDir()
		const staleUI = "0000000000000000000000000000000000000000000000000000000000000001"
		const savedMCP = "1111111111111111111111111111111111111111111111111111111111111112"
		if err := os.WriteFile(filepath.Join(dir, "runtime.json"), []byte(`{"pid":999999,"proxy_addr":"127.0.0.1:1"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "tokens.json"), []byte(fmt.Sprintf(`{"ui":%q,"mcp":%q}`, staleUI, savedMCP)), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "daemon.lock"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		cmd := helper(ctx, "--data-dir", dir, "--ready-json", "--proxy-addr", "127.0.0.1:0", "--api-addr", "127.0.0.1:0", "--upstream", "direct", "--exit-on-stdin-eof")
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		line, err := bufio.NewReader(stdout).ReadBytes('\n')
		if err != nil {
			t.Fatalf("ready line: %v", err)
		}
		var ready struct {
			PID      int    `json:"pid"`
			UIToken  string `json:"ui_token"`
			MCPToken string `json:"mcp_token"`
		}
		if err := json.Unmarshal(line, &ready); err != nil {
			t.Fatal(err)
		}
		if ready.PID != cmd.Process.Pid || len(ready.UIToken) != 64 || ready.UIToken == staleUI || ready.MCPToken != savedMCP {
			t.Fatal("crash recovery did not restore MCP, rotate UI credentials and report the new PID")
		}
		if err := stdin.Close(); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("exit: %v", err)
		}
		for _, file := range []string{"runtime.json", "tokens.json"} {
			if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
				t.Fatalf("%s left behind after exit: %v", file, err)
			}
		}
	})

	t.Run("temporary capture CLI rejects LAN and isolates temp data", func(t *testing.T) {
		dir := t.TempDir()
		const savedSettings = "{\"upstream_mode\":\"direct\",\"upstream_url\":\"\",\"bypass_hosts\":[\"keep.invalid\"],\"paused\":true,\"mcp_enabled\":true,\"storage_mb\":64,\"theme\":\"dark\"}\n"
		const savedRules = "{\"groups\":[{\"id\":\"g1\",\"name\":\"keep\",\"enabled\":true,\"source\":\"/keep statusCode://418\"}],\"values\":{},\"breakpoints\":[]}\n"
		const savedRuntime = "{\"pid\":424242,\"proxy_addr\":\"127.0.0.1:1\"}\n"
		const savedMCP = "{\"mcp\":\"2222222222222222222222222222222222222222222222222222222222222222\"}\n"
		for name, content := range map[string]string{
			"settings.json":  savedSettings,
			"rules.json":     savedRules,
			"runtime.json":   savedRuntime,
			"mcp-token.json": savedMCP,
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}

		lanCmd := helper(ctx, "--data-dir", dir, "--temporary-capture", "--lan-host", "192.168.1.2", "--ready-json", "--proxy-addr", "127.0.0.1:0", "--api-addr", "127.0.0.1:0", "--upstream", "direct")
		expectStartupFailure(t, lanCmd, 1)

		cmd := helper(ctx, "--data-dir", dir, "--temporary-capture", "--no-runtime-file", "--ready-json", "--proxy-addr", "127.0.0.1:0", "--api-addr", "127.0.0.1:0", "--upstream", "direct", "--exit-on-stdin-eof")
		var logs bytes.Buffer
		cmd.Stderr = &logs
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
		line, err := bufio.NewReader(stdout).ReadBytes('\n')
		if err != nil {
			t.Fatalf("temporary ready line: %v (%s)", err, logs.String())
		}
		var ready struct {
			Type             string `json:"type"`
			APIAddr          string `json:"api_addr"`
			CACertPath       string `json:"ca_cert_path"`
			UIToken          string `json:"ui_token"`
			MCPToken         string `json:"mcp_token"`
			TemporaryCapture bool   `json:"temporary_capture"`
		}
		if err := json.Unmarshal(line, &ready); err != nil {
			t.Fatal(err)
		}
		if ready.Type != "ready" || !ready.TemporaryCapture || len(ready.UIToken) != 64 || ready.MCPToken != "" || ready.CACertPath != filepath.Join(dir, "ca-cert.pem") {
			t.Fatalf("unexpected temporary ready message: %+v", ready)
		}

		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+ready.APIAddr+"/api/status", nil)
		req.Header.Set("X-Tap-Token", ready.UIToken)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var status struct {
			TemporaryCapture bool `json:"temporary_capture"`
			Paused           bool `json:"paused"`
		}
		if err := json.NewDecoder(res.Body).Decode(&status); err != nil {
			res.Body.Close()
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK || !status.TemporaryCapture || status.Paused {
			t.Fatalf("unexpected temporary CLI status: code=%d %+v", res.StatusCode, status)
		}

		mcpReq, _ := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+ready.APIAddr+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		mcpReq.Header.Set("Content-Type", "application/json")
		mcpReq.Header.Set("X-Tap-Token", "2222222222222222222222222222222222222222222222222222222222222222")
		mcpRes, err := http.DefaultClient.Do(mcpReq)
		if err != nil {
			t.Fatal(err)
		}
		mcpRes.Body.Close()
		if mcpRes.StatusCode != http.StatusUnauthorized {
			t.Fatalf("expected 401 on /mcp in temporary mode, got %d", mcpRes.StatusCode)
		}

		if err := stdin.Close(); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil {
			t.Fatalf("temporary CLI exit: %v (%s)", err, logs.String())
		}

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".temporary-capture-") {
				t.Fatalf("temporary subdir left behind: %s", e.Name())
			}
		}
		for name, want := range map[string]string{
			"settings.json":  savedSettings,
			"rules.json":     savedRules,
			"runtime.json":   savedRuntime,
			"mcp-token.json": savedMCP,
		} {
			got, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || string(got) != want {
				t.Fatalf("persistent file %s changed: err=%v got=%q", name, err, got)
			}
		}
	})
}
