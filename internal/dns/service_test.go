package dns_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/dns"
	"github.com/yadro/dnsmgr/internal/fsutil/atomicwrite"
	"github.com/yadro/dnsmgr/internal/resolvfile"
	"github.com/yadro/dnsmgr/internal/watcher/watchertest"
)

var errInjected = errors.New("injected")

const (
	srv1   = "10.0.0.1"
	srv2   = "10.0.0.2"
	srv3   = "10.0.0.3"
	opRead = "read"
)

func addrs(ss ...string) []netip.Addr {
	out := make([]netip.Addr, 0, len(ss))
	for _, s := range ss {
		out = append(out, netip.MustParseAddr(s))
	}

	return out
}

// calls is the shared log of store and file calls, for the write order.
type calls struct {
	mu  sync.Mutex
	log []string
}

func (c *calls) add(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.log = append(c.log, s)
}

func (c *calls) get() []string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return slices.Clone(c.log)
}

type fakeStore struct {
	calls    *calls
	onSave   func(cur dns.State, servers []netip.Addr) (dns.State, error)
	onCommit func(cur, next dns.State) (dns.State, error)
	healErr  error
}

func (f *fakeStore) Save(
	_ context.Context,
	cur dns.State,
	servers []netip.Addr,
) (dns.State, error) {
	f.calls.add("save")

	if f.onSave != nil {
		return f.onSave(cur, servers)
	}

	return dns.State{
		Servers: slices.Clone(servers), Generation: cur.Generation + 1,
		ApplyEmpty: len(servers) == 0 && (len(cur.Servers) > 0 || cur.ApplyEmpty),
	}, nil
}

func (f *fakeStore) Commit(_ context.Context, cur, next dns.State) (dns.State, error) {
	f.calls.add("commit")

	if f.onCommit != nil {
		return f.onCommit(cur, next)
	}

	return next, nil
}

func (f *fakeStore) HealBackup(context.Context, dns.State) error { return f.healErr }

type recFile struct {
	inner       dns.ResolvFile
	calls       *calls
	beforeApply func()
	applyErr    error
	readErrAt   int // fail the n-th Read (1-based); 0: never
	reads       int
}

func (r *recFile) Read(ctx context.Context) (dns.FileSnapshot, error) {
	r.calls.add(opRead)

	r.reads++
	if r.reads == r.readErrAt {
		return dns.FileSnapshot{}, errInjected
	}

	return r.inner.Read(ctx) //nolint:wrapcheck // test double
}

func (r *recFile) Apply(
	ctx context.Context,
	base dns.FileSnapshot,
	servers []netip.Addr,
) (dns.Fingerprint, error) {
	r.calls.add("apply")

	if r.beforeApply != nil {
		r.beforeApply()
	}

	if r.applyErr != nil {
		return "", r.applyErr
	}

	return r.inner.Apply(ctx, base, servers) //nolint:wrapcheck // test double
}

type env struct {
	dir   string
	path  string
	calls *calls
	store *fakeStore
	file  *recFile
	cfg   dns.Config
}

func newEnv(t *testing.T, content string) *env {
	t.Helper()
	dir := t.TempDir()

	path := filepath.Join(dir, "resolv.conf")
	if content != "" {
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}

	rf, err := resolvfile.New(
		path,
		resolvfile.ModeAuto,
		atomicwrite.OS{},
		slog.New(slog.DiscardHandler),
	)
	require.NoError(t, err)

	c := &calls{}

	return &env{
		dir: dir, path: path, calls: c,
		store: &fakeStore{calls: c},
		file:  &recFile{inner: rf, calls: c},
		cfg:   dns.Config{MaxServers: 3, BackupRequired: true},
	}
}

func (e *env) service(state dns.State) *dns.Service {
	return dns.New(e.cfg, state, e.store, e.file, time.Now, slog.New(slog.DiscardHandler))
}

func (e *env) read(t *testing.T) string {
	t.Helper()

	b, err := os.ReadFile(e.path)
	require.NoError(t, err)

	return string(b)
}

func gen(n uint64, servers ...string) dns.State {
	return dns.State{Generation: n, Servers: addrs(servers...)}
}

func TestParseServer(t *testing.T) {
	t.Parallel()

	a, _, ok := dns.ParseServer("2001:DB8::1")
	require.True(t, ok)

	b, _, _ := dns.ParseServer("2001:db8::1")
	assert.Equal(t, a, b)

	_, _, ok = dns.ParseServer("fe80::1%eth0")
	assert.True(t, ok)
	_, _, ok = dns.ParseServer("127.0.0.53")
	assert.True(t, ok)

	for _, bad := range []string{"", "foo", "0.0.0.0", "::", "224.0.0.1", "::ffff:1.2.3.4"} {
		_, reason, ok := dns.ParseServer(bad)
		assert.False(t, ok, bad)
		assert.NotEmpty(t, reason, bad)
	}
}

