#!/bin/bash
# Adds a comment with the summary of the known issues analysis to the upgrade pull request, with links to the
# artifact with the details and to the workflow run. Without the summary, the comment says that the analysis did not
# finish. The summary holds no text from the model or from the Jira issues.
#
# Environment:
#   NIFI_VERSION    target Apache NiFi version, for example 2.13.0
#   PR_NUMBER       number of the upgrade pull request
#   ARTIFACT_URL    link to the artifact with the details; empty when there is no artifact
#   SIGNATURE_FILE  AI agent signature, upgrade-temp-data/agent-signature.md by default; added when it is not empty
#   GH_TOKEN        token for the GitHub CLI that can write to pull requests
#   GITHUB_SERVER_URL, GITHUB_REPOSITORY, GITHUB_RUN_ID
#                   the repository and the workflow run; set by GitHub Actions

set -euo pipefail

: "${NIFI_VERSION:?NIFI_VERSION is not set}"
: "${PR_NUMBER:?PR_NUMBER is not set}"

main() {
    local summary_file="upgrade-temp-data/known-issues/known-issues-summary-$NIFI_VERSION.md"
    local signature_file="${SIGNATURE_FILE:-upgrade-temp-data/agent-signature.md}"
    local run_link="[workflow run $GITHUB_RUN_ID]($GITHUB_SERVER_URL/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID)"
    local body_file
    body_file=$(mktemp)

    if [ -s "$summary_file" ]; then
        cat "$summary_file" >"$body_file"
    else
        printf '## Known issues for Apache NiFi %s\n\nThe known issues analysis did not finish.\n' \
            "$NIFI_VERSION" >"$body_file"
    fi
    if [ -n "${ARTIFACT_URL:-}" ]; then
        printf '\nDetails: [known-issues artifact](%s) of %s\n' "$ARTIFACT_URL" "$run_link" >>"$body_file"
    else
        printf '\nDetails: %s\n' "$run_link" >>"$body_file"
    fi
    if [ -s "$signature_file" ]; then
        printf '\n' >>"$body_file"
        cat "$signature_file" >>"$body_file"
    fi
    gh api --silent --method POST "repos/$GITHUB_REPOSITORY/issues/$PR_NUMBER/comments" -F "body=@$body_file"
}

main "$@"
