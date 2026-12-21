## runware serverless volumes usage

Show the organization's Shared Volume storage against its limit

### Synopsis

Show the bytes the organization's Volumes store (Stored), against its
stored-byte limit (Max stored). The table adds what is left (Free); JSON and
YAML carry the exact bytes instead.

A file counts once however many Volumes, apps or environments use it, so
adding up the sizes 'volumes list' shows can give more than Stored. That list
also covers one environment, and Stored covers all of them.

An upload can be refused even when it fits in Free: content that upload
sessions hold, open or not yet cleaned up, counts against the limit too.

Like 'volumes settings', it exits non-zero when Shared Volumes are not available
to the organization, after printing the usage.

```
runware serverless volumes usage [flags]
```

### Examples

```
  runware serverless volumes usage
  runware serverless volumes usage --format json
```

### Options

```
  -h, --help   help for usage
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

