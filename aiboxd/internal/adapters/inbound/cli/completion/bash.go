package completion

import "strings"

func bashScript(s *completionSpec) string {
	var b strings.Builder
	b.WriteString("# bash completion for aiboxd\n\n")
	b.WriteString("_aiboxd_takes_value() {\n")
	b.WriteString("    case \"$1\" in\n")
	b.WriteString("        " + strings.Join(s.ValueFlags, "|") + ")\n")
	b.WriteString("            return 0\n")
	b.WriteString("            ;;\n")
	b.WriteString("        *) return 1 ;;\n")
	b.WriteString("    esac\n")
	b.WriteString("}\n\n")

	b.WriteString("_aiboxd() {\n")
	b.WriteString("    local cur prev cmd sub w name i pname flags\n")
	b.WriteString("    cur=\"${COMP_WORDS[COMP_CWORD]}\"\n")
	b.WriteString("    prev=\"\"\n")
	b.WriteString("    if (( COMP_CWORD > 0 )); then\n")
	b.WriteString("        prev=\"${COMP_WORDS[COMP_CWORD-1]}\"\n")
	b.WriteString("    fi\n")
	b.WriteString("    if [[ \"$prev\" == -* ]]; then\n")
	b.WriteString("        pname=\"${prev#-}\"; pname=\"${pname#-}\"; pname=\"${pname%%=*}\"\n")
	b.WriteString("        if [[ \"$prev\" != *=* ]] && _aiboxd_takes_value \"$pname\"; then\n")
	b.WriteString("            return 0\n")
	b.WriteString("        fi\n")
	b.WriteString("    fi\n")
	b.WriteString("    cmd=\"\"; sub=\"\"; i=1\n")
	b.WriteString("    while (( i < COMP_CWORD )); do\n")
	b.WriteString("        w=\"${COMP_WORDS[i]}\"\n")
	b.WriteString("        if [[ \"$w\" == \"--\" ]]; then\n")
	b.WriteString("            (( i++ )); continue\n")
	b.WriteString("        fi\n")
	b.WriteString("        if [[ \"$w\" == -* ]]; then\n")
	b.WriteString("            name=\"${w#-}\"; name=\"${name#-}\"; name=\"${name%%=*}\"\n")
	b.WriteString("            if [[ \"$w\" != *=* ]] && _aiboxd_takes_value \"$name\"; then\n")
	b.WriteString("                (( i += 2 ))\n")
	b.WriteString("            else\n")
	b.WriteString("                (( i += 1 ))\n")
	b.WriteString("            fi\n")
	b.WriteString("            continue\n")
	b.WriteString("        fi\n")
	b.WriteString("        if [[ -z \"$cmd\" ]]; then\n")
	b.WriteString("            cmd=\"$w\"\n")
	b.WriteString("        elif [[ -z \"$sub\" ]]; then\n")
	b.WriteString("            sub=\"$w\"\n")
	b.WriteString("        fi\n")
	b.WriteString("        (( i += 1 ))\n")
	b.WriteString("    done\n")
	b.WriteString("    case \"$cmd\" in\n")
	for _, alias := range s.aliasNames() {
		b.WriteString("        " + alias + ") cmd=\"" + s.Aliases[alias] + "\" ;;\n")
	}
	b.WriteString("    esac\n")
	b.WriteString("    if [[ -z \"$cmd\" ]]; then\n")
	b.WriteString("        if [[ \"$cur\" == -* ]]; then\n")
	b.WriteString("            COMPREPLY=( $(compgen -W \"" + joinFlagNames(s.RootFlags) + "\" -- \"$cur\") )\n")
	b.WriteString("        else\n")
	b.WriteString("            COMPREPLY=( $(compgen -W \"" + strings.Join(s.rootNames(), " ") + "\" -- \"$cur\") )\n")
	b.WriteString("        fi\n")
	b.WriteString("        return 0\n")
	b.WriteString("    fi\n")
	b.WriteString("    if [[ \"$cur\" == -* ]]; then\n")
	b.WriteString("        flags=\"\"\n")
	b.WriteString("        case \"$cmd\" in\n")
	for _, c := range s.Commands {
		if c.Group {
			b.WriteString("            " + c.Name + ")\n")
			b.WriteString("                case \"$sub\" in\n")
			for _, v := range c.Subverbs {
				b.WriteString("                    " + v + ") flags=\"" + joinFlagNames(c.Subflags[v]) + "\" ;;\n")
			}
			b.WriteString("                    *) flags=\"" + joinFlagNames(c.Flags) + "\" ;;\n")
			b.WriteString("                esac\n")
			b.WriteString("                ;;\n")
		} else {
			b.WriteString("            " + c.Name + ") flags=\"" + joinFlagNames(c.Flags) + "\" ;;\n")
		}
	}
	b.WriteString("        esac\n")
	b.WriteString("        if [[ -n \"$flags\" ]]; then\n")
	b.WriteString("            COMPREPLY=( $(compgen -W \"$flags\" -- \"$cur\") )\n")
	b.WriteString("        fi\n")
	b.WriteString("        return 0\n")
	b.WriteString("    fi\n")
	b.WriteString("    if [[ -n \"$sub\" ]]; then\n")
	b.WriteString("        if [[ \"$sub\" == \"help\" ]]; then\n")
	b.WriteString("            case \"$cmd\" in\n")
	for _, c := range s.Commands {
		if c.Group {
			b.WriteString("                " + c.Name + ") COMPREPLY=( $(compgen -W \"" + strings.Join(c.Subverbs, " ") + "\" -- \"$cur\") ) ;;\n")
		}
	}
	b.WriteString("            esac\n")
	b.WriteString("        fi\n")
	b.WriteString("        return 0\n")
	b.WriteString("    fi\n")
	b.WriteString("    case \"$cmd\" in\n")
	for _, c := range s.Commands {
		if c.Group {
			b.WriteString("        " + c.Name + ") COMPREPLY=( $(compgen -W \"" + strings.Join(c.Subverbs, " ") + "\" -- \"$cur\") ) ;;\n")
		}
	}
	b.WriteString("    esac\n")
	b.WriteString("    return 0\n")
	b.WriteString("}\n\n")
	b.WriteString("complete -F _aiboxd aiboxd\n")
	return b.String()
}
