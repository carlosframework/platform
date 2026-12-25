// carlos is the CARLOS platform binary: edge, host agent, and operator CLI
// in one artifact, selected by subcommand.
package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"runtime"
	"strings"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/rootaws"
)

func main() {
	runtime.KeepAlive(execsandbox.ProtocolMarker)
	// The placement shim (internal/cgroup, #272) must run before anything
	// else touches the environment or the logger: a shim process carries
	// none of the tenant's settings and exits from inside this call.
	cgroup.RunShimIfRequested()
	rootaws.ScrubEnvironment()
	// Failure is reported through log.Fatal everywhere in this binary, so
	// the logger is where the "this went wrong" colour goes — once, rather
	// than at a few hundred call sites. Off unless stderr is a terminal, so
	// journald and CI logs see exactly what they saw before.
	log.SetOutput(newErrorWriter(os.Stderr))
	code := 2
	if len(os.Args) < 2 {
		usage(os.Stderr)
	} else if code = runCommand(os.Args[1:]); code == 0 {
		return
	}
	os.Exit(code)
}

// runCommand walks the command tree with args and returns main's exit
// status. After a verb that ran to success it is 0, following the
// once-a-day newer-release hint (#161). A verb that fails never gets the
// hint, so a broken command is never followed by an upsell: most exit
// through log.Fatal before Dispatch returns, and one that returns its
// error (commandFailed) ends with exitStatus's. Paths through a
// NoUpdateHint node skip the hint (maybeUpdateHint).
func runCommand(args []string) int {
	path := clireg.Dispatch(commandRoot(), args)
	if failed.err != nil {
		return exitStatus(failed.path, failed.err)
	}
	maybeUpdateHint(path)
	return 0
}

// failed is the error a command handed to commandFailed, with the words
// it ran under; runCommand ends the binary with it.
var failed struct {
	path []string
	err  error
}

// commandFailed is the command tree root's OnError: the error path for
// commands that return their errors rather than exit (the code-health
// rule, AGENTS.md "Writing Go here"). It keeps the error for runCommand.
// A branch's Fallback, which returns nothing, may call it too.
func commandFailed(path []string, err error) {
	failed.path, failed.err = path, err
}

// exitError ends the binary with its code, printing err as log.Print
// would, or nothing for a nil err: for an error whose text is its own
// (a usage), or one the command has already printed.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("exit status %d", e.code)
	}
	return e.err.Error()
}

func (e *exitError) Unwrap() error { return e.err }

// exitStatus prints a failed command's error and returns its exit status:
// an exitError's own code, or 1 after "carlos <words>: <err>", which is
// what log.Fatalf with that text prints.
func exitStatus(path []string, err error) int {
	var ee *exitError
	if errors.As(err, &ee) {
		if ee.err != nil {
			log.Print(ee.err)
		}
		return ee.code
	}
	log.Printf("carlos %s: %v", strings.Join(path, " "), err)
	return 1
}

// usage prints the top-level command list, grouped by the role you are in
// when you type the command: shipping your own app, standing up and
// administering a deployment, or the verbs a host runs on itself. The
// one-liners here are deliberately thin — every command prints its own full
// usage (bare, or with -h), and that is where the detail belongs. A flat
// alphabetical list of every verb with every caveat inline was the previous
// shape, and it read as a wall rather than as an offer of what to do next.
// moveUsageLine is the move verb's line of the usage (MV-N363), one literal
// so the copy gate reads it whole. It prints wrapped like its neighbours.
const moveUsageLine = "move an instance to another region: status | cut | abort | resolve --retry (operators; off unless the console enables it)"

