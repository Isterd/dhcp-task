package cli

import (
	"fmt"
	"path/filepath"
	"strings"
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

// A bad config is a startup error with exit code 1; bad flags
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

// Report prints only what the logger has not printed yet.
func TestReport(t *testing.T) {
	t.Parallel()

	var printed strings.Builder

	Report(&printed, &loggedError{err: assert.AnError})
	assert.Empty(t, printed.String())

	Report(&printed, assert.AnError)
	assert.Equal(t, "dnsmgrd: "+assert.AnError.Error()+"\n", printed.String())
}
