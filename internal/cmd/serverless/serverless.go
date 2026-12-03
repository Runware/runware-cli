// Package serverless implements the "serverless" command group for deploying
// and managing Runware serverless applications.
package serverless

import (
	"github.com/charmbracelet/log"
	"github.com/spf13/cobra"
)

// NewCmd returns the "serverless" command group.
func NewCmd(logger *log.Logger) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "serverless",
		Short: "Manage Runware serverless applications",
		Long:  "Deploy, monitor, and manage Runware serverless applications on the platform",
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return announceEnvironment(cmd, logger)
		},
	}
	cmd.AddCommand(
		newInitCmd(),
		newDeployCmd(logger),
		newUsageCmd(logger),
		newGPUsCmd(logger),
		newRegionsCmd(logger),
		newOpenCmd(logger),
		newSecretsCmd(logger),
		newConnectorsCmd(logger),
		newAppsCmd(logger),
		newEnvironmentsCmd(logger),
		newVolumesCmd(logger),
	)
	return cmd
}
