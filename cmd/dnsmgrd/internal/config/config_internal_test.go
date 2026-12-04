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

// REQ-12: valid configs load with the documented defaults.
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

// REQ-12: a bad config refuses to start with an error naming the problem.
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

// REQ-12: the shipped example configs stay loadable.
func TestLoadConfig_examples(t *testing.T) {
	t.Parallel()

	cfg, err := Load("../../../../configs/local.yaml", hostname)
	require.NoError(t, err)

	assert.True(
		t,
		strings.HasPrefix(cfg.GetStateDir(), ".local/"),
		"run-local never touches system paths",
	)
	assert.False(t, cfg.GetBackup().GetRequireMountpoint())
}

func writeConfig(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

// REQ-12: a duration from the file replaces the default whole; a merge of
// proto messages would add it to the default's nanos (1s became 1.2s).
func TestLoadConfig_durationReplacesDefault(t *testing.T) {
	t.Parallel()

	cfg, err := Load(writeConfig(t, "backup:\n  dir: /mnt/backup\ndebounce: 1s\n"), hostname)

	require.NoError(t, err)
	assert.Equal(t, time.Second, cfg.GetDebounce().AsDuration())
	assert.Equal(t, 30*time.Second, cfg.GetRescanInterval().AsDuration())
}

// REQ-12: a key without a value keeps the default, also for a section;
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
	assert.Equal(t, "info", cfg.GetLog().GetLevel())
	assert.False(t, cfg.GetBackup().GetRequired())
	assert.True(t, cfg.GetBackup().GetRequireMountpoint())
}

// REQ-12: an empty string keeps the default, like a key without a value.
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
	assert.Equal(t, "auto", cfg.GetApplyMode())
	assert.Equal(t, "/var/lib/dnsmgr", cfg.GetStateDir())
	assert.Equal(t, "/run/dnsmgr/grpc.sock", cfg.GetListen().GetUnixSocket())
	assert.Equal(t, "text", cfg.GetLog().GetFormat())
}

// REQ-12: protojson's lowerCamelCase names are accepted next to the proto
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

func TestLoadConfig_emptyFile(t *testing.T) {
	t.Parallel()

	_, err := Load(writeConfig(t, ""), hostname)

	require.ErrorContains(t, err, "backup.dir")
}
