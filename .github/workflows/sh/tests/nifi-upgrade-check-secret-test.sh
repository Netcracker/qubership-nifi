#!/bin/bash
# Tests for nifi-upgrade-check-secret.sh. Each test works in a new git repository with one commit.

# shellcheck source=test-lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/test-lib.sh"

# Both are long enough for base64 and xxd -p to wrap their encoded forms.
KEY="test-key-0123456789-abcdefghijklmnopqrstuvwxyz-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
TOKEN="test-token-9876543210-zyxwvutsrqponmlkjihgfedcba-ZYXWVUTSRQPONMLKJIHGFEDCBA"

init_repo() {
    git init -q repo
    cd repo || return
    git config user.email test@example.com
    git config user.name test
    git config core.autocrlf false
    mkdir -p docs
    echo one >docs/a.txt
    echo 'upgrade-temp-data/' >.gitignore
    git add --all
    git commit -q -m init
}

write_file() {
    mkdir -p "$(dirname "$1")"
    echo "$2" >"$1"
}

run_check() {
    run env OPENAI_API_KEY="$KEY" GITHUB_TOKEN="$TOKEN" bash "$SH_DIR/nifi-upgrade-check-secret.sh"
}

# Prints stdin in hex, in lines of 60 characters as xxd -p does.
to_hex() {
    od -An -v -tx1 | tr -d ' \n' | fold -w 60
}

# Asserts that the check failed, named the file, and did not print a secret.
assert_key_found_in() {
    local path="$1" message="$2"
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "$message" "output"
    assert_contains "$OUTPUT" "$path" "output"
    assert_not_contains "$OUTPUT" "$KEY" "output"
    assert_not_contains "$OUTPUT" "$TOKEN" "output"
}

test_changes_and_temp_data_without_the_key_pass() {
    init_repo
    echo two >docs/a.txt
    write_file docs/b.txt new
    write_file upgrade-temp-data/pr-body.md "The report"
    run_check
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
}

test_empty_secrets_are_not_looked_for() {
    init_repo
    write_file upgrade-temp-data/pr-body.md "The report"
    run env OPENAI_API_KEY= GITHUB_TOKEN= bash "$SH_DIR/nifi-upgrade-check-secret.sh"
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "OPENAI_API_KEY is empty" "output"
    assert_contains "$OUTPUT" "GITHUB_TOKEN is empty" "output"
}

test_the_token_is_looked_for_when_the_key_is_empty() {
    init_repo
    write_file upgrade-temp-data/pr-body.md "The token is $TOKEN."
    run env OPENAI_API_KEY= GITHUB_TOKEN="$TOKEN" bash "$SH_DIR/nifi-upgrade-check-secret.sh"
    assert_key_found_in upgrade-temp-data/pr-body.md "GITHUB_TOKEN is in files that the workflow uploads"
}

test_a_run_without_temp_data_passes() {
    init_repo
    echo two >docs/a.txt
    run_check
    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
}

test_the_key_in_a_temp_data_file_fails() {
    init_repo
    write_file upgrade-temp-data/pr-body.md "The key is $KEY."
    run_check
    assert_key_found_in upgrade-temp-data/pr-body.md "OPENAI_API_KEY is in files that the workflow uploads"
}

test_the_key_in_a_nested_temp_data_file_fails() {
    init_repo
    write_file upgrade-temp-data/releases-notes/notes.md "key=$KEY"
    run_check
    assert_key_found_in upgrade-temp-data/releases-notes/notes.md \
        "OPENAI_API_KEY is in files that the workflow uploads"
}

test_the_key_in_a_changed_file_fails() {
    init_repo
    echo "one $KEY" >docs/a.txt
    run_check
    assert_key_found_in docs/a.txt "OPENAI_API_KEY is in files that the agent changed"
}

test_the_key_in_an_added_file_fails() {
    init_repo
    write_file nifi-config/new.properties "api.key=$KEY"
    run_check
    assert_key_found_in nifi-config/new.properties "OPENAI_API_KEY is in files that the agent changed"
}

test_the_token_in_a_temp_data_file_fails() {
    init_repo
    write_file upgrade-temp-data/pr-body.md "The token is $TOKEN."
    run_check
    assert_key_found_in upgrade-temp-data/pr-body.md "GITHUB_TOKEN is in files that the workflow uploads"
}

test_the_token_in_a_changed_file_fails() {
    init_repo
    echo "one $TOKEN" >docs/a.txt
    run_check
    assert_key_found_in docs/a.txt "GITHUB_TOKEN is in files that the agent changed"
}

# The text before a secret shifts its base64 form by 0, 1, or 2 bytes, and the text after it changes the end.
test_a_base64_form_of_a_secret_in_a_temp_data_file_fails() {
    local name secret before
    init_repo
    for name in OPENAI_API_KEY GITHUB_TOKEN; do
        if [ "$name" = GITHUB_TOKEN ]; then secret="$TOKEN"; else secret="$KEY"; fi
        for before in "" a ab; do
            write_file upgrade-temp-data/log.txt "$(printf '%s' "$before$secret" | base64)"
            run_check
            assert_key_found_in upgrade-temp-data/log.txt "$name is in files that the workflow uploads"
            write_file upgrade-temp-data/log.txt "$(echo "$before$secret" | base64 -w 0)"
            run_check
            assert_key_found_in upgrade-temp-data/log.txt "$name is in files that the workflow uploads"
        done
    done
}

