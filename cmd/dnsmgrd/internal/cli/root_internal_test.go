package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func execute(t *testing.T, args ...string) error {
	t.Helper()

	cmd := NewRootCmd()
	cmd.SetArgs(args)

	err := cmd.ExecuteContext(t.Context())
	if err != nil {
		return fmt.Errorf("dnsmgrd %v: %w", args, err)
	}

	return nil
}

// REQ-12: a bad config is a startup error with exit code 1; bad flags
// and arguments are 2.
func TestRootCmd_exitCodes(t *testing.T) {
	t.Parallel()

	err := execute(t, "--config", filepath.Join(t.TempDir(), "missing.yaml"))
	require.ErrorContains(t, err, "read config")
	assert.Equal(t, ExitFailure, ExitCode(err))

	err = execute(t, "--nope")
	require.Error(t, err)
	assert.Equal(t, ExitUsage, ExitCode(err))

	err = execute(t, "extra")
	require.Error(t, err)
	assert.Equal(t, ExitUsage, ExitCode(err))
}

// REQ-12: once the config is loaded, a startup error goes to the configured
// logger and is not printed a second time.
func TestRootCmd_startErrorLogged(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	socket := filepath.Join(root, "grpc.sock")
	require.NoError(t, os.WriteFile(socket, nil, 0o600))

	path := filepath.Join(root, "config.yaml")
	content := fmt.Sprintf(
		"node_id: test\nresolv_conf_path: %[1]s/resolv.conf\nstate_dir: %[1]s/state\n"+
			"backup:\n  dir: %[1]s\n  require_mountpoint: false\n"+
			"listen:\n  unix_socket: %[2]s\nlog:\n  format: json\n",
		root,
		socket,
	)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	var stderr bytes.Buffer

	cmd := NewRootCmd()
	cmd.SetArgs([]string{"--config", path})
	cmd.SetErr(&stderr)

	err := cmd.ExecuteContext(t.Context())
	require.ErrorContains(t, err, "not a socket")
	assert.Equal(t, ExitFailure, ExitCode(err))
	assert.Contains(t, stderr.String(), `"msg":"cannot start"`)

	var printed bytes.Buffer

	Report(&printed, err)
	assert.Empty(t, printed.String())

	Report(&printed, assert.AnError)
	assert.Equal(t, "dnsmgrd: "+assert.AnError.Error()+"\n", printed.String())
}