// Every row of the read-flow status table, in precedence order.
func TestService_List(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		setup      func(t *testing.T, e *env)
		state      dns.State
		want       dns.SyncStatus
		reason     string
		fileExists bool
	}{
		{
			name: "unmanaged", state: gen(
				1,
				srv1,
			), want: dns.StatusUnmanaged, reason: "systemd-resolved", fileExists: true,
			setup: func(t *testing.T, e *env) {
				t.Helper()

				target := filepath.Join(e.dir, "systemd/resolve/stub-resolv.conf")
				require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o750))
				watchertest.Symlink(t, e.path, target, watchertest.Content(t, "127.0.0.53"))
			},
		},
		{name: "missing", state: gen(1, srv1), want: dns.StatusUnknown, reason: "not found"},
		{
			name: "unreadable", state: gen(
				1,
				srv1,
			), want: dns.StatusUnknown, reason: "cannot read", fileExists: true,
			setup: func(t *testing.T, e *env) {
				t.Helper()
				require.NoError(t, os.Mkdir(e.path, 0o750))
			},
		},
		{
			name: "generation_zero", state: dns.State{}, want: dns.StatusUnknown, reason: "not set", fileExists: true,
			setup: func(t *testing.T, e *env) {
				t.Helper()
				watchertest.InPlace(t, e.path, watchertest.Content(t, srv1))
			},
		},
		{
			name: "drifted", state: gen(1, "1.1.1.1"), want: dns.StatusDrifted, fileExists: true,
			reason: "file has 10.0.0.1; expected 1.1.1.1",
			setup: func(t *testing.T, e *env) {
				t.Helper()
				watchertest.InPlace(t, e.path, watchertest.Content(t, srv1))
			},
		},
		{
			name: "more_than_maxns", state: gen(1, srv1, srv2, srv3), want: dns.StatusDrifted,
			reason: "10.0.0.4 ignored by glibc (MAXNS=3)", fileExists: true,
			setup: func(t *testing.T, e *env) {
				t.Helper()
				watchertest.InPlace(t, e.path, watchertest.Content(t, srv1, srv2, srv3, "10.0.0.4"))
			},
		},
		{
			name: "garbage", state: gen(
				1,
				srv1,
			), want: dns.StatusDrifted, reason: "malformed line", fileExists: true,
			setup: func(t *testing.T, e *env) {
				t.Helper()
				watchertest.InPlace(t, e.path, []byte("nameserver 10.0.0.1\nnameserver foo\n"))
			},
		},
		{
			name: "in_sync", state: gen(1, srv1), want: dns.StatusInSync, fileExists: true,
			setup: func(t *testing.T, e *env) {
				t.Helper()
				watchertest.InPlace(t, e.path, watchertest.Content(t, srv1))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, "")
			if tt.setup != nil {
				tt.setup(t, e)
			}

			o := e.service(tt.state).List(t.Context())

			assert.Equal(t, tt.want, o.Status)
			assert.Contains(t, o.Reason, tt.reason)
			assert.Equal(t, tt.fileExists, o.FileExists)
			assert.False(t, o.ObservedAt.IsZero())
		})
	}
}

// Add appends in request order, generation +1 once, the file
// gets the servers and keeps everything else.
func TestService_Add(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "# keep me\nsearch example.com\n")
	s := e.service(dns.State{})

	o, err := s.Add(t.Context(), []string{srv1, "2001:DB8::1"})

	require.NoError(t, err)
	assert.Equal(t, addrs(srv1, "2001:db8::1"), o.Desired.Servers)
	assert.Equal(t, uint64(1), o.Desired.Generation)
	assert.Equal(t, dns.StatusInSync, o.Status)
	assert.Equal(
		t,
		"# keep me\nsearch example.com\nnameserver 10.0.0.1\nnameserver 2001:db8::1\n",
		e.read(t),
	)
}

// Rejected requests change nothing.
func TestService_Add_limits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		req  []string
		want error
	}{
		{name: "existing", req: []string{srv2, srv1}, want: dns.ErrServerAlreadyExists},
		{name: "existing_other_case", req: []string{"2001:DB8::1"}, want: dns.ErrServerAlreadyExists},
		{name: "repeated_in_request", req: []string{srv2, srv2}, want: dns.ErrServerAlreadyExists},
		{name: "too_many", req: []string{srv2, srv3}, want: dns.ErrTooManyServers},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, "")
			s := e.service(gen(4, srv1, "2001:db8::1"))

			_, err := s.Add(t.Context(), tt.req)

			require.ErrorIs(t, err, tt.want)
			assert.Equal(t, uint64(4), s.List(t.Context()).Desired.Generation)
			assert.Empty(t, e.calls.get()[1:], "nothing but the final List read")
		})
	}

	t.Run("invalid", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "")
		_, err := e.service(dns.State{}).Add(t.Context(), []string{srv1, "224.0.0.1"})

		var inv *dns.InvalidServerError
		require.ErrorAs(t, err, &inv)
		assert.Equal(t, 1, inv.Index)
	})
}

