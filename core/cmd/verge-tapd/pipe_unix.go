//go:build unix

package main

import (
	"os/signal"
	"syscall"
)

// Losing the host's log pipes must still allow daemon cleanup.
func ignoreBrokenPipe() { signal.Ignore(syscall.SIGPIPE) }
