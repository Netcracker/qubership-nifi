#!/bin/bash
# Tests for nifi-upgrade-known-issues.sh, with the real scripts of nifi-known-issues-skill and the real
# opencode-known-issues.json. opencode is replaced by a stub, and so is curl in the tests that send a Jira request.

# shellcheck source=test-lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/test-lib.sh"

REPO_ROOT="$(cd "$SH_DIR/../../.." && pwd)"
DATA_DIR=upgrade-temp-data/known-issues

# The opencode stub counts the runs in the file runs. Run N saves its arguments to args-N, its stdin to input-N, and
# its working directory to pwd-N and lists that directory in files-N. Session commands return the saved transcript.
stub_opencode() {
    stub opencode <<EOF
#!/bin/bash
cd_dir="\$PWD"
cd "$TEST_DIR"
case "\$1" in
    run)
        echo run >>runs
        n=\$(wc -l <runs | tr -d ' ')
        printf '%s\n' "\$@" >"args-\$n"
        cat >"input-\$n"
        echo "\$cd_dir" >"pwd-\$n"
        ls -A "\$cd_dir" >"files-\$n"
        echo "\$OPENCODE_CONFIG" >config-path
        echo "OpenCode agent output"
        if [ -f run-stderr ]; then cat run-stderr >&2; fi
        exit "\$(cat run-status 2>/dev/null || echo 0)"
        ;;
    session)
        [[ "\$*" == "session list --format json" ]] || exit 1
        if [ -f session-list.json ]; then
            cat session-list.json
            exit
        fi
        jq -n --arg title "\$(sed -n '/^--title$/{n;p;}' args-1)" \
            '[{id: "ses_other", title: "NiFi known issues"}, {id: "ses_test", title: \$title}]'
        ;;
    export)
        [[ "\$2" == ses_test ]] || exit 1
        cat session.json
        ;;
    db)
        if [[ "\${@: -1}" == *"parent_id is null"* ]]; then
            echo '[{"model": "model-a", "effort": null}]'
        else
            echo '[{"input": 2000, "cached": 0, "output": 1000, "cost": 0}]'
        fi
        ;;
esac
EOF
}

# Writes the search result with the issues of the given keys.
search_result() {
    mkdir -p "$DATA_DIR"
    printf '%s\n' "$@" | jq -R . | jq -cs '{current: "2.7.2", target: "2.13.0",
        keywords: ["kafka", "redis"], duplicates: [],
        issues: map({key: ., fields: {summary: "Summary of \(.)", description: "Text of \(.)"}})}' \
        >"$DATA_DIR/jira-issues-2.13.0.json"
}

# Prints one object of a classification.
entry() {
    local key="$1" verdict="$2" keywords="$3" suspicious="${4:-no}" introduced_by="${5:-}"
    jq -n -c --arg key "$key" --arg verdict "$verdict" --argjson keywords "$keywords" \
        --arg suspicious "$suspicious" --arg introduced_by "$introduced_by" \
        '{key: $key, verdict: $verdict, keywords: $keywords, introduced_by: $introduced_by,
            suspicious: $suspicious, impact: "Impact line of \($key) for @someone"}'
}

answer() {
    jq -n --arg text "$1" --argjson trailing_lines "${2:-0}" '{info: {id: "ses_test"}, messages: [
        {info: {role: "user"}, parts: [{type: "text", text: "Jira input"}]},
        {info: {role: "assistant"}, parts: [{type: "step-start"},
            {type: "text", text: ($text + "\n" + ("More text.\n" * $trailing_lines))}]}
    ]}' >session.json
}

# Prints the entries given as arguments as a JSON array in a code block, as the agent returns them.
code_block() {
    # shellcheck disable=SC2016 # The backquotes are the code block.
    printf '```json\n%s\n```\n' "$(printf '%s\n' "$@" | jq -s .)"
}

run_analysis() {
    stub_opencode
    run env NIFI_VERSION=2.13.0 bash "$SH_DIR/nifi-upgrade-known-issues.sh"
}

run_count() {
    wc -l <runs | tr -d ' '
}

