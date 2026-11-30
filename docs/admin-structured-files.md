<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Structured admin files

## Preview and apply in the console

1. Open **Structured files** in the admin console. Select the file kind and choose **Download example** or **Download JSON Schema**.
2. Edit the example locally. Choose the file under **Upload** and select **Preview**. Check the record IDs, actions and counts. Correct any reported row errors and preview the complete file again. To discuss a preview in chat, choose **Copy summary** and paste it into the assistant. The copied text contains the visible kind, counts, IDs, actions and statuses.
3. Type the displayed phrase exactly, then select **Apply**. The console needs writes enabled and the corresponding operation grant for each record. Review the individual statuses, including any denials.
4. For successful credential issuance or rotation, save the one-time attachment from the confirming browser. A second request cannot retrieve the credential.

A structured file declares `apiVersion: metrum.ai/router/v1`, a `kind`, and a list of `records`. JSON and YAML use the same field names. The per-kind schemas and examples are published in the [admin OpenAPI components](specs/admin-v1.openapi.json).

`ProviderCredentials` updates the named environment reference for an existing provider. Provision the reference on each replica before applying the file. The operation preserves the provider’s endpoint, headers and model catalog. Restore a previous reference by applying its name using the current configuration revision.

```yaml
apiVersion: metrum.ai/router/v1
kind: ProviderCredentials
records:
  - id: example-provider
    action: update
    body:
      api_key_env: EXAMPLE_PROVIDER_KEY
```

`CallerQuotas` also accepts CSV with the header below. Provide all six columns in order. Request and token counts are nonnegative integers, and the soft threshold ranges from 0 to 100.

```csv
id,day_requests,day_tokens,month_requests,month_tokens,soft_pct
example-caller,100,10000,1000,100000,80
```

The standalone schemas include the record fields and examples for each kind.

| Import kinds | Export-only kinds |
| --- | --- |
| [ProviderCredentials](../docs-site/static/schemas/admin-structured-files/ProviderCredentials.json) | [ProviderConfiguration](../docs-site/static/schemas/admin-structured-files/ProviderConfiguration.json) |
| [CallerQuotas](../docs-site/static/schemas/admin-structured-files/CallerQuotas.json) | [ReportSummary](../docs-site/static/schemas/admin-structured-files/ReportSummary.json) |
| [CallerKeys](../docs-site/static/schemas/admin-structured-files/CallerKeys.json) | |
| [AdminCredentials](../docs-site/static/schemas/admin-structured-files/AdminCredentials.json) | |

Treat downloaded caller and administrator credentials as secrets. Save the attachment directly to protected storage and restrict access to its intended recipient. If delivery fails after issuance, check the record’s status before retrying. Rotate an issued credential whose value was lost.

## Apply a file with routerctl

With `routerctl`, download an editable example, inspect a file, then apply the reviewed file. The confirmation text includes the validated record count and kind. For credential issuance or rotation, supply a new path with `--out` so the CLI can save each successful response with owner-only permissions. Use `structured template --schema` to write the matching JSON Schema.

```sh
routerctl structured template --kind ProviderCredentials --file providers.json
routerctl --file providers.json
routerctl structured apply --file providers.json --confirm 'APPLY 1 ProviderCredentials'
```

By default, the CLI reads the current ETag from `GET /admin/v1/config/status` before each record. To bind a change to a revision you already reviewed, pass the full ETag, including its double quotes. In this example, set `REVIEWED_ETAG` to the value from that response header.

```sh
routerctl structured apply --file providers.json --confirm 'APPLY 1 ProviderCredentials' \
  --if-match "${REVIEWED_ETAG:?set the reviewed config ETag}"
```

An explicit ETag applies to every row. If an earlier row advances the configuration revision, a later row guarded by the old ETag can fail with HTTP 412. Review the new revision and the remaining rows before submitting another batch.

To rotate one caller key, edit the input to contain the caller ID, the action `rotate`, and an empty `body`. Use the configured admin endpoint or pass the socket and a protected admin key file explicitly.

```sh
routerctl structured template --kind CallerKeys --file callers.json
# Edit callers.json, then review the IDs and confirmation phrase.
routerctl --file callers.json
routerctl structured apply --file callers.json --confirm 'APPLY 1 CallerKeys' \
  --socket /run/router/admin.sock --admin-key-file ./operator.key --out ./issued-keys.json
```

Choose a new output path. The CLI creates the credential file with mode 0600. For quota CSV, run `routerctl --file quotas.csv` to check the complete file locally before applying it.

## Recover from a partially applied batch

The CLI writes one JSON result per record. A nonzero exit can accompany successful writes. For a credential batch, keep the private output file from that attempt. It can contain credentials from successful rows even when another row failed. Use a new output path for the next attempt.

| Reported outcome | Operator action |
| --- | --- |
| `revision_unavailable` | The CLI could not read the revision for this row. Check access to the config status endpoint or supply the reviewed ETag. |
| `outcome_unknown` | Check the active resource before deciding whether to retry. A lost response can follow a committed write. |
| `applied_credential_unavailable` or `applied_output_write_failed` | Check the issued credential’s status. If its value was lost, rotate it and save the replacement to a new private file. |

A file may contain up to 1,000 records and occupy up to 1 MiB. Validation finishes before the first mutation. Each machine call commits independently and reports its record ID and outcome. On a denial, correct the grant or omit that record. On a timeout or reload failure, check the active resource and revision before retrying. Retry only unresolved records, retaining the original CLI batch idempotency key when supplied.

Database-backed replicas can verify the same preview receipt after a restart or load-balancer handoff. The database retains a blinded verification record. The browser retains the proof and the file. File-mode previews use a process-local receipt. Receipts expire after five minutes or the configured idempotency retention period, whichever comes first. Preview again if the receipt expires, the configuration advances, or a reviewed administrative key rotates. Rotation rechecks the reviewed key revision in the lifecycle transaction.

## Export a redacted file

For a redacted export, choose **Report summary** or **Provider configuration** on the console file page. The report download contains aggregate counters within the operator’s authorized scope. It requires report read and export access with the report export feature enabled. The provider download requires global provider read access. It includes provider IDs, dialects and model counts. Both use output-only kinds.

```sh
routerctl structured export --kind ReportSummary --file summary.json
routerctl structured export --kind ProviderConfiguration --file provider-catalog.json
```
