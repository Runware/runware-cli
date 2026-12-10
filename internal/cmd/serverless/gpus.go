package serverless

import (
	"github.com/charmbracelet/log"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/runware/runware-cli/internal/cmdutil"
	"github.com/runware/runware-cli/internal/output"
	"github.com/spf13/cobra"
)

// gpuTypesResult wraps the GPU catalog for display. JSON and YAML output the
// raw GpuType structs; the table renderer flattens them into columns.
type gpuTypesResult []serverlessapi.GpuType

func (r gpuTypesResult) Headers() []string {
	return []string{colID, colName, "Memory", "Availability", colRegions, "Price ($/GPU/s)"}
}

func (r gpuTypesResult) Rows() [][]any {
	rows := make([][]any, len(r))
	for i := range r {
		g := &r[i]
		rows[i] = []any{
			g.Id,
			g.Name,
			g.Memory,
			string(g.Availability),
			formatGPURegions(g.Regions),
			g.Pricing.PerSecond,
		}
	}
	return rows
}

// formatGPURegions shows a GPU type's regions. An empty list is a type in no
// named region, which may still serve a global app, so it gets the empty-value
// marker. A missing list is an API older than the field: it says nothing about
// the regions, so it shows as unknown rather than as none.
func formatGPURegions(regions []string) string {
	if regions == nil {
		return servingVersionUnknown
	}
	return formatRegions(regions)
}

func newGPUsCmd(logger *log.Logger) *cobra.Command {
	return &cobra.Command{
		Use:   "gpus",
		Short: "List available GPU types, their regions and pricing",
		Long: `List available GPU types, their regions and pricing.

Regions lists the named regions that have pools for each GPU type. It does
not show free capacity or the regions your organization may choose; see
'runware serverless regions list'. A "-" means no named region has a pool
for the type, and an app placed in the global region may still run on it.
"unknown" means the API did not list the type's regions.`,
		Example: `  # list GPU types, their regions and per-second pricing
  runware serverless gpus`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			spin := cmdutil.NewSpinner("Fetching GPU types...")
			spin.Start()

			client := newServerlessClient(cmd, logger)
			gpus, err := client.ListGpuTypes(cmd.Context())
			if err != nil {
				spin.Stop()
				return err
			}
			spin.Stop()

			return output.Print(cmdutil.FormatFor(cmd), gpuTypesResult(gpus))
		},
	}
}
