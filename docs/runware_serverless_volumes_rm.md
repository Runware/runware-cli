## runware serverless volumes rm

Remove files from a Volume

### Synopsis

Remove files from a Volume's latest files. Each path is a file path as
'volumes files' lists it. With -r/--recursive a path may name a folder, and
every file under it is removed.

Workers that start afterwards mount the files that are left; running workers
keep the files they mounted until they stop.

A path that matches no file is not an error: it is listed on standard error
and the command still succeeds. A command sends one removal, and a retry of a
failed request repeats it with the same removal id, so a removal is never
applied twice. A command removes at most 1000 paths.

The command asks before it removes anything; --yes or --force skips the
question, which a command without a terminal must pass.

```
runware serverless volumes rm <volume> <path>... [flags]
```

### Examples

```
  # remove one file (prompts for confirmation)
  runware serverless volumes rm model-weights old/model.safetensors

  # remove two folders and every file under them, without the prompt
  runware serverless volumes rm -r --yes model-weights checkpoints/ tmp/
```

### Options

```
  -e, --env name           Environment the Volume belongs to (default RUNWARE_ENV, else the config's environment, else production)
      --environment name   Alias for --env
      --force              Skip the confirmation prompt
  -h, --help               help for rm
  -r, --recursive          Let a path name a folder and remove every file under it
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

