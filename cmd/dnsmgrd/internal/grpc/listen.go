package grpc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
)

const socketDirPerm = 0o750

var errNotSocket = errors.New("exists and is not a socket")

func listen(
	ctx context.Context,
	cfg *configv1.Listen,
	log *slog.Logger,
) (_ []net.Listener, err error) {
	var listeners []net.Listener

	defer func() {
		if err != nil {
			for _, l := range listeners {
				_ = l.Close()
			}
		}
	}()

	unix, err := listenUnix(ctx, cfg.GetUnixSocket(), cfg.GetUnixSocketMode())
	if err != nil {
		return nil, err
	}

	listeners = append(listeners, unix)

	if addr := cfg.GetTcpAddress(); addr != "" {
		var lc net.ListenConfig

		tcp, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			return nil, fmt.Errorf("listen %s: %w", addr, err)
		}

		listeners = append(listeners, tcp)

		log.Warn("TCP listener has no TLS and no authentication", "addr", tcp.Addr())
	}

	return listeners, nil
}

func listenUnix(ctx context.Context, path, modeStr string) (net.Listener, error) {
	mode, err := strconv.ParseUint(modeStr, 8, 32)
	if err != nil {
		return nil, fmt.Errorf("unix_socket_mode: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(path), socketDirPerm); err != nil {
		return nil, fmt.Errorf("create socket dir: %w", err)
	}

	// The state-dir lock proves no other instance owns a leftover socket.
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != fs.ModeSocket {
			return nil, fmt.Errorf("unix socket %s: %w", path, errNotSocket)
		}

		if err := os.Remove(path); err != nil {
			return nil, fmt.Errorf("remove stale socket: %w", err)
		}
	}

	var lc net.ListenConfig

	l, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", path, err)
	}

	if err := os.Chmod(path, fs.FileMode(mode)); err != nil {
		_ = l.Close()

		return nil, fmt.Errorf("chmod socket: %w", err)
	}

	return l, nil
}
