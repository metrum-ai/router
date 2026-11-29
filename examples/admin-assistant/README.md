<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Admin console preview

Run `examples/admin-assistant/start.sh` from the checkout root. Set `ROUTER_BIN` to the router binary, `DATA_DIR` to an existing private writable directory, and `ROUTER_ADMIN_PASSWORD_HASH` to the bcrypt verifier for the admin password. The example requires Python 3 and uses its standard library.

Visit `/admin/` and sign in as `admin`. The router listens on IPv4 loopback at `PORT` (default 8080). A reverse proxy on the host must terminate TLS for remote browsers. Basic authentication accepts plain HTTP on this loopback hop.

The Linux x64 router includes Node 24.22.3 for chat. Other targets require compatible system Node 24 on the service PATH. The embedded Pi app runs in private directories under `DATA_DIR`. Set `OPENAI_API_KEY` to enable the Assistant view with `gpt-6-luna`. Ask “Chart requests by hour for the last day.” Chat uses the configured OpenAI account. A local mock serves all generated data-plane traffic. Three synthetic callers exercise two model groups with different token counts. The foreground process supervises the mock and router. SQLite, rotating request logs, generated configuration and state live under `DATA_DIR`. Stop the service with SIGTERM. Build the router with the release build flags to show its commit in the console footer.

To run the real-model browser acceptance check against this example, install the console's Playwright dependencies, set `ASSISTANT_CONSOLE_URL` and `ASSISTANT_TEST_PASSWORD`, and run `node internal/router/admindist/web/live/assistant.mjs` from the checkout root. The check sends two chart requests and “list of api keys” using the configured provider account. It verifies both charts and the metadata table for the three synthetic callers. The example runs in file mode, so the admin-client credential directory is unavailable. Database-backed deployments with a client directory can also display credential metadata under the operator's global admin-client grants.

On SIGTERM the router gives active assistant runs up to `server.admin_reports.assistant.shutdown_grace` (default `60s`, maximum `5m`). For this supervised example, use systemd `KillMode=mixed` and `TimeoutStopSec=80s` so the supervisor can signal the router and Pi can finish before systemd terminates the control group.
