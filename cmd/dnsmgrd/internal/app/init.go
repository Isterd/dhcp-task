package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"time"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/dnsfile"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
	"github.com/yadro/dnsmgr/internal/reconciler"
	"github.com/yadro/dnsmgr/internal/resolvfile"
	"github.com/yadro/dnsmgr/internal/storage"
	"github.com/yadro/dnsmgr/internal/watcher"
)

const (
	lockFile     = "dnsmgrd.lock"
	stateDirPerm = 0o750
	lockFilePerm = 0o600
)

var errAlreadyRunning = errors.New("another dnsmgrd holds the state directory")

// A second instance on the same state_dir fails fast: two writers would
// interleave generations.
func lockStateDir(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, stateDirPerm); err != nil {
		return nil, fmt.Errorf("create state dir: %w", err)
	}

	path := filepath.Join(dir, lockFile)

	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, lockFilePerm) //nolint:gosec // path from config
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()

		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%s: %w", dir, errAlreadyRunning)
		}

		return nil, fmt.Errorf("lock state dir: %w", err)
	}

	return f, nil
}

func initStore(
	ctx context.Context,
	cfg *configv1.Config,
	log *slog.Logger,
) (*storage.Store, dns.State, error) {
	store := storage.New(
		storage.Config{
			NodeID:            cfg.GetNodeId(),
			StateDir:          cfg.GetStateDir(),
			BackupDir:         cfg.GetBackup().GetDir(),
			BackupRequired:    cfg.GetBackup().GetRequired(),
			RequireMountpoint: cfg.GetBackup().GetRequireMountpoint(),
		},
		atomicwrite.OS{},
		time.Now,
		log,
	)

	state, err := store.Load(ctx)
	if err != nil {
		return nil, dns.State{}, fmt.Errorf("load state: %w", err)
	}

	return store, state, nil
}

// Temp files a crash left next to resolv.conf are swept at startup.
func initResolvFile(cfg *configv1.Config, log *slog.Logger) (dnsfile.File, error) {
	rf, err := resolvfile.New(
		cfg.GetResolvConfPath(),
		resolvfile.Mode(cfg.GetApplyMode()),
		atomicwrite.OS{},
		log,
	)
	if err != nil {
		return dnsfile.File{}, fmt.Errorf("resolv.conf: %w", err)
	}

	removed, err := rf.RemoveStale()
	if err != nil {
		log.Warn("cannot clean temp files next to resolv.conf", "err", err)
	} else if len(removed) > 0 {
		log.Info("removed temp files left by a crash", "files", removed)
	}

	return dnsfile.New(rf), nil
}

func initService(
	ctx context.Context,
	cfg *configv1.Config,
	state dns.State,
	store *storage.Store,
	file dnsfile.File,
	log *slog.Logger,
) *dns.Service {
	svc := dns.New(
		dns.Config{
			MaxServers:     int(cfg.GetMaxServers()),
			BackupRequired: cfg.GetBackup().GetRequired(),
		},
		state,
		store,
		file,
		time.Now,
		log,
	)

	if cfg.GetBootstrapFromResolvConf() {
		svc.Bootstrap(ctx)
	}

	// Learn the current file before any request: otherwise the first write
	// would take a pending external change for the starting point.
	_, _ = svc.Observe(ctx)

	return svc
}

func initWatcher(cfg *configv1.Config, log *slog.Logger) *watcher.Watcher {
	return watcher.New(
		watcher.Config{
			Path:     cfg.GetResolvConfPath(),
			Debounce: cfg.GetDebounce().AsDuration(),
			Rescan:   cfg.GetRescanInterval().AsDuration(),
		},
		func() (watcher.Source, error) { return watcher.NewFSNotify() },
		log,
	)
}

func initReconciler(
	cfg *configv1.Config,
	svc *dns.Service,
	health reconciler.Health,
	w *watcher.Watcher,
	log *slog.Logger,
) (*reconciler.Reconciler, error) {
	r, err := reconciler.New(
		reconciler.Config{
			Policy:        reconciler.Policy(cfg.GetDriftPolicy()),
			CheckInterval: cfg.GetRescanInterval().AsDuration(),
		},
		svc,
		health,
		w.Signals(),
		time.Now,
		log,
	)
	if err != nil {
		return nil, fmt.Errorf("init reconciler: %w", err)
	}

	return r, nil
}
