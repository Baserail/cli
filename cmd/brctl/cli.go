package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Exit codes: scripts can tell why brctl failed without reading the message.
const (
	exitOK       = 0
	exitError    = 1 // anything else, including a declined confirmation
	exitUsage    = 2 // wrong arguments or flags, or invalid input the API refused (400, 422)
	exitAuth     = 3 // not logged in, token refused (401), or not allowed (403)
	exitNotFound = 4 // no such database, bucket, key, member... (404)
	exitConflict = 5 // clashes with the current state (409, 412): a name taken, a change already running
	exitServer   = 6 // Baserail or the network failed (5xx, 429, no answer): safe to try again
)

const exitCodesHelp = `Exit codes:
  0  done
  1  other errors (and a confirmation answered no)
  2  usage: wrong arguments or flags, or input the API refused
  3  auth: not logged in, the token was refused, or it may not do that
  4  not found: no database, bucket, key or member by that name
  5  conflict: it clashes with the current state (a name taken, a change already running)
  6  server or network: Baserail or the connection failed; safe to try again
`

// cliError is an error with an exit code and what to do next.
type cliError struct {
	Code int
	Msg  string
	Hint string // the next step: a command to run, a setting to check
	err  error
}

func (e *cliError) Error() string { return e.Msg }
func (e *cliError) Unwrap() error { return e.err }

func usageErr(format string, args ...any) error {
	return &cliError{Code: exitUsage, Msg: fmt.Sprintf(format, args...)}
}

func notFoundErr(hint, format string, args ...any) error {
	return &cliError{Code: exitNotFound, Msg: fmt.Sprintf(format, args...), Hint: hint}
}

// classify gives any error its exit code and a next step. cmd is the
// command being run, e.g. "db create", for help hints.
func classify(err error, cmd string) *cliError {
	var ce *cliError
	if errors.As(err, &ce) {
		if ce.Code == exitUsage && ce.Hint == "" && cmd != "" {
			ce.Hint = "brctl " + cmd + " --help shows how to use it"
		}
		return ce
	}
	var ae *apiError
	if errors.As(err, &ae) {
		ce := apiCLIError(ae)
		ce.Msg, ce.err = err.Error(), err // keep any context wrapped around it
		return ce
	}
	var ne *networkError
	if errors.As(err, &ne) {
		return &cliError{Code: exitServer, Msg: ne.Error(), err: err,
			Hint: "check your connection, or the API address: brctl login --api URL, or BASERAIL_API (now " + ne.api + ")"}
	}
	msg := err.Error()
	for _, p := range []string{"flag provided but not defined", "flag needs an argument", "invalid value", "invalid boolean"} {
		if strings.HasPrefix(msg, p) {
			hint := ""
			if cmd != "" {
				hint = "brctl " + cmd + " --help lists its flags"
			}
			return &cliError{Code: exitUsage, Msg: msg, Hint: hint, err: err}
		}
	}
	return &cliError{Code: exitError, Msg: msg, err: err}
}

func apiCLIError(ae *apiError) *cliError {
	e := &cliError{Msg: ae.Error(), err: ae}
	switch {
	case ae.Status == http.StatusUnauthorized:
		e.Code, e.Hint = exitAuth, "your token is missing, expired or revoked: run brctl login with a new one (Account → API tokens), or set BASERAIL_TOKEN"
	case ae.Status == http.StatusForbidden:
		e.Code, e.Hint = exitAuth, "this token or your role may not do that: brctl token shows what it may do; a team owner can change your role"
	case ae.Status == http.StatusNotFound || ae.Status == http.StatusGone:
		e.Code, e.Hint = exitNotFound, "check the name or id; brctl db list and brctl bucket list show what your team has"
	case ae.Status == http.StatusConflict || ae.Status == http.StatusPreconditionFailed:
		e.Code, e.Hint = exitConflict, "it clashes with the current state: brctl db show NAME says what's going on; wait for a running change to finish, or pick another name"
	case ae.Status == http.StatusTooManyRequests:
		e.Code, e.Hint = exitServer, "too many requests: wait a minute and try again"
	case ae.Status == http.StatusPaymentRequired:
		e.Code, e.Hint = exitError, "check the team's balance and plan in the console (Billing)"
	case ae.Status == http.StatusBadRequest || ae.Status == http.StatusUnprocessableEntity:
		e.Code = exitUsage
	case ae.Status >= 500:
		e.Code, e.Hint = exitServer, "Baserail had a problem; try again in a minute. If it keeps happening, email support with the command you ran"
	default:
		e.Code = exitError
	}
	return e
}

