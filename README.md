# Runware CLI

A command-line tool for interacting with the [Runware](https://runware.ai) API. Built in Go, distributed as a single static binary.

Run image generation, video generation, audio generation, 3D, upscaling, background removal, captioning, search models, deploy serverless applications, and more.

## Install

The Serverless install below installs the CLI and creates an App directory. The other install methods install only the CLI. If you do not need an App directory (for example, for inference only), use one of them.

### Serverless

To build and deploy an App on Runware Serverless, use the one-command install. It installs the CLI, or uses the CLI that you already have. If that CLI is too old, the install updates it. Then the install creates an App directory with `runware serverless init`.

macOS / Linux:

```shell
curl -fsSL https://serverless.runware.ai/install.sh | sh -s -- my-app
```

Windows (PowerShell):

```powershell
$env:RUNWARE_APP_DIR = "my-app"; irm https://serverless.runware.ai/install.ps1 | iex
```

If you already have the CLI:

```shell
runware serverless init my-app
```

`init` creates the App directory `my-app` with a `pyproject.toml`, a starter `app.py` and a `.venv` that has the Serverless library (`runware-serverless`) as a dev dependency. `init` installs nothing globally: the Serverless library goes only into the App directory's `.venv`. If `uv` is on your `PATH`, `init` uses `uv`. If not, `init` uses Python 3.10 or newer.

To use a different App name, replace `my-app` in each command. The name is also the App ID for `deploy --id`. An App ID has 6 to 30 characters: lowercase letters, digits and `-`. It starts with a letter and ends with a letter or a digit.

To continue, see [Serverless quick start](#serverless-quick-start).

### Homebrew (macOS)

The cask needs Homebrew 5.1.14 or newer. To update Homebrew, run `brew update`.

```shell
brew install --cask runware/tap/runware
```

### Scoop (Windows)

```shell
scoop bucket add runware https://github.com/Runware/scoop-bucket.git
scoop install runware
```

### Linux

```shell
curl -fsSL https://cli.runware.ai/install.sh | sh
```

### From source

```shell
git clone https://github.com/runware/runware-cli.git
cd runware-cli
make build
```

## Quick start

```shell
# Authenticate
runware auth login

# Check connectivity
runware ping

# Generate an image
runware run runware:400@1 positivePrompt="a chess match in the park" width=1024 height=1024

# Check your account details
runware account details
```

### Serverless quick start

After the [Serverless install](#serverless), go into the App directory, log in, and deploy the starter App:

```shell
# Go into the App directory
cd my-app

# Authenticate
runware auth login

# List GPU types, their regions and per-second pricing
runware serverless gpus

# Deploy the starter App
runware serverless deploy app.py --id my-app --gpu-type <gpu>
```

## Commands

Full command reference is available in the [docs](./docs/runware.md) directory.

### `runware run` — inference

The primary command for all inference tasks. The model is identified by its AIR (AI Resource) identifier; parameters are passed as `key=value` pairs. The model's JSON Schema is fetched automatically to validate inputs and choose the right task type.

```shell
runware run <model> [key=value ...] [flags]
```

**Flags:**

| Flag | Description |
|------|-------------|
| `--preset` | Load parameters from a saved preset (model and params used as defaults; `<model>` may be omitted when the preset provides one) |
| `--task-type` | Override the detected task type. Accepts any API task type, e.g. `imageInference`, `videoInference`, `audioInference`, `textInference`, `3dInference`, or an operation like `removeBackground` |
| `--output-dir` | Directory to save downloaded output files (default `./outputs`) |
| `--no-download` | Skip auto-downloading media files |
| `--delivery-method` | Delivery method (`sync` or `async`) (default `async`) |
| `--poll-interval` | Polling interval while waiting for a result (default `2s`) |
| `--no-wait` | Submit an async task and print its taskUUID without waiting for the result |
| `--validate` | Validate parameters against the model schema before submitting |

#### Image generation

```shell
# Text-to-image
runware run runware:400@1 positivePrompt="A serene mountain landscape" width=1024 height=1024

# Save to a specific directory
runware run runware:400@1 positivePrompt="Abstract art" --output-dir ./my-images width=1024 height=1024

# Get the URL without downloading
runware run runware:400@1 positivePrompt="Abstract art" --format json --no-download

# Community model — specify task type explicitly
runware run civitai:305149@392545 --task-type imageInference positivePrompt="A portrait" width=1024 height=1024
```

#### Video generation

```shell
runware run google:3@3 positivePrompt="Ocean waves at sunset" width=1280 height=720 duration=8
```

#### Audio generation

```shell
# Music generation
runware run minimax:music@2.6 positivePrompt="Upbeat electronic dance music with driving bass and synth leads" settings.instrumental=true

# Text-to-speech (the voice is designed from the prompt)
runware run alibaba:qwen@3-tts-1.7b-voicedesign positivePrompt="A calm, friendly young woman with a soft tone" speech.text="Hello, this is a text-to-speech example." speech.voice=design
```

#### Text inference (LLM)

```shell
# Single message
runware run openai:gpt@5.5 messages.0.role=user messages.0.content="Explain quantum computing"

# Multi-turn conversation
runware run openai:gpt@5.5 \
  messages.0.role=user    messages.0.content="What is Go?" \
  messages.1.role=assistant messages.1.content="A compiled language." \
  messages.2.role=user    messages.2.content="How do I install it?"
```

#### 3D inference

```shell
# Text to 3D
runware run tencent:hunyuan-3d@3.1-pro positivePrompt="A red vintage sports car"

# Image to 3D
runware run tencent:hunyuan-3d@3.1-pro inputs.images.0="https://example.com/product.jpg"
```

### `runware serverless` — applications

Deploy, invoke, and manage Runware serverless applications. Full command reference is in [docs/runware_serverless.md](./docs/runware_serverless.md).

```shell
# List GPU types, their regions and per-second pricing
runware serverless gpus

# List allowed regions; omitted --region lets the platform choose (global)
runware serverless regions list

# Choose one region when creating an app
runware serverless deploy ./app.py --id my-regional-app --gpu-type h100 --region na

# Permanently pin a global app to the region it already runs in
runware serverless apps pin-region my-app eu

# Create from a Python entry file (the working directory, or --src-dir, is zipped and uploaded)
runware serverless deploy ./app.py --id my-app --gpu-type h100 --wait

# Create from a container source (Dockerfile + container.yaml at the directory root)
runware serverless deploy --id my-app --gpu-type h100 --container ./wrapper --wait

# Later deploys with the same --id upload a new source and roll version N+1
runware serverless deploy ./app.py --id my-app --wait

# The same --id runs once per environment; --env picks the copy (default: see below)
runware serverless deploy ./app.py --id my-app --gpu-type h100 --env staging --wait
runware serverless apps invoke my-app infer -f payload.json --env staging --wait

# Inspect
runware serverless apps list
runware serverless apps show my-app
runware serverless apps endpoints my-app
runware serverless apps workers my-app --state live

# Invoke an endpoint (the path apps endpoints reports, e.g. infer or v1/chat/completions)
runware serverless apps invoke my-app infer -f payload.json --wait

# Logs, events, and usage
runware serverless apps logs my-app --follow
runware serverless apps events my-app
runware serverless apps errors my-app --window 1h --status-class 5xx
runware serverless usage --for this-month --group-by app,day
runware serverless usage events --app my-app --from 2026-09-01 --to 2026-09-02
runware serverless apps usage my-app --for this-month

# Environment variables, secrets, scale, and rename
runware serverless apps env-vars set my-app MY_KEY --value-file ./value.txt
runware serverless secrets set FOO --value-file ./foo.txt
runware serverless secrets attach my-app FOO
runware serverless apps scale my-app --max-workers 2
runware serverless apps rename my-app "Image generator"

# Lifecycle
runware serverless apps stop my-app
runware serverless apps resume my-app
runware serverless open my-app
```

Caches (`--mount kind=cache,mountPath=<path>`, or the deprecated `--volume <path>`), `--env-var`, `--env-file`, and `--name` apply on create only; a later deploy may repeat a cache the app has. Change `--gpu-type` and other worker settings with `apps scale`, environment variables with `apps env-vars`, and the display name with `apps rename`. An environment variable change or a secret attach, detach, or rotation records a new version (or rolls live workers) — you do not need to redeploy source to apply them.

Every app command and every `secrets` command takes `--env <name>` (`-e`) to address the copy in that environment. Without it, commands address `RUNWARE_ENV`, else the config's `environment` (`runware config set environment staging`), else `production`, and say which one when it is not `production`. Commands the CLI prints for you to run next always name a non-production environment with `--env`, and name `--env production` too while a default is set. A secret belongs to one environment, and an app attaches only secrets of its own. `usage` takes `--env` to report one environment instead of the whole organization. `usage events` takes `--env` only together with `--app`, and with `--app` it follows the default environment like an app command. Without `--app`, neither `usage` command takes the default environment. `gpus` takes no environment.

`.env` files are never packed into the source archive. Prefer `--env-file` and `secrets set --value-file` so values stay out of the process list.

#### Environments

`runware serverless environments` manages the organization's environments: the worker and GPU caps each one holds, its monthly budget, the budget alert thresholds, and whether it pauses at the budget. A cap an environment does not set is inherited from the organization defaults, and `list` and `show` mark it `(org default)`.

```shell
runware serverless environments list
runware serverless environments create staging --max-workers 4 --budget 50 --pause-at-budget
runware serverless environments update staging --max-gpus 8 --clear budget
runware serverless environments show staging
runware serverless environments delete staging   # only once it holds no apps or secrets

# The caps an environment inherits when it sets none of its own
runware serverless environments defaults show
runware serverless environments defaults set --max-workers 10 --clear max-gpus
```

### Authentication

```shell
runware auth login              # Authenticate with API key (interactive)
runware auth login --key <key>  # Non-interactive login
runware auth logout             # Clear stored credentials
runware auth status             # Show current auth state
```

### Account

```shell
runware account details         # Show account details, team, API keys, and usage stats
```

### Models

```shell
runware model search -q "flux"                          # Search available models
runware model search -q "portrait" --category checkpoint --architecture sdxl
runware model search -q "anime" --wide                  # Include tags and default size columns
runware model show civitai:305149@392545                # Full details for a model
runware model schema google:3@2                         # Show request parameters for a model
runware model schema google:3@2 --response              # Show response schema instead
runware model pricing google:gemini@3.1-pro             # Pricing breakdown for a model
runware model examples google:gemini@3.1-pro            # Example requests for a model
```

`model pricing` and `model examples` read from the public model catalog and accept either the AIR or the model id. `model examples` prints a ready-to-run `runware run` command for each example, so you can copy one, tweak the prompt, and run it. Add `--format json` for the full request and response payloads.

Upload a custom model to your account (WebSocket transport only):

```shell
runware model upload \
  --air "myorg:my-model@1.0" \
  --name "My Custom Model" \
  --category checkpoint \
  --architecture sdxl \
  --download-url "https://example.com/model.safetensors"
```

Run `runware model upload --help` for the full flag set (LoRA trigger words, default scheduler and steps, visibility, and more). Your AIR source is shown by `runware account details`.

### Presets

Save frequently used configurations:

```shell
runware preset save quick-flux runware:100@1 width=512 height=512 steps=4
runware preset list
runware preset show quick-flux
runware preset delete quick-flux
```

### Configuration

```shell
runware config show             # Print current config
runware config set <key> <val>  # Set a config value
runware config reset            # Reset to defaults
runware config path             # Print config file path
```

Config is stored at `~/.runware/config.yaml`.

### Media

```shell
runware media upload <file|url>   # Upload media; prints mediaUUID (and mediaURL) for use in run params
runware media delete <mediaUUID>  # Permanently delete stored media by its UUID
```

Accepts a local file path, public URL, or data URI for upload. The returned mediaUUID can be passed to parameters like `inputs.seedImage=<mediaUUID>` on the `run` command.

The older `runware upload` command is deprecated; use `runware media upload` instead.

### Result

```shell
runware result <taskUUID>       # Resume waiting for an async task by UUID
```

Use when `runware run` was interrupted before a task completed, or to collect a task sent with `runware run --no-wait`. The taskUUID is printed when the task is first submitted, in the command that collects it. It waits for every result of a task that asked for several.

### Other

```shell
runware ping                    # API connectivity check
runware version                 # Print version info
runware completion              # Generate shell completions (bash/zsh/fish/powershell, auto-detected)
```

## Global flags

| Flag | Description |
|------|-------------|
| `-F, --format json\|yaml\|table` | Output format (default: table) |
| `-v, --verbose` | Show request/response details |
| `--debug` | Full debug output |
| `--transport ws\|http` | Transport protocol: WebSocket or REST (default: `defaults.transport` from config, or `ws`) |

All commands support `--format json` for piping into `jq` or scripts.

## Configuration

### Environment variables

| Variable | Description |
|----------|-------------|
| `RUNWARE_API_KEY` | API key (overrides config file) |
| `RUNWARE_ENV` | Serverless environment a command addresses without `--env` (overrides config file) |

### Config file

```yaml
api_key: your-api-key

defaults:
    output_dir: ./outputs
    format: table
    transport: ws
    environment: staging  # serverless commands without --env; omit for production
presets:
    quick:
        model: runware:100@1
        params:
            height: "512"
            steps: "10"
            width: "512"
```

## Development

```shell
make build          # Build binary for current platform → ./bin/runware
make build-all      # Build all platforms → ./bin/
make install        # go install for current platform
make run ARGS="..." # Run without building (e.g. make run ARGS="ping")
make test           # Run all tests
make fix            # Apply go fix modernizations
make check-go-fix   # Fail when go fix would change Go source
make lint           # Check go fix, then run golangci-lint
make docs           # Regenerate ./docs/ command reference
make snapshot       # GoReleaser snapshot build
make clean          # Remove ./bin and ./dist
make go-tidy        # go mod tidy && go mod verify
make setup          # Once per clone: install the pre-push check (again after pulling checker changes)
make check-public   # Check this branch for text that must not be public
```

`make build` and `make run` compile with the `volumesdevkeys` build tag, which lets a Shared Volumes upload to an API host other than production trust the statement verification keys in `RUNWARE_VOLUMES_STATEMENT_KEY` (comma-separated `<version>:<base64 DER public key>` entries). Point a local build at a local API this way. A binary from `make install`, `make build-all` or a release ignores the variable and refuses such a host with "no verification keys"; the production host never reads it.

## Shell completions

`runware completion` generates a completion script for your shell. Once installed, press `Tab` to complete commands, flags, model AIR identifiers, and — for `runware run` — schema-driven parameter names like `positivePrompt=`, `width=`, or `messages.0.role=`.

When your shell sets a standard version variable (`FISH_VERSION`, `ZSH_VERSION`, `BASH_VERSION`, `PSModulePath`), running `runware completion` without arguments auto-detects your shell. Pass an explicit name to override.

### Bash

**Linux — system-wide:**

```shell
runware completion bash | sudo tee /etc/bash_completion.d/runware > /dev/null
```

**macOS — Homebrew `bash-completion@2`:**

```shell
runware completion bash > $(brew --prefix)/etc/bash_completion.d/runware
```

**Per-user (any platform):**

```shell
runware completion bash >> ~/.bash_completion
source ~/.bash_completion
```

### Zsh

Add `~/.zfunc` to your `fpath` **before** the `compinit` call in `~/.zshrc`:

```zsh
fpath=(~/.zfunc $fpath)
autoload -Uz compinit && compinit
```

Then generate the completion file and reload:

```shell
mkdir -p ~/.zfunc
runware completion zsh > ~/.zfunc/_runware
exec zsh
```

**Oh My Zsh:**

```shell
runware completion zsh > "${ZSH_CUSTOM:-$HOME/.oh-my-zsh/custom}/completions/_runware"
exec zsh
```

### Fish

```shell
runware completion fish > ~/.config/fish/completions/runware.fish
```

Fish picks up completions automatically — no shell restart needed.

### PowerShell

**Inline (recommended) — add to `$PROFILE`:**

```powershell
Invoke-Expression (& runware completion powershell | Out-String)
```

**Or generate a file and dot-source it:**

```powershell
runware completion powershell | Out-File -Encoding utf8 "$HOME\runware.ps1"
# Add this line to $PROFILE:
. "$HOME\runware.ps1"
```

### Demo

Once installed, `Tab` works at every level:

```
# Complete subcommands
$ runware <Tab>
auth        account     completion  config      media
model       ping        preset      result      run
serverless  upload      version

# Complete model AIR identifiers for `run`
$ runware run <Tab>
runware:400@1       -- FLUX.2 [dev] image generation
google:3@3          -- Veo 3.1 video generation
...

# Complete parameter names (schema-driven, per model)
$ runware run runware:400@1 <Tab>
positivePrompt=  -- Text prompt describing the image
width=           -- Output width in pixels
height=          -- Output height in pixels
steps=           -- Number of diffusion steps
...

# Array fields use dot-notation with auto-advancing indices
$ runware run tencent:hunyuan-3d@3.1-pro inputs.<Tab>
inputs.images.0=  -- Input images (UUID, URL, Data URI, or Base64)

# After inputs.images.0 is filled, next Tab suggests index 1
$ runware run tencent:hunyuan-3d@3.1-pro inputs.images.0="https://example.com/front.jpg" inputs.<Tab>
inputs.images.1=  -- Input images (UUID, URL, Data URI, or Base64)
```
