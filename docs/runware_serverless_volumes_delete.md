## runware serverless volumes delete

Delete a Volume

### Synopsis

Delete a Volume. A Volume that a current app version, a deploy or a running
worker uses is not deleted; when only older app versions use it, the command
asks first, since they lose their rollback.

Confirmation is required unless --yes or --force is passed.

```
runware serverless volumes delete <name> [flags]
```

### Examples

```
  # delete a Volume (prompts for confirmation)
  runware serverless volumes delete model-weights

  # skip the confirmation prompt
  runware serverless volumes delete model-weights --yes
```

### Options

```
  -e, --env name           Environment the Volume belongs to (default RUNWARE_ENV, else the config's environment, else production)
      --environment name   Alias for --env
      --force              Skip the confirmation prompt
  -h, --help               help for delete
  -y, --yes                Skip the confirmation prompt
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

