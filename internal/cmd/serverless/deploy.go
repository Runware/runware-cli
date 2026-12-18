package serverless

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/log"
	"github.com/google/uuid"
	serverlessapi "github.com/runware/runware-cli/internal/api/serverless"
	"github.com/runware/runware-cli/internal/cmdutil"
	"github.com/runware/runware-cli/internal/output"
	"github.com/spf13/cobra"
)

const deploySourceChoice = "pass an entry file, --container, or --from"

var codeOnlyDeployFlags = []string{
	"src-dir",
	"base-image",
	"requirement",
	"extra-index-url",
}

// fromOnlyConflictFlags name a local source, which --from already supplies.
var fromOnlyConflictFlags = []string{
	"src-dir",
	"container",
}

const appNameFlag = "name"

// shmSizeFlag sets the worker's /dev/shm size in MiB on deploy and apps scale.
const shmSizeFlag = "shm-size"

// workerConcurrencyFlag sets how many queued tasks one worker runs at once, on
// deploy and apps scale. volumes put has its own --concurrency for upload parts.
const workerConcurrencyFlag = "concurrency"

const workerConcurrencyHelp = "Requests one worker serves at once; queued tasks run as a continuous batch (at least 1; server default 1)"

// workerConcurrencyScaleHelp is the scale command's help: there an omitted flag keeps
// the app's value, and the server default applies only when an app is created.
const workerConcurrencyScaleHelp = "Requests one worker serves at once; queued tasks run as a continuous batch (at least 1; omit to keep the app's value)"

const shmSizeHelp = "Size of the worker's /dev/shm in MiB (server default 2048, or the worker's memory when smaller; at least 64, at most the worker's memory, which --gpu-type and --gpus-per-worker set). /dev/shm in use counts against the worker's memory, and a change makes the next worker start cold"

// createOnlyDeployFlags apply to CreateApp only. On an existing app a flag is
// accepted when its value matches the app, and a changed value is rejected, so
// a leftover create invocation cannot wipe environment variables or silently
// no-op. --volume matches when the app already has every cache it names
// (requestedCachesHeld). --mount is not here: its Shared Volume entries replace
// the mounts of the version an update records, and its caches are checked as
// --volume's are.
var createOnlyDeployFlags = []string{
	"gpu-type",
	"region",
	appNameFlag,
	"max-workers",
	"idle-ttl",
	"scaling-delay",
	"min-workers",
	"gpus-per-worker",
	"fallback-gpu-type",
	"min-available-workers",
	"available-workers-pct",
	workerConcurrencyFlag,
	shmSizeFlag,
	volumeFlag,
	"secret",
	envVarFlag,
	"env-file",
}

// deploySource is the packed archive's type plus the fields CreateApp needs
// once the upload publishes a sourceId.
type deploySource struct {
	sourceType   serverlessapi.AppSourceType
	baseImage    string
	modelFile    string
	requirements []string
}

func (s deploySource) appSource(sourceID uuid.UUID) (serverlessapi.AppSourceUpsert, error) {
	switch s.sourceType {
	case serverlessapi.AppSourceTypeContainer:
		return serverlessapi.NewContainerAppSource(serverlessapi.ContainerSource{
			SourceId: sourceID,
		})
	case serverlessapi.AppSourceTypeCode:
		return serverlessapi.NewCodeAppSource(serverlessapi.CodeSourceUpsert{
			BaseImage: s.baseImage,
			Codebase: serverlessapi.CodebaseSource{
				SourceId:  sourceID,
				ModelFile: s.modelFile,
			},
			Requirements: optionalStringSlice(s.requirements),
		})
	default:
		return serverlessapi.AppSourceUpsert{}, fmt.Errorf("unsupported source type %q", s.sourceType)
	}
}

func validateDeployArgs(cmd *cobra.Command, args []string, containerDir, from string) error {
	hasFile := len(args) == 1
	hasContainer := containerDir != ""
	hasFrom := from != ""

	chosen := 0
	for _, picked := range []bool{hasFile, hasContainer, hasFrom} {
		if picked {
			chosen++
		}
	}
	if chosen != 1 {
		if chosen == 0 {
			// A mounts change records a version with the image the app runs
			// now, so it needs no source; resolveDeployTarget refuses it on a
			// create.
			// --no-mounts=false removes nothing, so only a true value counts.
			removeMounts, _ := cmd.Flags().GetBool(noMountsFlag)
			if cmd.Flags().Changed(mountFlag) || removeMounts {
				return refuseCodeOnlyFlags(cmd, "pass a source to use it, or leave it out to change only the mounts")
			}
			return fmt.Errorf("%s", deploySourceChoice)
		}
		return fmt.Errorf("%s, not more than one", deploySourceChoice)
	}

	if hasFrom {
		for _, name := range fromOnlyConflictFlags {
			if cmd.Flags().Changed(name) {
				return fmt.Errorf("--%s names a local source; --from takes the source from the archive", name)
			}
		}
		// The source type is inside the archive, so the code-only flags cannot be
		// judged yet. refuseCodeOnlyFlags runs again once the manifest is read.
		return nil
	}
	if !hasContainer {
		return nil
	}
	return refuseCodeOnlyFlags(cmd, "omit it when using --container")
}

// refuseCodeOnlyFlags rejects the flags a container deploy has no use for. A
// deploy that accepted and then discarded them would differ from the command
// the person wrote without saying so.
func refuseCodeOnlyFlags(cmd *cobra.Command, remedy string) error {
	for _, name := range codeOnlyDeployFlags {
		if cmd.Flags().Changed(name) {
			return fmt.Errorf("--%s applies to code deploys only; %s", name, remedy)
		}
	}
	return nil
}

func buildDeployArchive(srcDir, containerDir, baseImage string, requirements []string, args []string) ([]byte, deploySource, error) {
	if containerDir != "" {
		archive, err := packContainerDirectory(containerDir)
		if err != nil {
			return nil, deploySource{}, err
		}
		return archive, deploySource{
			sourceType: serverlessapi.AppSourceTypeContainer,
		}, nil
	}

	archive, modelFile, err := packDirectory(srcDir, args[0])
	if err != nil {
		return nil, deploySource{}, err
	}
	return archive, deploySource{
		sourceType:   serverlessapi.AppSourceTypeCode,
		baseImage:    baseImage,
		modelFile:    modelFile,
		requirements: requirements,
	}, nil
}

