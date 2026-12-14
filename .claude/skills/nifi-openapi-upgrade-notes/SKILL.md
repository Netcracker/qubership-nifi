---
name: nifi-openapi-upgrade-notes
description: >-
  Draft grouped Markdown upgrade notes for Apache NiFi OpenAPI specification changes reported as breaking by the
  OpenAPI spec check GitHub Actions workflow. Use when given a workflow run, a pull request with an OpenAPI spec
  check run, or the corresponding openapi-reports artifact and OpenAPI specs.
---

# Draft NiFi OpenAPI upgrade notes

## Get the comparison inputs

1. Identify the requested `OpenAPI spec check` run and attempt. For a pull request without a run ID, use the run
   for the PR revision being documented. If no attempt is specified, use the latest attempt. For a GitHub run,
   use `gh run download <run-id> -R Netcracker/qubership-nifi -n openapi-reports` or the equivalent GitHub tool.
2. Read `spec-versions.json`, `compatibility-summary.json`, and `compatibility-issues.json`. Use
   `check-failures.json` when present to distinguish an incomplete comparison from a completed comparison that
   failed the CI gate. Check the affected-operation count and look for missing details or `detailError` entries.
   For a removed operation, the validator emits one synthetic issue even if APIHUB counted several. Include findings
   with an `exceptionReason`, which records CI approval.
3. Retrieve the exact candidate and baseline copies of `docs/openapi/openapi.json` from the run. The current
   workflow compares the checked-out commit with its first parent. On PR runs, use the merge commit from the
   checkout log for that attempt. The run API's `head_sha` can point to the PR head instead. Confirm the pair
   against `spec-versions.json`, since matching versions alone can identify several different spec revisions.
   Inspect `.github/workflows/openapi-spec-check.yml` at the run revision if the spec selection has changed.

If the comparison is complete and reports zero breaking changes, report that result and omit the snippet. If the
artifact has expired, the comparison is incomplete, or either exact spec is unavailable, explain which input is
missing. Ask for the reports or exact specs if they would let you finish. Label any partial findings outside the
snippet.

## Verify and group changes

- Start from the reported breaking findings and inspect the corresponding declarations in both specs. Use the
  previous operation for removals and the current operation for additions. Follow schema references where needed
  to verify the diff. Use nearby spec changes when they clarify a reported finding.
- Treat issue descriptions and declaration JSON paths as pointers into the specs. For an array add/remove pair,
  compare the complete affected array. An entry present at another index is still present. For `security`,
  compare whole requirement objects, preserving the grouping of keys and scopes within each object.
- Group operations only when the same description accurately covers the changes in each operation. If a reported
  add/remove pair is a typo fix or a reworded label, describe the edit once. Use a separate group when the spec
  declares a different change, such as a new documented permission or a removed response field.
- Limit the notes to what the two specs show. Use terms such as "the specification now declares" when the evidence
  is a changed security declaration. Leave runtime behavior, migration guidance, and upstream research out of scope.

## Return the Markdown snippet

Use the heading and numbered groups below. List each affected operation once per group as a nested bullet in the
form `METHOD /path`. Use the uppercase HTTP method, the documented server prefix (usually `/nifi-api`), and the
original path parameters (for example, `{id}`). List distinct methods on the same path in separate bullets.
Keep diagnostic details outside the snippet.

```markdown
## Breaking changes in Apache NiFi API specification

1. <Describe the first group>. Affected operations:
    - `PUT /nifi-api/<path>`
2. <Describe the second group>. Affected operations:
    - `POST /nifi-api/<path>`
```
