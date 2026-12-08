package main

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/cloudserver/centralbilling"
)

// newCentralBillingCmd is `observer-cloud central-billing check`: with
// SBCI_CENTRAL_BILLING_URL set (T13 B1 flag, off by default), it signs a
// call to SandHold billing and prints what the service is. Nothing else in
// observer-cloud reads the flag yet; the live Paddle path is unchanged.
func newCentralBillingCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "central-billing", Short: "SandHold billing (central billing service) client; off unless " + centralbilling.EnvURL + " is set"}
	cmd.AddCommand(&cobra.Command{
		Use:   "check",
		Short: "sign a call to the billing service and print what it is",
		RunE: func(cmd *cobra.Command, _ []string) error {
			c, err := centralbilling.FromEnv(os.Getenv)
			if err != nil {
				return err
			}
			if c == nil {
				fmt.Fprintln(cmd.OutOrStdout(), "central billing: off ("+centralbilling.EnvURL+" unset)")
				return nil
			}
			in, err := c.Info(cmd.Context())
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "central billing: %s as %s: provider %s, test mode %v, simulated %v, entitlement key %s\n", c.Base, c.ID, in.Provider, in.TestMode, in.Simulated, in.KeyID)
			return nil
		},
	})
	return cmd
}
