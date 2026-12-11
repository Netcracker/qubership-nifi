#!/bin/bash

set -euo pipefail

tags_file=.github/dev-tools-test-tags.yml
release_tag=$(timeout 30s gh api repos/Netcracker/qubership-nifi/releases/latest --jq .tag_name)
if [[ ! "$release_tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    printf 'Expected the latest Qubership NiFi release tag to have the form vX.Y.Z.\n' >&2
    exit 1
fi

tag=${release_tag#v}
tags=$(bash "$(dirname "${BASH_SOURCE[0]}")/read-dev-tools-test-tags.sh")
tag_present=$(jq --arg tag "$tag" 'index($tag) != null' <<<"$tags")
if [ "$tag_present" = true ]; then
    exit 0
fi

timeout 30s docker manifest inspect "ghcr.io/netcracker/qubership-nifi:$tag" >/dev/null
release_dockerfile=$(timeout 30s gh api --header 'Accept: application/vnd.github.raw+json' \
    "repos/Netcracker/qubership-nifi/contents/Dockerfile?ref=$release_tag")
nifi_version=$(sed -nE "s/^ARG[[:blank:]]+NIFI_VERSION=(['\"]?)([0-9]+\.[0-9]+\.[0-9]+)\1[[:space:]]*$/\2/p" \
    <<<"$release_dockerfile")
if [[ ! "$nifi_version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
    printf 'Expected one Apache NiFi version in the Dockerfile for release %s.\n' "$release_tag" >&2
    exit 1
fi

temp_file=$(mktemp "$tags_file.XXXXXX")
trap 'rm -f -- "$temp_file"' EXIT
DEV_TOOLS_TAG="$tag" DEV_TOOLS_TAG_COMMENT="Apache NiFi $nifi_version" \
    yq '. += [strenv(DEV_TOOLS_TAG)] | .[-1] line_comment = strenv(DEV_TOOLS_TAG_COMMENT)' \
    "$tags_file" >"$temp_file"
mv -f -- "$temp_file" "$tags_file"
