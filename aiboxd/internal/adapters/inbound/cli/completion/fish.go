package completion

import "strings"

func fishScript(s *completionSpec) string {
	var b strings.Builder
	b.WriteString("# fish completion for aiboxd\n")
	b.WriteString("complete -c aiboxd -f\n\n")
	b.WriteString("function __aiboxd_parse\n")
	b.WriteString("    set -l tokens (commandline -opc)\n")
	b.WriteString("    if test (count $tokens) -gt 0\n")
	b.WriteString("        set -e tokens[1]\n")
	b.WriteString("    end\n")
	b.WriteString("    set -l value_flags " + strings.Join(s.ValueFlags, " ") + "\n")
	b.WriteString("    set -l cmd \"\"\n")
	b.WriteString("    set -l sub \"\"\n")
	b.WriteString("    set -l i 1\n")
	b.WriteString("    while test $i -le (count $tokens)\n")
	b.WriteString("        set -l w $tokens[$i]\n")
	b.WriteString("        if test \"$w\" = \"--\"\n")
	b.WriteString("            set i (math $i + 1)\n")
	b.WriteString("            continue\n")
	b.WriteString("        end\n")
	b.WriteString("        if string match -q -- '-*' $w\n")
	b.WriteString("            set -l name (string replace -r '^-+' '' -- $w)\n")
	b.WriteString("            set -l parts (string split -m 1 '=' -- $name)\n")
	b.WriteString("            set name $parts[1]\n")
	b.WriteString("            if not string match -q -- '*=*' $w\n")
	b.WriteString("                if contains -- $name $value_flags\n")
	b.WriteString("                    set i (math $i + 2)\n")
	b.WriteString("                    continue\n")
	b.WriteString("                end\n")
	b.WriteString("            end\n")
	b.WriteString("            set i (math $i + 1)\n")
	b.WriteString("            continue\n")
	b.WriteString("        end\n")
	b.WriteString("        if test -z \"$cmd\"\n")
	b.WriteString("            set cmd $w\n")
	b.WriteString("        else if test -z \"$sub\"\n")
	b.WriteString("            set sub $w\n")
	b.WriteString("        end\n")
	b.WriteString("        set i (math $i + 1)\n")
	b.WriteString("    end\n")
	b.WriteString("    switch $cmd\n")
	for _, alias := range s.aliasNames() {
		b.WriteString("        case " + alias + "\n")
		b.WriteString("            set cmd " + s.Aliases[alias] + "\n")
	}
	b.WriteString("    end\n")
	b.WriteString("    set -g __aiboxd_cmd $cmd\n")
	b.WriteString("    set -g __aiboxd_sub $sub\n")
	b.WriteString("end\n\n")
	b.WriteString("function __aiboxd_is_cmd\n")
	b.WriteString("    __aiboxd_parse\n")
	b.WriteString("    test \"$argv[1]\" = \"$__aiboxd_cmd\"\n")
	b.WriteString("end\n\n")
	b.WriteString("function __aiboxd_is_sub\n")
	b.WriteString("    __aiboxd_parse\n")
	b.WriteString("    test \"$argv[1]\" = \"$__aiboxd_sub\"\n")
	b.WriteString("end\n\n")
	b.WriteString("function __aiboxd_no_cmd\n")
	b.WriteString("    __aiboxd_parse\n")
	b.WriteString("    test -z \"$__aiboxd_cmd\"\n")
	b.WriteString("end\n\n")
	b.WriteString("function __aiboxd_no_sub\n")
	b.WriteString("    __aiboxd_parse\n")
	b.WriteString("    test -z \"$__aiboxd_sub\"\n")
	b.WriteString("end\n\n")
	b.WriteString("function __aiboxd_cur_flag\n")
	b.WriteString("    string match -q -- '-*' (commandline -ct)\n")
	b.WriteString("end\n\n")

	for _, e := range s.rootEntries() {
		line := "complete -c aiboxd -n '__aiboxd_no_cmd' -a " + fishQuote(e.Name)
		if e.Desc != "" {
			line += " -d " + fishQuote(e.Desc)
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n")
	for _, f := range s.RootFlags {
		b.WriteString("complete -c aiboxd -n '__aiboxd_cur_flag; and __aiboxd_no_cmd' -a " + fishQuote("-"+f.Name) + "\n")
	}
	b.WriteString("\n")

	for _, c := range s.Commands {
		if c.Group {
			flagCond := "__aiboxd_cur_flag; and __aiboxd_is_cmd " + c.Name + "; and __aiboxd_no_sub"
			for _, f := range c.Flags {
				b.WriteString("complete -c aiboxd -n " + fishQuote(flagCond) + " -a " + fishQuote("-"+f.Name) + "\n")
			}
			for _, v := range c.Subverbs {
				verbCond := "__aiboxd_is_cmd " + c.Name + "; and __aiboxd_no_sub"
				b.WriteString("complete -c aiboxd -n " + fishQuote(verbCond) + " -a " + fishQuote(v) + "\n")
				subFlagCond := "__aiboxd_cur_flag; and __aiboxd_is_cmd " + c.Name + "; and __aiboxd_is_sub " + v
				for _, f := range c.Subflags[v] {
					b.WriteString("complete -c aiboxd -n " + fishQuote(subFlagCond) + " -a " + fishQuote("-"+f.Name) + "\n")
				}
			}
			helpCond := "__aiboxd_is_cmd " + c.Name + "; and __aiboxd_is_sub help"
			for _, v := range c.Subverbs {
				b.WriteString("complete -c aiboxd -n " + fishQuote(helpCond) + " -a " + fishQuote(v) + "\n")
			}
		} else {
			flagCond := "__aiboxd_cur_flag; and __aiboxd_is_cmd " + c.Name
			for _, f := range c.Flags {
				b.WriteString("complete -c aiboxd -n " + fishQuote(flagCond) + " -a " + fishQuote("-"+f.Name) + "\n")
			}
		}
	}
	return b.String()
}
