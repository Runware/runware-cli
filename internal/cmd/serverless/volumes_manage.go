package serverless

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/oapi-codegen/nullable"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/runware/runware-cli/internal/api/transport"
	"github.com/runware/runware-cli/internal/cmdutil"
	"github.com/runware/runware-cli/internal/config"
	"github.com/runware/runware-cli/internal/output"
	"github.com/spf13/cobra"
)

const (
	descriptionFlag  = "description"
	descriptionField = "description"
	// volumeNameFlag renames the Volume 'volumes update' addresses.
	volumeNameFlag = "name"
	// volumeSettingsCommand is the command that shows the organization's
	// access and limits.
	volumeSettingsCommand = "runware serverless volumes settings"
)

var (
	errNothingToUpdateOnVolume = errors.New("nothing to update; pass --name <new-name>, --description <text> or --clear description")
	errRenameToSameName        = errors.New("the new name is the Volume's current name; nothing to rename")
)

// volumeUsageNote says why the Volume sizes 'volumes list' shows do not add up
// to Stored, and why an upload that fits in Free can still be refused. The
// usage table prints it on stderr, and the usage help holds it, so each rule is
// written once.
const volumeUsageNote = `A file counts once however many Volumes, apps or environments use it, so
adding up the sizes 'volumes list' shows can give more than Stored. That list
also covers one environment, and Stored covers all of them.

An upload can be refused even when it fits in Free: content that upload
sessions hold, open or not yet cleaned up, counts against the limit too.`

// errVolumesNotEnabled makes 'volumes settings' and 'volumes usage' exit
// non-zero, after printing what they can, for an organization without Shared
// Volumes. It says what every other command says of that organization.
var errVolumesNotEnabled = errors.New(volumesNotEnabled(""))

// volumesHelpLong is the help of the volumes group.
const volumesHelpLong = `Manage Shared Volumes: named sets of files that apps mount read-only.

Create a Volume with 'volumes create', upload files with 'volumes put', then
mount it into an app with 'deploy --mount'. Workers mount the Volume's latest
files when they start. Rolling an app back does not bring back older files.
Remove files with 'volumes rm'.

A Volume belongs to one environment (--env) and is not the node-local cache
'deploy --mount kind=cache' declares.

These commands are in beta, and the API behind them may still change. Every
active organization has Shared Volumes; 'volumes settings' shows whether yours
has them.`

// addVolumeEnvironmentFlag registers --env on a Volume command that addresses
// one environment.
func addVolumeEnvironmentFlag(cmd *cobra.Command, logger *log.Logger) {
	addEnvironmentFlag(cmd, cmd.Flags(), logger, "Environment the Volume belongs to "+environmentFlagDefault)
}

func newVolumesListCmd(logger *log.Logger) *cobra.Command {
	cmd := &cobra.Command{
		Use:     connectorsListUse,
		Short:   "List Volumes",
		Long:    `List the Volumes in one environment, newest first.`,
		Example: `  runware serverless volumes list --env staging`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			spin := cmdutil.NewSpinner("Fetching Volumes...")
			spin.Start()

			client := newServerlessClient(cmd, logger)
			volumes, err := client.AllVolumes(cmd.Context())
			spin.Stop()
			if err != nil {
				return volumeError(cmd, client, err, volumeOperation{
					action: "Listing Volumes",
				})
			}

			return output.Print(cmdutil.FormatFor(cmd), volumesResult(volumes))
		},
	}
	addVolumeEnvironmentFlag(cmd, logger)
	return cmd
}

