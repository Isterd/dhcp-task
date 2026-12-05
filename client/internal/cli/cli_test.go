package cli_test

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"

	"github.com/yadro/dnsmgr/client/internal/cli"
	"github.com/yadro/dnsmgr/client/internal/dnsclient"
	"github.com/yadro/dnsmgr/client/internal/dnsclient/dnsclienttest"
)

var update = flag.Bool("update", false, "update golden files")

const (
	srv1  = "10.0.0.1"
	srv2  = "10.0.0.2"
	cList = "list"
	cAdd  = "add"
)

var observed = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

func dialTo(s *dnsclienttest.Server) cli.Dial {
	return func(string) (cli.Conn, error) { return s.Conn(), nil }
}

func run(t *testing.T, s *dnsclienttest.Server, args ...string) (int, string, string) {
	t.Helper()

	var out, errOut strings.Builder

	code := cli.Run(args, &out, &errOut, dialTo(s))

	return code, out.String(), errOut.String()
}

func golden(t *testing.T, name, got string) {
	t.Helper()

	path := filepath.Join("testdata", name+".golden")
	if *update {
		require.NoError(t, os.WriteFile(path, []byte(got), 0o600))

		return
	}

	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), got)
}

var states = map[string]dnsclient.State{
	"in_sync": {
		Desired: []string{srv1, srv2}, Applied: []string{srv1, srv2},
		Status: dnsclient.StatusInSync, Generation: 3, ObservedAt: observed,
	},
	"drifted": {
		Desired: []string{srv1}, Applied: []string{"192.0.2.1"}, Status: dnsclient.StatusDrifted,
		StatusReason: "file has 192.0.2.1; expected 10.0.0.1", Generation: 3,
		LastExternalChangeAt: observed.Add(-time.Minute), ObservedAt: observed,
	},
	"unmanaged": {
		Desired: []string{srv1}, Applied: []string{"127.0.0.53"}, Status: dnsclient.StatusUnmanaged,
		StatusReason: "resolv.conf is a symlink to /run/systemd/resolve/stub-resolv.conf; likely systemd-resolved",
		Generation:   3, ObservedAt: observed,
	},
	"unknown": {
		Status: dnsclient.StatusUnknown, StatusReason: "desired list is not set", ObservedAt: observed,
	},
	"cluster": {
		Desired: []string{srv1}, Applied: []string{srv1}, Status: dnsclient.StatusInSync,
		Generation: 3, ObservedAt: observed,
		Nodes: []dnsclient.Node{
			{NodeID: "ctrl-a", Role: "primary", Reachable: true, State: &dnsclient.State{
				Desired: []string{srv1}, Applied: []string{srv1}, Status: dnsclient.StatusInSync, Generation: 3,
			}},
			{NodeID: "ctrl-b", Role: "follower", Reachable: true, State: &dnsclient.State{
				Desired: []string{srv1}, Applied: []string{"192.0.2.9"}, Status: dnsclient.StatusDrifted,
				StatusReason: "file has 192.0.2.9; expected 10.0.0.1", Generation: 3,
			}},
		},
	},
	"cluster_peer_unreachable": {
		Desired: []string{srv1}, Applied: []string{srv1}, Status: dnsclient.StatusInSync,
		Generation: 3, ObservedAt: observed,
		Nodes: []dnsclient.Node{
			{NodeID: "ctrl-b", Role: "follower", Reachable: true, State: &dnsclient.State{
				Desired: []string{srv1}, Applied: []string{srv1}, Status: dnsclient.StatusInSync, Generation: 3,
			}},
			{NodeID: "ctrl-a", Role: "primary"},
		},
	},
}

// List output for every status, as a table and as JSON.
func TestList_golden(t *testing.T) {
	t.Parallel()

	for name, st := range states {
		for _, format := range []string{"table", "json"} {
			t.Run(name+"_"+format, func(t *testing.T) {
				t.Parallel()

				s := &dnsclienttest.Server{}
				s.Set(st, nil)

				code, out, errOut := run(t, s, cList, "-o", format)

				require.Equal(t, cli.ExitOK, code, errOut)
				golden(t, name+"_"+format, out)
			})
		}
	}
}

// Add and remove send the addresses in order and print the
// resulting state.
func TestCLI_addRemove(t *testing.T) {
	t.Parallel()

	s := &dnsclienttest.Server{}
	s.Set(states["in_sync"], nil)

	code, out, _ := run(t, s, cAdd, srv1, srv2)
	require.Equal(t, cli.ExitOK, code)
	assert.Equal(t, []string{srv1, srv2}, s.Got())
	assert.Contains(t, out, "Status:      IN_SYNC")

	code, _, _ = run(t, s, "remove", srv2)
	require.Equal(t, cli.ExitOK, code)
	assert.Equal(t, []string{srv2}, s.Got())
}

// Relative socket paths (configs/local.yaml) must dial.
func TestTarget(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "unix:.local/run/grpc.sock", cli.Target(".local/run/grpc.sock", ""))
	assert.Equal(t, "unix:/run/dnsmgr/grpc.sock", cli.Target("/run/dnsmgr/grpc.sock", ""))
	assert.Equal(t, "h:7000", cli.Target("/run/dnsmgr/grpc.sock", "h:7000"))
}