func TestService_Remove(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	s := e.service(gen(2, srv1, srv2, srv3))

	o, err := s.Remove(t.Context(), []string{srv3, srv1})
	require.NoError(t, err)
	assert.Equal(t, addrs(srv2), o.Desired.Servers)
	assert.Equal(t, uint64(3), o.Desired.Generation)

	_, err = s.Remove(t.Context(), []string{srv2, "10.0.0.9"})
	require.ErrorIs(t, err, dns.ErrServerNotFound)
	_, err = s.Remove(t.Context(), []string{srv2, srv2})

	var inv *dns.InvalidServerError
	require.ErrorAs(t, err, &inv)
	assert.Equal(t, addrs(srv2), s.List(t.Context()).Desired.Servers)

	o, err = s.Remove(t.Context(), []string{srv2})
	require.NoError(t, err)
	assert.Empty(t, o.Desired.Servers, "removing the last server is allowed")
	assert.Empty(t, e.read(t))
}

// Checks, then read, persist, read again, apply, read for the reply.
func TestService_Add_writeOrder(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")

	_, err := e.service(dns.State{}).Add(t.Context(), []string{srv1})

	require.NoError(t, err)
	assert.Equal(t, []string{opRead, "save", opRead, "apply", opRead}, e.calls.get())
}

// A failed persist changes neither memory nor the file.
func TestService_Add_persistFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "nameserver 10.0.0.1\n")
	e.store.onSave = func(
		cur dns.State,
		_ []netip.Addr,
	) (dns.State, error) {
		return cur, errInjected
	}
	s := e.service(gen(1, srv1))

	_, err := s.Add(t.Context(), []string{srv2})

	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, gen(1, srv1).Servers, s.List(t.Context()).Desired.Servers)
	assert.Equal(t, "nameserver 10.0.0.1\n", e.read(t))
	assert.NotContains(t, e.calls.get(), "apply")
}

// An unavailable backup rejects the write; a compensated one leaves
// the state the store reports (old servers, generation +2).
func TestService_Add_backupUnavailable(t *testing.T) {
	t.Parallel()
	t.Run("rejected", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "nameserver 10.0.0.1\n")
		e.store.onSave = func(
			cur dns.State,
			_ []netip.Addr,
		) (dns.State, error) {
			return cur, dns.ErrBackupUnavailable
		}
		s := e.service(gen(1, srv1))

		_, err := s.Add(t.Context(), []string{srv2})

		require.ErrorIs(t, err, dns.ErrBackupUnavailable)
		assert.Equal(t, uint64(1), s.List(t.Context()).Desired.Generation)
	})
	t.Run("compensated", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "nameserver 10.0.0.1\n")
		e.store.onSave = func(cur dns.State, _ []netip.Addr) (dns.State, error) {
			return dns.State{Servers: cur.Servers, Generation: cur.Generation + 2}, dns.ErrBackupUnavailable
		}
		s := e.service(gen(1, srv1))

		_, err := s.Add(t.Context(), []string{srv2})

		require.ErrorIs(t, err, dns.ErrBackupUnavailable)
		got := s.List(t.Context()).Desired
		assert.Equal(t, uint64(3), got.Generation)
		assert.Equal(t, addrs(srv1), got.Servers)
		assert.Equal(t, "nameserver 10.0.0.1\n", e.read(t))
	})
}

// After STATE_CORRUPTED every write is refused until restart.
func TestService_Add_afterStateCorrupted(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.store.onSave = func(
		dns.State,
		[]netip.Addr,
	) (dns.State, error) {
		return dns.State{}, dns.ErrStateCorrupted
	}
	s := e.service(gen(1, srv1))

	_, err := s.Add(t.Context(), []string{srv2})
	require.ErrorIs(t, err, dns.ErrStateCorrupted)

	e.store.onSave = nil
	_, err = s.Remove(t.Context(), []string{srv1})
	require.ErrorIs(t, err, dns.ErrStateCorrupted)
	require.ErrorIs(t, s.CheckWrites(t.Context()), dns.ErrStateCorrupted)
	assert.Equal(t, uint64(1), s.List(t.Context()).Desired.Generation)
}

