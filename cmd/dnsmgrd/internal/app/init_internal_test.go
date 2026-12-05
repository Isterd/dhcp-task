package app

import (
	"testing"

	"github.com/stretchr/testify/assert"

	configv1 "github.com/yadro/dnsmgr/gen/config/dnsmgr/config/v1"
	"github.com/yadro/dnsmgr/internal/cluster"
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
