## runware serverless volumes update

Update a Volume's description

### Synopsis

Change a Volume's description, or remove it with --clear description.

```
runware serverless volumes update <name> [flags]
```

### Examples

```
  runware serverless volumes update model-weights --description "SDXL weights, fp16"
```

### Options

```
      --clear strings        Clear a setting: description (repeatable)
      --description string   New description, at most 1024 characters
  -e, --env name             Environment the Volume belongs to (default RUNWARE_ENV, else the config's environment, else production)
      --environment name     Alias for --env
  -h, --help                 help for update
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

