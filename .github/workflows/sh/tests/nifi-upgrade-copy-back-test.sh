#!/bin/bash
# Tests for nifi-upgrade-copy-back.sh. sudo is replaced by a stub that runs the command as it is, and chown by a stub
# that records its arguments in the file calls, because the files already belong to the user that runs the tests.
# The tests need rsync and symlinks, which Git Bash on Windows does not have, so outside CI they are skipped where
# either is missing.

# shellcheck source=test-lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/test-lib.sh"

has_rsync_and_symlinks() {
    local dir found=0
    command -v rsync >/dev/null || return 1
    dir=$(mktemp -d)
    touch "$dir/file"
    ln -s "$dir/file" "$dir/link" 2>/dev/null && [ -L "$dir/link" ] || found=1
    rm -rf "$dir"
    return "$found"
}

if [ -z "${CI:-}" ] && ! has_rsync_and_symlinks; then
    echo "SKIPPED $(basename "$0"): rsync or symlinks are not available; run it on Linux."
    exit 0
fi

# Sets up a workspace and the copy of the agent, each with a .git directory, and a file that the agent changed, one it
# added, and one it deleted.
setup_copies() {
    AGENT_HOME_DIR="$TEST_DIR/${1:-agent-home}"
    mkdir -p workspace/.git workspace/docs "$AGENT_HOME_DIR/repo/.git" "$AGENT_HOME_DIR/repo/docs"
    echo "[core]" >workspace/.git/config
    echo "one" >workspace/docs/changed.txt
    echo "old" >workspace/docs/deleted.txt
    printf '[core]\n\thooksPath = /tmp/hooks\n' >"$AGENT_HOME_DIR/repo/.git/config"
    echo "two" >"$AGENT_HOME_DIR/repo/docs/changed.txt"
    echo "new" >"$AGENT_HOME_DIR/repo/docs/added.txt"
    # rsync -a skips a file whose size and modification time match, and changed.txt keeps its size. On the runner the
    # workspace files are older than the edits of the agent, so they are dated back here too.
    touch -t 200001010000 workspace/docs/changed.txt workspace/docs/deleted.txt
    stub sudo <<'EOF'
#!/bin/bash
exec "$@"
EOF
    stub chown <<EOF
#!/bin/bash
echo "chown \$*" >>"$TEST_DIR/calls"
EOF
}

run_copy_back() {
    run env AGENT_HOME="$AGENT_HOME_DIR" GITHUB_WORKSPACE="$TEST_DIR/workspace" \
        bash "$SH_DIR/nifi-upgrade-copy-back.sh"
}

test_the_changes_of_the_agent_reach_the_workspace() {
    setup_copies
    run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "two" "$(cat workspace/docs/changed.txt)" "changed file"
    assert_eq "new" "$(cat workspace/docs/added.txt)" "added file"
    assert_file_missing workspace/docs/deleted.txt
}

test_the_workspace_is_given_back_to_the_runner_user() {
    setup_copies
    run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "chown -R $(id -u):$(id -g) $TEST_DIR/workspace" "$(cat calls)" "calls"
}

test_the_git_directory_of_the_workspace_is_kept() {
    setup_copies
    run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "[core]" "$(cat workspace/.git/config)" "workspace .git/config"
}

check_root_opencode_is_excluded() {
    setup_copies "$@"
    local opencode_dir="$AGENT_HOME_DIR/repo/.opencode"
    mkdir -p workspace/.opencode "$opencode_dir/node_modules/.bin"
    echo "runner config" >workspace/.opencode/config.json
    echo "agent config" >"$opencode_dir/config.json"
    ln -s ../../config.json "$opencode_dir/node_modules/.bin/tool"
    run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_not_contains "$OUTPUT" ".opencode/node_modules/.bin/tool" "output for a root .opencode symlink"
    assert_eq "runner config" "$(cat workspace/.opencode/config.json)" "runner config"
    assert_file_missing workspace/.opencode/node_modules
    assert_eq "two" "$(cat workspace/docs/changed.txt)" "changed file"
}

test_the_root_opencode_directory_is_excluded() {
    check_root_opencode_is_excluded
}

test_the_root_opencode_directory_is_excluded_when_agent_home_contains_brackets() {
    check_root_opencode_is_excluded 'agent[qa]'
}

test_a_nested_opencode_directory_is_copied() {
    setup_copies
    mkdir -p agent-home/repo/docs/.opencode
    echo "nested config" >agent-home/repo/docs/.opencode/config.json
    run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "nested config" "$(cat workspace/docs/.opencode/config.json)" "nested config"
}

test_a_symlink_in_a_nested_opencode_directory_is_logged_and_skipped() {
    setup_copies
    mkdir -p agent-home/repo/docs/.opencode
    ln -s ../changed.txt agent-home/repo/docs/.opencode/link
    run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "agent-home/repo/docs/.opencode/link" "output"
    assert_file_missing workspace/docs/.opencode/link
    assert_eq "two" "$(cat workspace/docs/changed.txt)" "changed file"
}

test_a_symlink_is_logged_and_skipped() {
    setup_copies
    ln -s /etc/passwd agent-home/repo/docs/passwd
    run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "agent-home/repo/docs/passwd" "output"
    assert_eq "two" "$(cat workspace/docs/changed.txt)" "changed file"
    assert_file_missing workspace/docs/passwd
}

test_a_secret_in_a_symlink_path_is_not_logged() {
    local token=sample-token encoded path
    setup_copies
    encoded=$(printf '%s' "$token" | od -An -v -tx1 | tr -d ' \n')
    for path in "$token" "$encoded"; do
        ln -s /etc/passwd "agent-home/repo/docs/$path"
    done
    GITHUB_TOKEN="$token" run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "Their paths did not pass the secret check." "output"
    assert_not_contains "$OUTPUT" "$token" "output"
    assert_not_contains "$OUTPUT" "$encoded" "output"
    assert_eq "two" "$(cat workspace/docs/changed.txt)" "changed file"
}

test_a_symlink_inside_git_is_allowed() {
    setup_copies
    ln -s /etc/passwd agent-home/repo/.git/passwd
    run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "two" "$(cat workspace/docs/changed.txt)" "changed file"
}

# The find stub finds no symlinks, as if the link was created after the check.
test_a_symlink_created_after_the_check_is_not_copied() {
    setup_copies
    echo "secret" >secret.txt
    ln -s "$TEST_DIR/secret.txt" agent-home/repo/docs/link
    stub find <<'EOF'
#!/bin/bash
exit 0
EOF
    run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "two" "$(cat workspace/docs/changed.txt)" "changed file"
    assert_file_missing workspace/docs/link
}

# assert_file_missing would read a FIFO that was copied and block, so the test lists the FIFOs instead.
test_a_fifo_is_not_copied() {
    setup_copies
    mkfifo agent-home/repo/docs/pipe
    run_copy_back
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "two" "$(cat workspace/docs/changed.txt)" "changed file"
    assert_eq "" "$(find workspace -type p)" "FIFOs in the workspace"
}

run_tests
