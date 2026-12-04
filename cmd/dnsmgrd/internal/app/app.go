package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"golang.org/x/sync/errgroup"

	grpcserver "github.com/yadro/dnsmgr/cmd/dnsmgrd/internal/grpc"
	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/reconciler"
	"github.com/yadro/dnsmgr/internal/watcher"
)

// App is the only place where dependencies are assembled.
type App struct {
	cfg        *configv1.Config
	log        *slog.Logger
	lock       *os.File
	svc        *dns.Service
	server     *grpcserver.Server
	watcher    *watcher.Watcher
	reconciler *reconciler.Reconciler
}

func New(ctx context.Context, cfg *configv1.Config, log *slog.Logger) (_ *App, err error) {
	a := &App{
		cfg: cfg,
		log: log,
	}

	defer func() {
		if err != nil {
			a.close()
		}
	}()

	a.lock, err = lockStateDir(cfg.GetStateDir())
	if err != nil {
		return nil, err
	}

	store, state, err := initStore(ctx, cfg, log)
	if err != nil {
		return nil, err
	}

	file, err := initResolvFile(cfg, log)
	if err != nil {
		return nil, err
	}

	a.svc = initService(ctx, cfg, state, store, file, log)

	a.server, err = grpcserver.New(ctx, cfg.GetListen(), a.svc, time.Now, log)
	if err != nil {
		return nil, fmt.Errorf("init grpc server: %w", err)
	}

	a.watcher = initWatcher(cfg, log)

	a.reconciler, err = initReconciler(cfg, a.svc, a.server.Health(), a.watcher, log)
	if err != nil {
		return nil, err
	}

	return a, nil
}

// Run serves until ctx is done, then stops gracefully: in-flight writes
// finish (they run under context.WithoutCancel), new ones are refused.
func (a *App) Run(ctx context.Context) error {
	defer a.close()

	eg, ctx := errgroup.WithContext(ctx)

	eg.Go(func() error { return a.watcher.Run(ctx) })
	eg.Go(func() error { return a.reconciler.Run(ctx) })

	a.server.Run(ctx, eg)

	a.log.Info(
		"dnsmgrd started",
		"resolv_conf", a.cfg.GetResolvConfPath(),
		"drift_policy", driftPolicy(a.cfg.GetDriftPolicy()),
	)

	err := eg.Wait()

	a.log.Info("dnsmgrd stopped")

	if err != nil {
		return fmt.Errorf("dnsmgrd: %w", err)
	}

	return nil
}

func (a *App) close() {
	if a.server != nil {
		a.server.Close()
	}

	if a.lock != nil {
		_ = a.lock.Close()
	}
}