test_the_search_saves_the_versions_for_the_agent() {
    mkdir -p upgrade-temp-data/nifi-property-exports/2.13.0/processors
    echo '{}' >upgrade-temp-data/nifi-property-exports/2.13.0/processors/PublishKafka.json
    # The stub answers with one issue: it writes the page to the file in -o.
    stub curl <<'EOF'
#!/bin/bash
cat >/dev/null
while [ "$#" -gt 0 ]; do
    if [ "$1" = -o ]; then
        echo '{"total": 1, "issues": [{"key": "NIFI-1", "fields": {"summary": "Kafka"}}]}' >"$2"
    fi
    shift
done
EOF
    run bash "$REPO_ROOT/.claude/skills/nifi-known-issues-skill/scripts/searchJiraIssues.sh" 2.7.2 2.13.0
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq '["2.7.2","2.13.0",1]' \
        "$(jq -c '[.current, .target, (.issues | length)]' "$DATA_DIR/jira-issues-2.13.0.json" | tr -d '\r')" "search result"
}

test_all_issues_go_to_the_agent_in_one_request_on_stdin() {
    search_result NIFI-1 NIFI-2
    answer "$(code_block "$(entry NIFI-1 workaround '["kafka"]')" "$(entry NIFI-2 'not relevant' '[]')")"
    run_analysis
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
    assert_eq '["2.7.2","2.13.0",["kafka","redis"],["NIFI-1","NIFI-2"],"Text of NIFI-2"]' \
        "$(jq -c '[.current, .target, .keywords, (.issues | map(.key)), .issues[1].fields.description]' input-1 |
            tr -d '\r')" "input of the agent"
    assert_eq '["current","duplicates","issues","keywords","target"]' \
        "$(jq -c keys input-1 | tr -d '\r')" "input fields of the agent"
    assert_eq 1 "$(wc -l <input-1 | tr -d ' ')" "number of lines of the input"
    assert_eq "Classify the issues in the JSON object below." "$(tail -n 1 args-1)" "last opencode argument"
    assert_not_contains "$(cat args-1)" "Text of" "opencode arguments"
    # Without a title, opencode sends the issues to a model once more to name the session.
    assert_contains "$(cat args-1)" $'\n--title\nNiFi known issues (' "opencode arguments"
    assert_not_contains "$(cat args-1)" "--format" "opencode arguments"
    assert_contains "$OUTPUT" "OpenCode agent output" "output"
}

test_the_agent_runs_in_an_empty_directory_without_auto_approval() {
    search_result NIFI-1
    answer "$(code_block "$(entry NIFI-1 workaround '[]')")"
    run_analysis
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "" "$(cat files-1)" "files in the working directory of the agent"
    if [ "$(cat pwd-1)" = "$TEST_DIR" ]; then
        fail "the agent ran in the directory of the repository"
    fi
    assert_file_missing "$(dirname "$(cat pwd-1)")"
    assert_not_contains "$(cat args-1)" "--auto" "opencode arguments"
    assert_not_contains "$(cat args-1)" "--file" "opencode arguments"
}

# opencode runs its default agent, which has tools, when --agent names an unknown agent or a subagent.
test_the_agent_and_the_default_agent_have_no_tools() {
    local config agent
    search_result NIFI-1
    answer "$(code_block "$(entry NIFI-1 workaround '[]')")"
    run_analysis
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    config=$(cat config-path)
    agent=$(grep -A 1 -x -e --agent args-1 | tail -n 1)
    assert_eq "$agent" "$(jq -r .default_agent "$config" | tr -d '\r')" "default agent"
    assert_eq '["primary",{"*":"deny"}]' \
        "$(jq -c --arg agent "$agent" '.agent[$agent] | [.mode, .permission]' "$config" | tr -d '\r')" \
        "mode and permissions of the agent"
    assert_eq "{file:../../.claude/skills/nifi-known-issues-skill/SKILL.md}" \
        "$(jq -r --arg agent "$agent" '.agent[$agent].prompt' "$config" | tr -d '\r')" "prompt of the agent"
    [ -f "$REPO_ROOT/.claude/skills/nifi-known-issues-skill/SKILL.md" ] || fail "the prompt file is missing"
}

test_the_agent_uses_its_own_model_configuration() {
    search_result NIFI-1
    answer "$(code_block "$(entry NIFI-1 workaround '[]')")"
    run_analysis
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "$REPO_ROOT/.github/opencode/opencode-known-issues.json" "$(cat config-path)" "configuration path"
    assert_not_contains "$(cat args-1)" "--model" "opencode arguments"
}

test_the_agent_uses_medium_reasoning_effort() {
    search_result NIFI-1
    answer "$(code_block "$(entry NIFI-1 workaround '[]')")"
    run_analysis
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq medium "$(grep -A 1 -x -e --variant args-1 | tail -n 1)" "reasoning effort"
}

