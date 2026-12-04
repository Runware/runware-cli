package serverless

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/runware/runware-cli/internal/api/transport"
	"github.com/runware/runware-cli/internal/cmdutil"
	"github.com/runware/runware-cli/internal/config"
	"github.com/runware/runware-cli/internal/output"
	"github.com/runware/runware-cli/internal/volumes/put"
	"github.com/spf13/cobra"
)

const recursiveFlag = "recursive"

// maxRemovalPaths is how many distinct paths the API takes in one removal.
const maxRemovalPaths = 1000

var (
	errRemoveDeclined     = errors.New("remove canceled")
	errRemoveNeedsConfirm = errors.New("removing files requires confirmation; re-run with --yes or --force")
)

// removalPathPointer finds the index of the path a removal refusal points at,
// in the "/paths/<i>:" line of the error message.
var removalPathPointer = regexp.MustCompile(`(?m)^\s*/paths/(\d+):`)

func newVolumesRmCmd(logger *log.Logger) *cobra.Command {
	var recursive, yes, force bool

	cmd := &cobra.Command{
		Use:   "rm <volume> <path>...",
		Short: "Remove files from a Volume",
		Long: `Remove files from a Volume's latest files. Each path is a file path as
'volumes files' lists it. With -r/--recursive a path may name a folder, and
every file under it is removed.

Workers that start afterwards mount the files that are left; running workers
keep the files they mounted until they stop.

A path that matches no file is not an error: it is listed on standard error
and the command still succeeds. A command sends one removal, and a retry of a
failed request repeats it with the same removal id, so a removal is never
applied twice. A command removes at most 1000 paths.

The command asks before it removes anything; --yes or --force skips the
question, which a command without a terminal must pass.`,
		Example: `  # remove one file (prompts for confirmation)
  runware serverless volumes rm model-weights old/model.safetensors

  # remove two folders and every file under them, without the prompt
  runware serverless volumes rm -r --yes model-weights checkpoints/ tmp/`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			// The API counts a path listed twice once but refuses more than
			// maxRemovalPaths entries, so repeats are dropped before sending.
			name := args[0]
			if !volumeNamePattern.MatchString(name) {
				return errVolumeName
			}
			cleaned, err := removalPaths(args[1:])
			if err != nil {
				return err
			}
			paths := uniquePaths(cleaned)
			if n := len(paths); n > maxRemovalPaths {
				return fmt.Errorf("%d paths given; a command removes at most %d, so split them over several commands", n, maxRemovalPaths)
			}
			in := cmd.InOrStdin()
			subject := removalSubject(cmd, name, paths, recursive)
			if err := confirmAction("Remove", subject, errRemoveNeedsConfirm, errRemoveDeclined, yes || force, in, cmd.ErrOrStderr(), stdinIsTerminal(in), config.GetAPIKey()); err != nil {
				return err
			}
			// An interrupt at the prompt does not stop its read, so a yes typed
			// after it must not send a removal that could only fail and then
			// be reported as possibly applied.
			if err := cmd.Context().Err(); err != nil {
				return err
			}
			body := serverlessapi.VolumeFileRemoval{
				RemovalId: uuid.New(),
				Paths:     paths,
			}
			if recursive {
				body.Recursive = &recursive
			}

			spin := cmdutil.NewSpinner(fmt.Sprintf("Removing files from Volume %s...", name))
			spin.Start()

			client := newServerlessClient(cmd, logger)
			res, err := client.RemoveVolumeFiles(cmd.Context(), name, body)
			spin.Stop()
			if err != nil {
				return volumeRemoveError(cmd, client, err, name, paths)
			}

			result := newVolumeRemovedResult(name, volumeEnvironment(cmd), paths, res)
			if len(res.MissingPaths) > 0 {
				writeMissingPaths(cmd.ErrOrStderr(), res.MissingPaths)
			}
			return output.Print(cmdutil.FormatFor(cmd), result)
		},
	}
	cmd.Flags().BoolVarP(&recursive, recursiveFlag, "r", false, "Let a path name a folder and remove every file under it")
	addDeleteConfirmFlags(cmd, &yes, &force)
	addVolumeEnvironmentFlag(cmd, logger)
	return cmd
}

// removalPaths writes each path as 'volumes files' lists it: with forward
// slashes, as put writes a Windows path, and without the trailing slash shell
// completion leaves on a folder or a leading "./", which the API takes neither
// of. A path that is still not a Volume path is refused here, naming the
// argument, since the API refuses the whole removal for it.
func removalPaths(args []string) ([]string, error) {
	paths := make([]string, len(args))
	for i, arg := range args {
		p := filepath.ToSlash(arg)
		for strings.HasPrefix(p, "./") {
			p = p[len("./"):]
		}
		p = strings.TrimRight(p, "/")
		reason := put.CheckPath(p)
		// A Windows drive path such as C:\models\a.bin becomes C:/models/a.bin,
		// which CheckPath takes as relative.
		if strings.HasPrefix(p, "/") || filepath.VolumeName(arg) != "" {
			reason = "is absolute"
		}
		if reason != "" {
			return nil, fmt.Errorf("path %q %s; give a path relative to the Volume root, as 'volumes files' lists it", arg, reason)
		}
		paths[i] = p
	}
	return paths, nil
}

