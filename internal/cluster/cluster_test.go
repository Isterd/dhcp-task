package cluster_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/cluster"
	"github.com/yadro/dnsmgr/internal/dns"
)

var errDown = errors.New("peer down")

const (
	nodeA = "ctrl-a"
	srv1  = "10.0.0.1"
)

func state(gen uint64, servers ...string) dns.State {
	st := dns.State{Generation: gen, NodeID: nodeA}
	for _, s := range servers {
		st.Servers = append(st.Servers, netip.MustParseAddr(s))
	}

	return st
}

// logs records messages by level.
type logs struct {
	mu   sync.Mutex
	msgs map[slog.Level][]string
}

func newLogs() *logs { return &logs{msgs: map[slog.Level][]string{}} }

func (*logs) Enabled(context.Context, slog.Level) bool { return true }

func (l *logs) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.msgs[r.Level] = append(l.msgs[r.Level], r.Message)

	return nil
}

func (l *logs) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *logs) WithGroup(string) slog.Handler      { return l }

func (l *logs) at(level slog.Level) []string {
	l.mu.Lock()
	defer l.mu.Unlock()

	return slices.Clone(l.msgs[level])
}

// fakeService plays dns.Service for the cluster: it keeps a state and
// counts adopts.
type fakeService struct {
	mu        sync.Mutex
	st        dns.State
	writeErr  error
	adoptErrs []error
	adopts    int
	released  bool
	bootstrap int
	events    *[]string
}

func (f *fakeService) Add(_ context.Context, servers []string) (dns.Observation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.note("write")

	if f.writeErr != nil && !errors.Is(f.writeErr, dns.ErrApply) {
		return dns.Observation{Desired: f.st}, f.writeErr
	}

	f.st = state(f.st.Generation+1, servers...)

	return dns.Observation{Desired: f.st}, f.writeErr
}

func (f *fakeService) Remove(ctx context.Context, servers []string) (dns.Observation, error) {
	return f.Add(ctx, servers)
}

func (f *fakeService) Snapshot() dns.State {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.st.Clone()
}

func (f *fakeService) Generation() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.st.Generation
}

func (f *fakeService) Adopt(_ context.Context, st dns.State) (dns.Observation, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.adopts++

	if len(f.adoptErrs) > 0 {
		err := f.adoptErrs[0]
		f.adoptErrs = f.adoptErrs[1:]

		if err != nil {
			return dns.Observation{}, err
		}
	}

	if st.Generation <= f.st.Generation {
		return dns.Observation{}, fmt.Errorf("adopt: %w", dns.ErrNotNewer)
	}

	f.st = st

	return dns.Observation{Desired: st}, nil
}

func (f *fakeService) Bootstrap(context.Context) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.bootstrap++
}

func (f *fakeService) ReleaseWrites() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.released = true
}

func (f *fakeService) note(e string) {
	if f.events != nil {
		*f.events = append(*f.events, e)
	}
}

func (f *fakeService) isReleased() bool {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.released
}

func (f *fakeService) current() dns.State {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.st
}

// fakePeer is a follower or primary reached over the network.
type fakePeer struct {
	mu      sync.Mutex
	id      string
	down    bool
	delay   time.Duration
	role    cluster.Role
	st      dns.State
	pushed  []dns.State
	pushErr error
	gets    int
	events  *[]string
	// afterGet runs once the answer is taken, before it reaches the caller.
	afterGet func()
}

func (p *fakePeer) NodeID() string { return p.id }