test_the_summary_counts_the_verdicts_and_lists_the_issues_without_model_or_issue_text() {
    search_result NIFI-1 NIFI-2 NIFI-3 NIFI-4
    answer "$(code_block "$(entry NIFI-1 breaks-feature '["kafka","redis"]')" \
        "$(entry NIFI-2 workaround '[]')" "$(entry NIFI-3 'not relevant' '[]' yes)" \
        "$(entry NIFI-4 'not relevant' '[]')")"
    run_analysis
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq '## Known issues for Apache NiFi 2.13.0

Issues found: 4 (breaks-feature: 1, workaround: 1, not relevant: 2)

An AI model gave these verdicts from the text of the Jira issues. Review the detailed report before you merge.

Breaks a feature:

- NIFI-1 (kafka, redis)

Suspicious content, read these issues in Jira:

- NIFI-3' \
        "$(tr -d '\r' <"$DATA_DIR/known-issues-summary-2.13.0.md")" "summary"
    assert_contains "$(cat "$DATA_DIR/known-issues-2.13.0.md")" "Impact line of NIFI-1" "detailed report"
}

# The regression was introduced after the target version, so the bug is not in the target version.
test_the_summary_uses_the_verdict_after_the_regression_check() {
    search_result NIFI-1
    answer "$(code_block "$(entry NIFI-1 breaks-feature '["kafka"]' no NIFI-9)")"
    echo '{"issues": [{"key": "NIFI-9", "fields": {"fixVersions": [{"name": "2.14.0"}]}}]}' >jira-response
    stub curl <<EOF
#!/bin/bash
cat "$TEST_DIR/jira-response"
EOF
    run_analysis
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$(cat "$DATA_DIR/known-issues-summary-2.13.0.md")" \
        "Issues found: 1 (breaks-feature: 0, workaround: 0, not relevant: 1)" "summary"
}

test_without_issues_the_agent_does_not_run() {
    mkdir -p "$DATA_DIR"
    echo '{"current": "2.7.2", "target": "2.13.0", "total": 0, "keywords": ["kafka"], "duplicates": [], "issues": []}' \
        >"$DATA_DIR/jira-issues-2.13.0.json"
    run_analysis
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_file_missing runs
    assert_file_missing upgrade-temp-data/agent-signature.md
    assert_contains "$(cat "$DATA_DIR/known-issues-summary-2.13.0.md")" "Issues found: 0" "summary"
}

test_a_missing_search_result_fails_before_the_agent_runs() {
    run_analysis
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "::error::Cannot read $DATA_DIR/jira-issues-2.13.0.json" "output"
    assert_file_missing runs
}

test_an_answer_without_a_code_block_is_accepted() {
    search_result NIFI-1
    answer "[$(entry NIFI-1 workaround '[]')]"
    run_analysis
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
    assert_file_missing "$DATA_DIR/classification-2.13.0.json.parse-error.txt"
}

# The text is longer than a pipe buffer, so a reader that stops early would fail the command that writes it.
test_text_after_the_code_block_is_ignored() {
    local text
    search_result NIFI-1
    text=$(code_block "$(entry NIFI-1 workaround '[]')")
    answer "$text" 30000
    run_analysis
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
}

test_an_invalid_verdict_fails_after_one_run_without_a_summary() {
    search_result NIFI-1 NIFI-2
    answer "$(code_block "$(entry NIFI-1 unknown '[]')" "$(entry NIFI-2 workaround '[]')")"
    run_analysis
    assert_eq 2 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
    assert_contains "$OUTPUT" "NIFI-1: invalid verdict" "output"
    assert_file_missing "$DATA_DIR/known-issues-summary-2.13.0.md"
    assert_contains "$(cat upgrade-temp-data/agent-signature.md)" "model-a in=2k" "signature"
}

test_malformed_json_fails_with_a_parser_diagnostic() {
    local classification="$DATA_DIR/classification-2.13.0.json"
    search_result NIFI-1
    answer "I cannot do this."
    run_analysis
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
    assert_contains "$OUTPUT" "isn't valid JSON" "output"
    assert_contains "$OUTPUT" "$classification.parse-error.txt" "output"
    assert_contains "$(cat "$classification.parse-error.txt")" "line 1, column" "parser diagnostic"
    assert_eq "I cannot do this." "$(cat "$classification")" "saved classification"
    assert_contains "$(cat "$DATA_DIR/known-issues-2.13.0.md")" "$classification.parse-error.txt" "report"
    assert_file_missing "$DATA_DIR/known-issues-summary-2.13.0.md"
}

