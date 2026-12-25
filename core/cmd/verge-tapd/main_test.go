package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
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
				t.Fatalf("ready line %q: %v", line, err)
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
