//go:build integration

package grpc

import (
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
)

func listenConfig(t *testing.T) *configv1.Listen {
	t.Helper()

	return &configv1.Listen{
		UnixSocket:     filepath.Join(t.TempDir(), "run", "grpc.sock"),
		UnixSocketMode: "0600",
	}
}

func closeAll(t *testing.T, listeners []net.Listener) {
	t.Helper()

	t.Cleanup(func() {
		for _, l := range listeners {
			_ = l.Close()
		}
	})
}

// A leftover socket is replaced, any other file at the socket path
// stops the start, and the socket gets the configured mode.
func TestListen(t *testing.T) {
	t.Parallel()

	t.Run("stale_socket", func(t *testing.T) {
		t.Parallel()

		cfg := listenConfig(t)
		require.NoError(t, os.MkdirAll(filepath.Dir(cfg.GetUnixSocket()), 0o750))

		var lc net.ListenConfig

		l, err := lc.Listen(t.Context(), "unix", cfg.GetUnixSocket())
		require.NoError(t, err)

		ul, ok := l.(*net.UnixListener)
		require.True(t, ok)
		ul.SetUnlinkOnClose(false)
		require.NoError(t, l.Close())

		listeners, err := listen(t.Context(), cfg, slog.New(slog.DiscardHandler))
		require.NoError(t, err)
		closeAll(t, listeners)

		info, err := os.Stat(cfg.GetUnixSocket())
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm())
	})

	t.Run("not_a_socket", func(t *testing.T) {
		t.Parallel()

		cfg := listenConfig(t)
		require.NoError(t, os.MkdirAll(filepath.Dir(cfg.GetUnixSocket()), 0o750))
		require.NoError(t, os.WriteFile(cfg.GetUnixSocket(), []byte("x"), 0o600))

		_, err := listen(t.Context(), cfg, slog.New(slog.DiscardHandler))

		require.ErrorIs(t, err, errNotSocket)
		assert.FileExists(t, cfg.GetUnixSocket(), "never removes what is not a socket")
	})

	t.Run("tcp_fails_closes_unix", func(t *testing.T) {
		t.Parallel()

		cfg := listenConfig(t)
		cfg.TcpAddress = "256.0.0.1:1"

		_, err := listen(t.Context(), cfg, slog.New(slog.DiscardHandler))

		require.Error(t, err)
		assert.NoFileExists(t, cfg.GetUnixSocket(), "the unix listener is closed again")
	})
}