func (p *fakePeer) Push(ctx context.Context, st dns.State) (cluster.PushResult, error) {
	p.mu.Lock()
	down := p.down
	delay := p.delay
	p.mu.Unlock()

	if delay > 0 {
		select {
		case <-ctx.Done():
			return cluster.PushResult{}, fmt.Errorf("push: %w", ctx.Err())
		case <-time.After(delay):
		}
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.events != nil {
		*p.events = append(*p.events, "push")
	}

	switch {
	case down:
		return cluster.PushResult{}, errDown
	case p.pushErr != nil:
		return cluster.PushResult{}, p.pushErr
	}

	p.pushed = append(p.pushed, st)
	if st.Generation <= p.st.Generation {
		return cluster.PushResult{LocalGeneration: p.st.Generation}, nil
	}

	p.st = st

	return cluster.PushResult{Accepted: true, LocalGeneration: st.Generation}, nil
}

func (p *fakePeer) GetState(context.Context) (cluster.Remote, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.gets++

	if p.down {
		return cluster.Remote{}, errDown
	}

	r := cluster.Remote{NodeID: p.id, Role: p.role, State: p.st}
	if p.afterGet != nil {
		p.afterGet()
	}

	return r, nil
}

func (p *fakePeer) setDown(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.down = down
}

func (p *fakePeer) pushes() []dns.State {
	p.mu.Lock()
	defer p.mu.Unlock()

	return slices.Clone(p.pushed)
}

func follower(id string, st dns.State) *fakePeer {
	return &fakePeer{id: id, role: cluster.RoleFollower, st: st}
}

func replicator(svc *fakeService, l *logs, peers ...*fakePeer) *cluster.Replicator {
	ps := make([]cluster.Peer, 0, len(peers))
	for _, p := range peers {
		ps = append(ps, p)
	}

	return cluster.NewReplicator(svc, ps, 2*time.Second, slog.New(l))
}

func TestReplicator_pushesCommitted(t *testing.T) {
	t.Parallel()

	svc := &fakeService{st: state(1, srv1)}
	b := follower("ctrl-b", state(1, srv1))
	c := follower("ctrl-c", state(1, srv1))

	o, err := replicator(svc, newLogs(), b, c).Add(t.Context(), []string{"10.0.0.2"})

	require.NoError(t, err)
	assert.Equal(t, []dns.State{o.Desired}, b.pushes())
	assert.Equal(t, []dns.State{o.Desired}, c.pushes())
	assert.Equal(t, uint64(2), b.st.Generation)
}

func TestReplicator_pushBeforeReply(t *testing.T) {
	t.Parallel()

	events := make([]string, 0, 3)
	svc := &fakeService{st: state(1), events: &events}
	b := follower("ctrl-b", state(1))
	b.events = &events

	_, err := replicator(svc, newLogs(), b).Remove(t.Context(), []string{srv1})

	require.NoError(t, err)

	events = append(events, "reply")
	assert.Equal(t, []string{"write", "push", "reply"}, events)
}

func TestReplicator_peerDown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{st: state(1)}
		down := follower("ctrl-b", state(1))
		down.setDown(true)

		slow := follower("ctrl-c", state(1))
		slow.delay = time.Minute

		l := newLogs()

		_, err := replicator(svc, l, down, slow).Add(t.Context(), []string{srv1})

		require.NoError(t, err, "a follower never fails the primary's write")
		assert.Equal(
			t,
			[]string{"follower did not take the state", "follower did not take the state"},
			l.at(slog.LevelWarn),
		)
	})
}

func TestReplicator_afterApplyFailed(t *testing.T) {
	t.Parallel()

	svc := &fakeService{st: state(1), writeErr: &dns.ApplyError{Generation: 2, Err: errDown}}
	b := follower("ctrl-b", state(1))

	_, err := replicator(svc, newLogs(), b).Add(t.Context(), []string{srv1})

	require.ErrorIs(t, err, dns.ErrApply)
	assert.Len(t, b.pushes(), 1, "a committed change is pushed even if resolv.conf failed")
}

func TestReplicator_notCommitted(t *testing.T) {
	t.Parallel()

	for _, werr := range []error{dns.ErrBackupUnavailable, dns.ErrServerAlreadyExists, dns.ErrPrimaryUnavailable} {
		t.Run(werr.Error(), func(t *testing.T) {
			t.Parallel()

			svc := &fakeService{st: state(1), writeErr: werr}
			b := follower("ctrl-b", state(1))

			_, err := replicator(svc, newLogs(), b).Add(t.Context(), []string{srv1})

			require.ErrorIs(t, err, werr)
			assert.Empty(t, b.pushes())
		})
	}
}

