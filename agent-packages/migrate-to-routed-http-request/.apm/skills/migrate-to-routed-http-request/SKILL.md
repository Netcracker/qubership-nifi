---
name: migrate-to-routed-http-request
description: >-
  Migrate standard HandleHttpRequest processors in exported NiFi flow JSON to HandleRoutedHttpRequest
  using a shared root StandardHttpRouterService. Use for repository migrations and migration previews.
---

# Migrate NiFi HTTP requests

Work on exported snapshots in the flow repository.
Use Python 3.10 or later. Resolve `scripts/` relative to this skill.

## Identify the shared router

Assume the root flow has one `StandardHttpRouterService` named `DefaultStandardHttpRouterService`.
NiFi can resolve external services by name on upload or registry import. Reuse an existing external reference
by name even if its ID differs from the live service ID. Offline, the script generates a UUID for new references
and shares it across the exports in the run. No credentials are needed for an offline migration.

If the user provides a live NiFi URL, use their certificate paths and password source. If credentials are missing,
ask for the PKCS#12 client certificate path, the password file path or environment variable name if encrypted,
and the PEM CA bundle path if the server uses a private CA. Keep passwords out of chat and command arguments.

Install `requests-pkcs12` for the read-only check. Substitute the supplied URL and paths in this example.

```bash
python scripts/inspect_router.py "$NIFI_URL" --client-cert "$CLIENT_CERT" --ca-cert "$CA_CERT" \
  --password-env NIFI_CLIENT_PASSWORD
```

Use `--password-file "$PASSWORD_FILE"` for a file, or omit both password options for an unencrypted certificate.
Omit `--ca-cert` when the default trust store verifies the server. Check the router state, listener settings,
and installed processor bundles. To align new references with this environment, append `--router-id <instanceId>`
to the preview and apply commands using the returned `instanceId`. If offline, report any pending deployment checks.

## Preview the migration

Locate the directory containing the exports, usually `nifi`. Scan together the exports that
will share the router, including flows that already use it. A single file limits duplicate detection to that file.

```bash
python scripts/migrate.py nifi
```

The script follows nested process groups under `flowContents`. It retains processor IDs, custom names, connections,
the HTTP Context Map used by HandleHttpResponse, method settings, queue size, multipart limits, and parameter
selection. It copies the regular expression from Allowed Paths. For an HTTP Context Map defined in the export, the script
copies Request Expiration to Request Queue Timeout. It uses the StandardHttpContextMap default of `1 min`
when the local map omits the value. For an external map, it uses `30 sec`.
If the expiration references a parameter, verify that it resolves to the same value in the processor's group.
The processor bundle always uses `2.10.0`. NiFi resolves installed versions on upload or registry import.
Leave other bundles and the shared service unchanged.

Review the preview before applying it.

- For missing or blank Allowed Paths, leave the processor unchanged and ask the user for a route by processor ID.
  For an assessment, report any proposed route without editing the export. Only for a migration request,
  set Allowed Paths to the agreed regular expression once supplied and rerun the preview.
- Resolve duplicate patterns even when the methods differ. Check distinct patterns for overlaps and resolve
  parameter references against the deployment values. The router matches decoded paths after resolving dot segments.
  Check broad patterns against routes outside the scanned directory too.
- Compare the removed listener settings with the root service. Identify clients or ingress rules that must change
  ports. Check host binding, TLS, client authentication, protocols, header limits, threads, and URL decoding.
  If the shared listener cannot meet a required access restriction, hold the affected file for review.
- For other skipped processors, report the file, ID, and reason. Resolve missing context maps, conflicting service
  references, or unmapped properties before converting them.

## Apply and verify

Stop after the preview for an assessment request.
For a migration, run `--apply` once on the entire previewed directory by default. This keeps duplicate
detection across files and gives new offline router references a shared UUID.

Apply eligible files individually only when unresolved restrictions prevent a directory-wide migration.
Exclude files with unresolved duplicate routes identified in the directory preview.

```bash
python scripts/migrate.py nifi --apply
python scripts/migrate.py nifi
```

When the script prints a migration summary and exits with code 2, it skipped the processors marked `SKIP`.
With `--apply`, it still migrated eligible processors. A usage error also returns 2, but prints no summary
and leaves all files unchanged. Correct the arguments and rerun the command in that case.

A directory scan or JSON error stops the migration before any writes. Each export is replaced atomically.
If a write fails or an export changes during the run, earlier replacements remain in place. Resolve the error
and preview the directory again before retrying.

Check that the second preview proposes zero edits. Inspect the diff for unrelated formatting changes,
especially in files that mix JSON layouts. Confirm each router ID resolves through
`externalControllerServices` and each response processor still shares the original context map.
Report changed files, skipped IDs, and endpoint changes. If deployment testing is authorized, verify service
resolution and exercise accepted and rejected paths and methods on the shared port.
