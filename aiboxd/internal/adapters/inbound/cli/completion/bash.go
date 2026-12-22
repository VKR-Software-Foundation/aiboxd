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
    if [[ "$directive" == ":file" ]]; then
        COMPREPLY=( $(compgen -f -- "$cur") )
        return 0
    fi
    if [[ "$directive" == ":dir" ]]; then
        COMPREPLY=( $(compgen -d -- "$cur") )
        return 0
    fi
    COMPREPLY=( $(compgen -W "${cands[*]}" -- "$cur") )
    return 0
}

complete -F _aiboxd aiboxd
`
}