func newVolumesCreateCmd(logger *log.Logger) *cobra.Command {
	var description string

	cmd := &cobra.Command{
		Use:     "create <name>",
		Short:   "Create a Volume",
		Long:    `Create an empty Volume. Upload files to it with 'volumes put'.`,
		Example: `  runware serverless volumes create model-weights --description "Model weights"`,
		Args:    volumeNameArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			body := serverlessapi.VolumeCreate{
				Name: args[0],
			}
			if cmd.Flags().Changed(descriptionFlag) {
				body.Description = &description
			}

			spin := cmdutil.NewSpinner(fmt.Sprintf("Creating Volume %s...", body.Name))
			spin.Start()

			client := newServerlessClient(cmd, logger)
			volume, err := client.CreateVolume(cmd.Context(), body)
			spin.Stop()
			if err != nil {
				return volumeError(cmd, client, err, volumeOperation{
					action:    "Creating a Volume",
					name:      body.Name,
					creates:   true,
					unchanged: "nothing was created",
				})
			}

			return output.Print(cmdutil.FormatFor(cmd), volumeResult{
				volume: *volume,
			})
		},
	}
	cmd.Flags().StringVar(&description, descriptionFlag, "", "Description, at most 1024 characters")
	addVolumeEnvironmentFlag(cmd, logger)
	return cmd
}

func newVolumesShowCmd(logger *log.Logger) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <name>",
		Short: "Show a Volume",
		Long: `Show a Volume: its size, file count, the digest of its latest files and the
app versions that use it.`,
		Example: `  runware serverless volumes show model-weights`,
		Args:    volumeNameArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			spin := cmdutil.NewSpinner(fmt.Sprintf("Fetching Volume %s...", name))
			spin.Start()

			client := newServerlessClient(cmd, logger)
			volume, err := client.GetVolume(cmd.Context(), name)
			if err != nil {
				spin.Stop()
				return volumeError(cmd, client, err, volumeOperation{
					action: "Reading a Volume",
					name:   name,
				})
			}
			result := volumeResult{
				volume: *volume,
			}
			if cmdutil.FormatFor(cmd) == output.FormatTable {
				result.withUses = true
				// A failed read shows the uses as unavailable, never as
				// the pages read before it failed.
				refs, err := client.AllVolumeReferences(cmd.Context(), name)
				if err != nil {
					result.referencesErr = referencesUnavailable(err)
				} else {
					result.references = refs
				}
			}
			spin.Stop()

			return output.Print(cmdutil.FormatFor(cmd), result)
		},
	}
	addVolumeEnvironmentFlag(cmd, logger)
	return cmd
}

func newVolumesUpdateCmd(logger *log.Logger) *cobra.Command {
	var (
		newName     string
		description string
		clears      []string
	)

	cmd := &cobra.Command{
		Use:   "update <name>",
		Short: "Rename a Volume or change its description",
		Long: `Rename a Volume with --name, change its description with --description, or
remove the description with --clear description. One command can do both.

A renamed Volume keeps its id and its files, and the app versions that mount it
keep it: their running workers and rollbacks to them are not affected, and
apps show the new name. The old name is free at once. Update every
'deploy --mount', runware.yaml file and script that names it: a deploy that
names the old name fails, or mounts a different Volume if one is created under
that name. An upload in progress under the old name fails; run put again with
the new name.`,
		Example: `  # change the description
  runware serverless volumes update model-weights --description "Model weights, fp16"

  # rename the Volume, and change its description too
  runware serverless volumes update model-weights --name model-weights-v2 --description "Model weights, fp16"`,
		Args: volumeNameArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			body, err := volumeUpdateBody(cmd, name, newName, description, clears)
			if err != nil {
				return err
			}
			if body.Name != nil {
				return renameVolume(cmd, logger, name, body)
			}

			spin := cmdutil.NewSpinner(fmt.Sprintf("Updating Volume %s...", name))
			spin.Start()

			client := newServerlessClient(cmd, logger)
			volume, err := client.UpdateVolume(cmd.Context(), name, body, nil)
			spin.Stop()
			if err != nil {
				return volumeError(cmd, client, err, volumeOperation{
					action:    "Updating a Volume",
					name:      name,
					unchanged: "nothing was changed",
				})
			}

			return output.Print(cmdutil.FormatFor(cmd), volumeResult{
				volume: *volume,
			})
		},
	}
	cmd.Flags().StringVar(&newName, volumeNameFlag, "", "New name for the Volume; the old name is free at once")
	cmd.Flags().StringVar(&description, descriptionFlag, "", "New description, at most 1024 characters")
	addClearFlag(cmd, &clears, []string{descriptionField})
	addVolumeEnvironmentFlag(cmd, logger)
	return cmd
}

