package main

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
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/dnsfile"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
	grpchandler "github.com/yadro/dnsmgr/internal/handlers/grpc"
	"github.com/yadro/dnsmgr/internal/reconciler"
	"github.com/yadro/dnsmgr/internal/resolvfile"
	"github.com/yadro/dnsmgr/internal/storage"
	"github.com/yadro/dnsmgr/internal/watcher"
)

const (
	shutdownTimeout = 10 * time.Second
	lockFile        = "dnsmgrd.lock"
	stateDirPerm    = 0o750
	lockFilePerm    = 0o600
)

var (
	errAlreadyRunning = errors.New("another dnsmgrd holds the state directory")
	errNotSocket      = errors.New("exists and is not a socket")
)

// app is the only place where dependencies are assembled.
type app struct {
	cfg        *configv1.Config
	log        *slog.Logger
	lock       *os.File
	svc        *dns.Service
	srv        *grpc.Server
	health     *grpchandler.Health
	watcher    *watcher.Watcher
	reconciler *reconciler.Reconciler
	listeners  []net.Listener
}

func newApp(ctx context.Context, cfg *configv1.Config, log *slog.Logger) (_ *app, err error) {
	a := &app{cfg: cfg, log: log}
	defer func() {
		if err != nil {
			a.close()
		}
	}()

	if err := a.lockStateDir(); err != nil {
		return nil, err
	}
	store := storage.New(storage.Config{
		NodeID:            cfg.GetNodeId(),
		StateDir:          cfg.GetStateDir(),
		BackupDir:         cfg.GetBackup().GetDir(),
		BackupRequired:    cfg.GetBackup().GetRequired(),
		RequireMountpoint: cfg.GetBackup().GetRequireMountpoint(),
	}, atomicwrite.OS{}, time.Now, log)
	state, err := store.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load state: %w", err)
	}

	rf, err := a.resolvFile()
	if err != nil {
		return nil, err
	}

	a.svc = dns.New(dns.Config{
		MaxServers:     int(cfg.GetMaxServers()),
		BackupRequired: cfg.GetBackup().GetRequired(),
	}, state, store, dnsfile.New(rf), time.Now, log)
	if cfg.GetBootstrapFromResolvConf() {
		a.svc.Bootstrap(ctx)
	}
	// Learn the current file before any request: otherwise the first write
	// would take a pending external change for the starting point.
	if _, err := a.svc.Observe(ctx); err != nil {
		log.Warn("cannot read resolv.conf at startup", "err", err)
	}

	a.srv, a.health, err = grpchandler.NewServer(a.svc, grpchandler.Options{Reflection: cfg.GetListen().GetReflection()},
		time.Now, log)
	if err != nil {
		return nil, fmt.Errorf("grpc server: %w", err)
	}
	a.watcher = watcher.New(watcher.Config{
		Path:     cfg.GetResolvConfPath(),
		Debounce: cfg.GetDebounce().AsDuration(),
		Rescan:   cfg.GetRescanInterval().AsDuration(),
	}, func() (watcher.Source, error) { return watcher.NewFSNotify() }, log)
	a.reconciler, err = reconciler.New(reconciler.Config{
		Policy:        reconciler.Policy(cfg.GetDriftPolicy()),
		CheckInterval: cfg.GetRescanInterval().AsDuration(),
	}, a.svc, a.health, a.watcher.Signals(), time.Now, log)
	if err != nil {
		return nil, fmt.Errorf("reconciler: %w", err)
	}
	if err := a.listen(ctx); err != nil {
		return nil, err
	}

	return a, nil
}

