## runware serverless gpus

List available GPU types, their regions and pricing

### Synopsis

List available GPU types, their regions and pricing.

Regions lists the named regions that have pools for each GPU type. It does
not show free capacity or the regions your organization may choose; see
'runware serverless regions list'. A "-" means no named region has a pool
for the type, and an app placed in the global region may still run on it.
"unknown" means the API did not list the type's regions.

```
runware serverless gpus [flags]
```

### Examples

```
  # list GPU types, their regions and per-second pricing
  runware serverless gpus
```

### Options

```
  -h, --help   help for gpus
```

### Options inherited from parent commands

```
      --debug              Show full debug output
  -F, --format string      CLI output format: table, json, yaml (default "table")
      --transport string   Transport protocol: ws (WebSocket) or http (REST) (default "ws")
  -v, --verbose            Show request/response details
```

### SEE ALSO

* [runware serverless](runware_serverless.md)	 - Manage Runware serverless applications