func TestReplicator_followerAhead(t *testing.T) {
	t.Parallel()

	t.Run("ahead_reported", func(t *testing.T) {
		t.Parallel()

		svc := &fakeService{st: state(1)}
		b := follower("ctrl-b", state(9, "10.0.0.9"))
		l := newLogs()

		_, err := replicator(svc, l, b).Add(t.Context(), []string{srv1})

		require.NoError(t, err)
		assert.Equal(t, []string{"follower is ahead of primary"}, l.at(slog.LevelError))
	})

	t.Run("reordered_push_not_reported", func(t *testing.T) {
		t.Parallel()

		svc := &fakeService{st: state(3, "10.0.0.3")}
		b := follower("ctrl-b", state(3, "10.0.0.3"))
		l := newLogs()

		// The push of generation 2 arrives after generation 3 was taken.
		replicator(svc, l, b).Push(t.Context(), state(2, "10.0.0.2"))

		assert.Empty(t, l.at(slog.LevelError))
		assert.Equal(t, uint64(3), b.st.Generation)
	})
}

func runFollower(t *testing.T, svc *fakeService, primary *fakePeer, l *logs) func() {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	f := cluster.NewFollower(svc, primary, 10*time.Second, 2*time.Second, slog.New(l))
	done := make(chan error)

	go func() { done <- f.Run(ctx) }()

	return func() {
		cancel()
		assert.NoError(t, <-done)
	}
}

func TestFollower_catchUp(t *testing.T) {
	t.Parallel()

	t.Run("missed_push", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			svc := &fakeService{st: state(1, srv1)}
			primary := &fakePeer{id: nodeA, role: cluster.RolePrimary, st: state(3, "10.0.0.3")}

			stop := runFollower(t, svc, primary, newLogs())
			defer stop()

			synctest.Wait()
			assert.Equal(t, state(3, "10.0.0.3"), svc.current(), "caught up right after start")

			primary.mu.Lock()
			primary.st = state(4, "10.0.0.4")
			primary.mu.Unlock()

			time.Sleep(10 * time.Second)
			synctest.Wait()
			assert.Equal(t, uint64(4), svc.current().Generation, "and again within sync_interval")
		})
	})

	t.Run("after_error", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			svc := &fakeService{st: state(1), adoptErrs: []error{dns.ErrBackupUnavailable}}
			primary := &fakePeer{id: nodeA, role: cluster.RolePrimary, st: state(3, "10.0.0.3")}
			l := newLogs()

			stop := runFollower(t, svc, primary, l)
			defer stop()

			synctest.Wait()
			assert.Equal(t, uint64(1), svc.current().Generation)
			assert.Equal(t, []string{"cannot take the replicated state"}, l.at(slog.LevelWarn))

			time.Sleep(10 * time.Second)
			synctest.Wait()
			assert.Equal(t, uint64(3), svc.current().Generation)
		})
	})

	t.Run("after_compensation", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// The primary's failed write was compensated: the same servers
			// come with a higher generation.
			svc := &fakeService{st: state(2, srv1)}
			primary := &fakePeer{id: nodeA, role: cluster.RolePrimary, st: state(4, srv1)}

			stop := runFollower(t, svc, primary, newLogs())
			defer stop()

			synctest.Wait()
			assert.Equal(t, state(4, srv1), svc.current())
		})
	})

	t.Run("primary_behind", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			svc := &fakeService{st: state(5, "10.0.0.5")}
			primary := &fakePeer{id: nodeA, role: cluster.RolePrimary, st: state(2, "10.0.0.2")}
			l := newLogs()

			stop := runFollower(t, svc, primary, l)
			defer stop()

			synctest.Wait()
			assert.Equal(t, uint64(5), svc.current().Generation)
			assert.Equal(t, []string{"primary is behind follower"}, l.at(slog.LevelError))
		})
	})

	t.Run("primary_down", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			svc := &fakeService{st: state(1)}
			primary := &fakePeer{id: nodeA, role: cluster.RolePrimary, down: true}
			l := newLogs()

			stop := runFollower(t, svc, primary, l)
			defer stop()

			synctest.Wait()
			assert.Zero(t, svc.adopts)
			assert.Empty(t, l.at(slog.LevelWarn), "an unreachable primary is not a warning on every tick")
		})
	})

	t.Run("stops_on_cancel", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			primary := &fakePeer{id: nodeA, role: cluster.RolePrimary}
			stop := runFollower(t, &fakeService{}, primary, newLogs())

			synctest.Wait()
			stop()
		})
	})
}

