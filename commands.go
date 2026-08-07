// The command table: the ONE list of what `carlos` can do.
//
// Dispatch and the help text both read this table, so a command cannot be
// wired up but unlisted (`rollback` was, for months) or listed but dead
// (`canary` was). Adding a verb means adding one entry here; forgetting to
// document it is no longer possible, because the documentation IS the
// dispatch table.
//
// It is also the shape shell completion needs — a machine-readable list of
// verbs rather than prose in a string literal — which is why the table came
// before the completion work rather than after it.
package main

import (
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/ops"
	"github.com/carlosframework/platform/internal/version"
	"github.com/carlosframework/platform/internal/vet"
)

// A group is one section of the help text: the role you are acting in when
// you type the command. Order here is the order they print in, deliberately
// outermost-first — most people who run `carlos` are shipping an app, not
// standing up a box.
type group struct {
	title string
}

var (
	groupApps       = group{"Your apps — ship and run software on a CARLOS deployment"}
	groupDeployment = group{"Your deployment — stand up and administer boxes, routes and accounts"}
	groupHost       = group{"On the host — what systemd runs; rarely typed by hand"}

	groupOrder = []group{groupApps, groupDeployment, groupHost}
)

// A command is one verb of `carlos <verb>`.
//
// Exactly one entry per verb carries a run func — that entry IS the dispatch.
// An entry with run == nil is a display-only alias: a second place in the
// help text for a verb that genuinely wears two hats (see instances below).
// Aliases never dispatch, and TestEveryListedCommandDispatches asserts every
// alias names a real command, so a typo in one cannot produce a listing that
// goes nowhere.
type command struct {
	name string
	// group and summary are the help text. summary is a slice so the rare
	// command that needs two lines gets them; the renderer hangs the
	// continuations under the first.
	group   group
	summary []string
	run     func(args []string)
	// subs are the verb's own sub-verbs, for completion. They are checked
	// against what the run func actually dispatches by
	// TestDeclaredSubVerbsMatchDispatch, so this list cannot quietly rot the
	// way a hand-written one would.
	subs []string
	// hidden keeps a verb dispatchable but unlisted: help's own aliases, and
	// canary, which is still a stub and should not be advertised as if it
	// were not.
	hidden bool
}

// commands is the table. Order within a group is the order it prints.
var commands = []command{
	// Your apps.
	{name: "auth", group: groupApps, run: RunAuth,
		summary: []string{"log in, see who this terminal is, log out"},
		subs:    []string{"login", "whoami", "logout", "default"}},
	{name: "apps", group: groupApps, run: RunApps,
		summary: []string{"create | delete | restore an app name"},
		subs:    []string{"create", "delete", "restore"}},
	{name: "ship", group: groupApps, run: runShip,
		summary: []string{"publish a release of an app"}},
	{name: "promote", group: groupApps, run: runPromote,
		summary: []string{"move a version up the ladder: canary → edge → beta → stable"}},
	{name: "rollback", group: groupApps, run: runRollback,
		summary: []string{"point a channel back at an earlier version"}},
	{name: "channels", group: groupApps, run: runChannels,
		summary: []string{"show what each of an app's channels is serving"}},
	{name: "env", group: groupApps, run: RunEnv,
		summary: []string{"plain per-app config vars: set | unset | list"},
		subs:    []string{"set", "unset", "list", "environments", "exec-delivery", "sync"}},
	{name: "secrets", group: groupApps, run: RunSecrets,
		summary: []string{"sealed per-app secrets: set | unset | list | genkey"},
		subs:    []string{"set", "unset", "list", "genkey"}},
	{name: "instances", group: groupApps, run: runInstances,
		summary: []string{"an app's instances: enable | create | list | delete"},
		subs:    []string{"enable", "create", "list", "delete"}},
	{name: "ledger", group: groupApps, run: RunLedger,
		summary: []string{"open ledgers: append | head | list | publish | blob | verify"},
		subs:    []string{"append", "head", "list", "publish", "blob", "verify"}},
	{name: "vet", group: groupApps, run: vet.Run,
		summary: []string{"check a release against the platform contract"}},
	{name: "completion", group: groupApps, run: runCompletion,
		summary: []string{"print this shell's completion script: bash | zsh | fish"},
		subs:    []string{"bash", "zsh", "fish"}},

	// Your deployment.
	{name: "bootstrap", group: groupDeployment, run: host.RunBootstrap,
		summary: []string{"prepare a host: units, dirs, user"}},
	{name: "accounts", group: groupDeployment, run: RunAccounts,
		summary: []string{"the tenancy primitive: create | list | migrate"},
		subs:    []string{"create", "list", "migrate"}},
	{name: "add", group: groupDeployment, run: runAdd,
		summary: []string{"route a hostname on this box to an app"}},
	{name: "remove", group: groupDeployment, run: runRemove,
		summary: []string{"drop one of this box's routes"}},
	{name: "route", group: groupDeployment, run: runRoute,
		summary: []string{
			"repoint a route's channel or config environment, grant or",
			"revoke a capability, hibernate it, change its backing",
		}},
	// The alias: `carlos instances` with a sub-verb is an app-owner act
	// through the console API (listed above), while bare `carlos instances`
	// reads THIS box's registry off local disk. One word, two roles — an
	// operator scanning the deployment section should find it there.
	{name: "instances", group: groupDeployment,
		summary: []string{"with no sub-verb: list THIS box's registry routes"}},
	{name: "release-keygen", group: groupDeployment, run: runKeygen,
		summary: []string{"mint the root signing key, or a scoped signing key"}},
	{name: "status", group: groupDeployment, run: RunStatus,
		summary: []string{"-live: what every box last reported; -dry-run: leak check"}},

	// On the host.
	{name: "edge", group: groupHost, run: edge.Run,
		summary: []string{"the mesh front door (router)"}},
	{name: "agent", group: groupHost, run: host.RunAgent,
		summary: []string{"edge + activator + release adoption for this host"}},
	{name: "adopt", group: groupHost, run: host.RunAdopt,
		summary: []string{"one release-adoption pass (the hourly timer's verb)"}},
	{name: "ops", group: groupHost, run: ops.Run,
		summary: []string{"box operations: litestream | restore-verify"},
		subs:    []string{"litestream", "restore-verify"}},
	{name: "version", group: groupHost, run: runVersion,
		summary: []string{"print the build id"}},
}

