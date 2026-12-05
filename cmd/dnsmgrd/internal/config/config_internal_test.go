package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
)

var update = flag.Bool("update", false, "update golden files")

func hostname() (string, error) { return "ctrl-a", nil }

func golden(t *testing.T, path string, got []byte) {
	t.Helper()

	if *update {
		require.NoError(t, os.WriteFile(path, got, 0o600))

		return
	}

	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got), "golden %s (rerun with -update)", path)
}

// Valid configs load with the documented defaults.
func TestLoadConfig_golden(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"minimal", "full", "node_id_64", "durations", "debounce_10s"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, err := Load(filepath.Join("testdata", "config", name+".yaml"), hostname)
			require.NoError(t, err)

			raw, err := protojson.MarshalOptions{UseProtoNames: true, EmitUnpopulated: true}.Marshal(cfg)
			require.NoError(t, err)
			// protojson output is deliberately unstable; normalize it.
			var compact, out bytes.Buffer
			require.NoError(t, json.Compact(&compact, raw))
			require.NoError(t, json.Indent(&out, compact.Bytes(), "", "  "))
			golden(
				t,
				filepath.Join("testdata", "config", name+".golden.json"),
				append(out.Bytes(), '\n'),
			)
		})
	}
}

// A bad config refuses to start with an error naming the problem.
func TestLoadConfig_errors(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"err_node_id_65":       "node_id",
		"err_max_servers_0":    "max_servers",
		"err_max_servers_4":    "max_servers",
		"err_unknown_key":      "resolv_conf",
		"err_apply_mode":       "apply_mode",
		"err_no_backup":        "backup",
		"err_backup_dir_empty": "backup.dir",
		"err_debounce":         "debounce",
		"err_socket_mode":      "unix_socket_mode",
		"err_tcp_address":      "tcp_address",
		"err_yaml":             "parse config",
		"err_debounce_0":       "debounce",
		"err_rescan_short":     "rescan_interval",
		"err_drift_policy":     "drift_policy",
		"err_log_level":        "log.level",
		"does_not_exist":       "read config",
	}
	for name, want := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			_, err := Load(filepath.Join("testdata", "config", name+".yaml"), hostname)

			require.Error(t, err)
			assert.Contains(t, err.Error(), want)
		})
	}
}

func TestLoadConfig_hostnameFails(t *testing.T) {
	t.Parallel()

	_, err := Load(
		filepath.Join("testdata", "config", "minimal.yaml"),
		func() (string, error) { return "", errors.New("no hostname") },
	)

	require.ErrorContains(t, err, "node_id")
}

