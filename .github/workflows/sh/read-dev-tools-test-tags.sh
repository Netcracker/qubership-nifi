#!/bin/bash

set -euo pipefail

tags_file=.github/dev-tools-test-tags.yml
yq --output-format=json --indent=0 '.' "$tags_file" | jq -ces --arg file "$tags_file" '
    if length == 1 and (.[0] | type == "array" and length > 0 and length == (unique | length)
        and all(.[]; type == "string" and test("\\A[0-9]+\\.[0-9]+\\.[0-9]+\\z")))
    then .[0]
    else error("Expected a nonempty list of unique X.Y.Z tags in \($file)")
    end
'
