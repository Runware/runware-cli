## runware serverless volumes put

Upload files and directories to a Volume

### Synopsis

Upload local files and directories to a Volume, which must already exist:
create it first with 'volumes create'. Uploads are additive: each
file adds or replaces the file at its path, and other files stay; to remove
files, use 'volumes rm'. A directory's files keep their relative paths, under
--to when given. If put is interrupted, run the same command again to resume.

put checks the key pair it encrypts for against your organization. It looks up
the organization the API key belongs to, unless your organization id from the
Runware console is set in RUNWARE_ORGANIZATION or in the top-level line
"organization: <id>" of ~/.runware/config.yaml.

```
runware serverless volumes put <name> <local path>... [flags]
```

### Examples

```
  runware serverless volumes put model-weights ./weights
```

### Options

```
      --concurrency int    Parts to upload at once (1-64) (default 32)
  -e, --env name           Environment the Volume belongs to (default RUNWARE_ENV, else the config's environment, else production)
      --environment name   Alias for --env
  -h, --help               help for put
      --to string          Volume directory to upload under (default the root)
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

