#!/bin/bash

# shellcheck source=test-lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/test-lib.sh"

tags_file=.github/dev-tools-test-tags.yml
existing_tags=$'- 1.0.7 # Apache NiFi 1.28.1\n- 2.8.6 # Apache NiFi 2.10.0'

refresh_tags() {
    local release_dockerfile=${RELEASE_DOCKERFILE-"ARG NIFI_VERSION='2.12.0'"}
    stub gh <<'EOF'
#!/bin/bash
case "$*" in
    'api repos/Netcracker/qubership-nifi/releases/latest --jq .tag_name')
        printf '%s\n' "$LATEST_RELEASE"
        exit "$GH_STATUS"
        ;;
    'api --header Accept: application/vnd.github.raw+json repos/Netcracker/qubership-nifi/contents/Dockerfile?ref=v2.10.2')
        printf '%s\n' "$RELEASE_DOCKERFILE"
        exit "$DOCKERFILE_STATUS"
        ;;
    *) exit 2 ;;
esac
EOF
    stub docker <<'EOF'
#!/bin/bash
[[ "$*" == 'manifest inspect ghcr.io/netcracker/qubership-nifi:2.10.2' ]] || exit 2
exit "${DOCKER_STATUS-0}"
EOF
    run env LATEST_RELEASE="${LATEST_RELEASE-v2.10.2}" GH_STATUS="${GH_STATUS-0}" \
        DOCKER_STATUS="${DOCKER_STATUS-0}" RELEASE_DOCKERFILE="$release_dockerfile" \
        DOCKERFILE_STATUS="${DOCKERFILE_STATUS-0}" bash "$SH_DIR/nifi-upgrade-add-test-image.sh"
}

write_tags() {
    mkdir -p .github
    printf '%s\n' "$1" >"$tags_file"
}

test_the_latest_tag_is_appended_with_its_apache_nifi_version() {
    write_tags "$existing_tags"

    refresh_tags

    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "$existing_tags"$'\n- 2.10.2 # Apache NiFi 2.12.0' "$(cat "$tags_file")" "image tags and comments"
}

test_a_tag_already_in_the_list_leaves_the_file_untouched() {
    local tags=$'- 1.0.7 # Apache NiFi 1.28.1\n- 2.10.2 # Apache NiFi 2.12.0\n- 2.8.6 # Apache NiFi 2.10.0'
    write_tags "$tags"

    refresh_tags

    assert_eq 0 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "$tags" "$(cat "$tags_file")" "tag file contents"
}

test_a_failed_release_lookup_leaves_the_file_untouched() {
    write_tags "$existing_tags"

    GH_STATUS=1 refresh_tags

    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "$existing_tags" "$(cat "$tags_file")" "tag file contents"
}

test_an_invalid_release_tag_leaves_the_file_untouched() {
    write_tags "$existing_tags"

    LATEST_RELEASE=v2.10.2-RC1 refresh_tags

    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "$existing_tags" "$(cat "$tags_file")" "tag file contents"
}

test_an_unavailable_image_leaves_the_file_untouched() {
    write_tags "$existing_tags"

    DOCKER_STATUS=1 refresh_tags

    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "$existing_tags" "$(cat "$tags_file")" "tag file contents"
}

test_an_unavailable_release_dockerfile_leaves_the_file_untouched() {
    write_tags "$existing_tags"

    DOCKERFILE_STATUS=1 refresh_tags

    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "$existing_tags" "$(cat "$tags_file")" "tag file contents"
}

test_a_release_dockerfile_without_an_apache_nifi_version_leaves_the_file_untouched() {
    write_tags "$existing_tags"

    RELEASE_DOCKERFILE='FROM alpine:3.23' refresh_tags

    assert_eq 1 "$STATUS" "exit status, output: $OUTPUT"
    assert_eq "$existing_tags" "$(cat "$tags_file")" "tag file contents"
}

test_a_tag_file_with_a_yaml_mapping_is_preserved() {
    local tags='tag: 2.8.6'
    write_tags "$tags"

    refresh_tags

    [ "$STATUS" -ne 0 ] || fail "expected a nonzero exit status for $tags, got $STATUS: $OUTPUT"
    assert_eq "$tags" "$(cat "$tags_file")" "tag file contents"
}

test_a_tag_file_with_a_non_version_entry_is_preserved() {
    local tags=$'- 1.0.7\n- latest'
    write_tags "$tags"

    refresh_tags

    [ "$STATUS" -ne 0 ] || fail "expected a nonzero exit status for $tags, got $STATUS: $OUTPUT"
    assert_eq "$tags" "$(cat "$tags_file")" "tag file contents"
}

run_tests
