## runware serverless volumes files

List a Volume's latest files

### Synopsis

List a Volume's latest files by path, with their sizes, modes and digests.

```
runware serverless volumes files <name> [flags]
```

### Examples

```
  runware serverless volumes files model-weights
```

### Options

```
  -e, --env name           Environment the Volume belongs to (default RUNWARE_ENV, else the config's environment, else production)
      --environment name   Alias for --env
  -h, --help               help for files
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

