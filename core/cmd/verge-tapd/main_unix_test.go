//go:build darwin || linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"
)

func TestSidecarExitsWhenNonDirectParentBecomesZombie(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	parent := helper(ctx, "hold-parent")
	keep, err := parent.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer keep.Close()
	if err := parent.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = parent.Process.Kill()
		_ = parent.Wait()
	}()

	cmd := helper(ctx, "--data-dir", t.TempDir(), "--ready-json", "--proxy-addr", "127.0.0.1:0", "--api-addr", "127.0.0.1:0", "--upstream", "direct", "--parent-pid", fmt.Sprint(parent.Process.Pid))
	var logs bytes.Buffer
	cmd.Stderr = &logs
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	reader := bufio.NewReader(stdout)
	if _, err := reader.ReadBytes('\n'); err != nil {
		t.Fatalf("ready line: %v, logs=%s", err, logs.String())
	}

	// Kill parent without calling Wait() so it stays a zombie while sidecar checks it.
	if err := parent.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("sidecar exit on zombie parent: %v, logs=%s", err, logs.String())
		}
	case <-ctx.Done():
		t.Fatalf("sidecar did not exit after non-direct parent became zombie; logs=%s", logs.String())
	}
}
