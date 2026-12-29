package cli

import (
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
)

// Shell completion scripts, built from the same command table Run uses, so
// they can't drift from the real commands and flags.

const completionUsage = `Usage: sternlight completion bash|zsh|fish

Prints a completion script. For example:

  bash:  source <(sternlight completion bash)
  zsh:   source <(sternlight completion zsh)
  fish:  sternlight completion fish > ~/.config/fish/completions/sternlight.fish
`

func runCompletion(env Env, args []string) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(env.Stdout, completionUsage)
		return exitOK
	}
	if len(args) != 1 {
		fmt.Fprint(env.Stderr, completionUsage)
		return exitUsage
	}
	var err error
	switch args[0] {
	case "bash":
		err = writeBash(env.Stdout, false)
	case "zsh":
		err = writeBash(env.Stdout, true)
	case "fish":
		err = writeFish(env.Stdout)
	default:
		fmt.Fprintf(env.Stderr, "sternlight: no completion for shell %q\n\n%s", args[0], completionUsage)
		return exitUsage
	}
	if err != nil {
		fmt.Fprintf(env.Stderr, "sternlight: %v\n", err)
		return exitError
	}
	return exitOK
}

type flagInfo struct {
	name  string
	value bool // takes a value
	usage string
}

func flagsOf(register func(fs *flag.FlagSet)) []flagInfo {
	fs := flag.NewFlagSet("", flag.ContinueOnError)
	register(fs)
	var out []flagInfo
	fs.VisitAll(func(f *flag.Flag) {
		bf, ok := f.Value.(interface{ IsBoolFlag() bool })
		out = append(out, flagInfo{name: f.Name, value: !(ok && bf.IsBoolFlag()), usage: f.Usage})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

func globalFlagInfo() []flagInfo {
	return flagsOf(func(fs *flag.FlagSet) {
		(&app{}).globalFlags(fs)
		fs.Bool("version", false, "print the version")
	})
}

func commandFlagInfo(c *command) []flagInfo {
	if c.flags == nil {
		return nil
	}
	return flagsOf(c.flags)
}

// dash gives the spelling shown for a flag: -o for one letter, --name otherwise.
func dash(name string) string {
	if len(name) == 1 {
		return "-" + name
	}
	return "--" + name
}

func dashed(fl []flagInfo) string {
	parts := make([]string, len(fl))
	for i, f := range fl {
		parts[i] = dash(f.name)
	}
	return strings.Join(parts, " ")
}

func writeBash(w io.Writer, zsh bool) error {
	var b strings.Builder
	if zsh {
		b.WriteString("# zsh completion for sternlight, through bashcompinit. Source it from ~/.zshrc.\n(( $+functions[compdef] )) || { autoload -U +X compinit && compinit; }\n(( $+functions[complete] )) || { autoload -U +X bashcompinit && bashcompinit; }\n\n")
	} else {
		b.WriteString("# bash completion for sternlight\n")
	}
	globals := globalFlagInfo()
	var valueFlags []string
	for _, f := range globals {
		if f.value {
			valueFlags = append(valueFlags, dash(f.name))
		}
	}
	gs := groups()
	for _, g := range gs {
		for _, c := range g.commands {
			for _, f := range commandFlagInfo(c) {
				if f.value {
					valueFlags = append(valueFlags, dash(f.name))
				}
			}
		}
	}
	sort.Strings(valueFlags)
	valueFlags = uniq(valueFlags)

	var groupWords []string
	for _, g := range gs {
		groupWords = append(groupWords, g.name)
	}
	groupWords = append(groupWords, "completion", "help", "version")

	b.WriteString("_sternlight() {\n")
	// Split the line on spaces ourselves: bash also breaks words at = and :,
	// which would turn a URL or --flag=value into several words.
	b.WriteString("  local line=\"${COMP_LINE:0:COMP_POINT}\" words cword cur prev\n")
	b.WriteString("  read -ra words <<< \"$line\"\n")
	b.WriteString("  [[ -z $line || $line == *[[:space:]] ]] && words+=(\"\")\n")
	b.WriteString("  cword=$(( ${#words[@]} - 1 ))\n")
	b.WriteString("  cur=\"${words[cword]}\"\n")
	b.WriteString("  prev=\"\"\n  [[ $cword -gt 0 ]] && prev=\"${words[cword-1]}\"\n")
	b.WriteString("  local fcur=\"${cur##*[=:]}\"\n")
	fmt.Fprintf(&b, "  case \" %s \" in\n    *\" $prev \"*) COMPREPLY=($(compgen -f -- \"$fcur\")); return ;;\n  esac\n", strings.Join(valueFlags, " "))
	b.WriteString("  local group=\"\" cmd=\"\" i w skip=0\n")
	b.WriteString("  for ((i=1; i<cword; i++)); do\n    w=\"${words[i]}\"\n")
	b.WriteString("    if [[ $skip -eq 1 ]]; then skip=0; continue; fi\n")
	fmt.Fprintf(&b, "    case \" %s \" in *\" $w \"*) skip=1; continue ;; esac\n", strings.Join(valueFlags, " "))
	b.WriteString("    [[ $w == -* ]] && continue\n")
	b.WriteString("    if [[ -z $group ]]; then group=\"$w\"; elif [[ -z $cmd ]]; then cmd=\"$w\"; fi\n  done\n")
	fmt.Fprintf(&b, "  local globals=%q\n", dashed(globals))
	b.WriteString("  if [[ -z $group ]]; then\n")
	fmt.Fprintf(&b, "    if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W \"$globals\" -- \"$cur\")); else COMPREPLY=($(compgen -W %q -- \"$cur\")); fi\n    return\n  fi\n", strings.Join(groupWords, " "))
	b.WriteString("  case \"$group\" in\n")
	b.WriteString("    completion) [[ -z $cmd ]] && COMPREPLY=($(compgen -W \"bash zsh fish\" -- \"$cur\")); return ;;\n")
	for _, g := range gs {
		names := append([]string{g.name}, g.aliases...)
		var cmds []string
		for _, c := range g.commands {
			cmds = append(cmds, c.name)
		}
		fmt.Fprintf(&b, "    %s)\n", strings.Join(names, "|"))
		b.WriteString("      if [[ -z $cmd ]]; then\n")
		fmt.Fprintf(&b, "        if [[ $cur == -* ]]; then COMPREPLY=($(compgen -W \"$globals\" -- \"$cur\")); else COMPREPLY=($(compgen -W %q -- \"$cur\")); fi\n        return\n      fi\n", strings.Join(cmds, " "))
		b.WriteString("      case \"$cmd\" in\n")
		for _, c := range g.commands {
			words := strings.TrimSpace(dashed(commandFlagInfo(c)) + " $globals")
			fmt.Fprintf(&b, "        %s) [[ $cur == -* ]] && COMPREPLY=($(compgen -W \"%s\" -- \"$cur\")) || COMPREPLY=($(compgen -f -- \"$fcur\")) ;;\n", c.name, words)
		}
		b.WriteString("      esac ;;\n")
	}
	b.WriteString("  esac\n}\ncomplete -o default -F _sternlight sternlight\n")
	_, err := io.WriteString(w, b.String())
	return err
}

func uniq(s []string) []string {
	out := s[:0]
	for i, v := range s {
		if i == 0 || v != s[i-1] {
			out = append(out, v)
		}
	}
	return out
}

// fishQuote quotes s for fish, which only treats \ and ' specially inside
// single quotes.
func fishQuote(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(s) + "'"
}

func writeFish(w io.Writer) error {
	var b strings.Builder
	b.WriteString("# fish completion for sternlight\ncomplete -c sternlight -f\n")
	gs := groups()
	var all []string
	for _, g := range gs {
		all = append(all, g.name)
		all = append(all, g.aliases...)
	}
	all = append(all, "completion", "help", "version")
	for _, f := range globalFlagInfo() {
		line := "complete -c sternlight -l " + f.name
		if f.value {
			line += " -r -F"
		}
		fmt.Fprintf(&b, "%s -d %s\n", line, fishQuote(f.usage))
	}
	top := "not __fish_seen_subcommand_from " + strings.Join(all, " ")
	for _, g := range gs {
		fmt.Fprintf(&b, "complete -c sternlight -n %s -a %s -d %s\n", fishQuote(top), g.name, fishQuote(g.short))
	}
	fmt.Fprintf(&b, "complete -c sternlight -n %s -a completion -d 'print a shell completion script'\n", fishQuote(top))
	fmt.Fprintf(&b, "complete -c sternlight -n %s -a 'bash zsh fish'\n", fishQuote("__fish_seen_subcommand_from completion"))
	for _, g := range gs {
		names := strings.Join(append([]string{g.name}, g.aliases...), " ")
		var cmds []string
		for _, c := range g.commands {
			cmds = append(cmds, c.name)
		}
		inGroup := "__fish_seen_subcommand_from " + names
		noCmd := inGroup + "; and not __fish_seen_subcommand_from " + strings.Join(cmds, " ")
		for _, c := range g.commands {
			fmt.Fprintf(&b, "complete -c sternlight -n %s -a %s -d %s\n", fishQuote(noCmd), c.name, fishQuote(c.short))
		}
		for _, c := range g.commands {
			cond := inGroup + "; and __fish_seen_subcommand_from " + c.name
			for _, f := range commandFlagInfo(c) {
				opt := " -l " + f.name
				if len(f.name) == 1 {
					opt = " -s " + f.name
				}
				line := "complete -c sternlight -n " + fishQuote(cond) + opt
				if f.value {
					line += " -r -F"
				}
				fmt.Fprintf(&b, "%s -d %s\n", line, fishQuote(f.usage))
			}
		}
	}
	_, err := io.WriteString(w, b.String())
	return err
}
