<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Pi CLI source package

Use Node 24 and npm. From the repository root, install the locked dependencies and run the extension tests:

    npm ci --prefix agent --ignore-scripts --omit=dev --no-audit --no-fund
    npm test --prefix agent

The integration test launches the pinned CLI in RPC mode with a temporary Pi directory, a private Unix socket, and a loopback model fixture. It exercises a tool call and continuation.

Run `python3 scripts/package_assistant_agent.py` to generate `internal/router/assistantassets/pi-agent.tar.gz`. With the npm tarballs cached, pass `--offline`. The packager performs a fresh installation, checks the pinned CLI entry point, and includes the extension, installed runtime dependencies, license notices, an SPDX inventory, and any bundled `agent/skills/*/SKILL.md` files. Commit the sources and lockfile. Release consumers generate the archive locally.

## License text provenance

Most packages include their licenses in the npm tarball. Three AWS SDK packages omit the root license. The packager includes the Amazon copyright and Apache license from the locked sibling `@aws-sdk/core`. The `data-uri-to-buffer` npm README contains its license.

Supplemental texts retained in `agent/licenses` come from these upstream repositories.

- Pi monorepo MIT license at the CLI release tag. [Pi v1.6.0 LICENSE](https://github.com/earendil-works/pi/blob/v1.6.0/LICENSE)
- Standard Webhooks MIT license for the JavaScript library at the published package revision. [Library LICENSE](https://github.com/standard-webhooks/standard-webhooks/blob/daee8284cfe9d4e435ec16e3e68a8f30084d6aaf/libraries/LICENSE)
- The `proxy-agent-negotiate` package declares MIT and names Nathan Rajlich as its author. Its tarball omits the text. The copy here is the MIT notice from the sibling proxy-agent package in the same monorepo. [Proxy Agents LICENSE](https://github.com/TooTallNate/proxy-agents/blob/065d1ffc2c4d60a33091b0607d8706ebc4bae6b8/packages/proxy-agent/LICENSE)
