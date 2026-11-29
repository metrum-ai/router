# Console assistant runtime

Router builds include the scoped RPC extension in `router-extension.mjs`. When configured for `external_process`, the router writes this extension into a private per-run directory and launches the absolute Pi executable selected by the operator. The operator manages Pi, its interpreter, provider configuration and upgrades. The embedded Go backend does not require Pi.

See the [assistant operator guide](../docs/admin-assistant.md) for the configuration and supported Pi version.