// resolvFile opens the managed file and sweeps temp files a crash left.
func (a *app) resolvFile() (*resolvfile.File, error) {
	rf, err := resolvfile.New(a.cfg.GetResolvConfPath(), resolvfile.Mode(a.cfg.GetApplyMode()), atomicwrite.OS{}, a.log)
	if err != nil {
		return nil, fmt.Errorf("resolv.conf: %w", err)
	}
	if removed, err := rf.RemoveStale(); err != nil {
		a.log.Warn("cannot clean temp files next to resolv.conf", "err", err)
	} else if len(removed) > 0 {
		a.log.Info("removed temp files left by a crash", "files", removed)
	}

	return rf, nil
}

// run serves until ctx is done, then stops gracefully: in-flight writes
// finish (they run under context.WithoutCancel), new ones are refused.
func (a *app) run(ctx context.Context) error {
	defer a.close()
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return a.watcher.Run(gctx) })
	g.Go(func() error { return a.reconciler.Run(gctx) })
	for _, l := range a.listeners {
		g.Go(func() error {
			if err := a.srv.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
				return fmt.Errorf("serve %s: %w", l.Addr(), err)
			}

			return nil
		})
	}
	g.Go(func() error {
		<-gctx.Done()
		a.stop()

		return nil
	})
	a.log.Info("dnsmgrd started", "socket", a.cfg.GetListen().GetUnixSocket(), "tcp", a.cfg.GetListen().GetTcpAddress(),
		"resolv_conf", a.cfg.GetResolvConfPath(), "drift_policy", a.cfg.GetDriftPolicy())

	if err := g.Wait(); err != nil {
		return fmt.Errorf("dnsmgrd: %w", err)
	}

	return nil
}

func (a *app) stop() {
	a.health.Shutdown()
	done := make(chan struct{})
	go func() {
		a.srv.GracefulStop()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(shutdownTimeout):
		a.log.Warn("graceful stop timed out, closing connections", "timeout", shutdownTimeout)
		a.srv.Stop()
		<-done
	}
	a.log.Info("dnsmgrd stopped")
}

// lockStateDir makes a second instance on the same state_dir fail fast:
// two writers would interleave generations.
func (a *app) lockStateDir() error {
	dir := a.cfg.GetStateDir()
	if err := os.MkdirAll(dir, stateDirPerm); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	path := filepath.Join(dir, lockFile)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, lockFilePerm) //nolint:gosec // path from config
	if err != nil {
		return fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("%s: %w", dir, errAlreadyRunning)
		}

		return fmt.Errorf("lock state dir: %w", err)
	}
	a.lock = f

	return nil
}

func (a *app) listen(ctx context.Context) error {
	var lc net.ListenConfig
	path := a.cfg.GetListen().GetUnixSocket()
	mode, err := strconv.ParseUint(a.cfg.GetListen().GetUnixSocketMode(), 8, 32)
	if err != nil {
		return fmt.Errorf("unix_socket_mode: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), stateDirPerm); err != nil {
		return fmt.Errorf("create socket dir: %w", err)
	}
	// The state-dir lock proves no other instance owns a leftover socket.
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != fs.ModeSocket {
			return fmt.Errorf("unix socket %s: %w", path, errNotSocket)
		}
		if err := os.Remove(path); err != nil {
			return fmt.Errorf("remove stale socket: %w", err)
		}
	}
	l, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return fmt.Errorf("listen %s: %w", path, err)
	}
	a.listeners = append(a.listeners, l)
	if err := os.Chmod(path, fs.FileMode(mode)); err != nil {
		return fmt.Errorf("chmod socket: %w", err)
	}

	if addr := a.cfg.GetListen().GetTcpAddress(); addr != "" {
		l, err := lc.Listen(ctx, "tcp", addr)
		if err != nil {
			return fmt.Errorf("listen %s: %w", addr, err)
		}
		a.listeners = append(a.listeners, l)
		a.log.Warn("TCP listener has no TLS and no authentication", "addr", l.Addr())
	}

	return nil
}

func (a *app) close() {
	for _, l := range a.listeners {
		_ = l.Close()
	}
	if a.lock != nil {
		_ = a.lock.Close()
	}
}
