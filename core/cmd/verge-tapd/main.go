package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/verge-tap/verge-tap/core/internal/tap"
)

var version = "dev"

func main() {
	var cfg tap.Config
	flag.StringVar(&cfg.Dir, "dir", "", "Tap configuration and capture directory")
	flag.IntVar(&cfg.ProxyPort, "proxy-port", 8787, "proxy port (0 picks an available port)")
	flag.IntVar(&cfg.APIPort, "api-port", 0, "control API port (0 picks an available port)")
	flag.StringVar(&cfg.Upstream, "upstream", "", "auto, direct, or an HTTP(S) proxy URL")
	flag.StringVar(&cfg.VergeRuntime, "verge-runtime", "", "override the Verge runtime.json path")
	flag.StringVar(&cfg.LANHost, "lan-host", "", "opt in to proxy and CA download on a private local IPv4 address")
	bypass := flag.String("bypass", "", "comma-separated CONNECT hosts or *.suffix patterns to tunnel")
	list := flag.String("bypass-file", "", "path to a newline-delimited CONNECT bypass list")
	showVersion := flag.Bool("version", false, "print the release version and exit")
	flag.BoolVar(&cfg.AppManaged, "app-managed", false, "remove session credentials on shutdown when launched by Verge Tap.app")
	flag.Parse()
	if *showVersion {
		fmt.Println("verge-tapd " + version)
		return
	}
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