// A symlinked resolv.conf is reported, and writes are refused before
// desired changes.
func TestService_unmanaged(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	target := filepath.Join(e.dir, "stub")
	watchertest.Symlink(t, e.path, target, watchertest.Content(t, "127.0.0.53"))
	s := e.service(gen(1, srv1))

	_, err := s.Add(t.Context(), []string{srv2})

	require.ErrorIs(t, err, dns.ErrResolvConfUnmanaged)
	assert.NotContains(t, e.calls.get(), "save")
	o := s.List(t.Context())
	assert.Equal(t, dns.StatusUnmanaged, o.Status)
	assert.Equal(t, addrs("127.0.0.53"), o.Applied, "applied is read through the link")
}

// A symlink that appears between persist and apply is not written
// through: APPLY_FAILED, desired committed, the link's target untouched.
func TestService_Add_symlinkRace(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "nameserver 10.0.0.1\n")
	target := filepath.Join(e.dir, "stub")
	e.file.beforeApply = func() {
		watchertest.Symlink(
			t,
			e.path,
			target,
			[]byte("nameserver 127.0.0.53\n"),
		)
	}
	s := e.service(gen(1, srv1))

	_, err := s.Add(t.Context(), []string{srv2})

	require.ErrorIs(t, err, dns.ErrApply)

	b, rerr := os.ReadFile(target)
	require.NoError(t, rerr)
	assert.Equal(t, "nameserver 127.0.0.53\n", string(b))
	assert.Equal(t, uint64(2), s.List(t.Context()).Desired.Generation)
}

// A failed apply keeps desired committed, shows in the
// status and is cleared by the next successful Reapply.
func TestService_Add_applyFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "nameserver 10.0.0.1\n")
	e.file.applyErr = errInjected
	s := e.service(gen(1, srv1))

	_, err := s.Add(t.Context(), []string{srv2})

	var ae *dns.ApplyError
	require.ErrorAs(t, err, &ae)
	require.ErrorIs(t, err, dns.ErrApply)
	assert.Equal(t, uint64(2), ae.Generation)
	o := s.List(t.Context())
	assert.True(t, o.ApplyPending)
	assert.Equal(t, dns.StatusDrifted, o.Status)
	assert.Contains(t, o.Reason, "last apply failed")

	e.file.applyErr = nil
	o, err = s.Reapply(t.Context())
	require.NoError(t, err)
	assert.Equal(t, dns.StatusInSync, o.Status)
	assert.False(t, o.ApplyPending)
}

// An external change still inside the debounce window is recorded
// before our write replaces it.
func TestService_Add_externalChangeBeforeWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "nameserver 10.0.0.1\n")
	s := e.service(gen(1, srv1))
	_, err := s.Observe(t.Context())
	require.NoError(t, err)
	watchertest.Rename(t, e.path, watchertest.Content(t, "192.0.2.9"))

	_, err = s.Add(t.Context(), []string{srv2})

	require.NoError(t, err)
	assert.False(t, s.List(t.Context()).LastExternalChangeAt.IsZero())
}

// A client leaving mid-write does not stop the protocol.
func TestService_Add_ctxCancelledMidWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	e.store.onSave = func(cur dns.State, servers []netip.Addr) (dns.State, error) {
		cancel()

		return dns.State{Servers: servers, Generation: cur.Generation + 1}, nil
	}

	_, err := e.service(dns.State{}).Add(ctx, []string{srv1})

	require.NoError(t, err)
	assert.Equal(t, "nameserver 10.0.0.1\n", e.read(t))
}

// Concurrent writes are serialized and both land.
func TestService_concurrentWrites(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	s := e.service(dns.State{})

	var wg sync.WaitGroup
	for _, a := range []string{srv1, srv2} {
		wg.Go(func() {
			_, err := s.Add(t.Context(), []string{a})
			assert.NoError(t, err)
		})
	}

	wg.Wait()

	o := s.List(t.Context())
	assert.Equal(t, uint64(2), o.Desired.Generation)
	assert.ElementsMatch(t, addrs(srv1, srv2), o.Desired.Servers)
	assert.Equal(t, dns.StatusInSync, o.Status)
}

