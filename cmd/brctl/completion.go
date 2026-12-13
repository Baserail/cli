package main

import (
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"
)

// Shell completion: the scripts are made from the usage text, so a new
// command completes as soon as it's documented. Database and bucket names
// come from the API (brctl __names), quietly and quickly.

const completionHelp = `  brctl completion bash   # add to ~/.bashrc:   source <(brctl completion bash)
  brctl completion zsh    # add to ~/.zshrc:    source <(brctl completion zsh)
  brctl completion fish   # once:               brctl completion fish > ~/.config/fish/completions/brctl.fish
`

// commandTree maps a command path ("" for the top, "db" for brctl db) to
// the words that can follow it.
func commandTree() map[string][]string {
	tree := map[string][]string{}
	add := func(k, w string) {
		if !slices.Contains(tree[k], w) {
			tree[k] = append(tree[k], w)
		}
	}
	for _, e := range helpEntries() {
		for i, w := range e.words {
			add(strings.Join(e.words[:i], " "), w)
		}
	}
	add("", "help")
	for _, ws := range tree {
		sort.Strings(ws)
	}
	return tree
}

// nameArgs: the command paths whose next word is a database's or bucket's name.
func nameArgs() (dbs, buckets []string) {
	for path := range commandTree() {
		switch {
		case strings.HasPrefix(path, "db ") && path != "db preview":
			dbs = append(dbs, strings.TrimPrefix(path, "db "))
		case strings.HasPrefix(path, "bucket "):
			buckets = append(buckets, strings.TrimPrefix(path, "bucket "))
		}
	}
	for _, e := range helpEntries() {
		if len(e.words) == 2 && e.words[0] == "db" && !slices.Contains(dbs, e.words[1]) {
			dbs = append(dbs, e.words[1])
		}
		if len(e.words) == 2 && e.words[0] == "bucket" && !slices.Contains(buckets, e.words[1]) {
			buckets = append(buckets, e.words[1])
		}
	}
	noName := []string{"list", "create", "versions", "deleted", "preview", "restore-deleted"}
	dbs = slices.DeleteFunc(dbs, func(s string) bool { return slices.Contains(noName, s) })
	buckets = slices.DeleteFunc(buckets, func(s string) bool { return slices.Contains(noName, s) })
	sort.Strings(dbs)
	sort.Strings(buckets)
	return dbs, buckets
}

const globalFlags = "--json --team --yes --help"

