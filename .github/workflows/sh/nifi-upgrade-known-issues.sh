#!/bin/bash
# Classifies the Jira issues that searchJiraIssues.sh of nifi-known-issues-skill saved, and builds the known issues
# report and its summary with buildKnownIssues.sh. Without issues, only builds the report.
#
# The issue text is untrusted, so the agent has no tools. .github/opencode/opencode-known-issues.json denies them all, which
# removes them from the model request. It also makes the agent the default one, because opencode runs the default
# agent when it cannot use the agent in --agent. The agent gets all the issues in one request on stdin: --file reads
# the file with the Read tool, which cuts it at 50 KB. It runs in an empty directory, so that opencode does not load
# AGENTS.md, agents, or plugins of the repository. Each run has 10 minutes, because opencode can wait without an end,
# for example when the usage limit of the model is reached.
#
# Environment:
#   NIFI_VERSION      target Apache NiFi version, for example 2.13.0
#   SIGNATURE_FILE    path of the AI agent signature; upgrade-temp-data/agent-signature.md by default
#   OPENAI_API_KEY    OpenAI API key, read by opencode

set -euo pipefail

: "${NIFI_VERSION:?NIFI_VERSION is not set}"

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
BUILD_SCRIPT="$ROOT_DIR/.claude/skills/nifi-known-issues-skill/scripts/buildKnownIssues.sh"
DATA_DIR=upgrade-temp-data/known-issues
ISSUES_FILE="$DATA_DIR/jira-issues-$NIFI_VERSION.json"
CLASSIFICATION_FILE="$DATA_DIR/classification-$NIFI_VERSION.json"
SIGNATURE_FILE="${SIGNATURE_FILE:-upgrade-temp-data/agent-signature.md}"

# shellcheck source=nifi-upgrade-signature.sh
. "$(dirname "${BASH_SOURCE[0]}")/nifi-upgrade-signature.sh"

# Runs the agent on all the issues and saves its answer as the classification.
classify() {
    local work_dir="$WORK_DIR" status=0 session_id title="NiFi known issues (${WORK_DIR##*/})"
    local config="$ROOT_DIR/.github/opencode/opencode-known-issues.json" log_token="" started

    printf 'Starting OpenCode classification of %s Jira issues for NiFi %s.\n' "$1" "$NIFI_VERSION"

    # Jira-derived output can contain GitHub Actions workflow commands.
    if [ "${GITHUB_ACTIONS:-}" = true ]; then
        log_token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n') || return 1
        printf '::stop-commands::%s\n' "$log_token"
    fi
    # An explicit title avoids a model request to name the session. The temporary directory makes it unique.
    started=$SECONDS
    (cd "$work_dir/empty" \
        && OPENCODE_CONFIG="$config" timeout -k 30s 10m opencode run --agent nifi-known-issues --variant medium \
            --title "$title" "Classify the issues in the JSON object below.") <"$ISSUES_FILE" || status=$?
    if [ -n "$log_token" ]; then
        printf '\n::%s::\n' "$log_token"
    fi
    printf 'OpenCode run ended after %s seconds with exit status %s.\n' "$((SECONDS - started))" "$status"
    # timeout exits with 124 when opencode stops on TERM, and with 137 when it needs KILL 30 seconds later.
    if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
        echo "::error::opencode did not finish in 10 minutes."
        return 1
    fi
    if [ "$status" -ne 0 ]; then
        echo "::error::opencode exited with status $status."
        return 1
    fi
    echo "Looking up the OpenCode session ID."
    if ! session_id=$(
        cd "$work_dir/empty" &&
        OPENCODE_CONFIG="$config" opencode session list --format json |
            jq -er --arg title "$title" '[.[] | select(.title == $title) | .id]
                | select(length == 1) | .[0] | select(type == "string" and startswith("ses_"))' | tr -d '\r'
    ); then
        echo "::error::Cannot identify the OpenCode session for $title."
        return 1
    fi
    printf 'Exporting OpenCode session %s.\n' "$session_id"
    if ! (cd "$work_dir/empty" &&
        OPENCODE_CONFIG="$config" opencode export "$session_id"
    ) >"$work_dir/session.json"; then
        echo "::error::Cannot export OpenCode session $session_id."
        return 1
    fi
    printf 'Exported OpenCode session %s.\n' "$session_id"
    if ! jq -e --arg id "$session_id" '.info.id == $id and (.messages | type == "array")
        and all(.messages[]; (.info.role | type == "string") and (.parts | type == "array"))' \
        "$work_dir/session.json" >/dev/null; then
        echo "::error::Invalid export for OpenCode session $session_id."
        return 1
    fi
    if ! jq -e 'all(.messages[] | select(.info.role == "assistant") | .parts[]; .type != "tool")' \
        "$work_dir/session.json" >/dev/null; then
        echo "::error::The agent called a tool, but it must have none."
        return 1
    fi
    # Keeps the text of the first code block, or all the text when there is none. buildKnownIssues.sh checks it.
    jq -r '[.messages[] | select(.info.role == "assistant") | .parts[]
        | select(.type == "text") | .text] | join("\n")' "$work_dir/session.json" \
        | awk '/^```/ { if (++fences == 1) text = ""; next } fences < 2 { text = text $0 "\n" }
            END { printf "%s", text }' >"$CLASSIFICATION_FILE"
}

main() {
    local total start_ms status=0

    if ! total=$(jq -e '.issues | length' "$ISSUES_FILE" 2>/dev/null | tr -d '\r'); then
        echo "::error::Cannot read $ISSUES_FILE, the result of searchJiraIssues.sh."
        return 1
    fi
    if [ "$total" = 0 ]; then
        bash "$BUILD_SCRIPT" "$NIFI_VERSION"
        return
    fi
    WORK_DIR=$(mktemp -d)
    trap 'rm -rf "$WORK_DIR"' EXIT
    mkdir "$WORK_DIR/empty"
    start_ms=$(current_time_ms)
    if classify "$total"; then
        echo "Validating the classification and building the known issues report."
        bash "$BUILD_SCRIPT" "$NIFI_VERSION" || status=$?
        printf 'Validation and report generation ended with exit status %s.\n' "$status"
    else
        status=$?
    fi
    # The signature is written even when the analysis fails, so that the cost of every run is known.
    save_signature "$SIGNATURE_FILE" "$start_ms"
    return "$status"
}

main "$@"