test_a_json_object_fails_with_its_top_level_type() {
    search_result NIFI-1
    answer '{"issues":[]}'
    run_analysis
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
    assert_contains "$OUTPUT" "must contain exactly one top-level JSON array. Found top-level types [object]." "output"
    assert_file_missing "$DATA_DIR/known-issues-summary-2.13.0.md"
}

test_multiple_arrays_fail_with_both_top_level_types() {
    search_result NIFI-1
    answer $'[]\n[]'
    run_analysis
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
    assert_contains "$OUTPUT" "must contain exactly one top-level JSON array. Found top-level types [array, array]." "output"
    assert_file_missing "$DATA_DIR/known-issues-summary-2.13.0.md"
}

test_an_empty_answer_fails_with_no_top_level_values() {
    search_result NIFI-1
    answer ""
    run_analysis
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
    assert_contains "$OUTPUT" "must contain exactly one top-level JSON array. Found no JSON values." "output"
    assert_file_missing "$DATA_DIR/known-issues-summary-2.13.0.md"
}

test_an_empty_array_fails_with_the_unclassified_issue_key() {
    search_result NIFI-1
    answer '[]'
    run_analysis
    assert_eq 2 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
    assert_contains "$OUTPUT" "NIFI-1: not classified" "output"
    assert_file_missing "$DATA_DIR/known-issues-summary-2.13.0.md"
}

test_a_tool_call_fails_the_analysis() {
    search_result NIFI-1
    answer "$(code_block "$(entry NIFI-1 workaround '[]')")"
    jq '.messages[1].parts += [{type: "tool", tool: "bash"}]' session.json >tool-session.json
    mv tool-session.json session.json
    run_analysis
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
    assert_contains "$OUTPUT" "::error::The agent called a tool" "output"
    assert_file_missing "$DATA_DIR/classification-2.13.0.json"
    assert_file_missing "$DATA_DIR/known-issues-summary-2.13.0.md"
}

test_an_invalid_session_export_fails_the_analysis() {
    search_result NIFI-1
    echo "not a session export" >session.json
    run_analysis
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "::error::Invalid export for OpenCode session ses_test." "output"
}

test_a_missing_session_fails_the_analysis() {
    search_result NIFI-1
    echo '[{"id":"ses_other","title":"NiFi known issues"}]' >session-list.json
    run_analysis
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "::error::Cannot identify the OpenCode session" "output"
    assert_file_missing "$DATA_DIR/classification-2.13.0.json"
}

test_a_failed_session_export_fails_the_analysis() {
    search_result NIFI-1
    run_analysis
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "::error::Cannot export OpenCode session ses_test." "output"
    assert_file_missing "$DATA_DIR/classification-2.13.0.json"
}

test_a_failed_agent_run_is_not_repeated_and_still_writes_the_signature() {
    search_result NIFI-1
    echo "APIError: Request too large" >run-stderr
    echo 1 >run-status
    run_analysis
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq 1 "$(run_count)" "number of agent runs"
    assert_contains "$OUTPUT" "APIError: Request too large" "output"
    assert_contains "$OUTPUT" "::error::opencode exited with status 1." "output"
    assert_contains "$(cat upgrade-temp-data/agent-signature.md)" "model-a in=2k" "signature"
}

# opencode waits without an end when the provider reports that the free usage limit is reached.
test_an_agent_run_that_does_not_end_is_stopped_after_10_minutes() {
    local status
    search_result NIFI-1
    for status in 124 137; do
        stub timeout <<EOF
#!/bin/bash
echo "\$1 \$2 \$3 \$4 \$5" >"$TEST_DIR/timeout-args"
exit $status
EOF
        run_analysis
        assert_eq 1 "$STATUS" "exit status after timeout exits with $status, output: $OUTPUT"
        assert_eq "-k 30s 10m opencode run" "$(cat timeout-args)" "start of the timeout arguments"
        assert_contains "$OUTPUT" "::error::opencode did not finish in 10 minutes." "output"
    done
    assert_contains "$(cat upgrade-temp-data/agent-signature.md)" "model-a" "signature"
}

run_tests