func newDeployCmd(logger *log.Logger) *cobra.Command {
	var (
		id                  string
		name                string
		maxWorkers          int32
		idleTTL             int32
		scalingDelay        int32
		baseImage           string
		gpuType             string
		region              string
		requirements        []string
		extraIndexURLs      []string
		minWorkers          int32
		gpusPerWorker       int32
		fallbackGPUType     string
		minAvailableWorkers int32
		availableWorkersPct int32
		concurrency         int32
		shmSizeMib          int32
		srcDir              string
		containerDir        string
		from                string
		volumes             []string
		mounts              []string
		removeMounts        bool
		secrets             []string
		envVars             []string
		envFiles            []string
		wait                bool
		timeout             time.Duration
		pollInterval        time.Duration
	)

	cmd := &cobra.Command{
		Use:   "deploy [file]",
		Short: "Create or update a serverless application",
		Long: `Create or update a serverless application from Python code or a container source.

The same --id can run once in each environment as a separate copy, with its
own versions, workers, variables and secrets. --env selects the copy this
deploy creates or updates, else the default environment (RUNWARE_ENV, else the
config's) or production.

A first deploy of an --id in an environment creates that copy. A later deploy
with the same --id and environment uploads a new source, records version N+1,
and rolls it when the build is ready. A source update on a stopped application
is 409.

Create-only flags are --region, --gpu-type, --name, --max-workers, --idle-ttl,
--scaling-delay, --min-workers, --gpus-per-worker, --fallback-gpu-type,
--min-available-workers, --available-workers-pct, --concurrency, --shm-size,
--volume, --secret, --env-var and --env-file.

On an existing copy, a create-only flag is accepted when its value matches the
app, and a changed value is rejected; one error names every changed flag.
Change workers with 'apps scale', attach a secret later with 'secrets attach',
change environment variables with 'apps env-vars', and the display name with
'apps rename'. A cache, from --mount kind=cache or --volume, is accepted on an
existing copy when the app already has it, and a new one is rejected: caches
are set at create.

--region selects one region on create; omitted means global, where the
platform picks where the app runs. See 'regions list' for allowed regions.
Later deploys keep that region. To pin a global app to where it already runs,
use 'apps pin-region'. To move an app, create another one. The API hostname
stays the same for every region.

A code deploy takes a Python entry file. The whole source directory is zipped
and submitted as the application source, so the entry file can import its own
modules and read its own data files. That directory is the working directory
unless --src-dir says otherwise.

The entry file must live inside the source directory. A relative path is resolved
inside it; an absolute path is taken as given.

A container deploy takes --container pointing at a directory whose root contains
Dockerfile and container.yaml (plus any build-context files the Dockerfile
copies). The directory is zipped and uploaded as source type container. Runware
builds a hosted wrapper image from that archive; the version records a buildId,
not a customer image reference. Invalid container.yaml is rejected on create
(400 if it cannot be parsed, 422 if it breaks a rule). The app stays
initializing until that first build rolls out. Pass --wait to poll until the
application is active or failed, and --timeout to bound that wait. A successful
wait is not a live worker:
minWorkers=0 stays scaled to zero until the first invoke.

--container cannot be combined with an entry file, --src-dir, --base-image,
--requirement, or --extra-index-url.

--from takes the URL of a packaged source: a zip whose root holds the app's
files and a runware.yaml recording the deploy options. The CLI fetches it,
reads that file, and deploys what it describes, so a published example deploys
in one command instead of a clone and a command. Flags still win over the
file, so the same archive goes to another GPU type or another --id without
being edited first. The file is checked first, whole: a flag does not repair an
invalid value in it. An --env-var or --env-file sets one key over the
manifest's and leaves the rest, a cache from --mount or --volume replaces the
manifest's caches and a Shared Volume --mount its Shared Volume mounts, while
--requirement and --secret replace the manifest's whole list, and --extra-index-url adds to the manifest
requirements. The archive supplies the source directory,
so --from cannot be combined with an entry file, --container, or --src-dir.

--from only creates. A manifest names an id, and deploying it over an
application that already has that id would roll the archive out as that
application's next version, running this code with the secrets, environment
variables and caches it already has. So an existing id is refused: pass --id
to create a separate application, or unpack the archive and deploy the
directory to update the one that is there.

A runware.yaml carries no secret values. Its secrets name what the app needs,
and each one has to already exist in the environment. A manifest key this CLI
does not know is an error rather than a silent omission, which is what
configVersion is there to tell apart.

Exclude what the app does not need with a .runwareignore file at the root of the
source directory; it takes gitignore syntax. A .gitignore is NOT consulted --
what a project keeps out of version control is a different question from what it
ships. Either way .env files are never uploaded, and neither are .git,
__pycache__, .venv, node_modules or the usual build and tool caches.

Pass --env-var or --env-file on create to set the application's initial
environment variables. Change a variable afterwards with 'apps env-vars set'
or 'apps env-vars unset': a change records a new version with the same image
and rolls the workload when the app is active, initializing, or failed and its
image is deployable. A stopped or stopping app applies it on resume. A write
during an in-flight rollout returns 409 and does not store the value. Prefer
--env-file for anything secret: a value passed as --env-var is visible in the
process list and recorded in shell history.

--mount takes one entry of the app's mounts, in the API's own fields.
kind=cache,mountPath=<path> declares a cache. kind=volume,name=<volume>,
mountPath=<path>, or the short <volume>:<path>, mounts a Shared Volume of the
same environment read-only; Shared Volume mounts are in beta. On an update the
Shared Volume entries replace the app's, and --no-mounts removes them.

Anything the app downloads at runtime belongs in a cache, a node-local
directory declared with --mount kind=cache,mountPath=<path>; --volume <path> is
its deprecated older form. Caches are set at create: a later deploy may repeat
a cache the app has, and one that adds a cache is rejected. The app runs in a
sandbox whose filesystem is part of the checkpointed state, so a
download outside a cache is copied into every checkpoint and fetched again on
every cold start. A cache keeps it out of every checkpoint, and a cold start on
the same node finds it there. A cache lives on one node: the app's workers on
that node share it, so two of them can write to it at once, no other node sees
it, and the platform can clear it, so the app must be able to download its
files again.
Files that every worker reads belong on a Shared Volume, mounted with --mount
(see 'volumes').

--secret NAME, or NAME=ENV_VAR, attaches an existing secret of the same
environment at create so the first rollout carries it. Repeat the flag for
more than one. Attach or detach later with 'secrets attach' and
'secrets detach'.

Worker settings are supplied via flags on create, including a fallback GPU
type and the idle-worker buffer. Endpoints are derived server-side from the
SDK (code) or from container.yaml (container).

A code app's endpoint path is its handler's method name with underscores turned
into hyphens, so renaming a method moves a public endpoint and 404s its callers.
Updating an existing application with --wait reports what the deploy did to the
endpoint set once the rollout lands. It is a report, not a gate: renaming an
endpoint on purpose is allowed. A first deploy with --wait prints the endpoint
paths and an invoke example once the application is active.`,
		Example: `  # deploy the current directory, with app.py as the entry point
  runware serverless deploy ./app.py --id my-app --gpu-type h100

  # update source on an existing application
  runware serverless deploy ./app.py --id my-app --wait

  # create or update the staging copy of the application
  runware serverless deploy ./app.py --id my-app --gpu-type h100 --env staging

  # deploy a project that lives elsewhere; app.py is resolved inside --src-dir
  runware serverless deploy app.py --src-dir ~/projects/my-app --id my-app --gpu-type h100

  # an entry file in a subdirectory of the project
  runware serverless deploy src/app.py --src-dir ~/projects/my-app --id my-app --gpu-type h100

  # pass a token to the worker without putting it in the process list
  printf 'HF_TOKEN=%s' "$token" > .env.deploy
  runware serverless deploy model.py --id my-app --gpu-type l40s --env-file .env.deploy

  # keep downloaded model weights in a node-local cache
  runware serverless deploy model.py --id my-app --gpu-type l40s \
    --mount kind=cache,mountPath=/root/.cache/huggingface

  # mount a Shared Volume read-only, in the long or the short form
  runware serverless deploy model.py --id my-app --gpu-type l40s \
    --mount kind=volume,name=model-weights,mountPath=/models
  runware serverless deploy model.py --id my-app --gpu-type l40s \
    --mount model-weights:/models

  # attach an existing secret and keep one idle worker warm
  runware serverless deploy ./app.py --id my-app --gpu-type h100 \
    --secret HF_TOKEN=HUGGING_FACE_HUB_TOKEN --min-available-workers 1

  # override worker settings and base image
  runware serverless deploy ./app.py --id my-app --name "My App" \
    --max-workers 2 --idle-ttl 120 --gpu-type h100 \
    --base-image python:3.12-slim --requirement torch

  # deploy a container source (Dockerfile + container.yaml at the directory root)
  runware serverless deploy --id my-app --gpu-type h100 --container ./wrapper

  # wait until the first rollout is active or failed
  runware serverless deploy ./app.py --id my-app --gpu-type h100 --wait --timeout 10m

  # deploy a packaged source, reading its id and options from its runware.yaml
  runware serverless deploy --from https://runware.ai/docs/serverless/examples/echo.zip

  # the same archive under another id and on another GPU type
  runware serverless deploy --from https://runware.ai/docs/serverless/examples/echo.zip \
    --id my-echo --gpu-type l40s`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("region") {
				if err := validateRegion(region); err != nil {
					return err
				}
			}
			if err := validateWaitFlags(cmd, wait, timeout); err != nil {
				return err
			}
			if err := validateDeployArgs(cmd, args, containerDir, from); err != nil {
				return err
			}
			// --no-mounts conflicts only with the Shared Volume entries of
			// --mount. A cache is not one: the app keeps its caches, and a
			// deploy may repeat one beside --no-mounts, as with --volume.
			if _, flagVolumes := mountKindsOf(mounts); removeMounts && flagVolumes {
				return fmt.Errorf("--%s removes every Shared Volume mount, so it takes no Shared Volume --%s; pass one or the other", noMountsFlag, mountFlag)
			}

			var (
				manifest    deployManifest
				manifestEnv map[string]string
				// manifestSources are the mounts a --from deploy keeps from
				// its runware.yaml, named by their key in an error.
				manifestSources []mountSource
			)
			if from != "" {
				dir, cleanup, err := fetchSourceArchive(cmd.Context(), from)
				if err != nil {
					return err
				}
				defer cleanup()

				if manifest, err = readDeployManifest(dir); err != nil {
					return err
				}

				// The manifest's own values, for every flag the command line left
				// alone. A passed flag wins, which is what lets one packaged source
				// deploy on another GPU type without being edited first.
				//
				// Nothing here marks a flag as changed. The create-only flags are
				// refused on an update by exactly that test, and a deploy from a
				// packaged source only ever creates, so the manifest's own values
				// always reach a create.
				if manifest.Source.Type == string(serverlessapi.AppSourceTypeContainer) {
					if err := refuseCodeOnlyFlags(cmd, "this archive holds a container source"); err != nil {
						return err
					}
				}

				args, srcDir, containerDir = manifest.localSource(dir)
				id = manifestString(cmd, "id", id, manifest.ID)
				name = manifestString(cmd, appNameFlag, name, manifest.Name)
				baseImage = manifestString(cmd, "base-image", baseImage, manifest.Build.BaseImage)
				gpuType = manifestString(cmd, "gpu-type", gpuType, manifest.Compute.GpuType)
				maxWorkers = manifestInt32(cmd, "max-workers", maxWorkers, manifest.Compute.MaxWorkers)
				idleTTL = manifestInt32(cmd, "idle-ttl", idleTTL, manifest.Compute.IdleTTL)
				scalingDelay = manifestInt32(cmd, "scaling-delay", scalingDelay, manifest.Compute.ScalingDelay)
				if !cmd.Flags().Changed("requirement") {
					requirements = manifest.Build.Requirements
				}
				// Flags replace the manifest's entries of their own kind:
				// caches replace its caches, from volumes and mounts alike,
				// and Shared Volume mounts its Shared Volume mounts. Adding a
				// Shared Volume to an example then keeps the example's cache,
				// which could not be added once the app exists.
				flagCaches, flagVolumes := mountKindsOf(mounts)
				flagCaches = flagCaches || cmd.Flags().Changed(volumeFlag)
				var manifestMounts []string
				if !flagCaches {
					manifestSources = append(manifestSources, mountSource{
						label: manifestFile + " volumes",
						paths: true,
						specs: manifest.Volumes,
					})
					if len(manifest.Volumes) > 0 {
						_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: volumes is deprecated; declare each cache under mounts with kind: cache\n", manifestFile)
					}
					manifestMounts = append(manifestMounts, manifest.mountFlagsOfKind(true)...)
				}
				if !flagVolumes {
					manifestMounts = append(manifestMounts, manifest.mountFlagsOfKind(false)...)
				}
				manifestSources = append(manifestSources, mountSource{
					label: manifestFile + " mounts",
					specs: manifestMounts,
				})
				// The map itself, not rendered as KEY=VALUE: a value that
				// legitimately carries quotes would be unquoted a second time
				// on the way back in.
				//
				// Passed whether or not --env-var was, because
				// buildEnvironmentVariables reads it before --env-file and
				// --env-var. One flag then overrides one key rather than
				// dropping the whole set a template needs to run.
				manifestEnv = manifest.EnvVars
				if !cmd.Flags().Changed("secret") {
					secrets = manifest.secretFlags()
				}
			}

			if id == "" {
				return fmt.Errorf("--id is required")
			}
			// A mounts-only update: validateDeployArgs let it through without
			// a source.
			sourceless := len(args) == 0 && srcDir == "" && containerDir == ""
			if err := validateGPUsPerWorkerFlag(cmd, gpusPerWorker); err != nil {
				return err
			}
			if cmd.Flags().Changed("available-workers-pct") {
				if err := validateAvailableWorkersPct(availableWorkersPct); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed(workerConcurrencyFlag) {
				if err := validateConcurrency(concurrency); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed(shmSizeFlag) {
				if err := validateShmSize(shmSizeMib); err != nil {
					return err
				}
			}
			if cmd.Flags().Changed(appNameFlag) {
				if err := validateAppName(name); err != nil {
					return err
				}
			}
			if name == "" {
				name = id
			}

			for _, raw := range extraIndexURLs {
				if err := validateExtraIndexURL(raw); err != nil {
					return err
				}
				requirements = append(requirements, "--extra-index-url "+raw)
			}
			// Manifest entries, --requirement, and the lines just appended are
			// one slice now. An index URL in any of them is stored with the
			// source, so a credential has to be refused before the archive exists.
			if err := validateRequirementIndexURLs(requirements); err != nil {
				return err
			}

			// Before the archive and the upload: a path mistake should cost
			// nothing.
			requested, err := buildSandboxPaths(volumes, mounts, manifestSources...)
			if err != nil {
				return err
			}

			var (
				archive []byte
				source  deploySource
			)
			if !sourceless {
				archive, source, err = buildDeployArchive(srcDir, containerDir, baseImage, requirements, args)
				if err != nil {
					return err
				}
			}

			client := newServerlessClient(cmd, logger)

			update, err := resolveDeployTarget(cmd, client, id, gpuType, from, sourceless)
			if err != nil {
				return err
			}
			if !update && removeMounts {
				return fmt.Errorf("--%s applies to an existing application; %s does not exist yet", noMountsFlag, id)
			}
			// A create sends every entry. An update sends only the Shared Volume
			// entries, which replace the app's; its caches were checked against the
			// app's own (validateUpdateDeployFlags), and sending them changes nothing.
			appMounts := requested.all()
			if update {
				appMounts = requested.updateMounts(removeMounts)
				if sourceless && appMounts == nil {
					return fmt.Errorf("caches are set at create, so a deploy without a source has nothing to change; pass a Shared Volume --%s or --%s to change the mounts", mountFlag, noMountsFlag)
				}
			}
			if requested.hasVolumes() {
				if err := requireVolumesAvailable(cmd.Context(), client); err != nil {
					return err
				}
			}

			// The set the app serves now, to compare against what the new version
			// publishes. Only on an update we will wait for: a create has no
			// previous set, and without --wait this returns before the build that
			// decides the new one. A read failure costs the warning, not the deploy.
			var (
				endpointsBefore []string
				versionBefore   *uuid.UUID
				canCompare      bool
			)
			if update && wait && !sourceless {
				endpointsBefore, versionBefore, canCompare = endpointComparisonBase(cmd.Context(), client, id)
			}

			var (
				appEnv     *map[string]string
				appSecrets *[]serverlessapi.SecretAttach
			)
			if !update {
				appEnv, err = buildEnvironmentVariables(envFiles, envVars, manifestEnv)
				if err != nil {
					return err
				}
				appSecrets, err = parseSecretAttaches(secrets)
				if err != nil {
					return err
				}
			}

			var appSource *serverlessapi.AppSourceUpsert
			if !sourceless {
				spin := cmdutil.NewSpinner(fmt.Sprintf("Uploading source for %s...", id))
				spin.Start()
				sourceID, err := uploadSource(cmd.Context(), client, archive, source.sourceType)
				spin.Stop()
				if err != nil {
					return err
				}
				upsert, err := source.appSource(sourceID)
				if err != nil {
					return fmt.Errorf("build application source: %w", err)
				}
				appSource = &upsert
			}

			var (
				app  *serverlessapi.App
				spin *cmdutil.Spinner
			)
			if update {
				spin = cmdutil.NewSpinner(fmt.Sprintf("Updating application %s...", id))
				spin.Start()
				app, err = client.UpdateApp(cmd.Context(), id, serverlessapi.AppUpdate{
					AppSource: appSource,
					Mounts:    appMounts,
				})
			} else {
				spin = cmdutil.NewSpinner(fmt.Sprintf("Creating application %s...", id))
				spin.Start()
				app, err = client.CreateApp(cmd.Context(), serverlessapi.AppCreate{
					AppId:                id,
					AppName:              name,
					Regions:              createRegions(region),
					AppSource:            *appSource,
					Mounts:               appMounts,
					EnvironmentVariables: appEnv,
					Secrets:              appSecrets,
					Configuration: serverlessapi.WorkerConfigCreate{
						MaxWorkers:          maxWorkers,
						IdleTtlSecs:         idleTTL,
						ScalingDelaySecs:    scalingDelay,
						GpuType:             gpuType,
						MinWorkers:          manifestInt32Ptr(cmd, "min-workers", minWorkers, manifest.Compute.MinWorkers),
						GpusPerWorker:       manifestInt32Ptr(cmd, "gpus-per-worker", gpusPerWorker, manifest.Compute.GpusPerWorker),
						FallbackGpuType:     manifestStringPtr(cmd, "fallback-gpu-type", fallbackGPUType, manifest.Compute.FallbackGpuType),
						MinAvailableWorkers: manifestInt32Ptr(cmd, "min-available-workers", minAvailableWorkers, manifest.Compute.MinAvailableWorkers),
						AvailableWorkersPct: manifestInt32Ptr(cmd, "available-workers-pct", availableWorkersPct, manifest.Compute.AvailableWorkersPct),
						Concurrency:         manifestInt32Ptr(cmd, workerConcurrencyFlag, concurrency, manifest.Compute.Concurrency),
						ShmSizeMib:          manifestInt32Ptr(cmd, shmSizeFlag, shmSizeMib, manifest.Compute.ShmSizeMib),
					},
				})
			}
			if err != nil {
				spin.Stop()
				return err
			}
			appID := app.AppId
			waitCtx, cancelWait := waitContext(cmd.Context(), timeout)
			defer cancelWait()
			// A mounts-only update pins its version in the write itself, and an
			// unchanged list pins nothing, so the pin cannot tell when workers
			// roll; on a stopping app the change waits for the resume, and polling
			// would only wait out the drain. The write's answer decides, and the
			// command says what is left instead of waiting on it.
			rolloutNote, rollsLater := activateWaitNote(app.Status)
			waitOnApp := wait && (!sourceless || !rollsLater)
			watch := &workerWatch{client: client, appID: appID}
			if waitOnApp && !serverlessapi.AppDeployTerminal(app.Status) {
				var lastStatus string
				app, err = waitForAppDeploy(waitCtx, client, appID, pollInterval, func(appStatus, buildStatus string) {
					if trouble, changed := watch.observe(waitCtx); changed {
						_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Application %s: %s\n", appID, trouble)
					}
					msg := deployWaitMessage(appID, appStatus, buildStatus)
					if msg == lastStatus {
						return
					}
					lastStatus = msg
					_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s\n", msg)
					spin.SetMessage(msg)
				})
				if err != nil {
					spin.Stop()
					if cause := watch.cause(); cause != "" && waitCtx.Err() == context.DeadlineExceeded {
						return fmt.Errorf("%w; last seen: %s", waitTimeoutErr(waitCtx, err, "application "+appID, timeout), cause)
					}
					return waitTimeoutErr(waitCtx, err, "application "+appID, timeout)
				}
			}
			spin.Stop()

			if wait && !waitOnApp {
				_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Application %s is %s; %s.\n", app.AppId, app.Status, rolloutNote)
			}

			// The endpoint rows are the outgoing version's until the submitted one
			// activates, and a source update on an already-active app answers
			// `active` throughout its build — so the wait above returns at once and
			// says nothing about whether this deploy landed. The pin is what moves
			// when it does.
			if canCompare {
				settled, err := waitForSubmittedVersion(waitCtx, client, app.AppId, versionBefore, pollInterval)
				if waitCtx.Err() == context.DeadlineExceeded {
					return waitTimeoutErr(waitCtx, err, "application "+app.AppId, timeout)
				}
				if err == nil && activationMoved(versionBefore, settled.ActiveVersionId) {
					if paths, err := deployEndpointPaths(cmd.Context(), client, app.AppId); err == nil {
						reportEndpointSetChange(cmd.ErrOrStderr(), compareEndpointSets(endpointsBefore, paths))
					}
				}
			} else if wait && !update && app.Status == serverlessapi.AppStatusActive {
				if paths, err := deployEndpointPaths(cmd.Context(), client, app.AppId); err == nil {
					reportDeployEndpoints(cmd.ErrOrStderr(), app, paths, defaultEnvironment(cmd))
				}
			}

			if err := output.Print(cmdutil.FormatFor(cmd), deployResult{
				appResult: appResult(*app),
				mounts:    appMounts,
			}); err != nil {
				return err
			}
			if !waitOnApp {
				return nil
			}
			return appFailedErr(cmd.Context(), client, app, defaultEnvironment(cmd), watch.cause())
		},
	}

	cmd.Flags().StringVar(&srcDir, "src-dir", "", "Directory to package as the application source (default: the working directory; code deploys only)")
	cmd.Flags().StringVar(&region, "region", "", "Region for a new app (default: global; see 'serverless regions list'); create only")
	cmd.Flags().StringVar(&containerDir, "container", "", "Directory whose root contains Dockerfile and container.yaml")
	cmd.Flags().StringVar(&from, "from", "", "URL of a packaged source to fetch and deploy as a new application, reading its "+manifestFile)
	cmd.Flags().StringArrayVar(&volumes, volumeFlag, nil, "Absolute path inside the app for a node-local cache directory; set at create (repeatable)")
	_ = cmd.Flags().MarkDeprecated(volumeFlag, "declare a cache with --mount kind=cache,mountPath=<path>")
	cmd.Flags().StringArrayVar(&mounts, mountFlag, nil, "One entry of the app's mounts: kind=cache,mountPath=<path> declares a node-local cache, set at create; kind=volume,name=<volume>,mountPath=<path>, or <volume>:<path>, mounts a Shared Volume of the same environment read-only (beta), and on an update these replace the app's (repeatable)")
	cmd.Flags().BoolVar(&removeMounts, noMountsFlag, false, "Remove every Shared Volume mount of an existing application (beta)")
	cmd.Flags().StringArrayVar(&secrets, "secret", nil, "Secret of the same environment to attach at create, as NAME or NAME=ENV_VAR (repeatable)")
	cmd.Flags().StringArrayVar(&envVars, envVarFlag, nil, "Environment variable as KEY=VALUE (repeatable)")
	cmd.Flags().StringArrayVar(&envFiles, "env-file", nil, "File of KEY=VALUE lines to read environment variables from (repeatable)")
	cmd.Flags().StringVar(&id, "id", "", "Application ID (immutable, lowercase slug)")
	cmd.Flags().StringVar(&name, appNameFlag, "", "Display name (defaults to --id)")
	cmd.Flags().Int32Var(&maxWorkers, "max-workers", 1, "Maximum number of workers")
	cmd.Flags().Int32Var(&idleTTL, "idle-ttl", 60, "Idle TTL in seconds before scaling down")
	cmd.Flags().Int32Var(&scalingDelay, "scaling-delay", 10, "Scaling delay in seconds")
	cmd.Flags().StringVar(&baseImage, "base-image", "python:3.12-slim", "Builder base image (code deploys only; needs Python 3.12 or newer)")
	cmd.Flags().StringVar(&gpuType, "gpu-type", "", "GPU type ID (see 'serverless gpus'; required when creating)")
	cmd.Flags().StringArrayVar(&requirements, "requirement", nil, "Additional pip package to install (repeatable; code deploys only)")
	cmd.Flags().StringArrayVar(&extraIndexURLs, "extra-index-url", nil, "Extra package index for a code deploy, as an http or https URL with no credentials (repeatable). uv reads the index; its first-index strategy takes a package this index also publishes from this index only, not pip's best match across indexes")
	cmd.Flags().Int32Var(&minWorkers, "min-workers", 0, "Minimum number of workers")
	cmd.Flags().Int32Var(&gpusPerWorker, "gpus-per-worker", 1, "GPUs allocated per worker ("+gpusPerWorkerValuesText()+")")
	cmd.Flags().StringVar(&fallbackGPUType, "fallback-gpu-type", "", "Secondary GPU type if the preferred type is unavailable")
	cmd.Flags().Int32Var(&minAvailableWorkers, "min-available-workers", 0, "Minimum idle workers kept as a buffer")
	cmd.Flags().Int32Var(&availableWorkersPct, "available-workers-pct", 0, "Idle-worker buffer as a percentage of load (0-100)")
	cmd.Flags().Int32Var(&concurrency, workerConcurrencyFlag, 0, workerConcurrencyHelp)
	cmd.Flags().Int32Var(&shmSizeMib, shmSizeFlag, 0, shmSizeHelp)
	cmd.Flags().BoolVar(&wait, "wait", false, "Poll until the application is active or failed")
	cmd.Flags().DurationVar(&timeout, "timeout", 0, "Maximum time to wait (0 = no limit)")
	cmd.Flags().DurationVar(&pollInterval, "poll-interval", 2*time.Second, "Polling interval when waiting for the application")
	addEnvironmentFlag(cmd, cmd.Flags(), logger, environmentFlagHelp)

	return cmd
}

// resolveDeployTarget reports whether the deploy updates an existing copy or
// creates one. Before the archive is uploaded it refuses a copy that is still
// deleting, create-only flags on an update, and an unknown --env or a missing
// --gpu-type on a create. A sourceless deploy only changes the mounts of an
// existing copy, so it is refused when there is none.
func resolveDeployTarget(cmd *cobra.Command, client *serverlessapi.Client, id, gpuType, from string, sourceless bool) (update bool, err error) {
	app, err := existingApp(cmd.Context(), client, id)
	if err != nil {
		return false, err
	}
	if app != nil {
		if app.Status == serverlessapi.AppStatusDeleting {
			return false, fmt.Errorf("application %q is deleting; wait until it is deleted, then deploy", id)
		}
		if from != "" {
			return false, fmt.Errorf(
				"application %q already exists, and --from only creates: deploying would roll out this archive as the next version of that application, which keeps the secrets, environment variables and caches it has now. Pass --id to create a separate application, or unpack the archive and deploy the directory to update that one",
				id,
			)
		}
		return true, validateUpdateDeployFlags(cmd, app)
	}
	if sourceless {
		return false, fmt.Errorf(
			"application %q does not exist in this environment, and a deploy without a source only changes the mounts of an existing one; %s to create it",
			id, deploySourceChoice,
		)
	}
	if err := requireEnvironment(cmd.Context(), client, commandEnvironment(cmd)); err != nil {
		return false, err
	}
	region, err := cmd.Flags().GetString("region")
	if err != nil {
		return false, err
	}
	if err := checkRegionAllowed(cmd, client, region); err != nil {
		return false, err
	}
	return false, validateCreateDeployGPU(gpuType)
}

// existingApp returns the copy in the client's environment, or nil when getApp
// answers 404. The body is kept so a deleting copy can be refused before the
// upload; any other failure, including a 422 for a bad appId, is returned.
func existingApp(ctx context.Context, client *serverlessapi.Client, id string) (*serverlessapi.App, error) {
	app, err := client.GetApp(ctx, id)
	if err == nil {
		return app, nil
	}
	if isHTTPNotFound(err) {
		return nil, nil
	}
	return nil, err
}

// requireEnvironment fails when the named environment does not exist.
func requireEnvironment(ctx context.Context, client *serverlessapi.Client, environment string) error {
	if environment == "" {
		return nil
	}
	_, err := client.GetEnvironment(ctx, environment)
	if isHTTPNotFound(err) {
		return fmt.Errorf("environment %q not found", environment)
	}
	return err
}

func validateCreateDeployGPU(gpuType string) error {
	if gpuType == "" {
		return fmt.Errorf("--gpu-type is required when creating an application")
	}
	return nil
}

// gpusPerWorkerAllowed are the group sizes create and scale accept, in
// display order. The API rejects anything else with 422, which on deploy
// is after the archive upload.
var gpusPerWorkerAllowed = []int32{
	1,
	2,
	4,
	8,
}

func gpusPerWorkerValuesText() string {
	parts := make([]string, len(gpusPerWorkerAllowed))
	for i, n := range gpusPerWorkerAllowed {
		parts[i] = fmt.Sprint(n)
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + ", or " + parts[len(parts)-1]
}

func validateGPUsPerWorker(n int32) error {
	if slices.Contains(gpusPerWorkerAllowed, n) {
		return nil
	}
	return fmt.Errorf("--gpus-per-worker must be %s", gpusPerWorkerValuesText())
}

func validateGPUsPerWorkerFlag(cmd *cobra.Command, n int32) error {
	if !cmd.Flags().Changed("gpus-per-worker") {
		return nil
	}
	return validateGPUsPerWorker(n)
}

// validateRequirementIndexURLs rejects an index option on any requirement
// line, whether it came from the manifest, a --requirement flag, or a line
// appended for --extra-index-url. A line with no URL token fails the same
// check. The error is that rule and not the line, which can hold a credential.
func validateRequirementIndexURLs(requirements []string) error {
	for _, line := range requirements {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if fields[0] != "--extra-index-url" && fields[0] != "--index-url" {
			continue
		}
		raw := ""
		if len(fields) > 1 {
			raw = fields[1]
		}
		if err := validateExtraIndexURL(raw); err != nil {
			return err
		}
	}
	return nil
}

// minShmSizeMib is the smallest /dev/shm the API accepts. The largest is the
// worker's memory, which only the server knows, so that bound stays its 422.
const minShmSizeMib = 64

// validateShmSize refuses a size the API would reject, before deploy builds and
// uploads the source.
func validateShmSize(n int32) error {
	if n < minShmSizeMib {
		return fmt.Errorf("--shm-size must be at least %d MiB", minShmSizeMib)
	}
	return nil
}

// minConcurrency is the fewest requests one worker serves at once.
const minConcurrency = 1

// validateConcurrency refuses a concurrency below one before deploy builds and
// uploads the source. The maximum is the API's to check: its 422 names it, and a
// copy here would keep a raised maximum out of reach until the CLI is upgraded.
func validateConcurrency(n int32) error {
	if n < minConcurrency {
		return fmt.Errorf("--concurrency must be at least %d", minConcurrency)
	}
	return nil
}

// storedConcurrency reads an app's concurrency, taking 0 as the server default 1:
// an API without the field leaves it out, and it decodes as 0.
func storedConcurrency(cfg serverlessapi.WorkerConfig) int32 {
	if cfg.Concurrency < minConcurrency {
		return minConcurrency
	}
	return cfg.Concurrency
}

func validateExtraIndexURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || !httpScheme(parsed.Scheme) || parsed.Host == "" || parsed.User != nil {
		return fmt.Errorf("--extra-index-url needs an http or https URL with no credentials")
	}
	return nil
}

func validateAvailableWorkersPct(n int32) error {
	if n < 0 || n > 100 {
		return fmt.Errorf("--available-workers-pct must be between 0 and 100")
	}
	return nil
}

func validateUpdateDeployFlags(cmd *cobra.Command, app *serverlessapi.App) error {
	var names []string
	var hints []string
	seen := map[string]struct{}{}
	envChecked := false
	envSame := false
	var envErr error
	for _, name := range createOnlyDeployFlags {
		if !cmd.Flags().Changed(name) {
			continue
		}
		var (
			same bool
			err  error
		)
		if name == envVarFlag || name == "env-file" {
			if !envChecked {
				envSame, envErr = envFlagsMatchApp(cmd, app)
				envChecked = true
			}
			if envErr != nil {
				return envErr
			}
			same = envSame
		} else {
			same, err = createOnlyFlagMatches(cmd, app, name)
			if err != nil {
				return err
			}
		}
		if same {
			continue
		}
		names = append(names, "--"+name)
		hint := createOnlyDeployHint(name, commandEnvironment(cmd), defaultEnvironment(cmd))
		if _, ok := seen[hint]; !ok {
			seen[hint] = struct{}{}
			hints = append(hints, hint)
		}
	}
	// --mount's caches are judged as --volume's are, once, under --volume's name
	// when both were passed.
	if cmd.Flags().Changed(mountFlag) && !cmd.Flags().Changed(volumeFlag) {
		held, err := requestedCachesHeld(cmd, app)
		if err != nil {
			return err
		}
		if !held {
			names = append(names, "--"+mountFlag+" kind=cache")
			if _, ok := seen[cachesSetAtCreate]; !ok {
				hints = append(hints, cachesSetAtCreate)
			}
		}
	}
	if len(names) == 0 {
		return nil
	}
	verb := "applies"
	if len(names) != 1 {
		verb = "apply"
	}
	return fmt.Errorf("%s %s to create only; %s", strings.Join(names, ", "), verb, strings.Join(hints, "; "))
}

func createOnlyFlagMatches(cmd *cobra.Command, app *serverlessapi.App, name string) (bool, error) {
	cfg := app.Configuration
	switch name {
	case "region":
		got, err := cmd.Flags().GetString(name)
		// An app without regions runs globally.
		current := app.Regions
		if len(current) == 0 {
			current = []string{globalRegion}
		}
		return err == nil && slices.Equal(current, []string{got}), err
	case "gpu-type":
		got, err := cmd.Flags().GetString(name)
		return err == nil && sameOptionalString(got, cfg.GpuType), err
	case "fallback-gpu-type":
		got, err := cmd.Flags().GetString(name)
		return err == nil && sameOptionalString(got, cfg.FallbackGpuType), err
	case appNameFlag:
		got, err := cmd.Flags().GetString(name)
		return err == nil && got == app.AppName, err
	case "max-workers":
		return sameInt32Flag(cmd, name, cfg.MaxWorkers)
	case "idle-ttl":
		return sameInt32Flag(cmd, name, cfg.IdleTtlSecs)
	case "scaling-delay":
		return sameInt32Flag(cmd, name, cfg.ScalingDelaySecs)
	case "min-workers":
		return sameInt32Flag(cmd, name, cfg.MinWorkers)
	case "gpus-per-worker":
		return sameInt32Flag(cmd, name, cfg.GpusPerWorker)
	case "min-available-workers":
		return sameOptionalInt32Flag(cmd, name, cfg.MinAvailableWorkers)
	case "available-workers-pct":
		return sameOptionalInt32Flag(cmd, name, cfg.AvailableWorkersPct)
	case workerConcurrencyFlag:
		return sameInt32Flag(cmd, name, storedConcurrency(cfg))
	case shmSizeFlag:
		return sameInt32Flag(cmd, name, cfg.ShmSizeMib)
	case volumeFlag:
		return requestedCachesHeld(cmd, app)
	case "secret":
		return secretsMatchApp(cmd, app)
	default:
		return false, nil
	}
}

func sameOptionalString[T ~string](got string, stored *T) bool {
	if stored == nil {
		return got == ""
	}
	return got == string(*stored)
}

func sameInt32Flag(cmd *cobra.Command, name string, stored int32) (bool, error) {
	got, err := cmd.Flags().GetInt32(name)
	if err != nil {
		return false, err
	}
	return got == stored, nil
}

func sameOptionalInt32Flag(cmd *cobra.Command, name string, stored *int32) (bool, error) {
	got, err := cmd.Flags().GetInt32(name)
	if err != nil {
		return false, err
	}
	if stored == nil {
		return got == 0, nil
	}
	return got == *stored, nil
}

func secretsMatchApp(cmd *cobra.Command, app *serverlessapi.App) (bool, error) {
	values, err := cmd.Flags().GetStringArray("secret")
	if err != nil {
		return false, err
	}
	parsed, err := parseSecretAttaches(values)
	if err != nil {
		return false, err
	}
	want := map[string]struct{}{}
	if parsed != nil {
		for _, item := range *parsed {
			want[secretMatchKey(item.SecretName, item.EnvVarName)] = struct{}{}
		}
	}
	have := map[string]struct{}{}
	for _, item := range app.Secrets {
		have[secretMatchKey(item.Name, item.EnvVarName)] = struct{}{}
	}
	return maps.Equal(want, have), nil
}

// secretMatchKey identifies one attachment. The API omits envVarName when it
// equals the secret name, and --secret NAME=NAME is that same attachment, so
// both sides treat that env name as empty.
func secretMatchKey(name string, env *string) string {
	got := ""
	if env != nil {
		got = *env
	}
	if got == name {
		got = ""
	}
	return name + "\x00" + got
}

func envFlagsMatchApp(cmd *cobra.Command, app *serverlessapi.App) (bool, error) {
	var files, pairs []string
	var err error
	if cmd.Flags().Changed("env-file") {
		files, err = cmd.Flags().GetStringArray("env-file")
		if err != nil {
			return false, err
		}
	}
	if cmd.Flags().Changed(envVarFlag) {
		pairs, err = cmd.Flags().GetStringArray(envVarFlag)
		if err != nil {
			return false, err
		}
	}
	built, err := buildEnvironmentVariables(files, pairs, nil)
	if err != nil {
		return false, err
	}
	stored := make(map[string]string, len(app.EnvironmentVariables))
	for _, item := range app.EnvironmentVariables {
		stored[item.Key] = item.Value
	}
	// A missing key is not the empty string. maps.Equal rejects an app that
	// holds only OLD=x against --env-var NEW=, which a lookup of the missing
	// key would accept.
	var got map[string]string
	if built != nil {
		got = *built
	}
	return maps.Equal(got, stored), nil
}

// createOnlyDeployHint says how to change a create-only setting on the copy
// in environment, under defaultEnvironment.
func createOnlyDeployHint(name, environment, defaultEnvironment string) string {
	switch name {
	case "region":
		return "use '" + serverlessCommand(environment, defaultEnvironment, "apps", "pin-region") + "' to pin a global app to where it runs; create another app to move it"
	case "gpu-type", "max-workers", "idle-ttl", "scaling-delay", "min-workers", "gpus-per-worker", "fallback-gpu-type", "min-available-workers", "available-workers-pct", workerConcurrencyFlag, shmSizeFlag:
		return "use '" + serverlessCommand(environment, defaultEnvironment, "apps", "scale") + "' to change worker configuration"
	case envVarFlag, "env-file":
		return "use '" + serverlessCommand(environment, defaultEnvironment, "apps", envVarsGroup) + "' to change environment variables"
	case "secret":
		return "use '" + serverlessCommand(environment, defaultEnvironment, "secrets", "attach") + "' to attach a secret"
	case volumeFlag, mountFlag:
		return cachesSetAtCreate
	case appNameFlag:
		return "use '" + serverlessCommand(environment, defaultEnvironment, "apps", "rename") + "' to change the display name"
	default:
		return "omit it when updating an existing application"
	}
}

func parseSecretAttaches(values []string) (*[]serverlessapi.SecretAttach, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make([]serverlessapi.SecretAttach, 0, len(values))
	for _, raw := range values {
		name, envVar, err := splitSecretAttach(raw)
		if err != nil {
			return nil, err
		}
		attach := serverlessapi.SecretAttach{
			SecretName: name,
		}
		if envVar != "" {
			attach.EnvVarName = &envVar
		}
		out = append(out, attach)
	}
	return &out, nil
}

func splitSecretAttach(raw string) (string, string, error) {
	name, envVar, hasEnv := strings.Cut(raw, "=")
	if name == "" || !envNamePattern.MatchString(name) {
		return "", "", fmt.Errorf("invalid --secret %q (want NAME or NAME=ENV_VAR)", raw)
	}
	if hasEnv && (envVar == "" || !envNamePattern.MatchString(envVar)) {
		return "", "", fmt.Errorf("invalid --secret %q (want NAME or NAME=ENV_VAR)", raw)
	}
	return name, envVar, nil
}

func optionalStringSlice(vals []string) *[]string {
	if len(vals) == 0 {
		return nil
	}
	return &vals
}

func optionalStringPtr(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

// optionalInt32Ptr returns a pointer when the flag was explicitly changed from
// its default, so omitted API fields keep existing or server-default values.
func optionalInt32Ptr(cmd *cobra.Command, name string, v int32) *int32 {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	return &v
}

// optionalFlagStringPtr returns a pointer when the flag was explicitly set,
// including an empty string, so omitted flags stay omitted.
func optionalFlagStringPtr(cmd *cobra.Command, name, v string) *string {
	if !cmd.Flags().Changed(name) {
		return nil
	}
	return &v
}

// deployWaitMessage is the status line --wait prints while an image build is
// still running. buildStatus is empty when the build list cannot be read.
func deployWaitMessage(appID, appStatus, buildStatus string) string {
	if buildStatus == "" {
		return fmt.Sprintf("Waiting for application %s (%s)...", appID, appStatus)
	}
	return fmt.Sprintf("Waiting for application %s (%s, build %s)...", appID, appStatus, buildStatus)
}

// waitForAppDeploy polls until the app reaches a terminal status. Each
// non-terminal read reports the app status and the newest build status so a
// long image build is not a silent wait.
func waitForAppDeploy(
	ctx context.Context,
	client *serverlessapi.Client,
	appID string,
	interval time.Duration,
	report func(appStatus, buildStatus string),
) (*serverlessapi.App, error) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	for {
		app, err := client.GetApp(ctx, appID)
		if err != nil {
			return nil, err
		}
		if serverlessapi.AppDeployTerminal(app.Status) {
			return app, nil
		}
		if report != nil {
			report(string(app.Status), latestBuildStatus(ctx, client, appID))
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

// latestBuildStatus is the newest build's status. Newest first, as listBuilds
// returns them. An unreadable list is not a failure of the wait.
func latestBuildStatus(ctx context.Context, client *serverlessapi.Client, appID string) string {
	page, err := client.ListBuilds(ctx, appID, serverlessapi.ListBuildsParams{})
	if err != nil || len(page.Data) == 0 {
		return ""
	}
	return string(page.Data[0].Status)
}

// appFailedErr is the error for an app a wait left in a status other than
// active. workerCause, when the wait saw one, is a worker that could not start:
// after a ready build it says why the rollout failed, where the builds do not.
func appFailedErr(ctx context.Context, client *serverlessapi.Client, app *serverlessapi.App, defaultEnvironment, workerCause string) error {
	if app == nil {
		return nil
	}
	switch app.Status {
	case serverlessapi.AppStatusActive:
		return nil
	case serverlessapi.AppStatusFailed:
		if msg := latestBuildError(ctx, client, app.AppId); msg != "" {
			return fmt.Errorf("application %s failed: %s", app.AppId, msg)
		}
		if workerCause != "" {
			return fmt.Errorf("application %s failed: %s; inspect workers with '%s'", app.AppId, workerCause,
				appCommand(app, defaultEnvironment, "apps", "workers", app.AppId, "--version", "all"))
		}
		return fmt.Errorf("application %s failed; inspect builds with '%s'", app.AppId, appCommand(app, defaultEnvironment, "apps", "builds", "list", app.AppId))
	default:
		return fmt.Errorf("application %s ended in status %s", app.AppId, app.Status)
	}
}

func latestBuildError(ctx context.Context, client *serverlessapi.Client, appID string) string {
	page, err := client.ListBuilds(ctx, appID, serverlessapi.ListBuildsParams{})
	if err != nil {
		return ""
	}
	for i := range page.Data {
		if page.Data[i].Error != nil && *page.Data[i].Error != "" {
			return *page.Data[i].Error
		}
	}
	return ""
}

// requireVolumesAvailable refuses a deploy with Shared Volume mounts before the
// source is uploaded when the settings say the organization has no Shared Volumes, which
// the API would answer only after the upload, with a 422 at /mounts. A failed
// read leaves the answer to the API.
func requireVolumesAvailable(ctx context.Context, client *serverlessapi.Client) error {
	settings, err := client.GetVolumeSettings(ctx)
	if err == nil && !settings.Available {
		return serverlessapi.FieldRefusal("/mounts", volumesNotEnabled("; nothing was deployed"))
	}
	return nil
}

// cachesSetAtCreate is the hint for a cache an existing app does not have.
const cachesSetAtCreate = "caches are set at create: a deploy may repeat a cache the app has, not add one"

// requestedCachesHeld reports whether the app already has every cache that
// --volume and --mount ask for. The app read returns its caches as kind cache
// entries of mounts, whichever list declared them.
func requestedCachesHeld(cmd *cobra.Command, app *serverlessapi.App) (bool, error) {
	volumePaths, err := cmd.Flags().GetStringArray(volumeFlag)
	if err != nil {
		return false, err
	}
	mountSpecs, err := cmd.Flags().GetStringArray(mountFlag)
	if err != nil {
		return false, err
	}
	requested, err := buildSandboxPaths(volumePaths, mountSpecs)
	if err != nil {
		return false, err
	}
	held := make(map[string]struct{})
	if app.Mounts != nil {
		for _, mount := range *app.Mounts {
			if isCacheMount(mount) {
				held[path.Clean(mount.MountPath)] = struct{}{}
			}
		}
	}
	for _, cache := range requested.cachePaths() {
		if _, ok := held[cache]; !ok {
			return false, nil
		}
	}
	return true, nil
}

// mountKindsOf reports which kinds of entry the --mount values ask for. A value
// that does not parse counts as neither; buildSandboxPaths refuses it later.
func mountKindsOf(specs []string) (caches, volumes bool) {
	for _, spec := range specs {
		entry, err := parseMountSpec(spec)
		if err != nil {
			continue
		}
		if isCacheMount(entry) {
			caches = true
		} else {
			volumes = true
		}
	}
	return caches, volumes
}