// Fingerprints. Our own writes are not external; every new external
// content is recorded once, including DHCP rewriting the same old content
// after our reapply, deletion, and a no-DNS lease that keeps IN_SYNC.
func TestService_Observe(t *testing.T) {
	t.Parallel()

	type step struct {
		do       func(t *testing.T, e *env, s *dns.Service)
		external bool
		status   dns.SyncStatus
	}

	observe := func(*testing.T, *env, *dns.Service) {}
	add := func(a string) func(*testing.T, *env, *dns.Service) {
		return func(t *testing.T, _ *env, s *dns.Service) {
			t.Helper()
			_, err := s.Add(t.Context(), []string{a})
			require.NoError(t, err)
		}
	}
	dhcp := func(servers ...string) func(*testing.T, *env, *dns.Service) {
		return func(t *testing.T, e *env, _ *dns.Service) {
			t.Helper()
			watchertest.Rename(t, e.path, watchertest.Content(t, servers...))
		}
	}
	reapply := func(t *testing.T, _ *env, s *dns.Service) {
		t.Helper()
		_, err := s.Reapply(t.Context())
		require.NoError(t, err)
	}

	tests := []struct {
		name  string
		steps []step
	}{
		{name: "own_write", steps: []step{
			{do: observe, status: dns.StatusUnknown},
			{do: add(srv1), status: dns.StatusInSync},
		}},
		{name: "external_after_own", steps: []step{
			{do: observe, status: dns.StatusUnknown},
			{do: add(srv1), status: dns.StatusInSync},
			{do: dhcp("192.0.2.1"), external: true, status: dns.StatusDrifted},
			{do: observe, status: dns.StatusDrifted},
		}},
		{name: "identical_content_after_reapply", steps: []step{
			{do: add(srv1), status: dns.StatusInSync},
			{do: dhcp("192.0.2.1"), external: true, status: dns.StatusDrifted},
			{do: reapply, status: dns.StatusInSync},
			{do: dhcp("192.0.2.1"), external: true, status: dns.StatusDrifted},
		}},
		{name: "no_dns", steps: []step{
			{do: add(srv1), status: dns.StatusInSync},
			{do: func(t *testing.T, e *env, _ *dns.Service) {
				t.Helper()
				watchertest.Rename(t, e.path, watchertest.NoDNS(t, []byte(e.read(t))))
			}, external: true, status: dns.StatusInSync},
		}},
		{name: "deleted", steps: []step{
			{do: add(srv1), status: dns.StatusInSync},
			{do: func(t *testing.T, e *env, _ *dns.Service) {
				t.Helper()
				require.NoError(t, os.Remove(e.path))
			}, external: true, status: dns.StatusUnknown},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, "")

			s := e.service(dns.State{})
			for i, st := range tt.steps {
				st.do(t, e, s)
				o, err := s.Observe(t.Context())
				require.NoError(t, err)
				assert.Equal(t, st.external, o.ExternalChange, "step %d", i)
				assert.Equal(t, st.status, o.Status, "step %d", i)
			}
		})
	}
}

// ListServers during a partial in-place write records nothing; the
// write that settles is recorded once.
func TestService_listDuringPartialWrite(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	s := e.service(dns.State{})
	_, err := s.Add(t.Context(), []string{srv1})
	require.NoError(t, err)

	pause := make(chan struct{})
	done := make(chan struct{})
	content := watchertest.Content(t, "192.0.2.1")

	go func() {
		defer close(done)

		watchertest.InPlacePartial(t, e.path, content, 10, pause)
	}()

	require.Eventually(t, func() bool {
		info, err := os.Stat(e.path)

		return err == nil && info.Size() == 10
	}, 5*time.Second, 10*time.Millisecond)

	assert.Equal(
		t,
		dns.StatusDrifted,
		s.List(t.Context()).Status,
		"GET is honest about the partial file",
	)
	assert.True(t, s.List(t.Context()).LastExternalChangeAt.IsZero(), "GET records nothing")
	close(pause)
	<-done

	o, err := s.Observe(t.Context())
	require.NoError(t, err)
	assert.True(t, o.ExternalChange)
	o, err = s.Observe(t.Context())
	require.NoError(t, err)
	assert.False(t, o.ExternalChange)
}

// Reapply writes only when the file still needs it.
func TestService_Reapply(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		state  dns.State
		setup  func(t *testing.T, e *env)
		writes bool
	}{
		{name: "drifted", state: gen(1, srv1), writes: true, setup: func(t *testing.T, e *env) {
			t.Helper()
			watchertest.InPlace(t, e.path, watchertest.Content(t, "192.0.2.1"))
		}},
		{name: "missing", state: gen(1, srv1), writes: true, setup: func(*testing.T, *env) {}},
		{name: "in_sync", state: gen(1, srv1), setup: func(t *testing.T, e *env) {
			t.Helper()
			watchertest.InPlace(t, e.path, watchertest.Content(t, srv1))
		}},
		{name: "generation_zero", state: dns.State{}, setup: func(t *testing.T, e *env) {
			t.Helper()
			watchertest.InPlace(t, e.path, watchertest.Content(t, "192.0.2.1"))
		}},
		{name: "unmanaged", state: gen(1, srv1), setup: func(t *testing.T, e *env) {
			t.Helper()
			watchertest.Symlink(
				t,
				e.path,
				filepath.Join(e.dir, "stub"),
				watchertest.Content(t, "192.0.2.1"),
			)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, "")
			tt.setup(t, e)

			_, err := e.service(tt.state).Reapply(t.Context())

			require.NoError(t, err)
			assert.Equal(t, tt.writes, slices.Contains(e.calls.get(), "apply"))
		})
	}
}

