## runware serverless volumes update

Rename a Volume or change its description

### Synopsis

Rename a Volume with --name, change its description with --description, or
remove the description with --clear description. One command can do both.

A renamed Volume keeps its id and its files, and the app versions that mount it
keep it: their running workers and rollbacks to them are not affected, and
apps show the new name. The old name is free at once. Update every
'deploy --mount', runware.yaml file and script that names it: a deploy that
names the old name fails, or mounts a different Volume if one is created under
that name. An upload in progress under the old name fails; run put again with
the new name.

```
runware serverless volumes update <name> [flags]
```

### Examples

```
  # change the description
  runware serverless volumes update model-weights --description "Model weights, fp16"

  # rename the Volume, and change its description too
  runware serverless volumes update model-weights --name model-weights-v2 --description "Model weights, fp16"
```

### Options

```
      --clear strings        Clear a setting: description (repeatable)
      --description string   New description, at most 1024 characters
  -e, --env name             Environment the Volume belongs to (default RUNWARE_ENV, else the config's environment, else production)
      --environment name     Alias for --env
  -h, --help                 help for update
      --name string          New name for the Volume; the old name is free at once
```

### Options inherited from parent commands

```
      --debug              Show full debug output
  -F, --format string      CLI output format: table, json, yaml (default "table")
      --transport string   Transport protocol: ws (WebSocket) or http (REST) (default "ws")
  -v, --verbose            Show request/response details
```

### SEE ALSO

* [runware serverless volumes](runware_serverless_volumes.md)	 - Manage Shared Volumes (beta)