// renameVolume sends an update that renames the Volume. It reads the Volume
// first and sends the id it read, which the API requires, so a Volume that
// takes the name between the read and the rename is never renamed.
func renameVolume(cmd *cobra.Command, logger *log.Logger, name string, body serverlessapi.VolumeUpdate) error {
	if config.GetAPIKey() == "" {
		return transport.ErrNoAPIKey
	}
	newName := *body.Name
	client := newServerlessClient(cmd, logger)
	spin := cmdutil.NewSpinner(fmt.Sprintf("Renaming Volume %s...", name))
	spin.Start()
	env := volumeEnvironment(cmd)
	showNew := serverlessCommand(env, defaultEnvironment(cmd), "volumes", "show", newName)
	volume, err := client.GetVolume(cmd.Context(), name)
	if err != nil {
		spin.Stop()
		// A rename whose answer was lost leaves the old name free and the
		// new one taken, so running the command again finds no Volume to
		// read. Only a 404 for the new name too means nothing was renamed.
		if re, ok := errors.AsType[*transport.RunwareError](err); ok && re.StatusCode == http.StatusNotFound {
			_, newErr := client.GetVolume(cmd.Context(), newName)
			newRE, answered := errors.AsType[*transport.RunwareError](newErr)
			switch {
			case newErr == nil:
				return withMessage(re, fmt.Sprintf("no Volume named %s in environment %s, and one named %s exists: an earlier rename may already have taken effect, or the name is wrong; check with '%s'", name, env, newName, showNew))
			case !answered || newRE.StatusCode != http.StatusNotFound:
				return withMessage(re, fmt.Sprintf("no Volume named %s in environment %s, and reading %s failed (%v): an earlier rename may already have taken effect; check with '%s'", name, env, newName, newErr, showNew))
			}
		}
		return volumeError(cmd, client, err, volumeOperation{
			action:    "Reading the Volume to rename",
			name:      name,
			unchanged: "nothing was renamed",
		})
	}
	renamed, err := client.UpdateVolume(cmd.Context(), name, body, &volume.Id)
	spin.Stop()
	if err != nil {
		// Without an API answer the rename may have taken effect.
		if _, ok := errors.AsType[*transport.RunwareError](err); !ok {
			return fmt.Errorf("%w; the rename may have taken effect: check with '%s' before running it again", err, showNew)
		}
		op := volumeOperation{
			action:    "Renaming a Volume",
			name:      name,
			unchanged: "nothing was renamed",
		}
		re, _ := errors.AsType[*transport.RunwareError](err)
		switch re.StatusCode {
		case http.StatusConflict:
			// A conflict is about the name asked for, not the Volume's own.
			op.name = newName
		case http.StatusNotFound:
			// The rename names the Volume by the id read, so a 404 with
			// access says that Volume was renamed or deleted since; a Volume
			// under the old name now is another one. Settings that cannot
			// be read leave the API's own answer.
			switch explainVolumeNotFound(cmd.Context(), client, env, false) {
			case notFoundNoAccess:
				return withMessage(re, volumesNotEnabled("; "+op.unchanged))
			case notFoundUnexplained:
				return err
			}
			return withMessage(re, fmt.Sprintf("the Volume named %s (id %s) in environment %s was renamed or deleted after it was read, so nothing was renamed; find it by its id with '%s'",
				name, volume.Id, env, serverlessCommand(env, defaultEnvironment(cmd), "volumes", "list")))
		}
		return volumeError(cmd, client, err, op)
	}

	// The rename took effect, so the Volume is printed whatever follows.
	if err := output.Print(cmdutil.FormatFor(cmd), volumeResult{
		volume: *renamed,
	}); err != nil {
		return err
	}
	note := fmt.Sprintf("Volume %s is now %s. Update every 'deploy --mount', runware.yaml file and script that names %s: a deploy that names it fails, or mounts a different Volume if one is created under that name.\n",
		name, newName, name)
	_, _ = fmt.Fprint(cmd.ErrOrStderr(), note)
	// A Volume another caller renamed to the same name between the read and
	// the rename comes back unchanged, without the description this update
	// sent.
	if !descriptionApplied(body, renamed.Description) {
		return fmt.Errorf("volume %s is now %s, but its description was not changed: it already had that name when this update arrived, so the API changed nothing; run '%s' with --description or --clear description to change it",
			name, newName, serverlessCommand(env, defaultEnvironment(cmd), "volumes", "update", newName))
	}
	return nil
}

