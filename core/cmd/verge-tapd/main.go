package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/zzzgydi/verge-tap/core/internal/tap"
)

var version = "dev"

func main() {
	ignoreBrokenPipe()
	cfg := tap.Config{Version: version}
	flag.StringVar(&cfg.Dir, "dir", "", "Tap configuration and capture directory")
	flag.StringVar(&cfg.Dir, "data-dir", "", "alias for --dir")
	flag.StringVar(&cfg.ProxyAddr, "proxy-addr", "", "loopback proxy host:port (overrides --proxy-port)")
	flag.StringVar(&cfg.APIAddr, "api-addr", "", "loopback control host:port (overrides --api-port)")
	flag.BoolVar(&cfg.NoRuntimeFile, "no-runtime-file", false, "skip runtime.json and tokens.json")
	flag.IntVar(&cfg.ParentPID, "parent-pid", 0, "stop when this process exits")
	exitOnEOF := flag.Bool("exit-on-stdin-eof", false, "stop when the stdin pipe closes")
	readyJSON := flag.Bool("ready-json", false, "write one ready JSON line to stdout")
	flag.IntVar(&cfg.ProxyPort, "proxy-port", 8787, "proxy port (0 picks an available port)")
	flag.IntVar(&cfg.APIPort, "api-port", 0, "control API port (0 picks an available port)")
	flag.StringVar(&cfg.Upstream, "upstream", "", "auto, direct, or an HTTP(S) proxy URL")
	flag.StringVar(&cfg.VergeRuntime, "verge-runtime", "", "override the Verge runtime.json path")
	flag.StringVar(&cfg.LANHost, "lan-host", "", "opt in to proxy and CA download on a private local IPv4 address")
	bypass := flag.String("bypass", "", "comma-separated CONNECT hosts or *.suffix patterns to tunnel")
	list := flag.String("bypass-file", "", "path to a newline-delimited CONNECT bypass list")
	showVersion := flag.Bool("version", false, "print the release version and exit")
	flag.BoolVar(&cfg.AppManaged, "app-managed", false, "remove session credentials on shutdown when launched by Verge Tap.app")
	flag.BoolVar(&cfg.MCPAllowContent, "mcp-allow-content", false, "allow redacted content inspection via tap_inspect_flow on POST /mcp")
	flag.BoolVar(&cfg.TemporaryCapture, "temporary-capture", false, "run an isolated temporary capture session under --data-dir without touching persistent data")
	flag.Parse()
	if *showVersion {
		fmt.Println("verge-tapd " + version)
		return
	}
	if *exitOnEOF {
		// Avoid closing os.Stdin on exit; a blocked console Read on Windows cannot be interrupted by Close.
		cfg.ExitOnEOF = io.NopCloser(os.Stdin)
	}
	if *readyJSON {
		cfg.ReadyJSON = os.Stdout
	}
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "parent-pid" && cfg.ParentPID < 1 {
			fmt.Fprintln(os.Stderr, "--parent-pid must be positive")
			os.Exit(2)
		}
	})
	var err error
	if cfg.Dir == "" {
		cfg.Dir, err = tap.ConfigDir()
		if err != nil {
			log.Fatal(err)
		}
	}
	if *bypass != "" || *list != "" {
		cfg.Bypass, err = tap.ParseBypass(*bypass, *list)
		if err != nil {
			log.Fatal(err)
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := tap.Run(ctx, cfg); err != nil {
		log.Fatal(err)
	}
}