// CheckWrites accepts writes with an optional backup missing, not
// with a required one.
func TestService_CheckWrites(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	e.store.healErr = dns.ErrBackupUnavailable
	require.ErrorIs(t, e.service(dns.State{}).CheckWrites(t.Context()), dns.ErrBackupUnavailable)

	e.cfg.BackupRequired = false
	require.NoError(t, e.service(dns.State{}).CheckWrites(t.Context()))

	e.store.healErr = dns.ErrStateCorrupted
	s := e.service(dns.State{})
	require.ErrorIs(t, s.CheckWrites(t.Context()), dns.ErrStateCorrupted)

	e.store.healErr = nil

	require.ErrorIs(t, s.CheckWrites(t.Context()), dns.ErrStateCorrupted, "latched")
}

func TestService_Bootstrap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		saveErr error
		want    dns.State
		status  dns.SyncStatus
	}{
		{
			name: "imports", content: "nameserver 10.0.0.1\n# c\nnameserver 10.0.0.2\n",
			want: gen(1, srv1, srv2), status: dns.StatusInSync,
		},
		{name: "empty_file", content: "# nothing\n", want: dns.State{}, status: dns.StatusUnknown},
		{
			name:    "more_than_max",
			content: "nameserver 10.0.0.1\nnameserver 10.0.0.2\nnameserver 10.0.0.3\nnameserver 10.0.0.4\n",
			want:    gen(1, srv1, srv2, srv3), status: dns.StatusDrifted,
		},
		{
			name: "save_fails", content: "nameserver 10.0.0.1\n", saveErr: dns.ErrBackupUnavailable,
			want: dns.State{}, status: dns.StatusUnknown,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			e := newEnv(t, tt.content)
			if tt.saveErr != nil {
				e.store.onSave = func(
					cur dns.State,
					_ []netip.Addr,
				) (dns.State, error) {
					return cur, tt.saveErr
				}
			}

			s := e.service(dns.State{})

			s.Bootstrap(t.Context())

			o := s.List(t.Context())
			assert.Equal(t, tt.want.Generation, o.Desired.Generation)
			assert.Equal(t, tt.want.Servers, o.Desired.Servers)
			assert.Equal(t, tt.status, o.Status)
			assert.Equal(t, tt.content, e.read(t), "bootstrap never writes the file")
			assert.NotContains(t, e.calls.get(), "apply")
		})
	}
}

// The write is refused while the client is still there to see it;
// only from persist on does it run to the end.
func TestService_Add_cancelledBeforePersist(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := e.service(dns.State{}).Add(ctx, []string{srv1})

	require.ErrorIs(t, err, context.Canceled)
	assert.NotContains(t, e.calls.get(), "save")
}

// An empty request is invalid in the domain too.
func TestService_Add_empty(t *testing.T) {
	t.Parallel()
	_, err := newEnv(t, "").service(dns.State{}).Add(t.Context(), nil)

	require.ErrorIs(t, err, dns.ErrNoServers)
}

// A file unreadable after persist is not rendered over:
// APPLY_FAILED with the committed generation, the file untouched.
func TestService_Add_readFailsBeforeApply(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "search keep\nnameserver 10.0.0.1\n")
	e.file.readErrAt = 2
	s := e.service(gen(1, srv1))

	_, err := s.Add(t.Context(), []string{srv2})

	var ae *dns.ApplyError
	require.ErrorAs(t, err, &ae)
	assert.Equal(t, uint64(2), ae.Generation)
	assert.NotContains(t, e.calls.get(), "apply")
	assert.Equal(t, "search keep\nnameserver 10.0.0.1\n", e.read(t))
	assert.True(t, s.List(t.Context()).ApplyPending)
}

// An external write landing during persist is recorded at the
// re-read and rendered over, keeping its other lines.
func TestService_Add_externalDuringPersist(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "nameserver 10.0.0.1\n")
	s := e.service(gen(1, srv1))
	_, err := s.Observe(t.Context())
	require.NoError(t, err)

	e.store.onSave = func(cur dns.State, servers []netip.Addr) (dns.State, error) {
		watchertest.Rename(t, e.path, []byte("search corp\nnameserver 192.0.2.9\n"))

		return dns.State{Servers: servers, Generation: cur.Generation + 1}, nil
	}

	_, err = s.Add(t.Context(), []string{srv2})

	require.NoError(t, err)
	assert.False(t, s.List(t.Context()).LastExternalChangeAt.IsZero())
	assert.Equal(t, "search corp\nnameserver 10.0.0.1\nnameserver 10.0.0.2\n", e.read(t))
	o, err := s.Observe(t.Context())
	require.NoError(t, err)
	assert.False(t, o.ExternalChange)
}