func startup(svc *fakeService, l *logs, cfg cluster.StartupConfig, peers ...*fakePeer) *cluster.Startup {
	ps := make([]cluster.Peer, 0, len(peers))
	for _, p := range peers {
		ps = append(ps, p)
	}

	if cfg.Timeout == 0 {
		cfg.Timeout = 30 * time.Second
	}

	cfg.CallTimeout = 2 * time.Second
	cfg.Retry = 10 * time.Second

	return cluster.NewStartup(svc, ps, cfg, slog.New(l))
}

func TestStartup_adoptsNewest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		own  dns.State
	}{
		{name: "old_backup", own: state(2, "10.0.0.2")},
		{name: "primary_empty", own: dns.State{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				svc := &fakeService{st: tt.own}
				b := follower("ctrl-b", state(5, "10.0.0.5"))
				c := follower("ctrl-c", state(4, "10.0.0.4"))

				err := startup(svc, newLogs(), cluster.StartupConfig{Bootstrap: true}, b, c).Run(t.Context())

				require.NoError(t, err)
				assert.Equal(t, state(5, "10.0.0.5"), svc.current())
				assert.True(t, svc.isReleased())
				assert.Zero(t, svc.bootstrap, "a follower had a state: nothing to import")
			})
		})
	}
}

func TestStartup_timeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{st: state(2, "10.0.0.2")}
		b := follower("ctrl-b", dns.State{})
		b.setDown(true)

		l := newLogs()
		start := time.Now()

		err := startup(svc, l, cluster.StartupConfig{Bootstrap: true}, b).Run(t.Context())

		require.NoError(t, err)
		assert.Equal(t, 30*time.Second, time.Since(start))
		assert.True(t, svc.isReleased())
		assert.Equal(t, []string{"startup without followers"}, l.at(slog.LevelWarn))
		assert.Equal(t, 1, svc.bootstrap, "no follower answered: the own file may be imported")
		assert.Greater(t, b.gets, 1, "an unreachable follower is asked again")
	})
}

func TestStartup_lateFollower(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{st: state(2)}
		b := follower("ctrl-b", state(6, "10.0.0.6"))
		b.setDown(true)

		go func() {
			time.Sleep(5 * time.Second)
			b.setDown(false)
		}()

		err := startup(svc, newLogs(), cluster.StartupConfig{}, b).Run(t.Context())

		require.NoError(t, err)
		assert.Equal(t, uint64(6), svc.current().Generation)
	})
}

func TestStartup_adoptFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{
			st:        state(2),
			adoptErrs: []error{dns.ErrBackupUnavailable, dns.ErrBackupUnavailable},
		}
		b := follower("ctrl-b", state(6, "10.0.0.6"))
		done := make(chan error)

		go func() { done <- startup(svc, newLogs(), cluster.StartupConfig{}, b).Run(t.Context()) }()

		time.Sleep(time.Minute)
		synctest.Wait()
		assert.True(t, svc.isReleased(), "released after the third adopt")
		require.NoError(t, <-done)
		assert.Equal(t, 3, svc.adopts)
		assert.Equal(t, uint64(6), svc.current().Generation)
	})
}

func TestStartup_gateClosed(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{st: state(2), adoptErrs: []error{dns.ErrBackupUnavailable}}
		b := follower("ctrl-b", state(6, "10.0.0.6"))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)

		go func() { done <- startup(svc, newLogs(), cluster.StartupConfig{Timeout: time.Second}, b).Run(ctx) }()

		time.Sleep(5 * time.Second)
		synctest.Wait()
		assert.False(t, svc.isReleased(), "a newer state is never dropped for the timeout")

		cancel()
		require.NoError(t, <-done)
		assert.False(t, svc.isReleased())
	})
}

