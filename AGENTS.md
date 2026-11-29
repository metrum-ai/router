# Agent instructions

## Deployment

Releases ship router binaries. Kubernetes operators supply and validate their own router image. The repository no longer provides Docker or Compose installation tooling.

## Caller quota compatibility

Every caller needs a finite quota or an explicit unlimited declaration. Resolve caller, environment, project and global policy in that order. For migration changes, exercise the packaged candidate and v5.0.0 router against the same migrated file using the release upgrade and rollback check.

## Definition of done

Do not treat a change as done until the relevant end-to-end check has been run
locally on this machine.

- For request-path, streaming, identifier rewrite, or tool-call changes: start a
  localhost router from the working tree and prove a tool-using client
  continuation (for example a coding agent that creates a file, then continues
  with a tool result). Unit tests alone are not enough.
- For other surfaces: run the Make or Go tests that cover the changed path, plus
  any local smoke those docs already require.

Record the commands that actually ran and their outcomes before opening a pull
request or declaring the work finished.

## Extension boundary

User code never runs inside the router process. Custom routing logic must run as a standalone external policy service.


## Admin API compatibility

In v5.0.0, machine admin clients use `/admin/v1` on the admin listener. Legacy machine `/admin/*`
routes are removed from the serving port. The browser reports UI and `/admin/auth/*` session routes
remain on the serving port.

## Browser console routing

The console root comes from `server.admin_reports.path_prefix` (default `/admin`). Render chat at the root for authorized assistant users and the overview for reports-only users. Register explicit report pages under that root. Keep browser JSON and downloads under `{root}/api/{area}/` and immutable assets under `{root}/static/`. Check console login, domain authorization and audit on both canonical and compatible routes. Preserve `/admin/auth/*` for browser login and `/admin/v1/*` for the separate machine listener. Test unknown paths and removed machine endpoints for HTTP 404 before changing the allow-list.
