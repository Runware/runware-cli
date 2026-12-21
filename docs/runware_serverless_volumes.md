## runware serverless volumes

Manage Shared Volumes (beta)

### Synopsis

Manage Shared Volumes: named sets of files that apps mount read-only.

Create a Volume with 'volumes create', upload files with 'volumes put', then
mount it into an app with 'deploy --mount'. Workers mount the Volume's latest
files when they start. Rolling an app back does not bring back older files.
Remove files with 'volumes rm'.

A Volume belongs to one environment (--env) and is not the node-local cache
'deploy --mount kind=cache' declares.

These commands are in beta, and the API behind them may still change. Every
active organization has Shared Volumes; 'volumes settings' shows whether yours
has them.

```
runware serverless volumes [flags]
```

### Options

```
  -h, --help   help for volumes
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
* [runware serverless volumes create](runware_serverless_volumes_create.md)	 - Create a Volume
* [runware serverless volumes delete](runware_serverless_volumes_delete.md)	 - Delete a Volume
* [runware serverless volumes files](runware_serverless_volumes_files.md)	 - List a Volume's latest files
* [runware serverless volumes list](runware_serverless_volumes_list.md)	 - List Volumes
* [runware serverless volumes put](runware_serverless_volumes_put.md)	 - Upload files and directories to a Volume
* [runware serverless volumes references](runware_serverless_volumes_references.md)	 - List what uses a Volume
* [runware serverless volumes rm](runware_serverless_volumes_rm.md)	 - Remove files from a Volume
* [runware serverless volumes settings](runware_serverless_volumes_settings.md)	 - Show the organization's Shared Volume access and limits
* [runware serverless volumes show](runware_serverless_volumes_show.md)	 - Show a Volume
* [runware serverless volumes update](runware_serverless_volumes_update.md)	 - Rename a Volume or change its description
* [runware serverless volumes usage](runware_serverless_volumes_usage.md)	 - Show the organization's Shared Volume storage against its limit