// networkError: the API didn't answer.
type networkError struct {
	api string
	err error
}

func (e *networkError) Error() string {
	var dns *net.DNSError
	if errors.As(e.err, &dns) {
		return fmt.Sprintf("couldn't find %s (%s)", e.api, dns.Err)
	}
	return fmt.Sprintf("couldn't reach %s: %v", e.api, e.err)
}
func (e *networkError) Unwrap() error { return e.err }

// report writes err to w, as text or (with --json) as a JSON object, and
// returns the exit code.
func report(w io.Writer, err error, asJSON bool, cmd string) int {
	if err == nil {
		return exitOK
	}
	ce := classify(err, cmd)
	if asJSON {
		body := map[string]any{"code": ce.Code, "message": ce.Msg}
		if ce.Hint != "" {
			body["hint"] = ce.Hint
		}
		var ae *apiError
		if errors.As(err, &ae) {
			body["status"] = ae.Status
		}
		b, _ := json.Marshal(map[string]any{"error": body})
		fmt.Fprintln(w, string(b))
		return ce.Code
	}
	fmt.Fprintln(w, "error:", ce.Msg)
	if ce.Hint != "" {
		fmt.Fprintln(w, "  next:", ce.Hint)
	}
	return ce.Code
}

// splitFlags extracts known --flags from anywhere in args (before a bare
// "--"), returning the remaining positionals. Go's flag package stops at
// the first positional, which breaks commands shaped like
// `brctl db propose NAME "SQL" --wait`. valueFlags and boolFlags name the
// flags to pull out; unknown --flags are an error.
func splitFlags(args []string, valueFlags, boolFlags map[string]bool) (vals map[string]string, bools map[string]bool, pos []string, err error) {
	vals = map[string]string{}
	bools = map[string]bool{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "--") {
			pos = append(pos, arg)
			continue
		}
		name, val, hasEq := strings.Cut(arg[2:], "=")
		switch {
		case boolFlags[name]:
			if hasEq {
				b, perr := strconv.ParseBool(val)
				if perr != nil {
					return nil, nil, nil, usageErr("invalid value %q for --%s", val, name)
				}
				bools[name] = b
			} else {
				bools[name] = true
			}
		case valueFlags[name]:
			if !hasEq {
				if i+1 >= len(args) {
					return nil, nil, nil, usageErr("--%s needs a value", name)
				}
				i++
				val = args[i]
			}
			vals[name] = val
		default:
			return nil, nil, nil, usageErr("unknown flag --%s", name)
		}
	}
	return vals, bools, pos, nil
}

// newFlags makes a command's flag set: quiet (brctl reports the error), and
// help is handled before any command runs.
func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs
}

// ---- confirmation ----

// confirm asks before something that can't be undone. --yes skips it; with
// no terminal to ask on, brctl refuses rather than guess. want, when set,
// must be typed back (a database's name); otherwise y or yes will do.
func (a *app) confirm(args []string, what, want string) error {
	if a.yes || hasFlag(args, "--yes") || hasFlag(args, "-y") {
		return nil
	}
	if !a.interactive {
		return &cliError{Code: exitUsage, Msg: what + "; brctl won't do that without confirmation",
			Hint: "add --yes to confirm (no terminal to ask on)"}
	}
	if want != "" {
		fmt.Fprintf(a.errOut, "%s.\nType %s to confirm: ", what, want)
	} else {
		fmt.Fprintf(a.errOut, "%s.\nContinue? [y/N] ", what)
	}
	line, _ := a.reader().ReadString('\n')
	line = strings.TrimSpace(line)
	ok := line == want
	if want == "" {
		ok = strings.EqualFold(line, "y") || strings.EqualFold(line, "yes")
	}
	if !ok {
		return &cliError{Code: exitError, Msg: "not confirmed; nothing changed"}
	}
	return nil
}

