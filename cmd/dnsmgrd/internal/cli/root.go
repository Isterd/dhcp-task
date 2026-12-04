package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/yadro/dnsmgr/cmd/dnsmgrd/internal/app"
	"github.com/yadro/dnsmgr/cmd/dnsmgrd/internal/config"
	"github.com/yadro/dnsmgr/internal/logattr"
)

const (
	defaultConfigPath = "/etc/dnsmgr/config.yaml"

	ExitFailure = 1
	ExitUsage   = 2
)

type usageError struct {
	err error
}

func (e *usageError) Error() string { return e.err.Error() }

func (e *usageError) Unwrap() error { return e.err }

// loggedError has already gone to the configured logger.
type loggedError struct {
	err error
}

func (e *loggedError) Error() string { return e.err.Error() }

func (e *loggedError) Unwrap() error { return e.err }

func NewRootCmd() *cobra.Command {
	var configPath string

	cmd := &cobra.Command{
		Use:   "dnsmgrd",
		Short: "DNS servers management daemon",
		Args: func(cmd *cobra.Command, args []string) error {
			if err := cobra.NoArgs(cmd, args); err != nil {
				return &usageError{err: err}
			}

			return nil
		},
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return run(cmd.Context(), configPath, cmd.ErrOrStderr())
		},
	}

	cmd.Flags().StringVar(&configPath, "config", defaultConfigPath, "path to the config file")

	cmd.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return &usageError{err: err}
	})

	return cmd
}

// ExitCode keeps the exit codes of the flag-based CLI: 2 for a usage error,
// 1 for everything else.
func ExitCode(err error) int {
	if _, ok := errors.AsType[*usageError](err); ok {
		return ExitUsage
	}

	return ExitFailure
}

// Report prints an error that the logger has not printed yet: errors
// before the config is loaded have no logger to go to.
func Report(w io.Writer, err error) {
	if _, ok := errors.AsType[*loggedError](err); ok {
		return
	}

	_, _ = fmt.Fprintln(w, "dnsmgrd:", err)
}

func run(ctx context.Context, configPath string, stderr io.Writer) error {
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(configPath, os.Hostname)
	if err != nil {
		return err //nolint:wrapcheck // Load names the action and the path
	}

	log := newLogger(cfg.GetLog(), stderr)

	a, err := app.New(ctx, cfg, log)
	if err != nil {
		log.Error("cannot start", logattr.Err, err)

		return &loggedError{err: fmt.Errorf("init app: %w", err)}
	}

	if err := a.Run(ctx); err != nil {
		log.Error("stopped with an error", logattr.Err, err)

		return &loggedError{err: fmt.Errorf("run app: %w", err)}
	}

	return nil
}
