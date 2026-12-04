## runware serverless volumes references

List what uses a Volume

### Synopsis

List the app versions that use a Volume: those that block 'volumes delete'
and the older versions a delete takes the rollback from.

```
runware serverless volumes references <name> [flags]
```

### Examples

```
  runware serverless volumes references model-weights
```

### Options

```
  -e, --env name           Environment the Volume belongs to (default RUNWARE_ENV, else the config's environment, else production)
      --environment name   Alias for --env
  -h, --help               help for references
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

