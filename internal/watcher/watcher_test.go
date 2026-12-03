package watcher_test

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/watcher"
)

const (
	dir      = "/fake/etc"
	path     = dir + "/resolv.conf"
	debounce = 200 * time.Millisecond
	rescan   = 30 * time.Second
)

var errInjected = errors.New("injected")

// fakeSource is an in-memory Source driven by the test.
type fakeSource struct {
	events chan fsnotify.Event
	errs   chan error

	mu      sync.Mutex
	adds    int
	addErrs []error // returned by the first len(addErrs) Add calls
	removes int
}

func newFakeSource() *fakeSource {
	return &fakeSource{events: make(chan fsnotify.Event), errs: make(chan error)}
}

func (s *fakeSource) Add(string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adds++
	if s.adds <= len(s.addErrs) {
		return s.addErrs[s.adds-1]
	}

	return nil
}

func (s *fakeSource) Remove(string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removes++

	return nil
}

func (s *fakeSource) Events() <-chan fsnotify.Event { return s.events }
func (s *fakeSource) Errors() <-chan error          { return s.errs }
func (*fakeSource) Close() error                    { return nil }

func (s *fakeSource) addCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.adds
}

// harness runs a Watcher on a fake source inside a synctest bubble.
type harness struct {
	src    *fakeSource
	w      *watcher.Watcher
	cancel context.CancelFunc
	// wait returns Run's result; it blocks until Run returns.
	wait func() error
}

func start(t *testing.T, src *fakeSource) *harness {
	t.Helper()
	w := watcher.New(watcher.Config{Path: path, Debounce: debounce, Rescan: rescan},
		func() (watcher.Source, error) { return src, nil }, slog.New(slog.DiscardHandler))
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	h := &harness{src: src, w: w, cancel: cancel, wait: sync.OnceValue(func() error { return <-done })}
	synctest.Wait()
	t.Cleanup(func() {
		cancel()
		_ = h.wait()
	})

	return h
}

// signals counts the signals pending right now, after the bubble settles.
func (h *harness) signals() int {
	synctest.Wait()
	n := 0
	for {
		select {
		case _, ok := <-h.w.Signals():
			if !ok {
				return n
			}
			n++
		default:
			return n
		}
	}
}

func (h *harness) event(name string, op fsnotify.Op) {
	h.src.events <- fsnotify.Event{Name: name, Op: op}
}

// startDrained starts the watcher and consumes the signal it sends once the
// watch is in place.
func startDrained(t *testing.T) *harness {
	t.Helper()
	h := start(t, newFakeSource())
	require.Equal(t, 1, h.signals(), "one signal once the watch is in place")

	return h
}

// REQ-3: a burst of events gives exactly one signal, one debounce after the
// last event, and none before.
func TestWatcher_debounce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startDrained(t)

		for range 5 {
			h.event(path, fsnotify.Write)
			time.Sleep(debounce / 2)
		}
		assert.Equal(t, 0, h.signals(), "no signal while events keep coming")

		time.Sleep(debounce)
		assert.Equal(t, 1, h.signals())
		time.Sleep(rescan / 2)
		assert.Equal(t, 0, h.signals())
	})
}

// REQ-3: a partial in-place write (truncate, pause shorter than the
// debounce, rest) settles into exactly one signal.
func TestWatcher_partialWrite(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startDrained(t)

		h.event(path, fsnotify.Write) // truncate
		h.event(path, fsnotify.Write) // first half
		time.Sleep(debounce - time.Millisecond)
		assert.Equal(t, 0, h.signals(), "the half-written file must not be signalled")
		h.event(path, fsnotify.Write) // second half
		time.Sleep(debounce)

		assert.Equal(t, 1, h.signals())
	})
}

// REQ-3: events for other names in the directory are ignored.
func TestWatcher_otherNames(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startDrained(t)

		h.event(dir+"/hosts", fsnotify.Write)
		h.event(path+".dhclient-new", fsnotify.Create)
		time.Sleep(2 * debounce)

		assert.Equal(t, 0, h.signals())
	})
}

// REQ-3: an fsnotify error (queue overflow) triggers an immediate rescan.
func TestWatcher_overflow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startDrained(t)

		h.src.errs <- fsnotify.ErrEventOverflow

		assert.Equal(t, 1, h.signals(), "no debounce for a lost-events error")
	})
}

// REQ-3: without any event, a rescan signal comes every rescan interval.
func TestWatcher_rescan(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startDrained(t)

		time.Sleep(rescan - time.Millisecond)
		assert.Equal(t, 0, h.signals())
		time.Sleep(time.Millisecond)
		assert.Equal(t, 1, h.signals())
	})
}

// REQ-2, REQ-3: when the directory disappears the watch is dropped and
// re-installed on a later rescan; a directory missing at start is retried
// the same way.
func TestWatcher_dirRemoved(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		src := newFakeSource()
		src.addErrs = []error{errInjected, errInjected} // missing at start and at the first rescan
		h := start(t, src)
		require.Equal(t, 1, h.signals())

		time.Sleep(rescan)
		assert.Equal(t, 1, h.signals())
		time.Sleep(rescan)
		assert.Equal(t, 1, h.signals())
		require.Equal(t, 3, src.addCalls(), "retried on every rescan until it works")

		h.event(dir, fsnotify.Remove)
		time.Sleep(debounce)
		assert.Equal(t, 1, h.signals(), "losing the directory is signalled")
		time.Sleep(rescan - debounce)
		synctest.Wait()
		assert.Equal(t, 4, src.addCalls(), "re-installed on the next rescan")
		time.Sleep(rescan)
		synctest.Wait()
		assert.Equal(t, 5, src.addCalls(), "re-added on every rescan: fsnotify may drop it silently")
	})
}

// Every goroutine stops on cancel; the signal channel is closed.
func TestWatcher_stop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startDrained(t)

		h.cancel()

		require.NoError(t, h.wait())
		_, ok := <-h.w.Signals()
		assert.False(t, ok)
	})
}

func TestWatcher_sourceClosed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := startDrained(t)

		close(h.src.events)

		require.Error(t, h.wait())
	})
}

func TestWatcher_sourceFails(t *testing.T) {
	t.Parallel()
	w := watcher.New(watcher.Config{Path: filepath.Join(t.TempDir(), "resolv.conf"), Debounce: debounce, Rescan: rescan},
		func() (watcher.Source, error) { return nil, errInjected }, slog.New(slog.DiscardHandler))

	require.ErrorIs(t, w.Run(t.Context()), errInjected)
	_, ok := <-w.Signals()
	assert.False(t, ok)
}