// A symlink whose target cannot be read is still someone else's
// file: UNMANAGED, and writes are refused before desired changes.
func TestService_unmanagedUnreadableTarget(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "")
	require.NoError(t, os.Mkdir(filepath.Join(e.dir, "target-dir"), 0o750))
	require.NoError(t, os.Symlink("target-dir", e.path))
	s := e.service(gen(1, srv1))

	assert.Equal(t, dns.StatusUnmanaged, s.List(t.Context()).Status)
	_, err := s.Add(t.Context(), []string{srv2})
	require.ErrorIs(t, err, dns.ErrResolvConfUnmanaged)
	assert.NotContains(t, e.calls.get(), "save")
	o, err := s.Reapply(t.Context())
	require.NoError(t, err, "not a failure to retry: the file is not ours")
	assert.Equal(t, dns.StatusUnmanaged, o.Status)
}

// Imported content counts as our own, so the startup
// apply-once leaves a drifted import alone; a rolled-back import too.
func TestService_Bootstrap_ownContent(t *testing.T) {
	t.Parallel()

	four := "nameserver 10.0.0.1\nnameserver 10.0.0.2\nnameserver 10.0.0.3\nnameserver 10.0.0.4\n"

	t.Run("more_than_max", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, four)
		s := e.service(dns.State{})
		s.Bootstrap(t.Context())

		o, err := s.Observe(t.Context())

		require.NoError(t, err)
		assert.Equal(t, dns.StatusDrifted, o.Status)
		assert.True(t, o.OwnContent)
	})
	t.Run("rolled_back", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "nameserver 10.0.0.1\n")
		e.store.onSave = func(cur dns.State, _ []netip.Addr) (dns.State, error) {
			return dns.State{Generation: cur.Generation + 2}, dns.ErrBackupUnavailable
		}
		s := e.service(dns.State{})
		s.Bootstrap(t.Context())

		o, err := s.Observe(t.Context())

		require.NoError(t, err)
		assert.Equal(t, uint64(2), o.Desired.Generation)
		assert.True(
			t,
			o.OwnContent,
			"an empty rolled-back import must not wipe the file at startup",
		)
		_, err = s.Reapply(t.Context())
		require.NoError(t, err)
		assert.Equal(
			t,
			"nameserver 10.0.0.1\n",
			e.read(t),
			"an empty desired is never applied automatically",
		)
	})
	t.Run("corrupted", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "nameserver 10.0.0.1\n")
		e.store.onSave = func(
			dns.State,
			[]netip.Addr,
		) (dns.State, error) {
			return dns.State{}, dns.ErrStateCorrupted
		}
		s := e.service(dns.State{})
		s.Bootstrap(t.Context())

		_, err := s.Add(t.Context(), []string{srv2})

		require.ErrorIs(t, err, dns.ErrStateCorrupted)
	})
	t.Run("skips", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "")
		watchertest.Symlink(
			t,
			e.path,
			filepath.Join(e.dir, "stub"),
			[]byte("nameserver 10.0.0.1\n"),
		)
		e.service(dns.State{}).Bootstrap(t.Context())
		e.service(gen(3, srv1)).Bootstrap(t.Context())

		assert.NotContains(t, e.calls.get(), "save")
	})
	t.Run("q7_after_crash", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, "nameserver 192.0.2.1\n")
		o, err := e.service(gen(2, srv1)).Observe(t.Context())

		require.NoError(t, err)
		assert.False(t, o.OwnContent, "a file we never wrote is an unfinished apply")
	})
}

// An explicit remove of every server whose apply failed is
// still finished by the retry; only an automatic wipe is refused.
func TestService_Reapply_removeAllPending(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "nameserver 10.0.0.1\n")
	e.file.applyErr = errInjected
	s := e.service(gen(1, srv1))
	_, err := s.Remove(t.Context(), []string{srv1})
	require.ErrorIs(t, err, dns.ErrApply)

	e.file.applyErr = nil
	o, err := s.Reapply(t.Context())

	require.NoError(t, err)
	assert.Empty(t, e.read(t))
	assert.Equal(t, dns.StatusInSync, o.Status)
}

