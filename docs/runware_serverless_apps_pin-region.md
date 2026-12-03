## runware serverless apps pin-region

Permanently pin a global app to the region it runs in

### Synopsis

Pin a global app to the region it already runs in, in the selected environment.

This is one-way: the app cannot go back to global or change to another region.
Nothing moves and no workers restart. The server refuses a pin to another region
or a region the app cannot be pinned to yet. To move an app, create another one.

'apps show' prints global for an app the platform places, not the region it
runs in. If you do not know that region, the error for a wrong region names it.

Confirmation is required unless --yes or --force is passed.

```
runware serverless apps pin-region <appId> <region> [flags]
```

### Examples

```
  runware serverless apps pin-region my-app eu
```

### Options

```
      --force   Skip the confirmation prompt
  -h, --help    help for pin-region
  -y, --yes     Skip the confirmation prompt
```

### Options inherited from parent commands

```
      --debug              Show full debug output
  -e, --env name           Environment the app runs in (default RUNWARE_ENV, else the config's environment, else production)
      --environment name   Alias for --env
  -F, --format string      CLI output format: table, json, yaml (default "table")
      --transport string   Transport protocol: ws (WebSocket) or http (REST) (default "ws")
  -v, --verbose            Show request/response details
```

### SEE ALSO

* [runware serverless apps](runware_serverless_apps.md)	 - Manage deployed serverless applications

