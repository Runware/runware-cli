## runware serverless apps

Manage deployed serverless applications

### Synopsis

Manage deployed serverless applications on the Runware platform.

```
runware serverless apps [flags]
```

### Options

```
  -e, --env name           Environment the app runs in (default RUNWARE_ENV, else the config's environment, else production)
      --environment name   Alias for --env
  -h, --help               help for apps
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
* [runware serverless apps builds](runware_serverless_apps_builds.md)	 - Inspect application builds
* [runware serverless apps connectors](runware_serverless_apps_connectors.md)	 - Manage the OIDC connectors attached to an application
* [runware serverless apps delete](runware_serverless_apps_delete.md)	 - Delete a serverless application
* [runware serverless apps endpoints](runware_serverless_apps_endpoints.md)	 - List and inspect endpoints for a serverless application
* [runware serverless apps env-vars](runware_serverless_apps_env-vars.md)	 - Manage plain-text environment variables for an application
* [runware serverless apps errors](runware_serverless_apps_errors.md)	 - List failed requests for a serverless application
* [runware serverless apps events](runware_serverless_apps_events.md)	 - List events for a serverless application
* [runware serverless apps invoke](runware_serverless_apps_invoke.md)	 - Invoke an application endpoint
* [runware serverless apps list](runware_serverless_apps_list.md)	 - List serverless applications
* [runware serverless apps logs](runware_serverless_apps_logs.md)	 - Show or follow logs for a serverless application
* [runware serverless apps pin-region](runware_serverless_apps_pin-region.md)	 - Permanently pin a global app to the region it runs in
* [runware serverless apps rename](runware_serverless_apps_rename.md)	 - Rename a serverless application
* [runware serverless apps resume](runware_serverless_apps_resume.md)	 - Resume a stopped serverless application
* [runware serverless apps scale](runware_serverless_apps_scale.md)	 - Scale a serverless application
* [runware serverless apps show](runware_serverless_apps_show.md)	 - Show details for a serverless application
* [runware serverless apps stop](runware_serverless_apps_stop.md)	 - Stop a serverless application
* [runware serverless apps tasks](runware_serverless_apps_tasks.md)	 - List and inspect application tasks
* [runware serverless apps usage](runware_serverless_apps_usage.md)	 - Show usage and cost for a serverless application
* [runware serverless apps versions](runware_serverless_apps_versions.md)	 - Manage application versions
* [runware serverless apps workers](runware_serverless_apps_workers.md)	 - List and inspect workers for a serverless application

