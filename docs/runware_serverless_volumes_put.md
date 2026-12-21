## runware serverless volumes put

Upload files and directories to a Volume

### Synopsis

Upload local files and directories to a Volume, which must already exist:
create it first with 'volumes create'. Uploads are additive: each
file adds or replaces the file at its path, and other files stay; to remove
files, use 'volumes rm'. A directory's files keep their relative paths, under
--to when given. If put is interrupted, run the same command again to resume.

Hashing reports its average in bytes per second (for example, MiB/s).
During upload, stderr shows confirmed bytes and recent rates in Mbit/s
over up to 10 seconds.
When the upload sockets' source addresses identify one local interface, its
TX rate includes all traffic on that interface, not just this upload.
It can differ from the outgoing interface under custom routing. The rate is
omitted for proxies or when the source interface is ambiguous or unavailable.
On narrow terminals, the upload rate and ETA take priority.
The separate sending rate estimates TCP delivery for this upload, including
retries. ETA uses only that estimate and can lag when acknowledgements are
delayed. When a request uses a proxy or its socket cannot be measured, the
queue rate shows bytes handed to the transport and no ETA is shown. The final
average counts only bytes confirmed in this invocation, even if the upload
is interrupted.

put checks that the key pair it encrypts for belongs to the organization the
API key belongs to, which it looks up: no setting is needed. To skip the
lookup, set RUNWARE_ORGANIZATION or the top-level line
"organization: <id>" of ~/.runware/config.yaml to your organization id from
the Runware dashboard.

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

