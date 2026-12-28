#!/bin/bash
# Runs nifi-upgrade-skill through opencode to upgrade Apache NiFi in the working tree.
# The agent only changes files: committing, pushing, and opening the pull request are left
# to the caller. The agent writes its final report, which becomes the pull request
# description, to REPORT_FILE.
#
# Environment:
#   NIFI_VERSION       target Apache NiFi version, for example 2.13.0
#   NIFI_DIGEST        digest of the apache/nifi:<NIFI_VERSION> image, sha256:<hex>
#   REPORT_FILE        report path, upgrade-temp-data/pr-body.md by default
#   SIGNATURE_FILE     path of the AI agent signature with the token usage and cost of the run, in the
#                      qubership-ai-packages format; upgrade-temp-data/agent-signature.md by default
#   QUBERSHIP_NIFI_VERSION  planned qubership-nifi release for the release notes; when unset, the version
#                      in pom.xml without -SNAPSHOT for a patch upgrade of Apache NiFi, and the next minor
#                      release for a minor one: 2.3.2-SNAPSHOT gives 2.3.2 and 2.4.0
#   OPENCODE_CONFIG    opencode configuration file, .github/opencode/opencode.json by default
#   OPENAI_API_KEY     OpenAI API key, read by the openai provider of opencode

set -euo pipefail

# shellcheck source=nifi-upgrade-signature.sh
. "$(dirname "${BASH_SOURCE[0]}")/nifi-upgrade-signature.sh"

# Prints the value of a property of the root pom.xml.
evaluate_pom() {
    mvn --batch-mode --no-transfer-progress --non-recursive --quiet help:evaluate \
        -Dexpression="$1" -DforceStdout
}

# Prints the qubership-nifi release that ships the upgrade. pom.xml holds the next patch release as a
# -SNAPSHOT version, so a patch upgrade of Apache NiFi releases that version, and a minor upgrade releases
# the next minor version: with 2.3.2-SNAPSHOT and Apache NiFi 2.7.0, NiFi 2.7.1 gives 2.3.2 and 2.8.0 gives 2.4.0.
next_release() {
    local version current_nifi major minor
    version=$(evaluate_pom project.version)
    version="${version%-SNAPSHOT}"
    if [[ ! "$version" =~ ^([0-9]+)\.([0-9]+)\.[0-9]+$ ]]; then
        echo "::error::Cannot read the qubership-nifi version from pom.xml, found '$version'." >&2
        return 1
    fi
    major="${BASH_REMATCH[1]}"
    minor="${BASH_REMATCH[2]}"
    current_nifi=$(evaluate_pom nifi.version)
    if [[ ! "$current_nifi" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
        echo "::error::Cannot read nifi.version from pom.xml, found '$current_nifi'." >&2
        return 1
    fi
    if [ "${current_nifi%.*}" = "${NIFI_VERSION%.*}" ]; then
        echo "$version"
    else
        echo "$major.$((minor + 1)).0"
    fi
}

main() {
    local RUN_START_MS PROMPT RUN_STATUS

    : "${NIFI_VERSION:?NIFI_VERSION is not set}"
    : "${NIFI_DIGEST:?NIFI_DIGEST is not set}"
    REPORT_FILE="${REPORT_FILE:-upgrade-temp-data/pr-body.md}"
    # opencode looks for its configuration in the project root and .opencode/ only, so the path is set explicitly.
    export OPENCODE_CONFIG="${OPENCODE_CONFIG:-$PWD/.github/opencode/opencode.json}"

    SIGNATURE_FILE="${SIGNATURE_FILE:-upgrade-temp-data/agent-signature.md}"
    RUN_START_MS=$(current_time_ms)

    mkdir -p "$(dirname "$REPORT_FILE")" "$(dirname "$SIGNATURE_FILE")"

    QUBERSHIP_NIFI_VERSION="${QUBERSHIP_NIFI_VERSION:-$(next_release)}"
    export QUBERSHIP_NIFI_VERSION
    echo "Planned qubership-nifi release: $QUBERSHIP_NIFI_VERSION"

    PROMPT=$(
        cat <<EOF
Upgrade Apache NiFi to version ${NIFI_VERSION} by following the nifi-upgrade-skill skill.
Load it with the skill tool (@nifi-upgrade-skill) and run its steps in order.

Inputs for the "Get versions" step:
- Target NiFi version: ${NIFI_VERSION}
- SHA256 hash: ${NIFI_DIGEST}

This run is non-interactive in GitHub Actions. Follow these rules:
- Follow the skill's CI instructions. If the skill requires a user decision and gives no CI procedure for it,
    defer the affected change and record the decision needed under "Tasks for the reviewer".
- In the "Generate releases notes" step, use ${QUBERSHIP_NIFI_VERSION} as the planned qubership-nifi release version.
- Do not run git commit or git push, and do not create branches or pull requests. Leave the changes in the working tree.
- Docker is not available in this run. Do not run docker: the workflow has already prepared the data that needs it.
- Do not change your own instructions and tools, the CI that runs you, the build tooling, the configuration of
    the security scanners and linters, or the repository configuration: any file or directory in the repository root
    whose name starts with ".", such as .github/ or .gitignore, agent-packages/, a .agents/, .claude/, or .cursor/
    directory anywhere, a .gitattributes file anywhere, and any AGENTS.md or CLAUDE.md, including variants such as
    AGENTS.override.md and CLAUDE.local.md. Of the files in the repository root, change only Dockerfile and pom.xml.
    Do not create other files there, or any of the files and directories above. The workflow rejects such a change.
    Where the upgrade seems to need one, record it under "Tasks for the reviewer" instead.

When you finish, write the final report in GitHub-flavored Markdown to ${REPORT_FILE}.
The report becomes the pull request description. Start it with a one-paragraph summary, then include:
- every Migration Guidance item classified as applied, not applicable, or user action required, as the "Migration
    guidance" step requires;
- a "Tasks for the reviewer" section with the review requested by the "Update dev scripts" step and every other
    item that needs user action.
Do not list the changed files or their line counts: the pull request already shows them.
Keep the report short: the summary is at most three sentences, and each item is one line. Give the result, not the
process: do not describe the steps you ran, quote command output, or restate the skill. Leave out a section that has
nothing to report, except "Tasks for the reviewer", which says "None" when it is empty.
EOF
    )

    printf 'Refreshing the OpenCode model catalog.\n'
    timeout -k 5s 30s opencode models openai --refresh </dev/null >/dev/null \
        || printf 'OpenCode model catalog refresh failed with exit status %s.\n' "$?"

    RUN_STATUS=0
    opencode run --auto --variant medium "$PROMPT" || RUN_STATUS=$?

    if [ ! -s "$REPORT_FILE" ]; then
        echo "::warning::The agent did not write the report to $REPORT_FILE."
    fi

    # The signature is written even when the agent fails, so that the cost of every run is known.
    save_signature "$SIGNATURE_FILE" "$RUN_START_MS"

    return "$RUN_STATUS"
}

main "$@"
