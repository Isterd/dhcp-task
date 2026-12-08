//go:build integration

package app

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/yadro/dnsmgr/cmd/dnsmgrd/internal/config"
	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
	dnsmgrv1 "github.com/yadro/dnsmgr/gen/proto/dnsmgr/v1"
)

const (
	eventually = 10 * time.Second
	tick       = 20 * time.Millisecond
)

// testConfig is the embedded default config with every path under root,
// like configs/local.yaml.
func testConfig(t *testing.T, root string) *configv1.Config {
	t.Helper()

	for _, d := range []string{"etc", "backup", "run"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, d), 0o750))
	}

	cfg, err := config.Defaults()
	require.NoError(t, err)

	cfg.NodeId = "test"
	cfg.ResolvConfPath = filepath.Join(root, "etc", "resolv.conf")
	cfg.StateDir = filepath.Join(root, "state")
	cfg.Backup.Dir = filepath.Join(root, "backup")
	cfg.Backup.RequireMountpoint = new(false)
	cfg.Debounce = durationpb.New(20 * time.Millisecond)
	cfg.Listen.UnixSocket = filepath.Join(root, "run", "grpc.sock")

	return cfg
}

type running struct {
	cancel context.CancelFunc
	wait   func() error
	read   dnsmgrv1.DnsReadServiceClient
	write  dnsmgrv1.DnsWriteServiceClient
	health healthpb.HealthClient
}

func (r *running) writeHealth(t *testing.T) healthpb.HealthCheckResponse_ServingStatus {
	t.Helper()
	resp, err := r.health.Check(
		t.Context(),
		&healthpb.HealthCheckRequest{Service: "dnsmgr.v1.DnsWriteService"},
	)
	require.NoError(t, err)

	return resp.GetStatus()
}

func startApp(t *testing.T, cfg *configv1.Config) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	a, err := New(ctx, cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()

	r := &running{cancel: cancel, wait: sync.OnceValue(func() error { return <-done })}

	t.Cleanup(func() {
		cancel()

		_ = r.wait()
	})

	conn, err := grpc.NewClient(
		"unix://"+cfg.GetListen().GetUnixSocket(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	r.read = dnsmgrv1.NewDnsReadServiceClient(conn)
	r.write = dnsmgrv1.NewDnsWriteServiceClient(conn)
	r.health = healthpb.NewHealthClient(conn)

	return r
}

func readFile(t *testing.T, path string) string {
	t.Helper()

	b, err := os.ReadFile(path)
	require.NoError(t, err)

	return string(b)
}

func servers(ss ...string) []*dnsmgrv1.DnsServer {
	out := make([]*dnsmgrv1.DnsServer, len(ss))
	for i, s := range ss {
		out[i] = &dnsmgrv1.DnsServer{Address: s}
	}

	return out
}

// A second instance on the same state_dir refuses to start.
func TestApp_singleInstance(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t, t.TempDir())
	first, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(first.close)

	_, err = New(t.Context(), cfg, slog.New(slog.DiscardHandler))

	require.ErrorIs(t, err, errAlreadyRunning)
}

// The daemon serves over its unix socket, a stop during a
// write lets it finish, and nothing is left behind.
func TestApp_shutdown(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := testConfig(t, root)
	r := startApp(t, cfg)

	var wg sync.WaitGroup
	wg.Go(func() {
		_, _ = r.write.AddServers(
			t.Context(),
			&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")},
		)
	})
	require.Eventually(t, func() bool {
		b, err := os.ReadFile(cfg.GetResolvConfPath())

		return err == nil && strings.Contains(string(b), "10.0.0.1")
	}, eventually, tick)
	r.cancel()
	wg.Wait()

	require.NoError(t, r.wait())
	assert.Equal(t, "nameserver 10.0.0.1\n", readFile(t, cfg.GetResolvConfPath()))
	assert.NoFileExists(t, cfg.GetListen().GetUnixSocket())

	for _, dir := range []string{"etc", "state", "backup/dnsmgr"} {
		tmp, err := filepath.Glob(filepath.Join(root, dir, "*.tmp"))
		require.NoError(t, err)
		assert.Empty(t, tmp, dir)
	}

	_, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err, "the lock is released")
}