// descriptionApplied reports whether the Volume an update returned has the
// description the update sent: the text, or none for a cleared one. An update
// that sent none applied nothing to check.
func descriptionApplied(body serverlessapi.VolumeUpdate, got *serverlessapi.VolumeDescription) bool {
	switch {
	case !body.Description.IsSpecified():
		return true
	case body.Description.IsNull():
		return got == nil
	}
	want, err := body.Description.Get()
	return err == nil && got != nil && *got == want
}

// volumeUpdateBody is the patch the update flags ask for: a new name, and a
// description that replaces the current one or null to clear it.
func volumeUpdateBody(cmd *cobra.Command, name, newName, description string, clears []string) (serverlessapi.VolumeUpdate, error) {
	cleared, err := clearedFields(cmd.Flags(), clears, []string{descriptionField})
	if err != nil {
		return serverlessapi.VolumeUpdate{}, err
	}
	var body serverlessapi.VolumeUpdate
	sameName := false
	if cmd.Flags().Changed(volumeNameFlag) {
		if !volumeNamePattern.MatchString(newName) {
			return serverlessapi.VolumeUpdate{}, fmt.Errorf("--%s: %w", volumeNameFlag, errVolumeName)
		}
		// The Volume's own name is no rename, so a command that repeats it
		// still applies its description.
		sameName = newName == name
		if !sameName {
			body.Name = &newName
		}
	}
	switch {
	case len(cleared) > 0:
		body.Description = nullable.NewNullNullable[serverlessapi.VolumeDescription]()
	case cmd.Flags().Changed(descriptionFlag):
		body.Description = nullable.NewNullableWithValue(description)
	case sameName:
		return serverlessapi.VolumeUpdate{}, errRenameToSameName
	case body.Name == nil:
		return serverlessapi.VolumeUpdate{}, errNothingToUpdateOnVolume
	}
	return body, nil
}

func newVolumesDeleteCmd(logger *log.Logger) *cobra.Command {
	var (
		yes   bool
		force bool
	)

	cmd := &cobra.Command{
		Use:   "delete <name>",
		Short: "Delete a Volume",
		Long: `Delete a Volume. A Volume that a current app version, a deploy or a running
worker uses is not deleted; when only older app versions use it, the command
asks first, since they lose their rollback.

Confirmation is required unless --yes or --force is passed.`,
		Example: `  # delete a Volume (prompts for confirmation)
  runware serverless volumes delete model-weights

  # skip the confirmation prompt
  runware serverless volumes delete model-weights --yes`,
		Args: volumeNameArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			return deleteVolume(cmd, logger, args[0], yes || force)
		},
	}
	addDeleteConfirmFlags(cmd, &yes, &force)
	addVolumeEnvironmentFlag(cmd, logger)
	return cmd
}

