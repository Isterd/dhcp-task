package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

func run(args []string, stderr io.Writer) int {
	fl := flag.NewFlagSet("dnsmgrd", flag.ContinueOnError)
	fl.SetOutput(stderr)

	path := fl.String("config", "/etc/dnsmgr/config.yaml", "path to the config file")
	if err := fl.Parse(args); err != nil {
		return 2 //nolint:mnd // usage error
	}

	cfg, err := loadConfig(*path, os.Hostname)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "dnsmgrd:", err)

		return 1
	}

	log := newLogger(cfg.GetLog(), stderr)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	a, err := newApp(ctx, cfg, log)
	if err != nil {
		log.Error("cannot start", "err", err)

		return 1
	}

	if err := a.run(ctx); err != nil {
		log.Error("stopped with an error", "err", err)

		return 1
	}

	return 0
}

func newLogger(cfg *configv1.Log, w io.Writer) *slog.Logger {
	var level slog.Level

	_ = level.UnmarshalText([]byte(cfg.GetLevel())) // validated in loadConfig

	opts := &slog.HandlerOptions{Level: level}
	if cfg.GetFormat() == "json" {
		return slog.New(slog.NewJSONHandler(w, opts))
	}

	return slog.New(slog.NewTextHandler(w, opts))
}