// removalSubject is what the confirmation prompt says a removal removes.
func removalSubject(cmd *cobra.Command, name string, paths []string, recursive bool) string {
	what := fmt.Sprintf("%d paths", len(paths))
	if len(paths) == 1 {
		what = fmt.Sprintf("%q", paths[0])
	}
	if recursive {
		what += ", with every file under a folder,"
	}
	return deleteSubject(cmd, what+" from Volume "+name)
}

// uniquePaths is paths in their given order with repeats dropped: the API
// counts a path listed twice once.
func uniquePaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	unique := make([]string, 0, len(paths))
	for _, p := range paths {
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			unique = append(unique, p)
		}
	}
	return unique
}

// writeMissingPaths warns about the requested paths that matched no file.
func writeMissingPaths(w io.Writer, missing []string) {
	_, _ = fmt.Fprintf(w, "Warning: %d path(s) matched no file:\n", len(missing))
	for _, p := range missing {
		_, _ = fmt.Fprintf(w, "  %s\n", p)
	}
}

// volumeRemoveError explains a refused removal. A refused request removes
// nothing, but after a retry an earlier attempt may have been applied.
func volumeRemoveError(cmd *cobra.Command, client *serverlessapi.Client, err error, name string, paths []string) error {
	filesCommand := serverlessCommand(volumeEnvironment(cmd), defaultEnvironment(cmd), "volumes", "files", name)
	if interrupt := cmd.Context().Err(); interrupt != nil {
		// The request may have reached the API before the interrupt.
		return &removalInterruptedError{
			message:   fmt.Sprintf("interrupted while removing files from Volume %s: the removal may have been applied; check with '%s'", name, filesCommand),
			interrupt: interrupt,
		}
	}
	if re, ok := errors.AsType[*transport.RunwareError](err); ok && re.StatusCode == http.StatusConflict {
		switch re.ProblemType {
		case serverlessapi.ProblemVolumeRemovalPathIsFolder:
			path := "a path"
			if m := removalPathPointer.FindStringSubmatch(re.Message); m != nil {
				if i, convErr := strconv.Atoi(m[1]); convErr == nil && i < len(paths) {
					path = fmt.Sprintf("%q", paths[i])
				}
			}
			return withMessage(re, fmt.Sprintf("%s is a folder, so nothing was removed; pass -r to remove a folder and every file under it", path))
		case serverlessapi.ProblemVolumeRemovalIDReused:
			return withMessage(re, "the API already holds a different removal under this removal id, so nothing was removed; run the command again")
		}
	}
	mayHaveApplied := fmt.Sprintf("an earlier attempt may have been applied; check with '%s' or run the command again", filesCommand)
	unchanged := "nothing was removed"
	_, retried := errors.AsType[*serverlessapi.RemovalRetriedError](err)
	if retried {
		unchanged = mayHaveApplied
	}
	explained := volumeError(cmd, client, err, volumeOperation{
		action:    "Removing Volume files",
		name:      name,
		unchanged: unchanged,
	})
	//nolint:errorlint // identity check: did volumeError pass err through unexplained?
	if !retried || explained != err {
		return explained
	}
	// volumeError passed err through, so the warning is added here: in the
	// message of an API error, which text and structured output both print.
	if re, ok := errors.AsType[*transport.RunwareError](err); ok {
		return withMessage(re, re.Message+"; "+mayHaveApplied)
	}
	return fmt.Errorf("%w; %s", err, mayHaveApplied)
}

// volumeRemovedResult is what a removal did. JSON and YAML print the API's
// answer; the table adds the Volume's name and environment and how many of
// the requested paths matched a file.
type volumeRemovedResult struct {
	volume      string
	environment string
	matched     int
	result      serverlessapi.VolumeFileRemovalResult
}

func newVolumeRemovedResult(volume, environment string, paths []string, res *serverlessapi.VolumeFileRemovalResult) volumeRemovedResult {
	if res.MissingPaths == nil {
		res.MissingPaths = []string{}
	}
	return volumeRemovedResult{
		volume:      volume,
		environment: environment,
		matched:     max(len(paths)-len(res.MissingPaths), 0),
		result:      *res,
	}
}

func (r volumeRemovedResult) Headers() []string {
	return []string{colField, colValue}
}

func (r volumeRemovedResult) Rows() [][]any {
	digest := noValue
	if r.result.ManifestSha256 != nil {
		digest = *r.result.ManifestSha256
	}
	return [][]any{
		{colVolume, r.volume},
		{colEnvironment, r.environment},
		{"Paths matched", r.matched},
		{"Paths not found", len(r.result.MissingPaths)},
		{"Volume changed", formatYesNo(r.result.Changed)},
		{colFilesDigest, digest},
	}
}

func (r volumeRemovedResult) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.result)
}

// removalInterruptedError is how volumes rm fails when an interrupt stopped
// it during the removal. It is a cmdutil.ResumableError, so the CLI prints it
// even when interrupted, and it unwraps to the interrupt only, so the exit
// status still reports one and no API error replaces its message.
type removalInterruptedError struct {
	message   string
	interrupt error
}

var _ cmdutil.ResumableError = (*removalInterruptedError)(nil)

func (e *removalInterruptedError) Error() string { return e.message }

func (e *removalInterruptedError) Unwrap() error { return e.interrupt }

// Resumable marks the error as one the CLI prints even when interrupted.
func (*removalInterruptedError) Resumable() {}
