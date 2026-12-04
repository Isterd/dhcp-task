package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/yadro/dnsmgr/client/internal/dnsclient"
)

func newListCmd(o *options) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "Show desired and applied servers and the sync status",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list := func(ctx context.Context, c *dnsclient.Client) (dnsclient.State, error) {
				return c.List(ctx)
			}

			return o.call(cmd.Context(), list)
		},
	}
}
