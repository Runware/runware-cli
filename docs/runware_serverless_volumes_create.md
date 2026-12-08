## runware serverless volumes create

Create a Volume

### Synopsis

Create an empty Volume. Upload files to it with 'volumes put'.

```
runware serverless volumes create <name> [flags]
```

### Examples

```
  runware serverless volumes create model-weights --description "Model weights"
```

### Options

```
      --description string   Description, at most 1024 characters
  -e, --env name             Environment the Volume belongs to (default RUNWARE_ENV, else the config's environment, else production)
      --environment name     Alias for --env
  -h, --help                 help for create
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

