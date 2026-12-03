package watcher_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/watcher"
	"github.com/yadro/dnsmgr/internal/watcher/watchertest"
)

// Real fsnotify cannot run in a synctest bubble (go-testing §5): these
// tests prove the wiring with the kernel using Eventually.
const (
	eventually = 5 * time.Second
	tick       = 10 * time.Millisecond
)

func startReal(t *testing.T, path string) *watcher.Watcher {
	t.Helper()
	w := watcher.New(watcher.Config{Path: path, Debounce: 20 * time.Millisecond, Rescan: time.Hour},
		func() (watcher.Source, error) { return watcher.NewFSNotify() }, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	// The first signal means the watch is in place.
	select {
	case <-w.Signals():
	case <-time.After(eventually):
		t.Fatal("watcher did not start")
	}

	return w
}

// REQ-3: every DHCP write style from the dhcp-simulator skill reaches the
// watcher through the real kernel.
func TestWatcher_modes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		write func(t *testing.T, path string, old []byte)
	}{
		{name: "rename", write: func(t *testing.T, path string, _ []byte) {
			t.Helper()
			watchertest.Rename(t, path, watchertest.Content(t, "10.0.0.2"))
		}},
		{name: "inplace", write: func(t *testing.T, path string, _ []byte) {
			t.Helper()
			watchertest.InPlace(t, path, watchertest.Content(t, "10.0.0.2"))
		}},
		// The pause itself is proven with a fake clock in TestWatcher_partialWrite;
		// here the two writes come back to back.
		{name: "inplace_two_writes", write: func(t *testing.T, path string, _ []byte) {
			t.Helper()
			pause := make(chan struct{})
			close(pause)
			watchertest.InPlacePartial(t, path, watchertest.Content(t, "10.0.0.2"), 10, pause)
		}},
		{name: "delete_create", write: func(t *testing.T, path string, _ []byte) {
			t.Helper()
			watchertest.DeleteCreate(t, path, watchertest.Content(t, "10.0.0.2"))
		}},
		{name: "no_dns", write: func(t *testing.T, path string, old []byte) {
			t.Helper()
			watchertest.Rename(t, path, watchertest.NoDNS(t, old))
		}},
		{name: "wipe_dns", write: func(t *testing.T, path string, old []byte) {
			t.Helper()
			watchertest.InPlace(t, path, watchertest.WipeDNS(t, old))
		}},
		{name: "symlink", write: func(t *testing.T, path string, _ []byte) {
			t.Helper()
			target := filepath.Join(t.TempDir(), "stub-resolv.conf")
			watchertest.Symlink(t, path, target, watchertest.Content(t, "127.0.0.53"))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "resolv.conf")
			old := watchertest.Content(t, "10.0.0.1")
			require.NoError(t, os.WriteFile(path, old, 0o600))
			w := startReal(t, path)

			tt.write(t, path, old)

			require.Eventually(t, func() bool {
				select {
				case <-w.Signals():
					return true
				default:
					return false
				}
			}, eventually, tick)
		})
	}
}

// REQ-3: the helper's content transformations do what the skill says.
func TestWatchertest_content(t *testing.T) {
	t.Parallel()
	old := watchertest.Content(t, "10.0.0.1", "10.0.0.2")

	require.Equal(t, "search corp.example\nnameserver 10.0.0.1\nnameserver 10.0.0.2\n", string(watchertest.NoDNS(t, old)))
	require.Equal(t, "search example.com\n", string(watchertest.WipeDNS(t, old)))
}