test_a_hex_form_of_a_secret_in_a_temp_data_file_fails() {
    local name secret hex
    init_repo
    for name in OPENAI_API_KEY GITHUB_TOKEN; do
        if [ "$name" = GITHUB_TOKEN ]; then secret="$TOKEN"; else secret="$KEY"; fi
        hex=$(printf '%s' "$secret" | to_hex)
        write_file upgrade-temp-data/log.txt "$hex"
        run_check
        assert_key_found_in upgrade-temp-data/log.txt "$name is in files that the workflow uploads"
        write_file upgrade-temp-data/log.txt "${hex^^}"
        run_check
        assert_key_found_in upgrade-temp-data/log.txt "$name is in files that the workflow uploads"
    done
}

test_an_encoded_secret_in_a_changed_file_fails() {
    init_repo
    printf '%s' "$KEY" | base64 >docs/a.txt
    run_check
    assert_key_found_in docs/a.txt "OPENAI_API_KEY is in files that the agent changed"
    printf '%s' "$TOKEN" | to_hex >docs/a.txt
    run_check
    assert_key_found_in docs/a.txt "GITHUB_TOKEN is in files that the agent changed"
}

# Asserts that the check failed because of a file name, and did not print that name.
assert_key_found_in_a_file_name() {
    local name="$1" secret_form="$2"
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "::error::$name is in the name of a file" "output"
    assert_not_contains "$OUTPUT" "$secret_form" "output"
}

test_a_secret_in_the_name_of_a_temp_data_file_fails_without_printing_the_name() {
    init_repo
    write_file "upgrade-temp-data/$KEY/notes.md" "The report"
    run_check
    assert_key_found_in_a_file_name OPENAI_API_KEY "$KEY"
}

test_a_secret_in_the_name_of_an_added_file_fails_without_printing_the_name() {
    init_repo
    write_file "docs/$TOKEN.md" "The report"
    run_check
    assert_key_found_in_a_file_name GITHUB_TOKEN "$TOKEN"
}

test_an_encoded_secret_in_the_name_of_an_added_file_fails_without_printing_the_name() {
    local hex
    init_repo
    hex=$(printf '%s' "$KEY" | to_hex | tr -d '\n')
    write_file "docs/$hex.md" "The report"
    run_check
    assert_key_found_in_a_file_name OPENAI_API_KEY "$hex"
}

# A match in the content prints the name of the file, so the names are checked for both secrets before any content.
test_a_file_with_one_secret_in_its_name_and_the_other_in_its_content_is_not_named() {
    local dir
    for dir in docs upgrade-temp-data; do
        (init_repo
        write_file "$dir/$TOKEN.md" "The key is $KEY."
        run_check
        assert_key_found_in_a_file_name GITHUB_TOKEN "$TOKEN")
        rm -rf repo
    done
}

test_a_failed_search_of_the_file_names_fails() {
    init_repo
    stub grep <<'EOF'
#!/bin/bash
echo "grep: stub failure" >&2
exit 2
EOF
    run_check
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "Cannot search the file names for OPENAI_API_KEY: grep exited with status 2" "output"
}

test_a_failed_list_of_the_file_names_fails() {
    local tool real_tool
    init_repo
    write_file upgrade-temp-data/report.md "no key here"
    for tool in find git; do
        real_tool=$(command -v "$tool")
        stub "$tool" <<EOF
#!/bin/bash
if [ "$tool" = find ] || [ "\$1" = ls-files ]; then
    exit 1
fi
exec "$real_tool" "\$@"
EOF
        run_check
        assert_eq 1 "$STATUS" "exit status with a failed $tool, output: $OUTPUT"
        assert_contains "$OUTPUT" "Cannot list the files to look for OPENAI_API_KEY" "output with a failed $tool"
        rm "$TEST_DIR/bin/$tool"
    done
}

test_a_failed_encoding_fails() {
    local tool
    init_repo
    for tool in base64 od; do
        stub "$tool" <<'EOF'
#!/bin/bash
exit 1
EOF
        run_check
        assert_eq 1 "$STATUS" "exit status with a failed $tool, output: $OUTPUT"
        assert_contains "$OUTPUT" "Cannot encode OPENAI_API_KEY" "output with a failed $tool"
        rm "$TEST_DIR/bin/$tool"
    done
}

test_a_failed_search_of_the_changes_fails() {
    local real_git
    init_repo
    real_git=$(command -v git)
    stub git <<EOF
#!/bin/bash
if [ "\$1" = grep ]; then
    echo "fatal: stub failure" >&2
    exit 128
fi
exec "$real_git" "\$@"
EOF
    run_check
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "Cannot search the changes for OPENAI_API_KEY: git grep exited with status 128" \
        "output"
}

test_a_failed_search_of_the_temp_data_fails() {
    local real_grep
    init_repo
    write_file upgrade-temp-data/report.md "no key here"
    real_grep=$(command -v grep)
    stub grep <<EOF
#!/bin/bash
if [ "\$1" = -r ]; then
    echo "grep: stub failure" >&2
    exit 2
fi
exec "$real_grep" "\$@"
EOF
    run_check
    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_contains "$OUTPUT" "Cannot search upgrade-temp-data for OPENAI_API_KEY: grep exited with status 2" \
        "output"
}

run_tests
