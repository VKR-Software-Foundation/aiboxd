package completion

import "strings"

func zshScript(s *completionSpec) string {
	var b strings.Builder
	b.WriteString("#compdef aiboxd\n\n")
	b.WriteString("_aiboxd() {\n")
	b.WriteString("    local cur prev cmd sub w name i takes\n")
	b.WriteString("    local -a commands flags value_flags\n")
	b.WriteString("    value_flags=(" + strings.Join(s.ValueFlags, " ") + ")\n")
	b.WriteString("    cur=\"${words[CURRENT]}\"\n")
	b.WriteString("    prev=\"\"\n")
	b.WriteString("    if (( CURRENT > 1 )); then\n")
	b.WriteString("        prev=\"${words[CURRENT-1]}\"\n")
	b.WriteString("    fi\n")
	b.WriteString("    if [[ \"$prev\" == -* ]]; then\n")
	b.WriteString("        name=\"${prev#-}\"; name=\"${name#-}\"; name=\"${name%%=*}\"\n")
	b.WriteString("        if [[ \"$prev\" != *=* ]]; then\n")
	b.WriteString("            for w in \"${value_flags[@]}\"; do\n")
	b.WriteString("                if [[ \"$w\" == \"$name\" ]]; then\n")
	b.WriteString("                    return 0\n")
	b.WriteString("                fi\n")
	b.WriteString("            done\n")
	b.WriteString("        fi\n")
	b.WriteString("    fi\n")
	b.WriteString("    cmd=\"\"; sub=\"\"; i=2\n")
	b.WriteString("    while (( i < CURRENT )); do\n")
	b.WriteString("        w=\"${words[i]}\"\n")
	b.WriteString("        if [[ \"$w\" == \"--\" ]]; then\n")
	b.WriteString("            (( i++ )); continue\n")
	b.WriteString("        fi\n")
	b.WriteString("        if [[ \"$w\" == -* ]]; then\n")
	b.WriteString("            name=\"${w#-}\"; name=\"${name#-}\"; name=\"${name%%=*}\"\n")
	b.WriteString("            if [[ \"$w\" != *=* ]]; then\n")
	b.WriteString("                takes=0\n")
	b.WriteString("                for w in \"${value_flags[@]}\"; do\n")
	b.WriteString("                    if [[ \"$w\" == \"$name\" ]]; then\n")
	b.WriteString("                        takes=1\n")
	b.WriteString("                    fi\n")
	b.WriteString("                done\n")
	b.WriteString("                if (( takes )); then\n")
	b.WriteString("                    (( i++ ))\n")
	b.WriteString("                fi\n")
	b.WriteString("            fi\n")
	b.WriteString("            (( i++ ))\n")
	b.WriteString("            continue\n")
	b.WriteString("        fi\n")
	b.WriteString("        if [[ -z \"$cmd\" ]]; then\n")
	b.WriteString("            cmd=\"$w\"\n")
	b.WriteString("        elif [[ -z \"$sub\" ]]; then\n")
	b.WriteString("            sub=\"$w\"\n")
	b.WriteString("        fi\n")
	b.WriteString("        (( i++ ))\n")
	b.WriteString("    done\n")
	b.WriteString("    case \"$cmd\" in\n")
	for _, alias := range s.aliasNames() {
		b.WriteString("        " + alias + ") cmd=\"" + s.Aliases[alias] + "\" ;;\n")
	}
	b.WriteString("    esac\n")
	b.WriteString("    if [[ -z \"$cmd\" ]]; then\n")
	b.WriteString("        if [[ \"$cur\" == -* ]]; then\n")
	b.WriteString("            flags=(" + joinFlagNames(s.RootFlags) + ")\n")
	b.WriteString("            compadd -- \"${flags[@]}\"\n")
	b.WriteString("        else\n")
	b.WriteString("            commands=(\n")
	for _, e := range s.rootEntries() {
		b.WriteString("                " + shellSingleQuote(e.Name+":"+e.Desc) + "\n")
	}
	b.WriteString("            )\n")
	b.WriteString("            _describe 'command' commands\n")
	b.WriteString("        fi\n")
	b.WriteString("        return 0\n")
	b.WriteString("    fi\n")
	b.WriteString("    if [[ \"$cur\" == -* ]]; then\n")
	b.WriteString("        flags=()\n")
	b.WriteString("        case \"$cmd\" in\n")
	for _, c := range s.Commands {
		if c.Group {
			b.WriteString("            " + c.Name + ")\n")
			b.WriteString("                case \"$sub\" in\n")
			for _, v := range c.Subverbs {
				b.WriteString("                    " + v + ") flags=(" + joinFlagNames(c.Subflags[v]) + ") ;;\n")
			}
			b.WriteString("                    *) flags=(" + joinFlagNames(c.Flags) + ") ;;\n")
			b.WriteString("                esac\n")
			b.WriteString("                ;;\n")
		} else {
			b.WriteString("            " + c.Name + ") flags=(" + joinFlagNames(c.Flags) + ") ;;\n")
		}
	}
	b.WriteString("        esac\n")
	b.WriteString("        if (( ${#flags[@]} > 0 )); then\n")
	b.WriteString("            compadd -- \"${flags[@]}\"\n")
	b.WriteString("        fi\n")
	b.WriteString("        return 0\n")
	b.WriteString("    fi\n")
	b.WriteString("    if [[ -n \"$sub\" ]]; then\n")
	b.WriteString("        if [[ \"$sub\" == \"help\" ]]; then\n")
	b.WriteString("            case \"$cmd\" in\n")
	for _, c := range s.Commands {
		if c.Group {
			b.WriteString("                " + c.Name + ") _values 'verb' " + strings.Join(c.Subverbs, " ") + " ;;\n")
		}
	}
	b.WriteString("            esac\n")
	b.WriteString("        fi\n")
	b.WriteString("        return 0\n")
	b.WriteString("    fi\n")
	b.WriteString("    case \"$cmd\" in\n")
	for _, c := range s.Commands {
		if c.Group {
			b.WriteString("        " + c.Name + ") _values 'verb' " + strings.Join(c.Subverbs, " ") + " ;;\n")
		}
	}
	b.WriteString("    esac\n")
	b.WriteString("    return 0\n")
	b.WriteString("}\n\n")
	b.WriteString("if [ \"$funcstack[1]\" = \"_aiboxd\" ]; then\n")
	b.WriteString("    _aiboxd \"$@\"\n")
	b.WriteString("else\n")
	b.WriteString("    compdef _aiboxd aiboxd\n")
	b.WriteString("fi\n")
	return b.String()
}
