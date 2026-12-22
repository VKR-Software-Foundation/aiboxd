package completion

func zshScript(_ *completionSpec) string {
	return `#compdef aiboxd

_aiboxd() {
    local cur="${words[CURRENT]}"
    local -a args=()
    local -a cands=()
    local i line directive=""
    for (( i = 2; i < CURRENT; i++ )); do
        args+=("${words[i]}")
    done
    local out
    out=$(aiboxd __complete "${args[@]}" "$cur" 2>/dev/null)
    for line in "${(@f)out}"; do
        if [[ -z "$line" ]]; then
            continue
        fi
        if [[ "$line" == :* ]]; then
            directive="$line"
            continue
        fi
        cands+=("${line%%$'\t'*}")
    done
    if [[ "$directive" == ":file" ]]; then
        _files
        return 0
    fi
    if [[ "$directive" == ":dir" ]]; then
        _files -/
        return 0
    fi
    if (( ${#cands[@]} > 0 )); then
        compadd -- "${cands[@]}"
    fi
    return 0
}

if [ "$funcstack[1]" = "_aiboxd" ]; then
    _aiboxd "$@"
else
    compdef _aiboxd aiboxd
fi
`
}
