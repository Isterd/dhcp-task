package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/yadro/dnsmgr/client/internal/dnsclient"
)

func newRemoveCmd(o *options) *cobra.Command {
	return &cobra.Command{
		Use:   "remove ADDRESS...",
		Short: "Remove DNS servers",
		Args:  addresses,
		RunE: func(cmd *cobra.Command, args []string) error {
			remove := func(ctx context.Context, c *dnsclient.Client) (dnsclient.State, error) {
				return c.Remove(ctx, args)
			}

			return o.call(cmd.Context(), remove)
		},
	}
}
