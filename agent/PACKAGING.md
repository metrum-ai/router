<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Building the assistant from source

An untagged Go build compiles from a fresh checkout without either generated asset. To run assistant turns during development, install Node 24 on PATH, run `npm ci --prefix agent --ignore-scripts --omit=dev`, and set `ROUTER_ASSISTANT_DEV_DIR` to the absolute path of the trusted `agent` directory. Release builds ignore this development setting.

Release packaging generates the Pi archive from the locked npm dependencies on every target. Linux amd64 also generates a single signed-release-verified Node gzip. Both generated files are ignored by Git. Before packaging, `make check-assistant-source-assets` inspects the Git index and rejects generated payloads, executable modes, binary content and unreviewed paths under `assistantassets`. `make package` prepares the assets and compiles with `-tags assistant_embed`. For a standalone tagged build run `make assistant-release-assets` and then `go build -tags assistant_embed ./cmd/metrum-ai-router` with the same target environment. Offline generation requires a populated npm cache, `ASSISTANT_NPM_OFFLINE=1` and, on Linux amd64, `NODE_RELEASE_ARCHIVE` pointing to the pinned tarball.

## Embedded Pi application

Run `python3 scripts/package_assistant_agent.py` from the repository root after changing the router extension, built-in skills or npm lock. Pass `--offline` to rebuild from a populated npm cache. The build uses a temporary `npm ci` installation with lifecycle scripts disabled and checks the locked package versions, integrity metadata, license identifiers and notices. Tar entries have deterministic order, modes, ownership and timestamps. The generated file must stay below 50 MiB.

Go embeds `internal/router/assistantassets/pi-agent.tar.gz` in the executable. When the assistant starts, it materializes the application under `<instance-base>/agent/runtime/<sha256>/` and returns two absolute paths from `materializeAssistantRPC(dataDir)`. The CLI entry is `node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js` beneath that directory. The extension is `router-extension.mjs` at its root. Run the CLI using the selected Node executable and pass the extension with `-e`. The launcher sets `PI_CODING_AGENT_DIR` and `PI_CODING_AGENT_SESSION_DIR` for every supported Pi version. When the detected CLI advertises `--agent-dir` in its help, it also passes that option with the same resolved directory. A concurrent startup can reuse the completed directory. Reuse verifies the file set and contents, including the absence of unexpected files in the module search tree. Each digest has its own directory. An invalid existing directory fails assistant startup; stop its users and remove that digest directory to re-extract it. Linux x64 includes the Node executable described below. The application payload needs no runtime npm installation, downloads, user Pi installation or package cache.

The payload preserves JavaScript module boundaries and runtime data used by the pinned Pi CLI. It omits source maps, TypeScript declarations, type-only packages, tests, documentation, platform-native addons and the Bun distribution. The payload includes the Node CLI bundle and adjacent chunks. The router extension is packaged byte-for-byte from `agent/router-extension.mjs`. The extracted `sbom.spdx.json` identifies the shipped npm packages and their original tarball SHA-512 values. `THIRD_PARTY_NOTICES.txt` contains their license texts.

The Linux amd64 `TestEmbeddedAssistantNodeCleanPath` test starts the embedded Node and CLI with an empty PATH and a fresh home directory, loads the packaged extension, verifies its active tool list through a private Unix socket and checks the correlated RPC `get_state` response. For execution in a Node-free guest, build the standalone test executable with `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go test -tags assistant_embed -c -o router-runtime.test ./internal/router` and run `./router-runtime.test -test.run=^TestEmbeddedAssistantNodeCleanPath$ -test.v` inside the guest.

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

A stripped Linux x64 Go probe using the production application materializer was 10,440,967 bytes with the application payload and 54,980,871 bytes with Node and its license added. With an empty system executable search path, the bundled probe extracted Node in 660 ms, materialized the application in 284 ms, verified the existing application in 346 ms, and passed the adapter's real Pi tool-call test against a loopback relay. These are single-host measurements of a probe executable. These measurements preceded integration into the release executable.

## Embedded Node release

Linux amd64 release builds embed the official Node v24.22.3 Linux x64 executable and its complete upstream LICENSE. The generated deterministic gzip is 44,514,012 bytes. The lock covers its complete contents. This target requires the system dynamic loader, glibc and the shared libraries required by upstream Node. The runtime has been exercised on glibc Linux x64. Linux arm64 and Windows packages omit the asset. They select system Node in auto mode and have no bundled-runtime acceptance coverage. Musl-only Linux installations require a compatible system Node and explicit system mode.

The packager pins the upstream archive, decompressed executable, deterministic gzip, license, checksum manifest, and release public key in `internal/router/assistantassets/node-linux-x64/lock.json`. The key was exported from nodejs/release-keys commit `481637f813e912c4aa3622d7964ab426c97b8e8d` and the signed manifest came from the official Node v24.22.3 distribution. The verifier requires signer fingerprint `5BE8A3F6C8A5C01D106C0AD820B1A390B168D356`.

Run `make verify-assistant-node` for offline payload checks. Release packaging additionally compares the executable and notices with the signed upstream archive. For an offline release build, supply `NODE_RELEASE_ARCHIVE=/path/to/node-v24.22.3-linux-x64.tar.xz`. Use `python3 scripts/package_assistant_node.py --rebuild --archive PATH` to regenerate the locked gzip. For a version change, review the new release key, signature, hashes, notices and platform requirements together.

At first use the router hashes and extracts into a private staging directory and atomically publishes `<instance-base>/agent/runtime/node-<lock digest>/`. It verifies existing contents before execution. Stop users of a corrupt cache and remove the affected digest directory to allow clean extraction from the binary. Production extraction needs no downloads. Run `python3 scripts/test_assistant_node_release.py /path/to/metrum-ai-router` on Linux x64 for the clean-PATH release smoke test.

### Node security updates

1. Select the patched Node release and check its Linux x64 ABI requirements. Obtain its official SHASUMS256 manifest and detached signature. Verify the signer against the Node release-key project before changing the pinned public key or fingerprint.
2. Update the version, archive name, fingerprint, manifest and keyring digests in lock.json. Take the archive SHA-256 from the verified manifest. Compute the executable size and SHA-256, license SHA-256 and deterministic gzip SHA-256 from that verified archive. Update the pinned version in CI, release workflows and the runtime test.
3. Regenerate with `make assistant-release-assets`. Run both CI build variants, the release executable test and the clean-host test on Linux x64. Review upstream notices and confirm that git tracks only the updated source, lock and signing evidence.
4. Publish patched router releases through the normal release workflow. Deployment selects a separate directory for the new digest. Restart with the patched router binary to use the new runtime.
