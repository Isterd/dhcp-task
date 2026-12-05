package app

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/yadro/dnsmgr/cmd/dnsmgrd/internal/config"
	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
	"github.com/yadro/dnsmgr/internal/cluster"
	"github.com/yadro/dnsmgr/internal/handlers/health"
)

func TestClusterRole(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   configv1.Role
		want cluster.Role
	}{
		{in: configv1.Role_ROLE_STANDALONE, want: cluster.RoleStandalone},
		{in: configv1.Role_ROLE_PRIMARY, want: cluster.RolePrimary},
		{in: configv1.Role_ROLE_FOLLOWER, want: cluster.RoleFollower},
		{in: configv1.Role_ROLE_UNSPECIFIED, want: cluster.RoleUnknown},
		{in: configv1.Role(99), want: cluster.RoleUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.in.String(), func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, clusterRole(tt.in))
		})
	}
}

// A config that skipped validation has no role: the app refuses it instead
// of indexing an empty peer list.
func TestInitRole_unknown(t *testing.T) {
	t.Parallel()

	cfg, err := config.Defaults()
	require.NoError(t, err)

	a := &App{cfg: cfg, log: slog.New(slog.DiscardHandler)}

	_, err = a.initRole(t.Context(), cluster.RoleUnknown, health.New())

	require.ErrorIs(t, err, errUnknownRole)
	assert.Nil(t, a.cluster, "no listener for an unknown role")
}
