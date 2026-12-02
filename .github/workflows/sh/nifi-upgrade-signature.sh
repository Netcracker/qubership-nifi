#!/bin/bash
# Functions for the AI agent signature with the token usage and cost of an opencode run, shared by
# nifi-upgrade-agent.sh and nifi-upgrade-known-issues.sh.

# Prints the current time in milliseconds, the unit in which opencode stores the time of each message. Call it before
# the run: the messages from this time on belong to the run.
current_time_ms() {
    echo $(($(date +%s) * 1000))
}

# Prints the AI agent signature in the qubership-ai-packages format, with k for thousands in the token counts.
# The model, and its variant as the reasoning effort, are those of the last response of the main session.
# The totals cover every model response since the start time in $1 in the opencode database, so subagents and retries
# are counted too. Fails when the run has no model response, because the model is then unknown.
write_signature() {
    local start_ms="$1" main totals
    main=$(opencode db --format json "
        select json_extract(m.data, '\$.modelID') as model, json_extract(m.data, '\$.variant') as effort
        from message m join session s on s.id = m.session_id
        where s.parent_id is null and json_extract(m.data, '\$.role') = 'assistant'
            and m.time_created >= $start_ms
        order by m.time_created desc limit 1") || return 1
    totals=$(opencode db --format json "
        select coalesce(sum(json_extract(data, '\$.tokens.input')), 0)
                + coalesce(sum(json_extract(data, '\$.tokens.cache.write')), 0) as input,
            coalesce(sum(json_extract(data, '\$.tokens.cache.read')), 0) as cached,
            coalesce(sum(json_extract(data, '\$.tokens.output')), 0)
                + coalesce(sum(json_extract(data, '\$.tokens.reasoning')), 0) as output,
            coalesce(sum(json_extract(data, '\$.cost')), 0) as cost
        from message
        where json_extract(data, '\$.role') = 'assistant' and time_created >= $start_ms") || return 1
    jq -n -r -e --argjson main "$main" --argjson totals "$totals" '
        def tokens: if . < 1000 then tostring else (. / 100 | round) / 10 | tostring + "k" end;
        # Rounds to two significant digits.
        def usd:
            if . == 0 then "0"
            else ((log10 | floor) - 1) as $n
                | if $n >= 0 then (. / pow(10; $n) | round) * pow(10; $n)
                    else (. * pow(10; -$n) | round) / pow(10; -$n) end
                | tostring
            end;
        ($main[0] // empty) as $m
        | $totals[0] as $t
        | "<sub>\ud83e\udd16 \($m.model)\(if $m.effort then " " + $m.effort else "" end)"
            + " in=\($t.input | tokens) cached=\($t.cached | tokens) out=\($t.output | tokens)"
            + " usd=\($t.cost | usd)</sub>"
        '
}

# Writes the signature of the run that started at the time in $2 to the file in $1. Without a signature, prints a
# warning and removes the file.
save_signature() {
    local file="$1" start_ms="$2"
    if ! write_signature "$start_ms" >"$file"; then
        echo "::warning::Cannot read the token usage of the agent from opencode, so $file is not written."
        rm -f "$file"
    fi
}