// The verbs that dispatch but do not print. They are appended rather than
// written into the literal above because help's cannot live there: runHelp
// prints the table, and Go rejects a package-level variable whose
// initializer reaches itself through a function call.
func init() {
	commands = append(commands,
		command{name: "help", hidden: true, run: runHelp},
		command{name: "-h", hidden: true, run: runHelp},
		command{name: "--help", hidden: true, run: runHelp},
		// The machine interface the completion scripts call. Hidden because
		// it answers shells, not people.
		command{name: "__complete", hidden: true, run: runComplete},
		command{name: "canary", hidden: true, run: func([]string) {
			log.Fatal("not implemented: canary")
		}},
	)
}

func runVersion(args []string) { fmt.Printf("carlos %s\n", version.Build) }

// runHelp answers an explicit request for help, which is not an error: it
// prints on stdout and exits 0, so `carlos help | less` works. A bare
// `carlos` still fails (stderr, exit 2) — that one is a usage mistake.
func runHelp(args []string) { usage(stdout) }

// lookup finds the entry that dispatches verb, skipping display-only
// aliases. Returns nil for an unknown verb.
func lookup(verb string) *command {
	for i := range commands {
		if commands[i].name == verb && commands[i].run != nil {
			return &commands[i]
		}
	}
	return nil
}

// usage prints the command list, grouped by the role you are in when you
// type the command. The one-liners are deliberately thin — every command
// prints its own full usage (bare, or with -h), and that is where the detail
// belongs. A flat alphabetical list of every verb with its caveats inline
// was the previous shape, and it read as a wall rather than as an offer of
// what to do next.
func usage(w io.Writer) {
	fmt.Fprint(w, `usage: carlos <command> [flags]

One binary, three roles. "carlos <command> -h" prints a command's own flags.
`)
	// One name column across every group, sized to the longest listed name,
	// so adding a longer verb reflows the whole table instead of leaving one
	// section misaligned.
	width := 0
	for _, c := range commands {
		if !c.hidden && len(c.name) > width {
			width = len(c.name)
		}
	}
	for _, g := range groupOrder {
		fmt.Fprintf(w, "\n%s\n", g.title)
		for _, c := range commands {
			if c.hidden || c.group != g {
				continue
			}
			fmt.Fprintf(w, "  %-*s  %s\n", width, c.name, c.summary[0])
			// Continuations hang one space past the summary column, so a
			// wrapped line reads as continuation rather than as a new verb.
			for _, line := range c.summary[1:] {
				fmt.Fprintf(w, "  %s   %s\n", strings.Repeat(" ", width), line)
			}
		}
	}
}
