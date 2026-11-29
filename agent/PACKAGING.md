<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

Generate the Pi archive from the pinned npm lock with `python3 scripts/package_assistant_agent.py`. A tagged build (`go build -tags assistant_embed`) embeds it. An untagged build uses system Node and loads the adapter from an operator-prepared directory explicitly selected by `ROUTER_ASSISTANT_DEV_DIR`. Prepare that directory by running `npm ci --ignore-scripts` against the agent lockfile. No runtime downloads occur.

## License text provenance

Most packages include their licenses in the npm tarball. Three AWS SDK packages omit the root license. The packager includes the Amazon copyright and Apache license from the locked sibling `@aws-sdk/core`. The `data-uri-to-buffer` npm README contains its license.

Supplemental texts retained in `agent/licenses` come from these upstream repositories.

- Pi monorepo MIT license at the SDK release tag. [Pi v1.6.0 LICENSE](https://github.com/earendil-works/pi/blob/v1.6.0/LICENSE)
- Standard Webhooks MIT license for the JavaScript library at the published package revision. [Library LICENSE](https://github.com/standard-webhooks/standard-webhooks/blob/daee8284cfe9d4e435ec16e3e68a8f30084d6aaf/libraries/LICENSE)
- The `proxy-agent-negotiate` package declares MIT and names Nathan Rajlich as its author. Its tarball omits the text. The copy here is the MIT notice from the sibling proxy-agent package in the same monorepo. [Proxy Agents LICENSE](https://github.com/TooTallNate/proxy-agents/blob/065d1ffc2c4d60a33091b0607d8706ebc4bae6b8/packages/proxy-agent/LICENSE)

## Bundled Node measurement

A build-time comparison used Node v24.22.3 from the official Linux tarballs and Windows ZIP files. Each archive matched its SHA-256 in the signed release manifest. The detached signature verified against the Node release keyring at commit `481637f813e912c4aa3622d7964ab426c97b8e8d`, with signer fingerprint `5BE8A3F6C8A5C01D106C0AD820B1A390B168D356`. The gzip column measures a reproducible gzip-9 tar containing the executable and its full upstream LICENSE, including Node's third-party notices. It excludes the common JS application. [Release checksums](https://nodejs.org/dist/v24.22.3/SHASUMS256.txt) · [Release keys](https://github.com/nodejs/release-keys/tree/481637f813e912c4aa3622d7964ab426c97b8e8d)

| Platform | Executable bytes | LICENSE bytes | Compressed bytes |
|---|---:|---:|---:|
| Linux x64 | 126,891,984 | 157,609 | 44,538,434 |
| Linux arm64 | 123,446,736 | 157,609 | 44,261,523 |
| Windows x64 | 93,944,648 | 160,555 | 34,953,716 |
| Windows arm64 | 82,173,768 | 160,555 | 30,921,878 |

Each platform payload fits independently under 50 MiB. Store only compressed, platform-selected payloads if packaging the runtime. Both raw Linux executables exceed GitHub's 100 MiB per-file limit.

On the Linux x64 host, extraction of the executable and license took 0.48 s in one warm-filesystem trial. The extracted executable ran the packaged adapter's normal local-relay test with an empty executable search path. Linux deployment requires an executable filesystem and compatible system libraries, including glibc and libstdc++. The other three archives were size-measured only. Native execution, Windows directory ACLs and signing, and release-binary startup with automatic runtime selection need separate platform tests before enabling a bundled-runtime default.

A stripped Linux x64 Go probe using the production application materializer was 10,440,967 bytes with the application payload and 54,980,871 bytes with Node and its license added. With an empty system executable search path, the bundled probe extracted Node in 660 ms, materialized the application in 284 ms, verified the existing application in 346 ms, and passed the adapter's real Pi tool-call test against a loopback relay. These are single-host measurements of a probe executable. Production Router runtime selection remains system Node for this slice.
