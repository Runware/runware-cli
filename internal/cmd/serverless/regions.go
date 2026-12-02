package serverless

import (
	"fmt"
	"regexp"

	"github.com/charmbracelet/log"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/runware/runware-cli/internal/cmdutil"
	"github.com/runware/runware-cli/internal/output"
	"github.com/spf13/cobra"
)

const globalRegion = "global"

const regionsListUse = "list"

var regionPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func validateRegion(region string) error {
	if !regionPattern.MatchString(region) {
		return fmt.Errorf("region must be a code from 'serverless regions list' (1-32 lowercase letters, digits or hyphens, starting with a letter)")
	}
	return nil
}

func createRegions(region string) *[]string {
	if region == "" {
		return nil
	}
	return new([]string{region})
}

func newAppsPinRegionCmd(logger *log.Logger) *cobra.Command {
	return &cobra.Command{
		Use:   "pin-region <appId> <region>",
		Short: "Permanently pin a global app to the region it runs in",
		Long: `Pin a global app to the region it already runs in, in the selected environment.

This is one-way: the app cannot go back to global or change to another region.
Nothing moves and no workers restart. The server refuses a pin to another region
or a region the app cannot be pinned to yet. To move an app, create another one.`,
		Example: "  runware serverless apps pin-region my-app eu",
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			region := args[1]
			if err := validateRegion(region); err != nil {
				return err
			}
			if region == globalRegion {
				return fmt.Errorf("pinning cannot be undone: choose the region the app runs in, not global")
			}
			if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "Pinning %s to %s is permanent: it cannot return to global or move to another region.\n", args[0], region); err != nil {
				return err
			}
			app, err := newServerlessClient(cmd, logger).UpdateApp(cmd.Context(), args[0], serverlessapi.AppUpdate{
				Regions: createRegions(region),
			})
			if err != nil {
				return err
			}
			return output.Print(cmdutil.FormatFor(cmd), appResult(*app))
		},
	}
}

func newRegionsCmd(logger *log.Logger) *cobra.Command {
	cmd := stubGroup("regions", "List the regions available to your organization")
	cmd.AddCommand(&cobra.Command{
		Use:   regionsListUse,
		Short: "List the regions available to your organization",
		Long: `List the regions your organization may choose for an app.

global lets the platform pick where the app runs. All regions use the same API hostname.`,
		Example: "  runware serverless regions list",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			spin := cmdutil.NewSpinner("Fetching regions...")
			spin.Start()
			regions, err := newServerlessClient(cmd, logger).ListRegions(cmd.Context())
			spin.Stop()
			if err != nil {
				return err
			}
			return output.Print(cmdutil.FormatFor(cmd), regionsResult(regions))
		},
	})
	return cmd
}

type regionsResult []serverlessapi.Region

func (r regionsResult) Headers() []string {
	return []string{colCode, colName}
}

func (r regionsResult) Rows() [][]any {
	rows := make([][]any, len(r))
	for i, region := range r {
		rows[i] = []any{region.Code, region.Name}
	}
	return rows
}
