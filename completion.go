// Shell completion, driven by the command table in commands.go.
//
// The shell scripts below are deliberately dumb: each one collects the words
// typed so far and asks the binary what could come next, via the hidden
// `carlos __complete` verb. Nothing about the command set is baked into
// them, so a new verb completes the moment it is in the table — an installed
// completion script never goes stale, and never needs regenerating.
//
// __complete answers from the table alone: no config, no credentials, no
// network. Tab is therefore instant and works on a box with no login, and a
// broken or expired session can never turn a keypress into an error in the
// middle of someone's command line. Completing values that only the console
// or the registry knows (an app name, a route's host) is a later, and
// deliberately separate, decision.
package main

import (
	"fmt"
	"os"
	"strings"
)

const completionUsage = `usage: carlos completion <bash|zsh|fish>

Print a completion script for this shell. It asks the binary what to
complete, so it never needs regenerating as commands change.

  bash   carlos completion bash > /etc/bash_completion.d/carlos
          (or, per-user: source <(carlos completion bash) in ~/.bashrc)
  zsh    carlos completion zsh > "${fpath[1]}/_carlos"
  fish   carlos completion fish > ~/.config/fish/completions/carlos.fish
`

// runCompletion prints the completion script for one shell.
func runCompletion(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, completionUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "bash":
		fmt.Fprint(stdout, bashCompletion)
	case "zsh":
		fmt.Fprint(stdout, zshCompletion)
	case "fish":
		fmt.Fprint(stdout, fishCompletion)
	default:
		fmt.Fprint(os.Stderr, completionUsage)
		os.Exit(1)
	}
}

// runComplete is the machine interface the scripts call: every word after
// the binary name, the last being the (possibly empty) word under the
// cursor. It prints one candidate per line and always exits 0 — a
// completion helper that fails loudly, or at all, corrupts the line the user
// is typing.
func runComplete(args []string) {
	for _, c := range complete(args) {
		fmt.Fprintln(stdout, c)
	}
}

// complete returns the candidates for words, which is the command line minus
// the binary name. The last word is the prefix being completed; everything
// before it is context.
func complete(words []string) []string {
	if len(words) == 0 {
		words = []string{""}
	}
	prefix := words[len(words)-1]
	context := words[:len(words)-1]

	switch len(context) {
	case 0:
		return matching(listedNames(), prefix)
	case 1:
		// A verb is typed; offer its sub-verbs. A verb with none (ship,
		// route, edge) returns nothing, which leaves the shell free to fall
		// back to filenames — the right answer for `carlos ship <TAB>`.
		c := lookup(context[0])
		if c == nil {
			return nil
		}
		return matching(c.subs, prefix)
	}
	// Past the sub-verb, completion would have to know each command's flags,
	// which today live inside each run func's own FlagSet. Offering nothing
	// is the honest answer until they are reachable from here.
	return nil
}

// listedNames is every verb worth offering: the ones the help text lists,
// deduped, since a display-only alias names a verb already in the list.
// Hidden verbs are dispatchable but not offered — __complete is machinery,
// and canary is a stub nobody should be nudged toward.
func listedNames() []string {
	var names []string
	seen := map[string]bool{}
	for _, c := range commands {
		if c.hidden || seen[c.name] {
			continue
		}
		seen[c.name] = true
		names = append(names, c.name)
	}
	return names
}

// matching keeps the candidates that extend prefix, in table order.
func matching(candidates []string, prefix string) []string {
	var out []string
	for _, c := range candidates {
		if strings.HasPrefix(c, prefix) {
			out = append(out, c)
		}
	}
	return out
}

// The scripts. Each passes the words typed so far to __complete and offers
// whatever comes back, falling back to filename completion when nothing
// does — `carlos ship -app x <TAB>` should still offer the files to ship.

const bashCompletion = `# carlos completion for bash. Install with:
#   carlos completion bash > /etc/bash_completion.d/carlos
# or, per-user, add to ~/.bashrc:
#   source <(carlos completion bash)
_carlos() {
    local IFS=$'\n'
    local candidates
    candidates=$("${COMP_WORDS[0]}" __complete "${COMP_WORDS[@]:1}" 2>/dev/null)
    COMPREPLY=($(compgen -W "${candidates}" -- "${COMP_WORDS[COMP_CWORD]}"))
}
# -o default falls back to filenames when carlos offers nothing.
complete -o default -F _carlos carlos
`

const zshCompletion = `#compdef carlos
# carlos completion for zsh. Install with:
#   carlos completion zsh > "${fpath[1]}/_carlos"
# then restart the shell (or run: compinit).
_carlos() {
    local -a candidates
    candidates=("${(@f)$("${words[1]}" __complete "${(@)words[2,CURRENT]}" 2>/dev/null)}")
    if [[ -n "${candidates[*]}" ]]; then
        compadd -- "${candidates[@]}"
    else
        _files
    fi
}
compdef _carlos carlos
`

const fishCompletion = `# carlos completion for fish. Install with:
#   carlos completion fish > ~/.config/fish/completions/carlos.fish
function __carlos_complete
    set -l tokens (commandline -opc)
    set -e tokens[1]
    command carlos __complete $tokens (commandline -ct) 2>/dev/null
end
# First word: verbs only, no filenames. After that, offer whatever carlos
# knows alongside fish's own file completion, which "carlos ship" needs.
complete -c carlos -f -n __fish_is_first_arg -a '(__carlos_complete)'
complete -c carlos -n 'not __fish_is_first_arg' -a '(__carlos_complete)'
`
