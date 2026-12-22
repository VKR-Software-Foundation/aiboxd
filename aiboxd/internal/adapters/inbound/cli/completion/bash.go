package completion

func bashScript(_ *completionSpec) string {
	return `# bash completion for aiboxd

_aiboxd() {
    local cur
    cur="${COMP_WORDS[COMP_CWORD]}"
    local -a words=()
    if (( COMP_CWORD > 1 )); then
        words=("${COMP_WORDS[@]:1:COMP_CWORD-1}")
    fi
    local out line directive=""
    local -a cands=()
    out=$(aiboxd __complete "${words[@]}" "$cur" 2>/dev/null)
    while IFS= read -r line; do
        if [[ -z "$line" ]]; then
            continue
        fi
        if [[ "$line" == :* ]]; then
            directive="$line"
            continue
        fi
        cands+=("${line%%$'\t'*}")
    done <<< "$out"
    COMPREPLY=()
    local cand
    if [[ "$directive" == ":file" ]]; then
        while IFS= read -r line; do
            COMPREPLY+=("$line")
        done < <(compgen -f -- "$cur")
        return 0
    fi
    if [[ "$directive" == ":dir" ]]; then
        while IFS= read -r line; do
            COMPREPLY+=("$line")
        done < <(compgen -d -- "$cur")
        return 0
    fi
    if (( ${#cands[@]} > 0 )); then
        for cand in "${cands[@]}"; do
            if [[ "$cand" == "$cur"* ]]; then
                COMPREPLY+=("$cand")
            fi
        done
    fi
    return 0
}

complete -F _aiboxd aiboxd
`
}
