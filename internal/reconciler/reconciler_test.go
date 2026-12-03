package reconciler_test

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/reconciler"
)

var errInjected = errors.New("injected")

const checkInterval = 30 * time.Second

func obs(status dns.SyncStatus, gen uint64) dns.Observation {
	return dns.Observation{Status: status, Desired: dns.State{Generation: gen}, FileExists: true}
}

func external(o dns.Observation) dns.Observation {
	o.ExternalChange = true

	return o
}

// fakeService returns scripted observations and records the reapplies.
type fakeService struct {
	mu        sync.Mutex
	observed  dns.Observation // what Observe returns
	reapplied dns.Observation // what Reapply returns
	reapplyFn func() error    // optional error for Reapply
	writesErr error           // what CheckWrites returns
	reapplyAt []time.Time     // when Reapply ran
	observeAt []time.Time     // when Observe ran
}

func (s *fakeService) Observe(context.Context) (dns.Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.observeAt = append(s.observeAt, time.Now())

	return s.observed, nil
}

func (s *fakeService) Reapply(context.Context) (dns.Observation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reapplyAt = append(s.reapplyAt, time.Now())
	if s.reapplyFn != nil {
		if err := s.reapplyFn(); err != nil {
			return dns.Observation{}, err
		}
	}

	return s.reapplied, nil
}

func (s *fakeService) CheckWrites(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.writesErr
}

func (s *fakeService) set(f func(s *fakeService)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

func (s *fakeService) reapplies() []time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()

	return append([]time.Time(nil), s.reapplyAt...)
}

type fakeHealth struct {
	mu      sync.Mutex
	history []bool
}

func (h *fakeHealth) SetWriteServing(serving bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.history = append(h.history, serving)
}

func (h *fakeHealth) last() (bool, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.history) == 0 {
		return false, false
	}

	return h.history[len(h.history)-1], true
}

// countWarn counts Warn records.
type countWarn struct {
	mu   sync.Mutex
	warn int
}

func (*countWarn) Enabled(context.Context, slog.Level) bool { return true }

func (c *countWarn) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.Level == slog.LevelWarn {
		c.warn++
	}

	return nil
}

func (c *countWarn) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *countWarn) WithGroup(string) slog.Handler      { return c }

func (c *countWarn) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.warn
}

type harness struct {
	svc     *fakeService
	health  *fakeHealth
	log     *countWarn
	signals chan struct{}
	cancel  context.CancelFunc
	wait    func() error
}

// run starts a Reconciler inside the current synctest bubble and lets it
// settle.
func run(t *testing.T, policy reconciler.Policy, svc *fakeService) *harness {
	t.Helper()
	h := &harness{svc: svc, health: &fakeHealth{}, log: &countWarn{}, signals: make(chan struct{}, 1)}
	r, err := reconciler.New(reconciler.Config{Policy: policy, CheckInterval: checkInterval},
		svc, h.health, h.signals, time.Now, slog.New(h.log))
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	h.cancel, h.wait = cancel, sync.OnceValue(func() error { return <-done })
	t.Cleanup(func() {
		cancel()
		_ = h.wait()
	})
	synctest.Wait()

	return h
}

func (h *harness) signal() {
	h.signals <- struct{}{}
	synctest.Wait()
}

// gaps returns the intervals between consecutive times.
func gaps(ts []time.Time) []time.Duration {
	var out []time.Duration
	for i := 1; i < len(ts); i++ {
		out = append(out, ts[i].Sub(ts[i-1]))
	}

	return out
}

// REQ-4: report never touches the file, however long the drift lasts.
func TestReconciler_report(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{observed: obs(dns.StatusInSync, 1)}
		h := run(t, reconciler.PolicyReport, svc)

		svc.set(func(s *fakeService) { s.observed = external(obs(dns.StatusDrifted, 1)) })
		h.signal()
		time.Sleep(time.Hour)

		assert.Empty(t, svc.reapplies())
	})
}