func (a *app) reader() *bufio.Reader {
	if a.inReader == nil {
		in := a.in
		if in == nil {
			in = os.Stdin
		}
		a.inReader = bufio.NewReader(in)
	}
	return a.inReader
}

// isTerminal: stdin is a person rather than a pipe or CI.
func isTerminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// ---- output ----

// done prints a mutating command's result: v as JSON with --json, the
// sentence otherwise.
func (a *app) done(v any, format string, args ...any) error {
	if a.json {
		return a.printJSON(v)
	}
	fmt.Fprintf(a.out, format, args...)
	if !strings.HasSuffix(format, "\n") {
		fmt.Fprintln(a.out)
	}
	return nil
}

// ---- help ----

// helpEntry is one command in the usage text, with its continuation lines.
type helpEntry struct {
	words []string // the command's words, e.g. [db create]
	text  string
}

// aliases are the other names brctl answers to, for help and completion.
var aliases = map[string]string{
	"dbs": "db", "databases": "db", "buckets": "bucket", "storage": "bucket", "sites": "site", "sandboxes": "sandbox",
	"whoami": "token", "ls": "list", "rm": "delete", "get": "show", "uri": "url", "previews": "preview",
	"mark": "mark-deploy", "projects": "project", "envs": "env", "environment": "env", "environments": "env",
	"deploys": "deploy", "deployment": "deploy", "deployments": "deploy", "put": "upload", "new": "create", "claim": "keep", "up": "create", "down": "delete",
}

func alias(w string) string {
	if a, ok := aliases[w]; ok {
		return a
	}
	return w
}

func helpEntries() []helpEntry {
	var out []helpEntry
	for _, line := range strings.Split(usage, "\n") {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "brctl "):
			var words []string
			cmdPart, _, _ := strings.Cut(trimmed, "  ") // two spaces before the description
			for _, w := range strings.Fields(cmdPart)[1:] {
				if w == "" || strings.ToLower(w) != w || strings.ContainsAny(w, "[]()|\"{") || strings.HasPrefix(w, "-") {
					break
				}
				words = append(words, w)
			}
			out = append(out, helpEntry{words: words, text: line})
		case trimmed != "" && len(out) > 0 && strings.HasPrefix(line, "      ") && out[len(out)-1].text != "":
			out[len(out)-1].text += "\n" + line
		case trimmed == "" && len(out) > 0:
			out = append(out, helpEntry{}) // a blank line ends the entry
		}
	}
	return slices.DeleteFunc(out, func(e helpEntry) bool { return e.text == "" })
}

func hasPrefixWords(words, prefix []string) bool {
	return len(words) >= len(prefix) && slices.Equal(words[:len(prefix)], prefix)
}

// helpPath finds the longest command named by args' leading words.
func helpPath(entries []helpEntry, args []string) []string {
	var path []string
	for _, w := range args {
		if strings.HasPrefix(w, "-") || w == "help" {
			continue
		}
		cand := append(slices.Clone(path), alias(w))
		found := false
		for _, e := range entries {
			if hasPrefixWords(e.words, cand) {
				found = true
				break
			}
		}
		if !found {
			break
		}
		path = cand
	}
	return path
}

// help prints the commands under the path args name, or everything.
func (a *app) help(args []string) error {
	entries := helpEntries()
	path := helpPath(entries, args)
	if len(path) == 0 {
		for _, w := range args {
			if !strings.HasPrefix(w, "-") && w != "help" {
				return usageErr("unknown command %q", w)
			}
		}
		fmt.Fprint(a.out, usage)
		return nil
	}
	fmt.Fprintf(a.out, "brctl %s\n\n", strings.Join(path, " "))
	for _, e := range entries {
		if hasPrefixWords(e.words, path) {
			fmt.Fprintln(a.out, e.text)
		}
	}
	fmt.Fprint(a.out, "\n"+globalHelp)
	return nil
}

// wantsHelp: -h or --help anywhere (before --), or help as the first or
// second word (brctl help db, brctl db help).
func wantsHelp(args []string) bool {
	for i, w := range args {
		if w == "--" {
			return false
		}
		if w == "-h" || w == "--help" || (w == "help" && i < 2) {
			return true
		}
	}
	return false
}