func (a *app) completion(args []string) error {
	if len(args) != 1 {
		return &cliError{Code: exitUsage, Msg: "usage: brctl completion bash|zsh|fish", Hint: "\n" + completionHelp}
	}
	tree := commandTree()
	dbs, buckets := nameArgs()
	var keys []string
	for k := range tree {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var cmds []string // every command path
	for _, k := range keys {
		for _, w := range tree[k] {
			cmds = append(cmds, shellQuote(strings.TrimSpace(k+" "+w)))
		}
	}
	quoted := func(prefix string, ws []string) string {
		var out []string
		for _, w := range ws {
			out = append(out, shellQuote(prefix+w))
		}
		return strings.Join(out, "|")
	}
	// candidates sets $cands: the words after the command path so far.
	var cb strings.Builder
	cb.WriteString("  case \"$cmdpath\" in\n")
	for _, k := range keys {
		cb.WriteString("    " + shellQuote(k) + ") cands='" + strings.Join(tree[k], " ") + "';;\n")
	}
	cb.WriteString("  esac\n  case \"$cmdpath\" in\n")
	cb.WriteString("    " + quoted("db ", dbs) + ") cands=\"$cands $(brctl __names db 2>/dev/null)\";;\n")
	cb.WriteString("    " + quoted("bucket ", buckets) + ") cands=\"$cands $(brctl __names bucket 2>/dev/null)\";;\n")
	cb.WriteString("    'site rebuild'|'site builds') cands=\"$cands $(brctl __names bucket 2>/dev/null)\";;\n")
	cb.WriteString("    'completion') cands='bash zsh fish';;\n  esac\n")
	candidates := cb.String()
	var b strings.Builder
	switch args[0] {
	case "bash":
		b.WriteString("# brctl completion for bash: source <(brctl completion bash)\n")
		b.WriteString("_brctl_is_cmd() {\n  case \"$1\" in " + strings.Join(cmds, "|") + ") return 0;; esac\n  return 1\n}\n")
		b.WriteString(`_brctl() {
  local cur=${COMP_WORDS[COMP_CWORD]} cmdpath='' cand w i extra=0 cands=''
  for ((i=1; i<COMP_CWORD; i++)); do
    w=${COMP_WORDS[i]}
    case $w in --team) i=$((i+1)); continue;; -*) continue;; esac
    cand=${cmdpath:+$cmdpath }$w
    if [ $extra -eq 0 ] && _brctl_is_cmd "$cand"; then cmdpath=$cand; else extra=$((extra+1)); fi
  done
  if [ "${COMP_WORDS[COMP_CWORD-1]}" = --team ]; then COMPREPLY=(); return 0; fi
  case $cur in -*) COMPREPLY=($(compgen -W '` + globalFlags + `' -- "$cur")); return 0;; esac
  [ $extra -eq 0 ] || return 0
`)
		b.WriteString(candidates)
		b.WriteString("  COMPREPLY=($(compgen -W \"$cands\" -- \"$cur\"))\n}\n")
		b.WriteString("complete -o default -F _brctl brctl\n")
	case "zsh":
		b.WriteString("#compdef brctl\n# brctl completion for zsh: source <(brctl completion zsh), or save it as _brctl on your $fpath\n")
		b.WriteString("_brctl_is_cmd() {\n  case \"$1\" in " + strings.Join(cmds, "|") + ") return 0;; esac\n  return 1\n}\n")
		b.WriteString(`_brctl_complete() {
  local cur=${words[CURRENT]} cmdpath='' cand w i extra=0 cands=''
  for ((i=2; i<CURRENT; i++)); do
    w=${words[i]}
    case $w in --team) i=$((i+1)); continue;; -*) continue;; esac
    cand=${cmdpath:+$cmdpath }$w
    if [ $extra -eq 0 ] && _brctl_is_cmd "$cand"; then cmdpath=$cand; else extra=$((extra+1)); fi
  done
  [[ ${words[CURRENT-1]} == --team ]] && return 0
  case $cur in -*) compadd -- ` + globalFlags + `; return 0;; esac
  if [ $extra -ne 0 ]; then _files; return 0; fi
`)
		b.WriteString(candidates)
		b.WriteString("  compadd -- ${=cands}\n}\n")
		b.WriteString("if [ \"$funcstack[1]\" = _brctl ]; then _brctl_complete \"$@\"; else compdef _brctl_complete brctl; fi\n")
	case "fish":
		b.WriteString("# brctl completion for fish: brctl completion fish > ~/.config/fish/completions/brctl.fish\n")
		b.WriteString("function __brctl_at\n  set -l words (commandline -opc)\n  set -e words[1]\n  set -l path (string match -v -- '-*' $words)\n  test \"$path\" = \"$argv[1]\"\nend\n")
		b.WriteString("complete -c brctl -f\n")
		b.WriteString("complete -c brctl -l json -d 'machine-readable output'\n")
		b.WriteString("complete -c brctl -l team -r -d 'the team'\n")
		b.WriteString("complete -c brctl -l yes -s y -d 'skip confirmations'\n")
		b.WriteString("complete -c brctl -l help -s h -d 'help for the command'\n")
		for _, k := range keys {
			fmt.Fprintf(&b, "complete -c brctl -n \"__brctl_at %s\" -a %s\n", shellQuote(k), shellQuote(strings.Join(tree[k], " ")))
		}
		for _, d := range dbs {
			fmt.Fprintf(&b, "complete -c brctl -n \"__brctl_at %s\" -a '(brctl __names db 2>/dev/null)'\n", shellQuote("db "+d))
		}
		for _, d := range buckets {
			fmt.Fprintf(&b, "complete -c brctl -n \"__brctl_at %s\" -a '(brctl __names bucket 2>/dev/null)'\n", shellQuote("bucket "+d))
		}
		for _, d := range []string{"site rebuild", "site builds"} {
			fmt.Fprintf(&b, "complete -c brctl -n \"__brctl_at %s\" -a '(brctl __names bucket 2>/dev/null)'\n", shellQuote(d))
		}
		b.WriteString("complete -c brctl -n \"__brctl_at completion\" -a 'bash zsh fish'\n")
	default:
		return &cliError{Code: exitUsage, Msg: fmt.Sprintf("brctl completes in bash, zsh or fish, not %q", args[0]), Hint: "\n" + completionHelp}
	}
	fmt.Fprint(a.out, b.String())
	return nil
}

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// names prints the team's database or bucket names, one a line, for
// completion: fast (no retries, a short timeout) and silent on failure.
func (a *app) names(args []string) error {
	if len(args) != 1 || a.c.cfg.Token == "" {
		return nil
	}
	c := *a.c
	c.retries, c.http = -1, &http.Client{Timeout: 3 * time.Second}
	a.c = &c
	switch args[0] {
	case "db":
		dbs, err := a.databases()
		if err != nil {
			return nil
		}
		for _, d := range dbs {
			fmt.Fprintln(a.out, d.Name)
		}
	case "bucket":
		bs, err := a.buckets()
		if err != nil {
			return nil
		}
		for _, b := range bs {
			fmt.Fprintln(a.out, b.Name)
		}
	}
	return nil
}