// deleteVolume deletes a Volume after reading it and its references: it
// refuses a Volume in use, and names the app versions a confirmed delete takes
// the rollback from before it asks, and again when they change while it asks.
// The references come first even without a terminal, so a script that forgot
// --yes still learns what uses the Volume. The delete sends the id read
// first, which the API requires, so a Volume that takes the name between the
// read and the delete is never deleted.
func deleteVolume(cmd *cobra.Command, logger *log.Logger, name string, skipConfirm bool) error {
	if config.GetAPIKey() == "" {
		return transport.ErrNoAPIKey
	}
	in, errOut := cmd.InOrStdin(), cmd.ErrOrStderr()
	isTTY := stdinIsTerminal(in)

	client := newServerlessClient(cmd, logger)
	spin := cmdutil.NewSpinner(fmt.Sprintf("Reading Volume %s...", name))
	spin.Start()
	volume, err := client.GetVolume(cmd.Context(), name)
	spin.Stop()
	if err != nil {
		return volumeError(cmd, client, err, volumeOperation{
			action:    "Reading the Volume to delete",
			name:      name,
			unchanged: "nothing was deleted",
		})
	}
	refs, err := readDeletableReferences(cmd, client, name)
	if err != nil {
		return err
	}

	var confirmRollbackLoss bool
	for {
		confirmRollbackLoss = len(refs.RollbackTargets) > 0
		if confirmRollbackLoss {
			_, _ = fmt.Fprintf(errOut, "Deleting Volume %s removes the rollback of %s.\n", name, describeVolumeReferences(refs.RollbackTargets))
		}
		if err := confirmDelete(deleteSubject(cmd, "Volume "+name), skipConfirm, in, errOut, isTTY, config.GetAPIKey()); err != nil {
			return err
		}
		if skipConfirm {
			break
		}
		// The prompt waits without a time limit, so the confirmed rollback
		// targets may be stale: read them again, and ask again on a change.
		var fresh *serverlessapi.VolumeReferences
		fresh, err = readDeletableReferences(cmd, client, name)
		if err != nil {
			return err
		}
		if sameVolumeReferences(fresh.RollbackTargets, refs.RollbackTargets) {
			break
		}
		refs = fresh
		_, _ = fmt.Fprintf(errOut, "What uses Volume %s changed while the prompt waited.\n", name)
	}

	spin = cmdutil.NewSpinner(fmt.Sprintf("Deleting Volume %s...", name))
	spin.Start()
	err = client.DeleteVolume(cmd.Context(), name, volume.Id, confirmRollbackLoss)
	spin.Stop()
	if err != nil {
		return volumeDeleteError(cmd, client, err, name)
	}

	return output.Print(cmdutil.FormatFor(cmd), volumeDeletedResult{
		ID:           volume.Id.String(),
		Name:         name,
		Environment:  volumeEnvironment(cmd),
		LostRollback: nonNilReferences(refs.RollbackTargets),
	})
}

// readDeletableReferences reads what uses Volume name for a delete. A use
// that blocks the delete is printed and refused.
func readDeletableReferences(cmd *cobra.Command, client *serverlessapi.Client, name string) (*serverlessapi.VolumeReferences, error) {
	spin := cmdutil.NewSpinner(fmt.Sprintf("Reading what uses Volume %s...", name))
	spin.Start()
	refs, err := client.AllVolumeReferences(cmd.Context(), name)
	spin.Stop()
	if err != nil {
		return nil, volumeError(cmd, client, err, volumeOperation{
			action:    "Listing what uses a Volume, which a delete reads first,",
			name:      name,
			unchanged: "nothing was deleted",
		})
	}
	if len(refs.Blocking) > 0 {
		if err := output.Print(cmdutil.FormatFor(cmd), volumeReferencesResult(*refs)); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("volume %s is in use by %s, so nothing was deleted; remove it from those apps, wait for their deploys and workers to finish, and retry", name, describeVolumeReferences(refs.Blocking))
	}
	return refs, nil
}

// sameVolumeReferences reports whether a and b name the same app versions,
// in any order.
func sameVolumeReferences(a, b []serverlessapi.VolumeReference) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[serverlessapi.VolumeReference]struct{}, len(a))
	for _, r := range a {
		seen[r] = struct{}{}
	}
	for _, r := range b {
		if _, ok := seen[r]; !ok {
			return false
		}
	}
	return true
}

