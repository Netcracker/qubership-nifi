# Git service API reference

Both endpoints use the repository and credentials from the [service configuration](../README.md#configuration).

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
