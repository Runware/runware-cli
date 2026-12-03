package run

import (
	"fmt"
	"log/slog"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"
	"github.com/runware/runware-cli/internal/api"
	"github.com/runware/runware-cli/internal/cmdutil"
	"github.com/runware/runware-cli/internal/config"
	"github.com/spf13/cobra"
)

// resultFlags holds the flags of the result command.
type resultFlags struct {
	outputDir    string
	noDownload   bool
	pollInterval time.Duration
}

// NewResultCmd returns the "result" command — wait for and display a task
// result by its taskUUID.
func NewResultCmd(logger *log.Logger) *cobra.Command {
	var flags resultFlags

	cmd := &cobra.Command{
		Use:   "result <taskUUID>",
		Short: "Wait for and display the result of a task by taskUUID",
		Long: `Wait for and display the result of a task by its taskUUID.

Polls the API until the task completes, then displays the result. This does
not re-submit the task — it only retrieves an existing one.

For async delivery, use this to resume waiting when "runware run" was
interrupted before the task completed, or to collect a task sent with
"runware run --no-wait". The taskUUID is printed when the task is first
submitted, in the command that collects it.

It waits for every result of a task that asked for several.

Only an async task can be read back, or a sync one the API continued as async
after its 120 s sync wait: one that came back still processing, or one sent
over HTTP that ran past the wait after its connection dropped. It keeps no
record of any other sync task, so for one, as for a taskUUID it never
received, the command fails once the API has answered for 30 seconds that it
has no record of it.`,
		Example: `  # Wait for a training task to complete
  runware result 7fbf4fc9-5b61-461c-84a4-1e496da4debb

  # Output as JSON without downloading
  runware result 7fbf4fc9-5b61-461c-84a4-1e496da4debb -F json --no-download`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			taskUUID, err := uuid.Parse(args[0])
			if err != nil {
				return fmt.Errorf("invalid taskUUID %q: %w", args[0], err)
			}

			spin := cmdutil.NewSpinner("Waiting for result...")
			spin.Start()

			t, err := cmdutil.NewTransport(cmd, slog.New(logger))
			if err != nil {
				spin.Stop()
				return err
			}
			defer t.Close() //nolint:errcheck

			client := api.NewClient(t, slog.New(logger))

			results, err := client.Poll(cmd.Context(), taskUUID, flags.pollInterval, 1, func(p int) {
				if p > 0 {
					spin.SetMessage(fmt.Sprintf("Waiting for result... %d%%", p))
					return
				}
				spin.SetMessage("Waiting for result...")
			})
			if err != nil {
				spin.Stop()
				return err
			}

			spin.Stop()

			return handleResults(cmd, logger, results, flags.outputDir, flags.noDownload, spin)
		},
	}

	f := cmd.Flags()
	f.StringVar(&flags.outputDir, "output-dir", config.Get().Defaults.OutputDir, "Directory to save downloaded output files")
	f.BoolVar(&flags.noDownload, "no-download", false, "Skip auto-downloading media files")
	f.DurationVar(&flags.pollInterval, "poll-interval", 2*time.Second, "Polling interval")

	return cmd
}