// volumeDeleteError explains a refused delete. The references were read
// before the delete, so a conflict means a use appeared in between. A 501
// comes from an older API release that does not delete this Volume, so it
// says which Volumes that release deletes and to retry only once the API
// supports this delete, not at once.
func volumeDeleteError(cmd *cobra.Command, client *serverlessapi.Client, err error, name string) error {
	re, ok := errors.AsType[*transport.RunwareError](err)
	if ok && re.StatusCode == http.StatusNotImplemented {
		return withMessage(re, fmt.Sprintf("the API answered 501 Not Implemented, so Volume %s was not deleted: this API release deletes only a Volume that has never had files published and that no app version uses; retry once it supports deleting this one", name))
	}
	if ok && re.StatusCode == http.StatusConflict {
		refsCommand := serverlessCommand(volumeEnvironment(cmd), defaultEnvironment(cmd), "volumes", "references", name)
		switch re.ProblemType {
		case serverlessapi.ProblemVolumeInUse:
			return withMessage(re, fmt.Sprintf("Volume %s came into use after its references were read, so nothing was deleted; see '%s'", name, refsCommand))
		case serverlessapi.ProblemVolumeRollbackConfirmationRequired:
			return withMessage(re, fmt.Sprintf("an older app version started using Volume %s after its references were read, so nothing was deleted; retry to review it", name))
		}
	}
	return volumeError(cmd, client, err, volumeOperation{
		action:    "Deleting a Volume",
		name:      name,
		unchanged: "the Volume was not deleted",
	})
}

func newVolumesReferencesCmd(logger *log.Logger) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "references <name>",
		Short: "List what uses a Volume",
		Long: `List the app versions that use a Volume: those that block 'volumes delete'
and the older versions a delete takes the rollback from.`,
		Example: `  runware serverless volumes references model-weights`,
		Args:    volumeNameArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			spin := cmdutil.NewSpinner(fmt.Sprintf("Reading what uses Volume %s...", name))
			spin.Start()

			client := newServerlessClient(cmd, logger)
			refs, err := client.AllVolumeReferences(cmd.Context(), name)
			spin.Stop()
			if err != nil {
				return volumeError(cmd, client, err, volumeOperation{
					action: "Listing what uses a Volume",
					name:   name,
				})
			}
			if len(refs.Blocking) == 0 && len(refs.RollbackTargets) == 0 && cmdutil.FormatFor(cmd) == output.FormatTable {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "No app version uses Volume %s.\n", name)
			}

			return output.Print(cmdutil.FormatFor(cmd), volumeReferencesResult(*refs))
		},
	}
	addVolumeEnvironmentFlag(cmd, logger)
	return cmd
}

func newVolumesFilesCmd(logger *log.Logger) *cobra.Command {
	cmd := &cobra.Command{
		Use:     "files <name>",
		Short:   "List a Volume's latest files",
		Long:    `List a Volume's latest files by path, with their sizes, modes and digests.`,
		Example: `  runware serverless volumes files model-weights`,
		Args:    volumeNameArg,
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]

			spin := cmdutil.NewSpinner(fmt.Sprintf("Fetching the files of Volume %s...", name))
			spin.Start()

			client := newServerlessClient(cmd, logger)
			files, err := client.LatestVolumeFiles(cmd.Context(), name)
			spin.Stop()
			if err != nil {
				return volumeError(cmd, client, err, volumeOperation{
					action: "Listing a Volume's files",
					name:   name,
				})
			}
			if len(files.Data) == 0 && cmdutil.FormatFor(cmd) == output.FormatTable {
				// A Volume that published files and had them all removed has
				// a file list digest and mounts as an empty folder; one that
				// never published files has none and cannot be mounted yet.
				if files.ManifestSha256 != nil {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Volume %s has no files: they were all removed. Workers mount it as an empty folder.\n", name)
				} else {
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Volume %s has no files yet.\n", name)
				}
			}

			return output.Print(cmdutil.FormatFor(cmd), volumeFilesResult(files))
		},
	}
	addVolumeEnvironmentFlag(cmd, logger)
	return cmd
}

func newVolumesSettingsCmd(logger *log.Logger) *cobra.Command {
	return &cobra.Command{
		Use:     "settings",
		Short:   "Show the organization's Shared Volume access and limits",
		Long:    `Show whether Shared Volumes are available to the organization, and its limits.`,
		Example: `  runware serverless volumes settings`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			spin := cmdutil.NewSpinner("Fetching Shared Volume settings...")
			spin.Start()

			settings, err := newServerlessClient(cmd, logger).GetVolumeSettings(cmd.Context())
			spin.Stop()
			if err != nil {
				return err
			}

			if err := output.Print(cmdutil.FormatFor(cmd), volumeSettingsResult(*settings)); err != nil {
				return err
			}
			if !settings.Available {
				return errVolumesNotEnabled
			}
			return nil
		},
	}
}

