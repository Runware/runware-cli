## runware serverless volumes show

Show a Volume

### Synopsis

Show a Volume: its size, file count, the digest of its latest files and the
app versions that use it.

```
runware serverless volumes show <name> [flags]
```

### Examples

```
  runware serverless volumes show model-weights
```

### Options

```
  -e, --env name           Environment the Volume belongs to (default RUNWARE_ENV, else the config's environment, else production)
      --environment name   Alias for --env
  -h, --help               help for show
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

