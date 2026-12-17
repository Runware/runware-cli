package serverless

import (
	"fmt"

	"github.com/charmbracelet/log"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/runware/runware-cli/internal/cmdutil"
	"github.com/runware/runware-cli/internal/output"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// scaleFlags are worker-config values bound to apps scale flags.
type scaleFlags struct {
	maxWorkers          int32
	minWorkers          int32
	idleTTL             int32
	scalingDelay        int32
	gpuType             string
	gpusPerWorker       int32
	fallbackGPUType     string
	minAvailableWorkers int32
	availableWorkersPct int32
	concurrency         int32
	shmSizeMib          int32
}

func newAppsScaleCmd(logger *log.Logger) *cobra.Command {
	var flags scaleFlags

	cmd := &cobra.Command{
		Use:   "scale <appId>",
		Short: "Scale a serverless application",
		Long: `Patch live worker configuration for a serverless application.

Omitted flags are left unchanged. A configuration change records a new version
with the same image and rolls the workload when the app is active or
initializing. A failed app is moved to initializing and rolled. A stopped or
stopping app applies the change on resume. This command does not wait for that
rollout. A change during an in-flight rollout returns 409.

The server rejects unsupported or invalid fields with HTTP 422. A capacity
increase without enough credit returns 402.`,
		Example: `  # set the worker cap
  runware serverless apps scale my-app --max-workers 2

  # scale to zero and raise idle TTL
  runware serverless apps scale my-app --min-workers 0 --idle-ttl 120

  # change GPU type; the rollout replaces workers with the new type
  runware serverless apps scale my-app --gpu-type h100

  # let each worker run up to 8 queued tasks at once
  runware serverless apps scale my-app --concurrency 8

  # give each worker 8 GiB of /dev/shm
  runware serverless apps scale my-app --shm-size 8192`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id := args[0]
			patch, err := workerConfigPatchFromFlags(cmd, flags)
			if err != nil {
				return err
			}

			spin := cmdutil.NewSpinner(fmt.Sprintf("Updating application %s...", id))
			spin.Start()

			client := newServerlessClient(cmd, logger)
			app, err := client.UpdateApp(cmd.Context(), id, serverlessapi.AppUpdate{
				Configuration: patch,
			})
			if err != nil {
				spin.Stop()
				return err
			}
			spin.Stop()

			return output.Print(cmdutil.FormatFor(cmd), appResult(*app))
		},
	}

	bindScaleFlags(cmd, &flags)
	var names []string
	cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
		names = append(names, f.Name)
	})
	cmd.MarkFlagsOneRequired(names...)
	return cmd
}

func bindScaleFlags(cmd *cobra.Command, flags *scaleFlags) {
	f := cmd.Flags()
	f.Int32Var(&flags.maxWorkers, "max-workers", 0, "Maximum number of workers")
	f.Int32Var(&flags.minWorkers, "min-workers", 0, "Minimum number of workers (0 = scale to zero)")
	f.Int32Var(&flags.idleTTL, "idle-ttl", 0, "Idle TTL in seconds before scaling down")
	f.Int32Var(&flags.scalingDelay, "scaling-delay", 0, "Scaling delay in seconds")
	f.StringVar(&flags.gpuType, "gpu-type", "", "Preferred GPU type ID (see 'serverless gpus')")
	f.Int32Var(&flags.gpusPerWorker, "gpus-per-worker", 0, "GPUs allocated per worker ("+gpusPerWorkerValuesText()+")")
	f.StringVar(&flags.fallbackGPUType, "fallback-gpu-type", "", "Secondary GPU type if the preferred type is unavailable")
	f.Int32Var(&flags.minAvailableWorkers, "min-available-workers", 0, "Minimum idle workers kept as a buffer")
	f.Int32Var(&flags.availableWorkersPct, "available-workers-pct", 0, "Idle-worker buffer as a percentage of load (0-100)")
	f.Int32Var(&flags.concurrency, workerConcurrencyFlag, 0, workerConcurrencyScaleHelp)
	f.Int32Var(&flags.shmSizeMib, shmSizeFlag, 0, shmSizeHelp)
}

// workerConfigPatchFromFlags builds a partial configuration from flags that
// were explicitly set. Unchanged flags are omitted so existing values are
// not cleared.
func workerConfigPatchFromFlags(cmd *cobra.Command, flags scaleFlags) (*serverlessapi.WorkerConfigPatch, error) {
	if err := validateGPUsPerWorkerFlag(cmd, flags.gpusPerWorker); err != nil {
		return nil, err
	}
	if cmd.Flags().Changed(workerConcurrencyFlag) {
		if err := validateConcurrency(flags.concurrency); err != nil {
			return nil, err
		}
	}
	patch := &serverlessapi.WorkerConfigPatch{
		MaxWorkers:          optionalInt32Ptr(cmd, "max-workers", flags.maxWorkers),
		MinWorkers:          optionalInt32Ptr(cmd, "min-workers", flags.minWorkers),
		IdleTtlSecs:         optionalInt32Ptr(cmd, "idle-ttl", flags.idleTTL),
		ScalingDelaySecs:    optionalInt32Ptr(cmd, "scaling-delay", flags.scalingDelay),
		GpuType:             optionalFlagStringPtr(cmd, "gpu-type", flags.gpuType),
		GpusPerWorker:       optionalInt32Ptr(cmd, "gpus-per-worker", flags.gpusPerWorker),
		FallbackGpuType:     optionalFlagStringPtr(cmd, "fallback-gpu-type", flags.fallbackGPUType),
		MinAvailableWorkers: optionalInt32Ptr(cmd, "min-available-workers", flags.minAvailableWorkers),
		AvailableWorkersPct: optionalInt32Ptr(cmd, "available-workers-pct", flags.availableWorkersPct),
		Concurrency:         optionalInt32Ptr(cmd, workerConcurrencyFlag, flags.concurrency),
		ShmSizeMib:          optionalInt32Ptr(cmd, shmSizeFlag, flags.shmSizeMib),
	}
	if *patch == (serverlessapi.WorkerConfigPatch{}) {
		return nil, fmt.Errorf("at least one scaling flag is required")
	}
	return patch, nil
}