// Bootstrap imports the file and never rewrites it, also when the
// import leaves it DRIFTED (more than max_servers, a malformed line) and
// the startup apply-once runs.
func TestApp_bootstrap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		gen     uint64
		status  dnsmgrv1.SyncStatus
	}{
		{
			name: "imports", content: "nameserver 10.0.0.1\n# c\nnameserver 10.0.0.2\n",
			gen: 1, status: dnsmgrv1.SyncStatus_SYNC_STATUS_IN_SYNC,
		},
		{
			name:    "more_than_max",
			content: "nameserver 10.0.0.1\nnameserver 10.0.0.2\nnameserver 10.0.0.3\nnameserver 10.0.0.4\n",
			gen:     1, status: dnsmgrv1.SyncStatus_SYNC_STATUS_DRIFTED,
		},
		{
			name: "malformed_line", content: "nameserver 10.0.0.1\nnameserver foo\n",
			gen: 1, status: dnsmgrv1.SyncStatus_SYNC_STATUS_DRIFTED,
		},
		{name: "empty", content: "# nothing\n", gen: 0, status: dnsmgrv1.SyncStatus_SYNC_STATUS_UNKNOWN},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t, t.TempDir())
			cfg.BootstrapFromResolvConf = true
			require.NoError(t, os.WriteFile(cfg.GetResolvConfPath(), []byte(tt.content), 0o600))
			r := startApp(t, cfg)

			resp, err := r.read.ListServers(t.Context(), &dnsmgrv1.ListServersRequest{})

			require.NoError(t, err)
			assert.Equal(t, tt.gen, resp.GetState().GetGeneration())
			assert.Equal(t, tt.status, resp.GetState().GetStatus())
			// The startup apply-once would run right away; give it time to.
			require.Never(
				t,
				func() bool { return readFile(t, cfg.GetResolvConfPath()) != tt.content },
				time.Second,
				tick,
			)
		})
	}
}

// Without the backup the daemon starts, reads work, writes
// are refused and write health is NOT_SERVING; the backup coming back
// restores writes without a restart.
func TestApp_backupMissing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfg := testConfig(t, root)
	require.NoError(t, os.Remove(cfg.GetBackup().GetDir()))
	cfg.RescanInterval = durationpb.New(time.Second)
	r := startApp(t, cfg)

	_, err := r.read.ListServers(t.Context(), &dnsmgrv1.ListServersRequest{})
	require.NoError(t, err)
	_, err = r.write.AddServers(
		t.Context(),
		&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")},
	)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, healthpb.HealthCheckResponse_NOT_SERVING, r.writeHealth(t))
	assert.NoFileExists(t, cfg.GetResolvConfPath())

	require.NoError(t, os.Mkdir(cfg.GetBackup().GetDir(), 0o750))
	require.Eventually(
		t,
		func() bool { return r.writeHealth(t) == healthpb.HealthCheckResponse_SERVING },
		eventually,
		tick,
	)
	_, err = r.write.AddServers(
		t.Context(),
		&dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")},
	)
	require.NoError(t, err)
}

// A file at the socket path stops the start and releases the lock.
func TestApp_notSocket(t *testing.T) {
	t.Parallel()

	cfg := testConfig(t, t.TempDir())
	require.NoError(t, os.WriteFile(cfg.GetListen().GetUnixSocket(), []byte("x"), 0o600))

	_, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))

	require.ErrorContains(t, err, "is not a socket")
	assert.FileExists(t, cfg.GetListen().GetUnixSocket(), "never removes what is not a socket")

	require.NoError(t, os.Remove(cfg.GetListen().GetUnixSocket()))

	a, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err, "the lock is released")
	t.Cleanup(a.close)
}

