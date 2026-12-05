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
	"github.com/yadro/dnsmgr/internal/cluster"
	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
	"github.com/yadro/dnsmgr/internal/logattr"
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
func initResolvFile(cfg *configv1.Config, log *slog.Logger) (*resolvfile.File, error) {
	rf, err := resolvfile.New(
		cfg.GetResolvConfPath(),
		applyMode(cfg.GetApplyMode()),
		atomicwrite.OS{},
		log,
	)
	if err != nil {
		return nil, fmt.Errorf("resolv.conf: %w", err)
	}

	removed, err := rf.RemoveStale()
	if err != nil {
		log.Warn("cannot clean temp files next to resolv.conf", logattr.Err, err)
	} else if len(removed) > 0 {
		log.Info("removed temp files left by a crash", logattr.Files, removed)
	}

	return rf, nil
}

// A primary holds writes until it has polled its followers, and imports
// resolv.conf only then; a follower never imports: its generations come
// from the primary.
func initService(
	ctx context.Context,
	cfg *configv1.Config,
	role cluster.Role,
	state dns.State,
	store *storage.Store,
	file *resolvfile.File,
	log *slog.Logger,
) *dns.Service {
	svc := dns.New(
		dns.Config{
			MaxServers:     int(cfg.GetMaxServers()),
			BackupRequired: cfg.GetBackup().GetRequired(),
			HoldWrites:     role == cluster.RolePrimary,
		},
		state,
		store,
		file,
		time.Now,
		log,
	)

	switch {
	case !cfg.GetBootstrapFromResolvConf(), role == cluster.RolePrimary:
	case role == cluster.RoleFollower:
		log.Warn("bootstrap_from_resolv_conf ignored on a follower: its state comes from the primary")
	default:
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
			Policy:        driftPolicy(cfg.GetDriftPolicy()),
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

// The config enums map to package types only here. An unknown value passes
// through as its number, so the package rejects it with its own error.
func applyMode(m configv1.ApplyMode) resolvfile.Mode {
	switch m {
	case configv1.ApplyMode_APPLY_MODE_AUTO:
		return resolvfile.ModeAuto
	case configv1.ApplyMode_APPLY_MODE_RENAME:
		return resolvfile.ModeRename
	case configv1.ApplyMode_APPLY_MODE_INPLACE:
		return resolvfile.ModeInPlace
	case configv1.ApplyMode_APPLY_MODE_UNSPECIFIED:
	}

	return resolvfile.Mode(m.String())
}

func driftPolicy(p configv1.DriftPolicy) reconciler.Policy {
	switch p {
	case configv1.DriftPolicy_DRIFT_POLICY_REPORT:
		return reconciler.PolicyReport
	case configv1.DriftPolicy_DRIFT_POLICY_ENFORCE:
		return reconciler.PolicyEnforce
	case configv1.DriftPolicy_DRIFT_POLICY_UNSPECIFIED:
	}

	return reconciler.Policy(p.String())
}

func clusterRole(r configv1.Role) cluster.Role {
	switch r {
	case configv1.Role_ROLE_STANDALONE:
		return cluster.RoleStandalone
	case configv1.Role_ROLE_PRIMARY:
		return cluster.RolePrimary
	case configv1.Role_ROLE_FOLLOWER:
		return cluster.RoleFollower
	case configv1.Role_ROLE_UNSPECIFIED:
	}

	return cluster.RoleUnknown
}
