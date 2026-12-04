package cli

import (
	"log/slog"
	"os"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
)

func newLogger(cfg *configv1.Log) *slog.Logger {
	var level slog.Level

	// Validated in config.Load.
	_ = level.UnmarshalText([]byte(cfg.GetLevel()))

	opts := &slog.HandlerOptions{Level: level}

	if cfg.GetFormat() == "json" {
		return slog.New(slog.NewJSONHandler(os.Stderr, opts))
	}

	return slog.New(slog.NewTextHandler(os.Stderr, opts))
}