func newVolumesUsageCmd(logger *log.Logger) *cobra.Command {
	return &cobra.Command{
		Use:   "usage",
		Short: "Show the organization's Shared Volume storage against its limit",
		Long: `Show the bytes the organization's Volumes store (Stored), against its
stored-byte limit (Max stored). The table adds what is left (Free); JSON and
YAML carry the exact bytes instead.

` + volumeUsageNote + `

Like 'volumes settings', it exits non-zero when Shared Volumes are not available
to the organization, after printing the usage.`,
		Example: `  runware serverless volumes usage
  runware serverless volumes usage --format json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			spin := cmdutil.NewSpinner("Fetching Shared Volume usage...")
			spin.Start()

			settings, err := newServerlessClient(cmd, logger).GetVolumeSettings(cmd.Context())
			spin.Stop()
			if err != nil {
				return err
			}
			format := cmdutil.FormatFor(cmd)
			if err := output.Print(format, volumeUsageResult{
				StoredBytes:    settings.Usage.StoredBytes,
				MaxStoredBytes: settings.Limits.MaxStoredBytes,
			}); err != nil {
				return err
			}
			if format == output.FormatTable {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), volumeUsageNote)
			}
			if !settings.Available {
				return errVolumesNotEnabled
			}
			return nil
		},
	}
}

// volumeNameArg takes one argument, a Volume name the API accepts.
func volumeNameArg(cmd *cobra.Command, args []string) error {
	if err := cobra.ExactArgs(1)(cmd, args); err != nil {
		return err
	}
	if !volumeNamePattern.MatchString(args[0]) {
		return errVolumeName
	}
	return nil
}

// referencesUnavailable is the short reason show gives when it cannot read a
// Volume's references.
func referencesUnavailable(err error) string {
	if re, ok := errors.AsType[*transport.RunwareError](err); ok && re.StatusCode == http.StatusNotImplemented {
		return "unavailable: not implemented by the API yet"
	}
	msg, _, _ := strings.Cut(err.Error(), "\n")
	return "unavailable: " + msg
}

// volumeEnvironment is the environment a Volume command addresses.
func volumeEnvironment(cmd *cobra.Command) string {
	return cmp.Or(commandEnvironment(cmd), serverlessapi.ProductionEnvironment)
}

// volumeOperation describes the command a Shared Volume refusal stopped.
type volumeOperation struct {
	// action names the operation as the start of a sentence.
	action string
	// name is the Volume the command addresses, or "" for list.
	name string
	// creates marks an operation whose 404 cannot mean an unknown Volume.
	creates bool
	// unchanged says what did not happen, for an operation that would change
	// something, or "".
	unchanged string
}

// volumeError turns a Shared Volume refusal into one line that says what to
// do next. Any other error passes through unchanged.
func volumeError(cmd *cobra.Command, client *serverlessapi.Client, err error, op volumeOperation) error {
	re, ok := errors.AsType[*transport.RunwareError](err)
	if !ok {
		return err
	}
	unchanged := ""
	if op.unchanged != "" {
		unchanged = "; " + op.unchanged
	}
	env := volumeEnvironment(cmd)
	switch re.StatusCode {
	case http.StatusNotFound:
		// Any other cause keeps the 404 as the API said it.
		switch explainVolumeNotFound(cmd.Context(), client, env, op.name != "" && !op.creates) {
		case notFoundNoAccess:
			return withMessage(re, volumesNotEnabled(unchanged))
		case notFoundVolume:
			return withMessage(re, fmt.Sprintf("no Volume named %s in environment %s%s; list them with '%s'", op.name, env, unchanged, serverlessCommand(env, defaultEnvironment(cmd), "volumes", "list")))
		}
	case http.StatusNotImplemented:
		return withMessage(re, op.action+" is not available yet: the API answered 501 Not Implemented"+unchanged+"; retry after the API release that adds it")
	case http.StatusConflict:
		if re.ProblemType == serverlessapi.ProblemVolumeNameTaken {
			return withMessage(re, fmt.Sprintf("a Volume named %s already exists in environment %s, or one by that name is still being deleted%s; choose another name", op.name, env, unchanged))
		}
	}
	return err
}

// volumesNotEnabled says that the organization has no Shared Volumes access
// and how to check it. unchanged is "" or "; " and what did not happen.
func volumesNotEnabled(unchanged string) string {
	return "Shared Volumes are not available to this organization, which happens while it is not active, such as while it is being set up, disabled or being deleted" + unchanged + "; check it with '" + volumeSettingsCommand + "', and contact Runware support if the organization should be active"
}

// volumeNotFound is the cause of a Volume route's 404.
type volumeNotFound int

const (
	// notFoundUnexplained: the settings could not be read, so the 404 may
	// mean any cause.
	notFoundUnexplained volumeNotFound = iota
	// notFoundNoAccess: the organization has no Shared Volumes.
	notFoundNoAccess
	// notFoundVolume: the environment exists, so the Volume does not.
	notFoundVolume
	// notFoundVolumeOrEnvironment: the organization has Shared Volumes, and
	// the Volume or its environment does not exist.
	notFoundVolumeOrEnvironment
)

// explainVolumeNotFound tells the causes of a Volume route's 404 in
// environment env apart, for every Volume command to word. An organization
// without Shared Volume access gets the 404 of an unknown path on every Volume route but
// the settings, so the settings tell it apart. An unknown environment is a 404
// too, so a missing Volume is the cause only once its environment is known to
// exist. named is false for an operation whose 404 cannot mean a missing
// Volume, which skips the environment read.
func explainVolumeNotFound(ctx context.Context, client *serverlessapi.Client, env string, named bool) volumeNotFound {
	settings, err := client.GetVolumeSettings(ctx)
	switch {
	case err != nil:
		return notFoundUnexplained
	case !settings.Available:
		return notFoundNoAccess
	case named && environmentExists(ctx, client, env):
		return notFoundVolume
	}
	return notFoundVolumeOrEnvironment
}

// environmentExists reports whether the API knows environment env. Every
// organization has production; any other environment is read, and a failed
// read counts as unknown, so the caller keeps the API's own answer.
func environmentExists(ctx context.Context, client *serverlessapi.Client, env string) bool {
	if isProductionEnvironment(env) {
		return true
	}
	_, err := client.GetEnvironment(ctx, env)
	return err == nil
}

// withMessage is a copy of re that says message instead.
func withMessage(re *transport.RunwareError, message string) error {
	out := *re
	out.Message = message
	return &out
}

// describeVolumeReferences names app versions as "img-gen v7 (current app
// version), img-gen v3".
func describeVolumeReferences(refs []serverlessapi.VolumeReference) string {
	parts := make([]string, len(refs))
	for i, r := range refs {
		parts[i] = fmt.Sprintf("%s v%d", referenceApp(r), r.AppVersionNumber)
		if r.Kind != serverlessapi.VolumeReferenceRollbackTarget {
			parts[i] += " (" + volumeReferenceKind(r.Kind) + ")"
		}
	}
	return strings.Join(parts, ", ")
}

// referenceApp names the app of a use, marking a deleted app, whose id a new
// app may have taken since.
func referenceApp(r serverlessapi.VolumeReference) string {
	if r.AppDeleted {
		return r.AppId + " (deleted app)"
	}
	return r.AppId
}

// volumeReferenceKind is a reference kind in words.
func volumeReferenceKind(kind serverlessapi.VolumeReferenceKind) string {
	return strings.ReplaceAll(string(kind), "-", " ")
}

func nonNilReferences(refs []serverlessapi.VolumeReference) []serverlessapi.VolumeReference {
	if refs == nil {
		return []serverlessapi.VolumeReference{}
	}
	return refs
}
