package cli

import (
	"io"
	"log/slog"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
)

func newLogger(cfg *configv1.Log, w io.Writer) *slog.Logger {
	opts := &slog.HandlerOptions{
		Level:     toSlogLevel(cfg.GetLevel()),
		AddSource: cfg.GetAddSource(),
	}

	if cfg.GetFormat() == configv1.LogFormat_LOG_FORMAT_JSON {
		return slog.New(slog.NewJSONHandler(w, opts))
	}

	return slog.New(slog.NewTextHandler(w, opts))
}

func toSlogLevel(level configv1.LogLevel) slog.Level {
	switch level {
	case configv1.LogLevel_LOG_LEVEL_DEBUG:
		return slog.LevelDebug
	case configv1.LogLevel_LOG_LEVEL_WARN:
		return slog.LevelWarn
	case configv1.LogLevel_LOG_LEVEL_ERROR:
		return slog.LevelError
	case configv1.LogLevel_LOG_LEVEL_INFO, configv1.LogLevel_LOG_LEVEL_UNSPECIFIED:
	}

	return slog.LevelInfo
}