// 2 for what the CLI rejects itself, 1 for anything after calling.
func TestExitCodes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		args    []string
		failure *dnsclienttest.Failure
		want    int
	}{
		{name: "ok", args: []string{cList}, want: cli.ExitOK},
		{name: "unknown_command", args: []string{"purge"}, want: cli.ExitUsage},
		{name: "unknown_flag", args: []string{cList, "--nope"}, want: cli.ExitUsage},
		{name: "add_without_args", args: []string{cAdd}, want: cli.ExitUsage},
		{name: "bad_address", args: []string{cAdd, srv1, "foo"}, want: cli.ExitUsage},
		{name: "socket_and_addr", args: []string{cList, "--socket", "/x", "--addr", "h:1"}, want: cli.ExitUsage},
		{name: "list_with_args", args: []string{cList, "x"}, want: cli.ExitUsage},
		{name: "bad_output", args: []string{cList, "-o", "yaml"}, want: cli.ExitUsage},
		{
			name: "server_invalid_argument", args: []string{cAdd, "224.0.0.1"}, want: cli.ExitError,
			failure: &dnsclienttest.Failure{
				Code: codes.InvalidArgument, Field: "servers[0].address", Message: "multicast address",
			},
		},
		{
			name: "server_unavailable", args: []string{cList}, want: cli.ExitError,
			failure: &dnsclienttest.Failure{Code: codes.Unavailable, Message: "connection refused"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			s := &dnsclienttest.Server{}
			s.Set(states["in_sync"], tt.failure)

			code, _, _ := run(t, s, tt.args...)

			assert.Equal(t, tt.want, code)
		})
	}
}

// Errors read as one sentence chosen by ErrorReason, with the
// messages the real server sends.
func TestErrors_byReason(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		failure dnsclienttest.Failure
		want    string
	}{
		"exists": {
			failure: dnsclienttest.Failure{
				Code: codes.AlreadyExists, Reason: "SERVER_ALREADY_EXISTS", Message: "add 10.0.0.1: server already exists",
			},
			want: "dnsctl: already in the list: add 10.0.0.1: server already exists\n",
		},
		"not_found": {
			failure: dnsclienttest.Failure{
				Code: codes.NotFound, Reason: "SERVER_NOT_FOUND", Message: "remove 10.0.0.9: server not found",
			},
			want: "dnsctl: not in the list: remove 10.0.0.9: server not found\n",
		},
		"too_many": {
			failure: dnsclienttest.Failure{
				Code: codes.FailedPrecondition, Reason: "TOO_MANY_SERVERS", Message: "4 servers, max 3: too many servers",
			},
			want: "dnsctl: 4 servers, max 3: too many servers\n",
		},
		"backup": {
			failure: dnsclienttest.Failure{
				Code: codes.FailedPrecondition, Reason: "BACKUP_UNAVAILABLE", Message: "backup copy unavailable",
			},
			want: "dnsctl: backup disk unavailable, nothing changed\n",
		},
		"unmanaged": {
			failure: dnsclienttest.Failure{
				Code: codes.FailedPrecondition, Reason: "RESOLV_CONF_UNMANAGED",
				Message: "resolv.conf is a symlink managed by another subsystem",
			},
			want: "dnsctl: resolv.conf is managed by another subsystem (symlink), dnsmgr does not write it\n",
		},
		"apply_failed": {
			failure: dnsclienttest.Failure{
				Code: codes.Internal, Reason: "APPLY_FAILED", Message: "change saved, applying it to resolv.conf failed",
				Generation: 7,
			},
			want: "dnsctl: saved (generation 7), but not applied to resolv.conf; dnsmgrd will retry\n",
		},
		"corrupted": {
			failure: dnsclienttest.Failure{
				Code: codes.Internal, Reason: "STATE_CORRUPTED",
				Message: "state copies diverged; writes are blocked until restart",
			},
			want: "dnsctl: state copies diverged, writes are blocked until dnsmgrd restarts\n",
		},
		"primary_unavailable": {
			failure: dnsclienttest.Failure{
				Code: codes.Unavailable, Reason: "PRIMARY_UNAVAILABLE", Message: "primary node unavailable, nothing changed",
			},
			want: "dnsctl: the cluster primary cannot take the write now, nothing changed; see dnsctl list\n",
		},
		"not_primary": {
			failure: dnsclienttest.Failure{
				Code: codes.FailedPrecondition, Reason: "NOT_PRIMARY", Message: "not possible in this node's cluster role",
			},
			want: "dnsctl: not possible in this node's cluster role; check cluster.role on both nodes\n",
		},
		"invalid": {
			failure: dnsclienttest.Failure{
				Code: codes.InvalidArgument, Field: "servers[0].address", Message: "multicast address",
			},
			want: "dnsctl: invalid servers[0].address: multicast address\n",
		},
		"unavailable": {
			failure: dnsclienttest.Failure{Code: codes.Unavailable, Message: "connection refused"},
			want:    "dnsctl: dnsmgrd is not reachable: connection refused\n",
		},
		"deadline": {
			failure: dnsclienttest.Failure{Code: codes.DeadlineExceeded, Message: "context deadline exceeded"},
			want:    "dnsctl: no answer in time; a write may still have been applied, check with dnsctl list\n",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := &dnsclienttest.Server{}
			s.Set(dnsclient.State{}, &tt.failure)

			code, _, errOut := run(t, s, cAdd, srv1)

			assert.Equal(t, cli.ExitError, code)
			assert.Equal(t, tt.want, errOut)
		})
	}
}

// Through the real dialer, a missing socket is an operation
// error (exit 1) that says the daemon is not reachable.
func TestRun_noDaemon(t *testing.T) {
	t.Parallel()

	var out, errOut strings.Builder

	socket := filepath.Join(t.TempDir(), "none.sock")

	code := cli.Run(
		[]string{"list", "--socket", socket, "--timeout", "2s"},
		&out,
		&errOut,
		cli.GRPCDial,
	)

	assert.Equal(t, cli.ExitError, code)
	assert.Contains(t, errOut.String(), "dnsmgrd is not reachable")
}