// REQ-4: enforce reapplies a drifted or deleted file after the first
// backoff delay (1 s).
func TestReconciler_enforce(t *testing.T) {
	t.Parallel()
	missing := external(obs(dns.StatusUnknown, 1))
	missing.FileExists = false
	for name, drift := range map[string]dns.Observation{
		"drifted": external(obs(dns.StatusDrifted, 1)),
		"deleted": missing,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				svc := &fakeService{observed: obs(dns.StatusInSync, 1), reapplied: obs(dns.StatusInSync, 1)}
				h := run(t, reconciler.PolicyEnforce, svc)
				svc.set(func(s *fakeService) { s.observed = drift })
				h.signal()

				time.Sleep(time.Second - time.Millisecond)
				synctest.Wait()
				assert.Empty(t, svc.reapplies())
				time.Sleep(time.Millisecond)
				synctest.Wait()
				assert.Len(t, svc.reapplies(), 1)
			})
		})
	}
}

// REQ-4: a file rewritten again and again is reapplied with growing
// delays (1, 2, 4, 8 s), a Warn with the counter from the second time on,
// and the backoff resets after 5 minutes without external changes. The
// identical_content case is the same at this level: the service records a
// change by fingerprint, so the reconciler sees ExternalChange either way.
func TestReconciler_enforceBackoff(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"different_content", "identical_content"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				svc := &fakeService{observed: obs(dns.StatusInSync, 1), reapplied: obs(dns.StatusInSync, 1)}
				h := run(t, reconciler.PolicyEnforce, svc)
				svc.set(func(s *fakeService) { s.observed = external(obs(dns.StatusDrifted, 1)) })

				signalled := make([]time.Time, 0, 5)
				for range 5 {
					signalled = append(signalled, time.Now())
					h.signal() // DHCP rewrote the file again
					time.Sleep(time.Minute)
					synctest.Wait()
				}

				ts := svc.reapplies()
				require.Len(t, ts, 5)
				delays := make([]time.Duration, 0, len(ts))
				for i := range ts {
					delays = append(delays, ts[i].Sub(signalled[i]))
				}
				assert.Equal(t, []time.Duration{
					time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second,
				}, delays)
				assert.GreaterOrEqual(t, h.log.count(), 4, "Warn with the counter from the second reapply")
			})
		})
	}

	t.Run("delays_grow", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// Reapply never fixes the file: the reconciler keeps retrying.
			svc := &fakeService{observed: obs(dns.StatusInSync, 1), reapplied: obs(dns.StatusDrifted, 1)}
			h := run(t, reconciler.PolicyEnforce, svc)
			svc.set(func(s *fakeService) { s.observed = external(obs(dns.StatusDrifted, 1)) })
			start := time.Now()
			h.signal()

			time.Sleep(10*time.Minute + time.Second)
			synctest.Wait()

			ts := svc.reapplies()
			require.GreaterOrEqual(t, len(ts), 6)
			assert.Equal(t, time.Second, ts[0].Sub(start))
			assert.Equal(t, []time.Duration{
				2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
			}, gaps(ts)[:5])
			for _, g := range gaps(ts) {
				assert.LessOrEqual(t, g, 5*time.Minute, "capped at 5 minutes")
			}
		})
	})

	t.Run("reset_after_quiet", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			svc := &fakeService{observed: obs(dns.StatusInSync, 1), reapplied: obs(dns.StatusInSync, 1)}
			h := run(t, reconciler.PolicyEnforce, svc)
			svc.set(func(s *fakeService) { s.observed = external(obs(dns.StatusDrifted, 1)) })
			for range 3 {
				h.signal()
				time.Sleep(10 * time.Second) // delays 1, 2, 4 s: grows
			}
			time.Sleep(5 * time.Minute) // quiet
			before := len(svc.reapplies())
			signalAt := time.Now()
			h.signal()
			time.Sleep(time.Second)
			synctest.Wait()

			ts := svc.reapplies()
			require.Len(t, ts, before+1)
			assert.Equal(t, time.Second, ts[len(ts)-1].Sub(signalAt), "back to the base delay")
		})
	})
}