func TestStartup_canceled(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{st: state(2)}
		b := follower("ctrl-b", dns.State{})
		b.setDown(true)

		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)

		go func() { done <- startup(svc, newLogs(), cluster.StartupConfig{}, b).Run(ctx) }()

		time.Sleep(time.Second)
		cancel()
		require.NoError(t, <-done)
		assert.False(t, svc.isReleased(), "a stop during the poll does not open writes")
	})
}

func TestStartup_peerNotFollower(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{st: state(2)}
		other := &fakePeer{id: "ctrl-b", role: cluster.RolePrimary, st: state(9, "10.0.0.9")}
		l := newLogs()

		err := startup(svc, l, cluster.StartupConfig{}, other).Run(t.Context())

		require.NoError(t, err)
		assert.Equal(t, uint64(2), svc.current().Generation, "another primary's state is not taken")
		assert.Equal(t, []string{"peer is not a follower"}, l.at(slog.LevelError))
	})
}

// A push that lands between the catch-up question and its answer makes the
// answer older than this node: a race, not a primary that is behind.
func TestFollower_pushDuringCatchUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{st: state(2)}
		primary := &fakePeer{id: nodeA, role: cluster.RolePrimary, st: state(3, "10.0.0.3")}
		primary.afterGet = func() {
			primary.afterGet = nil

			_, _ = svc.Adopt(t.Context(), state(4, "10.0.0.4"))
		}

		l := newLogs()

		stop := runFollower(t, svc, primary, l)
		defer stop()

		synctest.Wait()
		assert.Equal(t, uint64(4), svc.current().Generation)
		assert.Empty(t, l.at(slog.LevelError))
	})
}

func TestFollower_peerNotPrimary(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		svc := &fakeService{st: state(1)}
		other := follower("ctrl-c", state(9, "10.0.0.9"))
		l := newLogs()

		stop := runFollower(t, svc, other, l)
		defer stop()

		synctest.Wait()
		assert.Zero(t, svc.adopts, "only the primary's state is taken")
		assert.Equal(t, []string{"peer is not a primary"}, l.at(slog.LevelError))
	})
}

// A second primary refuses pushes: that is a split brain, not a follower
// that is down.
func TestReplicator_peerNotFollower(t *testing.T) {
	t.Parallel()

	svc := &fakeService{st: state(1)}
	other := follower("ctrl-b", state(1))
	other.pushErr = fmt.Errorf("push: %w", dns.ErrNotPrimary)
	l := newLogs()

	_, err := replicator(svc, l, other).Add(t.Context(), []string{srv1})

	require.NoError(t, err)
	assert.Equal(t, []string{"peer is not a follower"}, l.at(slog.LevelError))
	assert.Empty(t, l.at(slog.LevelWarn))
}

func TestStartup_sameGeneration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		own      dns.State
		remotes  []dns.State
		wantOpen bool
	}{
		{name: "matching", own: state(5, srv1), remotes: []dns.State{state(5, srv1)}, wantOpen: true},
		{name: "empty_intent_conflict", own: dns.State{Generation: 5, ApplyEmpty: true}, remotes: []dns.State{state(5)}},
		{name: "local_conflict", own: state(5, srv1), remotes: []dns.State{state(5, "10.0.0.2")}},
		{name: "peer_conflict", own: state(1, srv1), remotes: []dns.State{state(5, srv1), state(5, "10.0.0.2")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				svc := &fakeService{st: tt.own}

				var peers []*fakePeer
				for i, st := range tt.remotes {
					peers = append(peers, follower(fmt.Sprintf("peer-%d", i), st))
				}

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()

				done := make(chan error, 1)
				go func() { done <- startup(svc, newLogs(), cluster.StartupConfig{}, peers...).Run(ctx) }()

				synctest.Wait()

				assert.Equal(t, tt.wantOpen, svc.isReleased())

				if !tt.wantOpen {
					assert.Equal(t, tt.own, svc.current())
				}

				cancel()
				require.NoError(t, <-done)
			})
		})
	}
}
