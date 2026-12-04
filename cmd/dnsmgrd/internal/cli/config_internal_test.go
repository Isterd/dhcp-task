package cli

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

			cfg, err := loadConfig(filepath.Join("testdata", "config", name+".yaml"), hostname)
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

			_, err := loadConfig(filepath.Join("testdata", "config", name+".yaml"), hostname)

			require.Error(t, err)
			assert.Contains(t, err.Error(), want)
		})
	}
}

func TestLoadConfig_hostnameFails(t *testing.T) {
	t.Parallel()

	_, err := loadConfig(
		filepath.Join(
			"testdata",
			"config",
			"minimal.yaml",
		),
		func() (string, error) {
			return "", errors.New("no hostname")
		},
	)

	require.ErrorContains(t, err, "node_id")
}

// REQ-12: the shipped example configs stay loadable.
func TestLoadConfig_examples(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"../../../../configs/local.yaml"} {
		cfg, err := loadConfig(path, hostname)
		require.NoError(t, err, path)

		if strings.HasSuffix(path, "local.yaml") {
			assert.True(
				t,
				strings.HasPrefix(cfg.GetStateDir(), ".local/"),
				"run-local never touches system paths",
			)
			assert.False(t, cfg.GetBackup().GetRequireMountpoint())
		}
	}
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

	cfg, err := loadConfig(writeConfig(t, "backup:\n  dir: /mnt/backup\ndebounce: 1s\n"), hostname)

	require.NoError(t, err)
	assert.Equal(t, time.Second, cfg.GetDebounce().AsDuration())
	assert.Equal(t, 30*time.Second, cfg.GetRescanInterval().AsDuration())
}

// REQ-12: a key without a value keeps the default, also for a section;
// a key set to zero or false overrides it.
func TestLoadConfig_nullAndZero(t *testing.T) {
	t.Parallel()

	cfg, err := loadConfig(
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

func TestLoadConfig_emptyFile(t *testing.T) {
	t.Parallel()

	_, err := loadConfig(writeConfig(t, ""), hostname)

	require.ErrorContains(t, err, "backup.dir")
}