// A start with desired committed and the file drifted applies
// desired once, even under report.
func TestApp_startWithDrift(t *testing.T) {
	t.Parallel()

	for _, removeAll := range []bool{false, true} {
		name := "nonempty"
		if removeAll {
			name = "explicit_empty"
		}

		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t, t.TempDir())
			first := startApp(t, cfg)
			_, err := first.write.AddServers(t.Context(), &dnsmgrv1.AddServersRequest{Servers: servers("10.0.0.1")})
			require.NoError(t, err)

			if removeAll {
				_, err = first.write.RemoveServers(t.Context(), &dnsmgrv1.RemoveServersRequest{Servers: servers("10.0.0.1")})
				require.NoError(t, err)
			}

			first.cancel()
			require.NoError(t, first.wait())
			require.NoError(t, os.WriteFile(cfg.GetResolvConfPath(), []byte("nameserver 192.0.2.1\n"), 0o600))
			r := startApp(t, cfg)
			require.Eventually(t, func() bool {
				resp, err := r.read.ListServers(t.Context(), &dnsmgrv1.ListServersRequest{})
				return err == nil && resp.GetState().GetStatus() == dnsmgrv1.SyncStatus_SYNC_STATUS_IN_SYNC
			}, eventually, tick)

			want := "nameserver 10.0.0.1\n"
			if removeAll {
				want = ""
			}

			assert.Equal(t, want, readFile(t, cfg.GetResolvConfPath()))
		})
	}
}

// dnsmgrd learns the file before serving, so a change made between
// start and the first write is recorded, not taken for the starting point.
func TestApp_observesBeforeServing(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t, t.TempDir())
	require.NoError(
		t,
		os.WriteFile(cfg.GetResolvConfPath(), []byte("nameserver 10.0.0.1\n"), 0o600),
	)
	a, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(a.close)

	require.NoError(
		t,
		os.WriteFile(cfg.GetResolvConfPath(), []byte("nameserver 192.0.2.1\n"), 0o600),
	)
	_, err = a.svc.Add(t.Context(), []string{"10.0.0.2"})

	require.NoError(t, err)
	assert.False(t, a.svc.List(t.Context()).LastExternalChangeAt.IsZero())
}

// A startup failure after the listener is open removes the socket
// and releases the lock.
func TestApp_failsAfterListen(t *testing.T) {
	t.Parallel()

	cfg := testConfig(t, t.TempDir())
	cfg.DriftPolicy = configv1.DriftPolicy(99)

	_, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))

	require.ErrorContains(t, err, "drift policy")
	assert.NoFileExists(t, cfg.GetListen().GetUnixSocket())

	cfg.DriftPolicy = configv1.DriftPolicy_DRIFT_POLICY_REPORT

	a, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err, "the lock is released")
	t.Cleanup(a.close)
}

// A state copy from a newer schema refuses the start before the
// listener is open, and releases the lock.
func TestApp_loadFails(t *testing.T) {
	t.Parallel()

	cfg := testConfig(t, t.TempDir())
	require.NoError(t, os.MkdirAll(cfg.GetStateDir(), 0o750))

	state := filepath.Join(cfg.GetStateDir(), "state.json")
	require.NoError(t, os.WriteFile(state, []byte(`{"schema_version": 99}`), 0o600))

	_, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))

	require.ErrorContains(t, err, "load state")
	assert.NoFileExists(t, cfg.GetListen().GetUnixSocket())

	require.NoError(t, os.Remove(state))

	a, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err, "the lock is released")
	t.Cleanup(a.close)
}

// Temp files a crash left next to resolv.conf are removed at startup; the
// socket is created with the configured mode.
func TestApp_startupCleanup(t *testing.T) {
	t.Parallel()

	cfg := testConfig(t, t.TempDir())
	dir := filepath.Dir(cfg.GetResolvConfPath())
	stale := filepath.Join(dir, ".resolv.conf.12345.tmp")
	require.NoError(t, os.WriteFile(stale, []byte("x"), 0o600))
	require.NoError(t, os.WriteFile(cfg.GetResolvConfPath(), []byte("nameserver 1.1.1.1\n"), 0o600))

	a, err := New(t.Context(), cfg, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(a.close)

	assert.NoFileExists(t, stale)
	assert.Equal(t, "nameserver 1.1.1.1\n", readFile(t, cfg.GetResolvConfPath()))

	info, err := os.Stat(cfg.GetListen().GetUnixSocket())
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
