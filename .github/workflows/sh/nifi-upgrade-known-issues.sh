#!/bin/bash
# Classifies the Jira issues that searchJiraIssues.sh of nifi-known-issues-skill saved, and builds the known issues
# report and its summary with buildKnownIssues.sh. When the answer of the agent has problems, runs the agent once
# more with the list of problems. Without issues, only builds the report.
#
# The issue text is untrusted, so the agent has no tools. .github/opencode-known-issues.json denies them all, which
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

# Runs the agent on all the issues and saves its answer as the classification. $1 lists the problems with the
# previous answer, and is empty for the first run.
classify() {
    local problems="$1" message="Classify the issues in the JSON object below." model work_dir="$WORK_DIR" status=0
    if [ -n "$problems" ]; then
        message+=$'\n\n'"Problems with your previous answer:"$'\n'"$problems"$'\n'
    fi
    model=$(jq -r '.model' "$ROOT_DIR/.github/opencode.json" | tr -d '\r') || return 1
    jq -c '{current, target, keywords, duplicates, issues}' "$ISSUES_FILE" >"$work_dir/input.json" || return 1

    # With a title, opencode does not send the issues to a model in one more request to name the session.
    (cd "$work_dir/empty" \
        && OPENCODE_CONFIG="$ROOT_DIR/.github/opencode-known-issues.json" \
            timeout -k 30s 10m opencode run --agent nifi-known-issues --model "$model" --variant medium \
                --title "NiFi known issues" --format json "$message" \
                <"$work_dir/input.json") >"$work_dir/events.json" || status=$?
    # timeout exits with 124 when opencode stops on TERM, and with 137 when it needs KILL 30 seconds later.
    if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
        echo "::error::opencode did not finish in 10 minutes."
        return 1
    fi
    if [ "$status" -ne 0 ]; then
        jq -r 'select(.type == "error") | .error
            | "opencode error: \(.name): \(.data.message // "" | tostring | gsub("[\r\n]+"; " ") | .[0:500])"' \
            "$work_dir/events.json" || true
        echo "::error::opencode exited with status $status."
        return 1
    fi
    if ! jq -es 'all(.[]; .type | type == "string")' "$work_dir/events.json" >/dev/null 2>&1; then
        echo "::error::Cannot read the output of opencode as JSON events."
        return 1
    fi
    if ! jq -es 'all(.[]; .type != "tool_use")' "$work_dir/events.json" >/dev/null; then
        echo "::error::The agent called a tool, but it must have none."
        return 1
    fi
    # Keeps the text of the first code block, or all the text when there is none. buildKnownIssues.sh checks it.
    jq -rs 'map(select(.type == "text") | .part.text) | join("\n")' "$work_dir/events.json" \
        | awk '/^```/ { if (++fences == 1) text = ""; next } fences < 2 { text = text $0 "\n" }
            END { printf "%s", text }' >"$CLASSIFICATION_FILE"
}

# buildKnownIssues.sh exits with 2 when the answer of the agent has problems. It prints the problems without any text
# from the answer, so they are safe to pass to the second run.
analyze() {
    local output="" status run
    for run in 1 2; do
        classify "$output" || return 1
        status=0
        output=$(bash "$BUILD_SCRIPT" "$NIFI_VERSION" 2>&1) || status=$?
        echo "Agent run $run: $output"
        if [ "$status" -ne 2 ]; then
            return "$status"
        fi
    done
    echo "::error::The second answer of the agent has problems too."
    return 1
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
    analyze || status=$?
    # The signature is written even when the analysis fails, so that the cost of every run is known.
    save_signature "$SIGNATURE_FILE" "$start_ms"
    return "$status"
}

main "$@"