func moveUsageWrapped() string {
	return strings.Replace(moveUsageLine, "abort | ", "abort |\n                   ", 1)
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `usage: carlos <command> [flags]

One binary, three roles. "carlos <command> -h" prints a command's own
flags; --app, the flag on nearly every app verb, shortens to -a.

Your apps — ship and run software on a CARLOS deployment
  auth            log in, see who this terminal is, log out
  config          edit .carlos/config: "config destinations" lists, adds,
                   changes and removes the named places -d deploys to
  apps            create | place | delete | restore an app name — --place
                   fleet/<f> claims and places in one step, and "apps place"
                   repoints an app's routes and instances onto a customer
                   fleet or back to ""
  deploy          put a build live: ship it, promote it and wait until the
                   URL serves it. Use this unless you need the steps apart
  canary          the same, onto a host and channel of this branch's own, so
                   nothing the app already serves changes: deploy | ls | rm
  ship            upload a release without putting it live; --label and
                   --notes name it, and --version is optional once a version
                   target is set
  promote         move a shipped version onto one of the app's own channels —
                   the channel is optional when the app has only one
                   ("carlos channels" lists them; "carlos pipeline" orders them)
  devbox          publish a dev server or a folder as a link on this devbox
  restart         cycle an app's instances — no new version, no config change;
                   --host or --environment narrows it, --dry-run names the set
  db              read a copy of an instance's database, restored from its
                   replica: pull (save it) | query (one read-only query)
  run             run one of your app's commands against one instance, as that instance
  console         open the console process your app's manifest declares, on one instance, in a terminal session
  schedule        recurring or one-shot work per app: ls | set | rm | run
  store           object storage: create | status | apply | approvals | approve | decline | grant | rotate
  relay           the platform STUN/TURN relay: serve (what the unit runs)
                   and keygen (mint a region master)
  email           tenant email sending: enable | domains add | status | test |
                   credentials create/list/revoke | rotate | pause | resume
  rollback        point a channel back at an earlier version
  channels        show what each of an app's channels is serving
  pipeline        show or shape an app's release channels
  releases        every version shipped, newest first, with labels and tags
  version target  the semver ship counts iterations under: print it, or set
                   it — "carlos version target --app <a> 0.5.0"
  env             plain per-app config vars: set | unset | list
  secrets         sealed per-app secrets: set | unset | list | genkey
  instances       an app's instances: enable | create | list | delete |
                   set-upstreams | set-channel | set-assets | set-pages — set-channel is
                   the only door onto which channel a route follows
  sidecars        a process nothing dials, one per enrolled member: enable |
                   create | ls | wake | rm | logs
  steering        opt an instance into DNS latency steering, or back off —
                   --app <a> --host <h> latency|off (shared pool only, v1)
  routes          an app's routes and what each is bound to: upstream,
                   channel, config environment, status
  domains         a customer's own hostname attached to an app's route:
                   attach | detach | list
  features        an app's own feature flags, stored and served by the
                   platform, never interpreted: set | list
  assets          the copies servers keep of an app's asset files: purge | status
  gate            a shared password in front of an app's hostnames
  ratelimit       per-client limits on an app's instances
  logs            an app's merged log timeline: its own output plus platform
                   events (wakes, restarts, failures); -f follows live
  errors          error groups for an app: log lines at the set level plus
                   500s the edge saw
  availability    requests an app's instances could not answer (502/503/504),
                   grouped by cause, plus failed wakes and exits
  analytics       an app's page views and visitors from a terminal, counted at
                   the edge as it serves your app
  protection      show or set whether protection only records on this app
  geo             what the platform's GeoIP database says about an address
  explain         what a reference code from a page the edge answered says
  ledger          open ledgers: append | head | list | publish | blob | verify
  vet             check a release against the platform contract
  update          update this carlos binary to the latest release (or name
                   the brew/apt command when a package manager owns it);
                   -y skips the prompt, terminal still required
  skills          the platform's published agent skills: list them, or print one —
                   "carlos skills getting-started" pipes the recipe to an agent

Services your app can use — the platform runs these, so look here before adding your own
  PDFs            turn HTML or Office files into PDFs, or merge PDFs, with an
                   HTTP request from your app. There is no command for it:
                   https://carlosframework.com/docs/pdfs
  media           convert an uploaded video or audio file so it plays in
                   browsers: convert | status
  store scan      check the files people upload for viruses: request | status
  Guides to these and the rest: https://carlosframework.com/docs

Your deployment — stand up and administer boxes, routes and accounts
  bootstrap       prepare a host: units, dirs, user
  accounts        the tenancy primitive: create | list | migrate
  billing         billing problems, house accounts: problems | close | house
  fleets          account-owned groups of remote boxes that dial this
                   console: create | add-box | rotate-token | tag-box |
                   detach-box | ls — box tokens print exactly once, at mint
                   or rotate, and a compromised box needs detach-box, not
                   rotate-token
  link            `+linkUsageWrapped()+`
  links           `+copyLinksUsageLine+`
  services        credentials a SERVER holds, not a person: create | ls |
                   rotate | revoke, owner-only and closed to service
                   credentials themselves — secrets print exactly once, and
                   a compromised one needs revoke, not rotate
  platform        `+cliPlatformCopyHelpLine+`
  add             route a hostname on this box to an app
  remove          drop one of this box's routes
  route           repoint a route's channel or config environment, grant or
                   revoke a capability, hibernate it, change its backing
  instances       with no sub-verb: list THIS box's registry routes
  release-keygen  mint the root signing key, or a scoped signing key
  proof           dev proofs a box requires before adopting: keygen | get | put
  economics       bill: record the month's AWS bill; backhaul: what region
                   edges cost us this period
  status          --live: what every box last reported; --dry-run: leak check
  operator        look up people, accounts and activity across the platform
  move            `+moveUsageWrapped()+`

On the host — what systemd runs; rarely typed by hand
  edge            the mesh front door (router)
  agent           edge + activator + release adoption for this host
  adopt           one release-adoption pass (the hourly timer's verb)
  ops             box operations: litestream | restore-verify
  system          platform self-update: update | status | rollback (apply is the
                   root oneshot); antivirus: deployment-wide object scanning
  version         print the build id`)
}