func TestService_Adopt(t *testing.T) {
	t.Parallel()

	const file = "search corp\nnameserver " + srv1 + "\n"

	remote := dns.State{Generation: 5, Servers: addrs(srv2, srv3), NodeID: "ctrl-a"}

	t.Run("newer", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, file)
		s := e.service(gen(2, srv1))

		o, err := s.Adopt(t.Context(), remote)

		require.NoError(t, err)
		assert.Equal(t, remote, o.Desired, "generation and node come from the primary")
		assert.Equal(t, dns.StatusInSync, o.Status)
		assert.Equal(t, "search corp\nnameserver "+srv2+"\nnameserver "+srv3+"\n", e.read(t))
		assert.Equal(t, []string{opRead, "commit", opRead, "apply", opRead}, e.calls.get())
	})

	refused := []struct {
		name  string
		state dns.State
		want  error
	}{
		{name: "older", state: gen(4, srv2), want: dns.ErrNotNewer},
		{name: "same", state: gen(5, srv2, srv3), want: dns.ErrNotNewer},
		{name: "same_generation_conflict", state: gen(5, srv1), want: dns.ErrStateConflict},
		{name: "too_many_servers", state: gen(6, srv1, srv2, srv3, "10.0.0.4"), want: dns.ErrTooManyServers},
		{name: "duplicate_server", state: gen(6, srv1, srv1)},
		{name: "invalid_server", state: dns.State{Generation: 6, Servers: []netip.Addr{{}}}},
		{name: "invalid_empty_intent", state: dns.State{Generation: 6, ApplyEmpty: true, Servers: addrs(srv1)}},
	}
	for _, tt := range refused {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, file)
			s := e.service(gen(5, srv2, srv3))

			_, err := s.Adopt(t.Context(), tt.state)

			if tt.want == nil {
				var inv *dns.InvalidServerError
				require.ErrorAs(t, err, &inv)
			} else {
				require.ErrorIs(t, err, tt.want)
			}

			assert.Empty(t, e.calls.get(), "a refused state touches nothing")
			assert.Equal(t, uint64(5), s.Generation())
			assert.Equal(t, file, e.read(t))
		})
	}

	t.Run("backup_unavailable", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, file)
		e.store.onCommit = func(cur, _ dns.State) (dns.State, error) {
			return cur, fmt.Errorf("write backup: %w", dns.ErrBackupUnavailable)
		}
		s := e.service(gen(2, srv1))

		_, err := s.Adopt(t.Context(), remote)

		require.ErrorIs(t, err, dns.ErrBackupUnavailable)
		assert.Equal(t, uint64(2), s.Generation(), "a follower never makes a generation of its own")
		assert.Equal(t, file, e.read(t))
	})

	t.Run("apply_failed", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, file)
		e.file.applyErr = errInjected
		s := e.service(gen(2, srv1))

		o, err := s.Adopt(t.Context(), remote)

		require.ErrorIs(t, err, dns.ErrApply)
		assert.Equal(t, uint64(5), o.Desired.Generation, "committed despite the failed apply")
		assert.Equal(t, dns.StatusDrifted, o.Status)
	})

	for _, target := range []string{"target", "missing_target"} {
		t.Run("unmanaged_"+target, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, "")

			if target == "target" {
				require.NoError(t, os.WriteFile(filepath.Join(e.dir, target), []byte(file), 0o600))
			}

			require.NoError(t, os.Symlink(target, e.path))
			s := e.service(gen(2, srv1))

			o, err := s.Adopt(t.Context(), remote)

			require.NoError(t, err)
			assert.Equal(t, uint64(5), o.Desired.Generation)
			assert.Equal(t, dns.StatusUnmanaged, o.Status)
			assert.False(t, o.ApplyPending, "nothing to retry in a file that is not ours")
		})
	}

	t.Run("corrupted", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, file)
		e.store.onSave = func(dns.State, []netip.Addr) (dns.State, error) {
			return dns.State{}, dns.ErrStateCorrupted
		}
		s := e.service(gen(2, srv1))
		_, err := s.Add(t.Context(), []string{srv2})
		require.ErrorIs(t, err, dns.ErrStateCorrupted)

		_, err = s.Adopt(t.Context(), remote)

		require.ErrorIs(t, err, dns.ErrStateCorrupted)
	})
}

// A held primary refuses writes and reports it to the health check, but
// still adopts a newer state from a follower.
func TestService_holdWrites(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "nameserver "+srv1+"\n")
	e.cfg.HoldWrites = true
	s := e.service(gen(2, srv1))

	_, err := s.Add(t.Context(), []string{srv2})
	require.ErrorIs(t, err, dns.ErrPrimaryUnavailable)
	require.ErrorIs(t, s.CheckWrites(t.Context()), dns.ErrPrimaryUnavailable)

	_, err = s.Adopt(t.Context(), gen(3, srv3))
	require.NoError(t, err)

	s.ReleaseWrites()

	require.NoError(t, s.CheckWrites(t.Context()))
	o, err := s.Add(t.Context(), []string{srv2})
	require.NoError(t, err)
	assert.Equal(t, uint64(4), o.Desired.Generation)
}

func TestService_Observe_readError(t *testing.T) {
	t.Parallel()
	e := newEnv(t, "nameserver 10.0.0.1\n")
	e.file.readErrAt = 1
	s := e.service(gen(1, srv1))

	o, err := s.Observe(t.Context())

	require.ErrorIs(t, err, errInjected)
	assert.Equal(t, dns.StatusUnknown, o.Status)
	_, err = s.Observe(t.Context())
	require.NoError(t, err)
}
