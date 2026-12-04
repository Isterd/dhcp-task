package reconciler_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/dnsfile"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
	"github.com/yadro/dnsmgr/internal/reconciler"
	"github.com/yadro/dnsmgr/internal/resolvfile"
	"github.com/yadro/dnsmgr/internal/storage"
	"github.com/yadro/dnsmgr/internal/watcher"
	"github.com/yadro/dnsmgr/internal/watcher/watchertest"
)

// started closes ready after the reconciler's startup Observe, so a test
// write cannot be taken for drift at startup.
type started struct {
	*dns.Service

	once  sync.Once
	ready chan struct{}
}

func (s *started) Observe(ctx context.Context) (dns.Observation, error) {
	defer s.once.Do(func() { close(s.ready) })

	return s.Service.Observe(ctx) //nolint:wrapcheck // test wrapper
}

type nopHealth struct{}

func (nopHealth) SetWriteServing(bool) {}

// stack runs the real watcher, reconciler and service on t.TempDir().
func stack(t *testing.T, policy reconciler.Policy) (*dns.Service, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "etc", "resolv.conf")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.Mkdir(filepath.Join(root, "backup"), 0o750))

	log := slog.New(slog.DiscardHandler)

	store := storage.New(storage.Config{
		StateDir: filepath.Join(
			root,
			"state",
		), BackupDir: filepath.Join(
			root,
			"backup",
		), BackupRequired: true,
	}, atomicwrite.OS{}, time.Now, log)
	state, err := store.Load(t.Context())
	require.NoError(t, err)
	rf, err := resolvfile.New(path, resolvfile.ModeAuto, atomicwrite.OS{}, log)
	require.NoError(t, err)

	svc := dns.New(
		dns.Config{MaxServers: 3, BackupRequired: true},
		state,
		store,
		dnsfile.New(rf),
		time.Now,
		log,
	)
	_, err = svc.Add(t.Context(), []string{"10.0.0.1"})
	require.NoError(t, err)

	w := watcher.New(
		watcher.Config{Path: path, Debounce: 20 * time.Millisecond, Rescan: time.Hour},
		func() (watcher.Source, error) { return watcher.NewFSNotify() },
		log,
	)
	wrapped := &started{Service: svc, ready: make(chan struct{})}
	r, err := reconciler.New(
		reconciler.Config{Policy: policy, CheckInterval: time.Hour},
		wrapped,
		nopHealth{},
		w.Signals(),
		time.Now,
		log,
	)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{}, 2)

	go func() { _ = w.Run(ctx); done <- struct{}{} }()
	go func() { _ = r.Run(ctx); done <- struct{}{} }()

	t.Cleanup(func() {
		cancel()
		<-done
		<-done
	})
	<-wrapped.ready

	return svc, path
}

// REQ-4: under enforce every DHCP write style is undone; REQ-3: under
// report it is only recorded.
func TestReconciler_enforceModes(t *testing.T) {
	t.Parallel()

	modes := map[string]func(t *testing.T, path string){
		"rename": func(t *testing.T, p string) {
			t.Helper()
			watchertest.Rename(t, p, watchertest.Content(t, "192.0.2.1"))
		},
		"inplace": func(t *testing.T, p string) {
			t.Helper()
			watchertest.InPlace(t, p, watchertest.Content(t, "192.0.2.1"))
		},
		"wipe_dns": func(t *testing.T, p string) {
			t.Helper()
			watchertest.Rename(t, p, watchertest.WipeDNS(t, readFile(t, p)))
		},
		"delete_create": func(t *testing.T, p string) {
			t.Helper()
			watchertest.DeleteCreate(t, p, watchertest.Content(t, "192.0.2.1"))
		},
	}
	for name, write := range modes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, path := stack(t, reconciler.PolicyEnforce)

			write(t, path)

			require.Eventually(t, func() bool {
				o := svc.List(t.Context())

				return o.Status == dns.StatusInSync && !o.LastExternalChangeAt.IsZero()
			}, 10*time.Second, 20*time.Millisecond)
		})
	}

	t.Run("report", func(t *testing.T) {
		t.Parallel()
		svc, path := stack(t, reconciler.PolicyReport)

		watchertest.Rename(t, path, watchertest.Content(t, "192.0.2.1"))

		require.Eventually(t, func() bool {
			return !svc.List(t.Context()).LastExternalChangeAt.IsZero()
		}, 10*time.Second, 20*time.Millisecond)
		require.Equal(t, dns.StatusDrifted, svc.List(t.Context()).Status)
	})
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()

	b, err := os.ReadFile(path)
	require.NoError(t, err)

	return b
}
