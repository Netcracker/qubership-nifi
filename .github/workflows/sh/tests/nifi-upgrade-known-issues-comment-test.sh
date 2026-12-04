#!/bin/bash
# Tests for nifi-upgrade-known-issues-comment.sh. gh is replaced by a stub that saves its arguments to gh-args and
# the body of the comment to comment, and exits with the status in gh-status, 0 by default.

# shellcheck source=test-lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/test-lib.sh"

ARTIFACT_URL=https://github.com/owner/repo/actions/runs/7/artifacts/8

run_comment() {
    stub gh <<'EOF'
#!/bin/bash
printf '%s\n' "$@" >gh-args
for arg in "$@"; do
    case "$arg" in
        body=@*) cat "${arg#body=@}" >comment ;;
    esac
done
exit "$(cat gh-status 2>/dev/null || echo 0)"
EOF
    run env NIFI_VERSION=2.13.0 PR_NUMBER=12 ARTIFACT_URL="$ARTIFACT_URL" GITHUB_SERVER_URL=https://github.com \
        GITHUB_REPOSITORY=owner/repo GITHUB_RUN_ID=7 bash "$SH_DIR/nifi-upgrade-known-issues-comment.sh"
}

write_summary() {
    mkdir -p upgrade-temp-data/known-issues
    echo "The summary" >upgrade-temp-data/known-issues/known-issues-summary-2.13.0.md
}

test_the_comment_has_the_summary_the_artifact_and_the_signature() {
    write_summary
    echo "<sub>model-a</sub>" >upgrade-temp-data/agent-signature.md
    run_comment
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$(cat gh-args)" "repos/owner/repo/issues/12/comments" "gh arguments"
    assert_eq "The summary

Details: [known-issues artifact]($ARTIFACT_URL) of [workflow run 7](https://github.com/owner/repo/actions/runs/7)

<sub>model-a</sub>" "$(cat comment)" "comment"
}

test_the_comment_of_a_run_without_the_agent_has_no_signature() {
    write_summary
    run_comment
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_not_contains "$(cat comment)" "<sub>" "comment"
}

test_a_failed_analysis_is_reported_with_the_artifact_and_the_run() {
    run_comment
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "## Known issues for Apache NiFi 2.13.0

The known issues analysis did not finish.

Details: [known-issues artifact]($ARTIFACT_URL) of [workflow run 7](https://github.com/owner/repo/actions/runs/7)" \
        "$(cat comment)" "comment"
}

test_without_an_artifact_the_comment_links_to_the_run_only() {
    ARTIFACT_URL=""
    write_summary
    run_comment
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "The summary

Details: [workflow run 7](https://github.com/owner/repo/actions/runs/7)" "$(cat comment)" "comment"
}

test_a_failed_comment_fails_the_script() {
    write_summary
    echo 1 >gh-status
    run_comment
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
}

run_tests
