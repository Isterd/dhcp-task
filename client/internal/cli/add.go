package cli

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/yadro/dnsmgr/client/internal/dnsclient"
)

func newAddCmd(o *options) *cobra.Command {
	return &cobra.Command{
		Use:   "add ADDRESS...",
		Short: "Append DNS servers, in the given order",
		Args:  addresses,
		RunE: func(cmd *cobra.Command, args []string) error {
			add := func(ctx context.Context, c *dnsclient.Client) (dnsclient.State, error) {
				return c.Add(ctx, args)
			}

			return o.call(cmd.Context(), add)
		},
	}
}