// REQ-4, REQ-9: a symlink that appears while waiting for the backoff is
// not written: Reapply re-checks under the lock, and nothing is scheduled
// after it reports UNMANAGED.
func TestReconciler_symlinkDuringBackoff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{observed: obs(dns.StatusInSync, 1), reapplied: obs(dns.StatusUnmanaged, 1)}
		h := run(t, reconciler.PolicyEnforce, svc)
		svc.set(func(s *fakeService) { s.observed = external(obs(dns.StatusDrifted, 1)) })
		h.signal()
		svc.set(func(s *fakeService) { s.observed = external(obs(dns.StatusUnmanaged, 1)) })
		h.signal()

		time.Sleep(time.Hour)
		synctest.Wait()

		assert.Len(t, svc.reapplies(), 1, "one check under the lock, then nothing")
	})
}

// REQ-4: while desired is not set, enforce applies nothing.
func TestReconciler_generationZero(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{observed: obs(dns.StatusUnknown, 0)}
		h := run(t, reconciler.PolicyEnforce, svc)
		svc.set(func(s *fakeService) { s.observed = external(obs(dns.StatusUnknown, 0)) })
		h.signal()

		time.Sleep(time.Hour)

		assert.Empty(t, svc.reapplies())
	})
}

// REQ-2, REQ-6: a failed apply of our own is retried under report too,
// with backoff, until it succeeds.
func TestReconciler_retryApply(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pending := obs(dns.StatusDrifted, 2)
		pending.ApplyPending = true
		failures := 3
		svc := &fakeService{observed: obs(dns.StatusInSync, 1), reapplied: obs(dns.StatusInSync, 2)}
		svc.reapplyFn = func() error {
			if failures > 0 {
				failures--

				return errInjected
			}

			return nil
		}
		h := run(t, reconciler.PolicyReport, svc)
		svc.set(func(s *fakeService) { s.observed = pending })
		start := time.Now()
		h.signal()

		time.Sleep(time.Hour)
		synctest.Wait()

		ts := svc.reapplies()
		require.Len(t, ts, 4, "three failures, then success, then nothing")
		assert.Equal(t, time.Second, ts[0].Sub(start))
		assert.Equal(t, []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}, gaps(ts))
	})
}

// REQ-4, Q7: at startup a committed desired state the file does not match
// is applied once, even under report; then report leaves the file alone.
func TestReconciler_startWithDrift(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		obs  dns.Observation
		want int
	}{
		{name: "drifted", obs: obs(dns.StatusDrifted, 3), want: 1},
		{name: "in_sync", obs: obs(dns.StatusInSync, 3), want: 0},
		{name: "unmanaged", obs: obs(dns.StatusUnmanaged, 3), want: 0},
		{name: "generation_zero", obs: obs(dns.StatusUnknown, 0), want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				svc := &fakeService{observed: tt.obs, reapplied: obs(dns.StatusInSync, 3)}
				h := run(t, reconciler.PolicyReport, svc)
				svc.set(func(s *fakeService) { s.observed = external(obs(dns.StatusDrifted, 3)) })
				h.signal()

				time.Sleep(time.Hour)

				assert.Len(t, svc.reapplies(), tt.want)
			})
		})
	}
}

// REQ-6: write health follows CheckWrites, at startup and every interval.
func TestReconciler_writeHealth(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{observed: obs(dns.StatusInSync, 1), writesErr: dns.ErrBackupUnavailable}
		h := run(t, reconciler.PolicyReport, svc)

		serving, ok := h.health.last()
		require.True(t, ok)
		assert.False(t, serving)

		svc.set(func(s *fakeService) { s.writesErr = nil })
		time.Sleep(checkInterval)
		synctest.Wait()

		serving, _ = h.health.last()
		assert.True(t, serving)
	})
}

// Every goroutine stops on cancel; a closed signal channel is an error.
func TestReconciler_stop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := run(t, reconciler.PolicyReport, &fakeService{})
		h.cancel()
		require.NoError(t, h.wait())
	})
	synctest.Test(t, func(t *testing.T) {
		h := run(t, reconciler.PolicyReport, &fakeService{})
		close(h.signals)
		require.Error(t, h.wait())
	})
}

func TestNew_unknownPolicy(t *testing.T) {
	t.Parallel()
	_, err := reconciler.New(reconciler.Config{Policy: "fight"}, &fakeService{}, &fakeHealth{},
		nil, time.Now, slog.New(slog.DiscardHandler))

	require.Error(t, err)
}