// The shipped example configs stay loadable.
func TestLoadConfig_examples(t *testing.T) {
	t.Parallel()

	cfg, err := Load("../../../../configs/local.yaml", hostname)
	require.NoError(t, err)

	assert.True(
		t,
		strings.HasPrefix(cfg.GetStateDir(), ".local/"),
		"the local config never touches system paths",
	)
	assert.False(t, cfg.GetBackup().GetRequireMountpoint())
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

// A duration from the file replaces the default whole; a merge of
// proto messages would add it to the default's nanos (1s became 1.2s).
func TestLoadConfig_durationReplacesDefault(t *testing.T) {
	t.Parallel()

	cfg, err := Load(writeConfig(t, "backup:\n  dir: /mnt/backup\ndebounce: 1s\n"), hostname)

	require.NoError(t, err)
	assert.Equal(t, time.Second, cfg.GetDebounce().AsDuration())
	assert.Equal(t, 30*time.Second, cfg.GetRescanInterval().AsDuration())
}

// A key without a value keeps the default, also for a section;
// a key set to zero or false overrides it.
func TestLoadConfig_nullAndZero(t *testing.T) {
	t.Parallel()

	cfg, err := Load(
		writeConfig(t, "backup:\n  dir: /mnt/backup\n  required: false\ndebounce:\nlisten:\nlog:\n  level:\n"),
		hostname,
	)

	require.NoError(t, err)
	assert.Equal(t, 200*time.Millisecond, cfg.GetDebounce().AsDuration())
	assert.Equal(t, "/run/dnsmgr/grpc.sock", cfg.GetListen().GetUnixSocket())
	assert.Equal(t, configv1.LogLevel_LOG_LEVEL_INFO, cfg.GetLog().GetLevel())
	assert.False(t, cfg.GetBackup().GetRequired())
	assert.True(t, cfg.GetBackup().GetRequireMountpoint())
}

// An empty string keeps the default, like a key without a value.
func TestLoadConfig_emptyString(t *testing.T) {
	t.Parallel()

	cfg, err := Load(
		writeConfig(
			t,
			"backup:\n  dir: /mnt/backup\napply_mode: \"\"\nstate_dir: \"\"\n"+
				"listen:\n  unix_socket: \"\"\nlog:\n  format: \"\"\n",
		),
		hostname,
	)

	require.NoError(t, err)
	assert.Equal(t, configv1.ApplyMode_APPLY_MODE_AUTO, cfg.GetApplyMode())
	assert.Equal(t, "/var/lib/dnsmgr", cfg.GetStateDir())
	assert.Equal(t, "/run/dnsmgr/grpc.sock", cfg.GetListen().GetUnixSocket())
	assert.Equal(t, configv1.LogFormat_LOG_FORMAT_TEXT, cfg.GetLog().GetFormat())
}

// protojson's lowerCamelCase names are accepted next to the proto
// names; the same key spelled both ways is an error.
func TestLoadConfig_camelCase(t *testing.T) {
	t.Parallel()

	cfg, err := Load(
		writeConfig(t, "backup:\n  dir: /mnt/backup\n  requireMountpoint: false\nmaxServers: 2\n"),
		hostname,
	)

	require.NoError(t, err)
	assert.Equal(t, uint32(2), cfg.GetMaxServers())
	assert.False(t, cfg.GetBackup().GetRequireMountpoint())

	_, err = Load(
		writeConfig(t, "backup:\n  dir: /mnt/backup\nmaxServers: 2\nmax_servers: 1\n"),
		hostname,
	)

	require.ErrorIs(t, err, errDuplicateKey)
}

// The defaults alone are the minimal config without its required keys.
func TestDefaults(t *testing.T) {
	t.Parallel()

	want, err := Load(filepath.Join("testdata", "config", "minimal.yaml"), hostname)
	require.NoError(t, err)

	got, err := Defaults()
	require.NoError(t, err)

	got.NodeId = want.GetNodeId()
	got.GetBackup().Dir = want.GetBackup().GetDir()

	assert.True(t, proto.Equal(want, got), "defaults %v, minimal %v", got, want)
}

// Enum values are written short (info) or as the full proto name; anything
// else names the field and lists the short values.
func TestLoadConfig_enums(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		yaml    string
		want    configv1.LogLevel
		wantErr string
	}{
		"short": {
			yaml: "level: debug",
			want: configv1.LogLevel_LOG_LEVEL_DEBUG,
		},
		"short_upper": {
			yaml: "level: WARN",
			want: configv1.LogLevel_LOG_LEVEL_WARN,
		},
		"full_name": {
			yaml: "level: LOG_LEVEL_INFO",
			want: configv1.LogLevel_LOG_LEVEL_INFO,
		},
		"unknown": {
			yaml:    "level: verbose",
			wantErr: `log.level: unknown value "verbose", allowed: debug, info, warn, error`,
		},
		"unspecified": {
			yaml:    "level: unspecified",
			wantErr: `log.level: unknown value "unspecified"`,
		},
		"unspecified_full_name": {
			yaml:    "level: LOG_LEVEL_UNSPECIFIED",
			wantErr: "log.level",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg, err := Load(
				writeConfig(t, "backup:\n  dir: /mnt/backup\nlog:\n  "+tt.yaml+"\n"),
				hostname,
			)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, cfg.GetLog().GetLevel())
		})
	}
}

