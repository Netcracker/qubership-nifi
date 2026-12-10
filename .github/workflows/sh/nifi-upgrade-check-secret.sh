#!/bin/bash
# Fails when OPENAI_API_KEY, the key of the model provider, or GITHUB_TOKEN is in a file under upgrade-temp-data/
# or in a file that the agent changed or added, so that neither secret leaves the job in an artifact or the patch.
# Looks for each secret as is and encoded in base64 or hex, in the names and the contents of the files. GitHub masks a
# secret in the log, but not in an artifact or a commit. Prints the names of the files with a secret in their content,
# but not a name with a secret in it. Skips a secret that is empty.
#
# Environment:
#   OPENAI_API_KEY, GITHUB_TOKEN  secrets to look for
#   TEMP_DATA_DIR                 directory that the workflow uploads as artifacts, upgrade-temp-data by default

set -euo pipefail

# Prints the strings to look for, one per line: the secret, and its base64 and hex forms. Only the first 24 bytes are
# encoded, because base64 and xxd -p wrap their output, and the form of a longer part could be split between lines.
print_patterns() {
    local secret="$1" skip part hex
    printf '%s\n' "$secret"
    # base64 encodes each 3 bytes on their own, so the text before the secret shifts its form by 0, 1, or 2 bytes.
    # Each part is cut to whole groups of 3 bytes, so that the text after it does not change its form.
    for skip in 0 1 2; do
        part="${secret:skip:24}"
        printf '%s' "${part:0:${#part} / 3 * 3}" | base64 -w 0 || return 1
        echo
    done
    hex=$(printf '%s' "${secret:0:24}" | od -An -v -tx1 | tr -d ' \n') || return 1
    printf '%s\n%s\n' "$hex" "${hex^^}"
}

# Fails when the secret in the variable with the given name is in the path of a file in the temporary data or in the
# index. Does not print the path, because it contains the secret.
check_names() {
    local name="$1" temp_data_dir="$2" secret="${!1:-}" patterns names status=0

    if [ -z "$secret" ]; then
        echo "$name is empty, so it is not looked for."
        return 0
    fi
    if ! patterns=$(print_patterns "$secret"); then
        echo "::error::Cannot encode $name in base64 and hex to look for it."
        return 1
    fi
    if ! names=$(print_names "$temp_data_dir"); then
        echo "::error::Cannot list the files to look for $name in their names."
        return 1
    fi
    grep -q -F -f - -- <(printf '%s\n' "$names") <<<"$patterns" || status=$?
    if [ "$status" -gt 1 ]; then
        echo "::error::Cannot search the file names for $name: grep exited with status $status."
        return 1
    fi
    if [ "$status" -eq 0 ]; then
        echo "::error::$name is in the name of a file that the workflow uploads or that the agent changed," \
            "as is or in base64 or hex."
        return 1
    fi
}

# Prints the paths of the files in the temporary data and in the index. With -z, git does not quote the paths.
print_names() {
    local temp_data_dir="$1"
    if [ -d "$temp_data_dir" ]; then
        find "$temp_data_dir" || return 1
    fi
    git ls-files -z | tr '\0' '\n'
}

# Fails when the secret in the variable with the given name is in the content of a file in the temporary data or in
# the staged changes, and prints the paths of these files.
check_contents() {
    local name="$1" temp_data_dir="$2" secret="${!1:-}" patterns files status=0

    if [ -z "$secret" ]; then
        return 0
    fi
    if ! patterns=$(print_patterns "$secret"); then
        echo "::error::Cannot encode $name in base64 and hex to look for it."
        return 1
    fi

    # The patterns are read from stdin, because the command line of a process shows in ps to every user.
    # grep and git grep exit with 1 when nothing matches, which is the expected result, and with 2 or more on an
    # error, which fails the check, because the files were then not searched at all.
    if [ -d "$temp_data_dir" ]; then
        files=$(grep -r -l -F -f - -- "$temp_data_dir" <<<"$patterns") || status=$?
        if [ "$status" -gt 1 ]; then
            echo "::error::Cannot search $temp_data_dir for $name: grep exited with status $status."
            return 1
        fi
        if [ -n "$files" ]; then
            echo "::error::$name is in files that the workflow uploads as artifacts, as is or in base64 or hex:"
            echo "$files"
            return 1
        fi
    fi

    # A file the agent did not change cannot hold the secret, so searching the whole index finds only changed files.
    status=0
    files=$(git grep --cached -l -F -f - <<<"$patterns") || status=$?
    if [ "$status" -gt 1 ]; then
        echo "::error::Cannot search the changes for $name: git grep exited with status $status."
        return 1
    fi
    if [ -n "$files" ]; then
        echo "::error::$name is in files that the agent changed, as is or in base64 or hex:"
        echo "$files"
        return 1
    fi
    echo "$name is in neither $temp_data_dir nor the changes."
}

check_link_paths() {
    local paths name secret patterns pattern
    paths=$(cat) || return 1
    for name in OPENAI_API_KEY GITHUB_TOKEN; do
        secret="${!name:-}"
        [ -n "$secret" ] || continue
        patterns=$(print_patterns "$secret") || return 1
        while IFS= read -r pattern; do
            if [ -n "$pattern" ] && [[ "$paths" == *"$pattern"* ]]; then
                return 1
            fi
        done <<<"$patterns"
    done
}

main() {
    if [ "${1:-}" = --check-link-paths ]; then
        check_link_paths
        return
    fi

    local temp_data_dir="${TEMP_DATA_DIR:-upgrade-temp-data}"

    # The changes are staged, so that git grep --cached searches the added files as well as the changed ones.
    git add --all
    # check_contents prints paths, so the paths are checked for both secrets first.
    check_names OPENAI_API_KEY "$temp_data_dir"
    check_names GITHUB_TOKEN "$temp_data_dir"
    check_contents OPENAI_API_KEY "$temp_data_dir"
    check_contents GITHUB_TOKEN "$temp_data_dir"
}

main "$@"
