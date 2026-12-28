# Git service API reference

All endpoints use the repository and credentials from the [service configuration](../README.md#configuration).

## Create a namespace branch

Clients send `POST /api/v1/branches` with `Content-Type: application/json`
and `Authorization: Bearer <service-token>`. Example body:

```json
{"namespace":"orders-dev"}
```

The service creates `nifi-orders-dev` and returns HTTP 201 with `branchCreated: true`.
If the service finds the target branch already exists, including after a
concurrent or unconfirmed creation attempt, it returns HTTP 200 with
`branchCreated: false` and the observed tip SHA. The optional `sourceBranch`
defaults to `main` for GitHub and `master` for GitLab when creating a branch.
Every request uses the repository set by `GIT_REPOSITORY`. Sending a
`repository` field returns HTTP 400 with `INVALID_REQUEST`.

Example HTTP 201 response for a GitLab repository:

```json
{
  "provider": "gitlab",
  "repository": "platform/data/nifi-flows",
  "branchName": "nifi-orders-dev",
  "commitSha": "2f6d2cc854d049fe950d6349edd8cadc43ca3ac2",
  "branchCreated": true
}
```

The `commitSha` identifies the observed commit at the tip of the target branch.

Use the following branch naming rules.

- `namespace` must contain 1 to 63 characters. Use lowercase ASCII letters,
  digits, and hyphens. The first and last characters must be letters or digits.
  For example, `orders-dev` is valid.
- `sourceBranch` must be a short Git branch name of 1 to 1024 bytes, such as
  `release/2026.12`. Omit the `refs/heads/` prefix.

### Error responses

JSON error responses contain a machine-readable `code` and a human-readable
`message`. For example, HTTP 404 when the source branch is missing:

```json
{
  "code": "SOURCE_BRANCH_NOT_FOUND",
  "message": "The source branch could not be found."
}
```

| HTTP status | Error code | Meaning and action |
| --- | --- | --- |
| 400 | `INVALID_REQUEST` | Correct the JSON body or invalid fields, and set `Content-Type` to `application/json`. |
| 401 | `UNAUTHENTICATED` | Send a valid service token in the Bearer authorization header. |
| 403 | `PROVIDER_ACCESS_FORBIDDEN` | The Git provider denied a read. Check repository read permissions for `GIT_TOKEN`. |
| 403 | `BRANCH_CREATION_FORBIDDEN` | The Git provider denied branch creation. Check token permissions and repository rules. |
| 404 | `REPOSITORY_NOT_FOUND` | Check the configured `GIT_REPOSITORY` and whether the Git token can access it. |
| 404 | `SOURCE_BRANCH_NOT_FOUND` | Check that the supplied or default source branch exists. |
| 413 | None (plain text) | Reduce the request body to at most 8 KiB in both transmitted and decoded form. |
| 502 | `PROVIDER_AUTHENTICATION_FAILED` | The Git provider rejected its credentials. Ask the service operator to check `GIT_TOKEN`. |
| 502 | `PROVIDER_ERROR` | The Git provider failed, rate-limited the request, or did not confirm the result. Check provider availability and retry after any rate limit resets. |

The HTTP 413 response uses a plain-text body (`Request Entity Too Large`).

## Import a single flow version

The import endpoint requires the complete NiFi flow as a JSON object and an
existing namespace branch. It creates or updates the flow file under
`nifi/versioned-flows/<bucketName>/<flowName>.json` in the configured repository.

```sh
curl -X POST 'http://localhost:8080/api/v1/flow/import/orders/parent?namespace=orders-dev' \
  -H 'Authorization: Bearer <service-token>' \
  -H 'Content-Type: application/json' \
  --data-binary '@parent.json'
```

The bucket and flow names must each be a non-empty path segment. Percent-encode
special characters and omit slashes and reserved segments. Remove every `.json`
substring from `flowName` and child `flowId` values. Names such as `orders.v2`
are valid. The namespace follows the branch naming rules above. The maximum
transmitted and decoded request body size is 10 MiB.
Uncompressed JSON and a single gzip, deflate, Brotli, or zstd content coding
are supported.

During import, the service uses the repository set by `GIT_REPOSITORY` and the
branch `nifi-<namespace>` for the parent and all child flows. It resolves each
`versionedFlowCoordinates` reference in that branch, including references with a
different source branch.
It updates `branch` and `version` to the shared branch and the confirmed commit
SHA of the stored child, and removes the source `storageLocation`. When loading
the parent, NiFi 2.12.0 tries its configured registry clients until one can fetch the child.
If any child is missing from the target branch, the import returns HTTP 422
with `CHILD_FLOW_NOT_FOUND` and the original `childReference`.

The service compares JSON after dependency resolution, including numeric values
and object members, and commits only when the stored content differs.
Top-level `snapshotMetadata` is excluded from the comparison, and the value of
`flow.identifier`, when present, is determined by the destination filename.

On a create or content update, the service sets
`snapshotMetadata.flowIdentifier` to that filename without its extension,
preserves exported author and timestamp values, and omits `bucketIdentifier`,
`branch`, `version`, and `comments` from snapshot metadata. Nonblank export comments
become the Git commit message. The service returns HTTP 200 with the result.

```json
{
  "provider": "gitlab",
  "repository": "platform/data/nifi-flows",
  "branchName": "nifi-orders-dev",
  "commitSha": "2f6d2cc854d049fe950d6349edd8cadc43ca3ac2",
  "commitCreated": true,
  "path": "nifi/versioned-flows/orders/parent.json"
}
```

For matching content, `commitCreated` is false and `commitSha` identifies the
last commit affecting the flow file at the checked branch snapshot. If a write
response is unconfirmed, a matching file observed on the branch also yields
`commitCreated: false` and the last commit affecting that file.

The service resolves dependencies at a checked commit of the shared branch.
If the branch advances before writing, it checks that the snapshot remains
reachable and resolves the dependencies again. For a confirmed write, both
the checked snapshot and the new commit must be reachable in the branch at
verification time. A concurrent advance during the Git write can leave a
parent referencing the earlier verified child version.

If concurrent history rewriting or branch deletion makes the checked snapshot
or the confirmed import commit unavailable, the service returns HTTP 409 with
`TARGET_BRANCH_CHANGED`. A Git write may have occurred before the service
detected the history change. Retry against the current branch.

Errors include `INVALID_REQUEST` (400), `INVALID_FLOW_FILE` (400),
`UNAUTHENTICATED` (401), `IMPORT_FORBIDDEN` (403),
`REPOSITORY_NOT_FOUND` (404), `TARGET_BRANCH_NOT_FOUND` (404),
`TARGET_PATH_CONFLICT` (409), `TARGET_BRANCH_CHANGED` (409),
`FLOW_FILE_LIMIT_EXCEEDED` (413), `CHILD_FLOW_NOT_FOUND` (422),
`CHILD_FLOW_VERSION_NOT_FOUND` (422), and `PROVIDER_ERROR` (502).
The two child errors include the original coordinates in `childReference`.
An invalid Git token returns 502 with `PROVIDER_AUTHENTICATION_FAILED`.

## Import a batch of flow versions

Use `POST /api/v1/flow/batchImport` to import multiple NiFi flows into an existing namespace branch.

Send a `multipart/form-data` request with exactly two parts.

- `namespace` - A text field. Follow the [branch creation rules](#create-a-namespace-branch) for the namespace.
- `archive` - A ZIP archive containing NiFi flow JSON files, with a nonblank filename and exactly one
  `Content-Type: application/zip` header. See [Archive requirements](#archive-requirements).

The following header requirements apply.

- `Content-Encoding` - Omit the request header or send a single `identity` value.
- `Content-Transfer-Encoding` - Omit this header on both parts.
- `Content-Disposition` - Supply exactly one header per part.

The complete multipart request must not exceed `BATCH_ARCHIVE_SIZE + 65536` bytes
(64 KiB reserved for multipart overhead).

```sh
curl -X POST 'http://localhost:8080/api/v1/flow/batchImport' \
  -H 'Authorization: Bearer <service-token>' \
  -F 'namespace=orders-dev' \
  -F 'archive=@flows.zip;type=application/zip'
```

### Archive requirements

Each flow must be a complete JSON object stored at `<bucketId>/<flowId>.json` relative to `BATCH_ARCHIVE_ROOT`.
For example, with the default root `nifi/versioned-flows`, the ZIP can contain these entries.

```text
nifi/versioned-flows/orders/parent.json
nifi/versioned-flows/shared/child.json
```

Use `/` as the configured root if the bucket directories are at the top level of the ZIP.
The uploaded ZIP must not exceed `BATCH_ARCHIVE_SIZE` (25 MiB by default).
Each flow file in the configured root must not exceed `BATCH_FLOW_SIZE` (64 MiB by default) after decompression.
Regular files outside the configured root are excluded from import. All entries must still have safe, unique paths
and supported entry types.
The ZIP and dependencies between archived flows are validated before any Git writes.
Cyclic dependencies reject the batch.

### Import behavior

The service imports children before their parents, resolves references outside the archive on the target branch, and
stores flows under `nifi/versioned-flows/<bucketId>/<flowId>.json`.
[Each changed flow](#import-a-single-flow-version) gets its own Git commit.
If a child cannot be imported, dependent flows are skipped. Independent flows may still be imported.

### Batch results

Check the response `status` and every entry in `results`. HTTP 200 can indicate complete or partial success.
For example, a batch can return the following response when one external child is missing.

```json
{
  "provider": "gitlab",
  "repository": "platform/data/nifi-flows",
  "branchName": "nifi-orders-dev",
  "status": "partially_succeeded",
  "results": [
    {
      "path": "nifi/versioned-flows/orders/parent.json",
      "status": "skipped",
      "error": {
        "code": "CHILD_FLOW_NOT_FOUND",
        "message": "Could not find the referenced child flow on the target branch. Check that the child was imported into this namespace.",
        "childReference": {"bucketId": "shared", "flowId": "missing"}
      }
    },
    {
      "path": "nifi/versioned-flows/shared/child.json",
      "status": "committed",
      "commitSha": "2f6d2cc854d049fe950d6349edd8cadc43ca3ac2"
    }
  ]
}
```

| Batch status | HTTP status | Meaning |
| --- | --- | --- |
| `succeeded` | 200 | All flows were committed or unchanged. |
| `partially_succeeded` | 200 | Some flows succeeded and others failed or were skipped. |
| `failed` | 422 | No flow was successfully imported (`BATCH_IMPORT_FAILED`). |
| `unknown` | 502 | At least one Git write could not be confirmed (`PROVIDER_ERROR`). |

If the target branch changes incompatibly during import, the service returns HTTP 409 with
`TARGET_BRANCH_CHANGED`, unless a Git write outcome is unknown (502).
An HTTP 409 response can have `status` set to `partially_succeeded` or `failed`.

After flow processing starts, HTTP 409, 422, and 502 responses include the batch response fields
`provider`, `repository`, `branchName`, `status`, and `results`, along with top-level `code` and `message` fields.

The results identify each flow by its repository-relative `path` and are sorted by path.

| Flow status | Meaning |
| --- | --- |
| `committed` | A Git commit was created and confirmed. |
| `unchanged` | The matching stored flow was confirmed. |
| `failed` | The flow could not be imported. |
| `skipped` | The flow could not proceed, for example because a required child was missing. |
| `unknown` | A Git write could not be confirmed. |

Successful flow results contain `commitSha`. Other results contain an `error` with `code` and `message`.
For `DEPENDENCY_NOT_IMPORTED`, the error message identifies the required child's repository-relative path.
For `CHILD_FLOW_NOT_FOUND` and `CHILD_FLOW_VERSION_NOT_FOUND`, `error.childReference` contains the failing child
coordinates, including `bucketId` and `flowId`. Import the missing child into the target namespace or verify its
version, then retry.

### Request errors

Errors before flow processing return a JSON object with `code` and `message`. Invalid archive entries may include
`entryPath`. Size limit errors include `limit` (`archive_size` or `flow_size`) and `max` in bytes.
An error for an oversized flow also identifies the offending ZIP entry in `entryPath`.

| HTTP status | Error code | Meaning |
| --- | --- | --- |
| 400 | `INVALID_REQUEST`, `INVALID_ARCHIVE`, `INVALID_FLOW_FILE` | Correct the multipart request, ZIP layout, or flow JSON. |
| 401 | `UNAUTHENTICATED` | Provide the service token. |
| 403 | `IMPORT_FORBIDDEN` | Check Git permissions and repository rules. |
| 404 | `REPOSITORY_NOT_FOUND`, `TARGET_BRANCH_NOT_FOUND` | Check the configured repository and namespace branch. |
| 413 | `ARCHIVE_LIMIT_EXCEEDED` | Reduce the uploaded ZIP size, multipart overhead, or uncompressed flow size according to `limit`. |
| 422 | `INVALID_FLOW_DEPENDENCIES` | Remove cyclic dependencies from the archive. |
| 502 | `PROVIDER_AUTHENTICATION_FAILED`, `PROVIDER_ERROR` | Check Git credentials or provider availability. |