func TestLoadConfig_enumFields(t *testing.T) {
	t.Parallel()

	cfg, err := Load(
		writeConfig(
			t,
			"backup:\n  dir: /mnt/backup\napply_mode: inplace\ndrift_policy: enforce\n"+
				"log:\n  format: json\n  add_source: true\n",
		),
		hostname,
	)

	require.NoError(t, err)
	assert.Equal(t, configv1.ApplyMode_APPLY_MODE_INPLACE, cfg.GetApplyMode())
	assert.Equal(t, configv1.DriftPolicy_DRIFT_POLICY_ENFORCE, cfg.GetDriftPolicy())
	assert.Equal(t, configv1.LogFormat_LOG_FORMAT_JSON, cfg.GetLog().GetFormat())
	assert.True(t, cfg.GetLog().GetAddSource())

	_, err = Load(writeConfig(t, "backup:\n  dir: /mnt/backup\ndrift_policy: fight\n"), hostname)

	require.ErrorContains(t, err, `drift_policy: unknown value "fight", allowed: report, enforce`)
}

func TestLoadConfig_emptyFile(t *testing.T) {
	t.Parallel()

	_, err := Load(writeConfig(t, ""), hostname)

	require.ErrorContains(t, err, "backup.dir")
}

func TestLoadConfig_cluster(t *testing.T) {
	t.Parallel()

	const peerB = "  peers:\n    - node_id: ctrl-b\n      address: 10.0.0.2:7070\n"

	tests := []struct {
		name     string
		yaml     string
		wantRole configv1.Role
		wantErr  string
	}{
		{name: "standalone_default", yaml: "", wantRole: configv1.Role_ROLE_STANDALONE},
		{
			name:     "primary_ok",
			yaml:     "cluster:\n  role: primary\n  listen: 0.0.0.0:7070\n" + peerB,
			wantRole: configv1.Role_ROLE_PRIMARY,
		},
		{
			name:     "follower_ok",
			yaml:     "cluster:\n  role: follower\n  listen: 0.0.0.0:7070\n" + peerB,
			wantRole: configv1.Role_ROLE_FOLLOWER,
		},
		{
			name:    "standalone_with_peers",
			yaml:    "cluster:\n" + peerB,
			wantErr: "cluster.peers",
		},
		{
			name:    "standalone_with_listen",
			yaml:    "cluster:\n  listen: 0.0.0.0:7070\n",
			wantErr: "cluster.listen",
		},
		{
			name:    "no_listen",
			yaml:    "cluster:\n  role: primary\n" + peerB,
			wantErr: "cluster.listen",
		},
		{
			name: "follower_two_peers",
			yaml: "cluster:\n  role: follower\n  listen: 0.0.0.0:7070\n" + peerB +
				"    - node_id: ctrl-c\n      address: 10.0.0.3:7070\n",
			wantErr: "exactly one peer",
		},
		{
			name:    "primary_no_peers",
			yaml:    "cluster:\n  role: primary\n  listen: 0.0.0.0:7070\n",
			wantErr: "at least one follower",
		},
		{
			name: "bad_peer_address",
			yaml: "cluster:\n  role: follower\n  listen: 0.0.0.0:7070\n" +
				"  peers:\n    - node_id: ctrl-b\n      address: ctrl-b\n",
			wantErr: "address",
		},
		{
			name: "duplicate_peer",
			yaml: "cluster:\n  role: primary\n  listen: 0.0.0.0:7070\n" + peerB +
				"    - node_id: ctrl-b\n      address: 10.0.0.3:7070\n",
			wantErr: "cluster.peers[1].node_id",
		},
		{
			name: "peer_is_self",
			yaml: "cluster:\n  role: follower\n  listen: 0.0.0.0:7070\n" +
				"  peers:\n    - node_id: ctrl-a\n      address: 10.0.0.2:7070\n",
			wantErr: "cluster.peers[0].node_id",
		},
		{
			name:    "zero_duration",
			yaml:    "cluster:\n  sync_interval: 0s\n",
			wantErr: "sync_interval",
		},
		{
			name:    "unknown_role",
			yaml:    "cluster:\n  role: leader\n",
			wantErr: `cluster.role: unknown value "leader", allowed: standalone, primary, follower`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, err := Load(writeConfig(t, "backup:\n  dir: /mnt/backup\n"+tt.yaml), hostname)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)

				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantRole, cfg.GetCluster().GetRole())
		})
	}
}
