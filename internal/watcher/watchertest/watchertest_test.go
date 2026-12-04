package watchertest_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/internal/watcher/watchertest"
)

// The content transformations do what the dhcp-simulator skill says.
func TestContent(t *testing.T) {
	t.Parallel()
	old := watchertest.Content(t, "10.0.0.1", "10.0.0.2")

	require.Equal(
		t,
		"search corp.example\nnameserver 10.0.0.1\nnameserver 10.0.0.2\n",
		string(watchertest.NoDNS(t, old)),
	)
	require.Equal(t, "search example.com\n", string(watchertest.WipeDNS(t, old)))
}
