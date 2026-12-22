package completion

func fishScript(_ *completionSpec) string {
	return `# fish completion for aiboxd
complete -c aiboxd -f

function __aiboxd_complete
    set -l tokens (commandline -opc)
    set -l cur ""
    set -l curtoken (commandline -ct)
    if test (count $curtoken) -gt 0
        set cur $curtoken[1]
    end
    if test (count $tokens) -gt 0
        set -e tokens[1]
    end
    for line in (aiboxd __complete $tokens "$cur" 2>/dev/null)
        if test -z "$line"
            continue
        end
        if test "$line" = ":file"
            __fish_complete_path "$cur"
            return
        end
        if test "$line" = ":dir"
            __fish_complete_directories "$cur"
            return
        end
        printf "%s\n" "$line"
    end
end

complete -c aiboxd -f -a '(__aiboxd_complete)'
`
}
