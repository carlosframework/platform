// The `carlos env` and `carlos secrets` verbs: per-app config, backed by
// internal/appconfig. Dispatch shape mirrors RunAccounts/RunAuth (accounts.go,
// auth.go) — a flat switch on the first arg.
package main

import (
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/mattn/go-isatty"
)

// restartAnswer is what one config write can be said to have left behind
// on the box, and it exists to keep THREE outcomes apart where a bool or an
// empty slice would keep two.
//
// A nil *restartAnswer means "no claim was made" — an older console that
// does not send the field, or a direct-mode run with no registry anywhere
// near it. Nothing is printed: silence about a question nobody was in a
// position to ask is honest, where a "could not check" line printed on
// every laptop-side `env set` would be noise that teaches people to skip
// the line that matters.
//
// known == false means the opposite: someone WAS in a position to look and
// could not. That gets said out loud. Conflating it with "all clear" is
// discussion #16's bug, and reproducing it inside the fix would be a poor
// joke.
type restartAnswer struct {
	known   bool
	pending appconfig.RestartPending
	// The console's classifier buckets, when it sent any (restartFromAPI).
	// Direct mode leaves them empty and prints the legacy notice.
	self, yours, starting []apiConfigReachHost
	unseen                []string
	unresolved            []apiConfigReachHost
}

// buckets reports whether the answer carries the classifier's buckets, in
// which case they are printed in place of pending.Hosts.
func (a *restartAnswer) buckets() bool {
	return len(a.self) > 0 || len(a.yours) > 0 || len(a.starting) > 0 || len(a.unseen) > 0 || len(a.unresolved) > 0
}

// restartFromAPI converts the console's answer, preserving the nil case.
func restartFromAPI(r *apiConfigRestart) *restartAnswer {
	if r == nil {
		return nil
	}
	out := &restartAnswer{known: r.Known}
	out.pending.Unresolved = r.Unresolved
	for _, h := range r.Hosts {
		out.pending.Hosts = append(out.pending.Hosts, appconfig.RestartHost{Host: h.Host, Unit: h.Unit})
	}
	out.pending.Undelivered = r.Undelivered
	for _, b := range r.Blocked {
		out.pending.Blocked = append(out.pending.Blocked, appconfig.BlockedHost{Host: b.Host, Reason: b.Reason})
	}
	out.self, out.yours, out.starting, out.unseen = r.Self, r.Yours, r.Starting, r.Unseen
	out.unresolved = r.UnresolvedRoutes
	return out
}

// localRestartAnswer is the direct-mode (on-box, CARLOS_DEPLOYMENT_BUCKET)
// half: the same question asked of this box's own registry file.
//
// A registry that is not THERE returns nil rather than known:false. Direct
// mode is equally the mode an operator runs from a laptop against the
// bucket, where no registry exists, none is expected, and there is no box
// in the picture to have routes on. A registry that exists but will not
// open or list is the other thing entirely — a box that should be able to
// answer and cannot — and that one says so.
//
// Deliberately os.Stat before registry.Open: Open CREATES an empty database
// at a path that has none (see SyncExec's own note on this), so opening
// optimistically would answer "no routes, nothing to restart" with complete
// confidence, having just minted the empty file it read that from.
func localRestartAnswer(ctx context.Context, s release.Store, regPath, acct, app, env string, keys []string) *restartAnswer {
	path := regPath
	if _, err := os.Stat(path); err != nil {
		return nil
	}
	reg, err := registry.Open(path)
	if err != nil {
		return &restartAnswer{}
	}
	defer reg.Close()
	routes, err := reg.List()
	if err != nil {
		return &restartAnswer{}
	}
	return &restartAnswer{known: true, pending: appconfig.AwaitingRestart(ctx, s, routes, acct, app, env, keys)}
}

// printRestartNotice writes the line discussion #16 was filed for: the
// config write landed, and here is what is still running without it.
//
// One renderer for all four writing verbs (env set/unset, secrets
// set/unset) and both modes, because the thing being reported is a property
// of the write rather than of the verb — and because four hand-written
// variants of one sentence is how they end up disagreeing about which
// routes count.
func printRestartNotice(w io.Writer, app string, a *restartAnswer) {
	if a == nil {
		return
	}
	c := colorFor(w)
	if !a.known {
		fmt.Fprintf(w, "%s %s\n", c.warn("note:"), restartCopyUnknown)
		return
	}
	if a.pending.Empty() && !a.buckets() {
		return
	}
	// A console that sent buckets has said everything Hosts says, and more
	// precisely, so Hosts is not printed again. A legacy host no bucket
	// names (a route the classifier sent elsewhere, such as an addr route
	// whose config file name collides) is still printed the old way, so a
	// newer console never makes a host vanish from the notice.
	named, unresolved := map[string]bool{}, map[string]bool{}
	if a.buckets() {
		for _, h := range a.self {
			named[h.Host] = true
			fmt.Fprintf(w, "%s %s\n", c.warn("note:"), fmt.Sprintf(restartCopySelf, h.Host))
		}
		for _, h := range a.yours {
			named[h.Host] = true
			line := fmt.Sprintf(restartCopyPlain, h.Host)
			if h.How == string(appconfig.ReachHowSidecar) {
				line = fmt.Sprintf(restartCopyYoursSidecar, h.Host)
			}
			fmt.Fprintf(w, "%s %s\n", c.warn("note:"), line)
		}
		for _, h := range a.starting {
			named[h.Host] = true
			line := fmt.Sprintf(restartCopyStarting, h.Host)
			if h.Why == string(appconfig.ReachWhyAsleep) {
				line = fmt.Sprintf(restartCopyAsleep, h.Host)
			}
			fmt.Fprintf(w, "%s %s\n", c.warn("note:"), line)
		}
		for _, h := range a.unseen {
			named[h] = true
			fmt.Fprintf(w, "%s %s\n", c.warn("note:"), fmt.Sprintf(restartCopyUnseen, h))
		}
		// The classifier's whole Unresolved bucket. Its hosts are named,
		// so neither a legacy Hosts line nor a legacy Unresolved line for
		// the same host is printed below.
		for _, h := range a.unresolved {
			named[h.Host] = true
			unresolved[h.Host] = true
			fmt.Fprintf(w, "%s %s\n", c.warn("note:"), fmt.Sprintf(restartCopyCouldNotWorkOut, h.Host))
		}
	}
	for _, h := range a.pending.Hosts {
		if named[h.Host] {
			continue
		}
		line := fmt.Sprintf(restartCopyPlain, h.Host)
		if h.Unit != "" {
			line = fmt.Sprintf(restartCopyUnit, h.Host, app, h.Unit)
		}
		fmt.Fprintf(w, "%s %s\n", c.warn("note:"), line)
	}
	for _, h := range a.pending.Unresolved {
		if unresolved[h] {
			continue
		}
		fmt.Fprintf(w, "%s %s\n", c.warn("note:"), fmt.Sprintf(restartCopyUnresolved, h))
	}
	for _, h := range a.pending.Undelivered {
		fmt.Fprintf(w, "%s %s\n", c.warn("note:"), fmt.Sprintf(restartCopyUndelivered, h, app))
	}
	for _, b := range a.pending.Blocked {
		fmt.Fprintf(w, "%s %s\n", c.warn("note:"), fmt.Sprintf(restartCopyBlocked, b.Host, b.Reason))
	}
	// Once, under the list, rather than on every line: the caveat is about
	// the LIST — what this box could see — so repeating it per host would be
	// three copies of one sentence saying nothing more the third time.
	fmt.Fprintf(w, "%s\n", c.muted(restartCopyScope))
}

// checkNoEmptyValues refuses a `secrets set` carrying any empty value, and
// is a returned error rather than an inline log.Fatalf so that it can be
// tested for what it says as well as for whether it fires.
//
// Keys are named, values never — parseKV's rule, for the same reason: a
// mistyped `secrets set` argument IS a secret, and this text lands in stderr
// and in shell scrollback. All of them at once, sorted, because a caller who
// mistyped one field name has usually mistyped several and Go's map order
// would otherwise pick a different one to complain about each run.
func checkNoEmptyValues(kv map[string]string) error {
	var empty []string
	for k, v := range kv {
		if v == "" {
			empty = append(empty, k)
		}
	}
	if len(empty) == 0 {
		return nil
	}
	sort.Strings(empty)
	return fmt.Errorf(secretsCopyEmpty, strings.Join(empty, ", "))
}

// The notice's words, in one block because they are one message in four
// shapes and were reviewed as one. The verb sites format these; they do not
// write their own.
const (
	// Carries its own "secrets set:" prefix, so its one call site prints it
	// bare rather than prefixing it again.
	secretsCopyEmpty       = "secrets set: %s: empty value: nothing stored. To remove a secret use `carlos secrets unset`; for a deliberately empty value use `carlos env set`. (A command substitution that produced nothing is the usual cause.)"
	restartCopyPlain       = "%s has the file but is still running the old values. carlos routes to this process without owning it. Restart to fix."
	restartCopyUnit        = "%s has the file but is still running the old values. carlos restart --app %s cycles %s."
	restartCopyUnresolved  = "could not tell whether %s picked this up. Its config bundle would not load."
	restartCopyUnknown     = "could not check which routes are still running the old values. This console cannot see the route registry."
	restartCopyScope       = "(this machine's routes only)"
	restartCopyUndelivered = "this write did not reach %s. No pass delivers config to it. If a systemd unit runs its process, name it on the box (carlos route --unit); if the app's own supervisor reads a delivered file, opt the bundle in (carlos env exec-delivery --app %s file)."
	restartCopyBlocked     = "delivery to %s is blocked: %s"
	// The classifier's buckets, from a console that sends them. Not yet
	// through a copy pass.
	restartCopySelf         = "%s will get the new values. carlos expects it to restart by itself, or to pick them up when it next wakes."
	restartCopyYoursSidecar = "%s is a background worker. carlos can't tell from here whether it has picked up the new values. check that it is running them, and restart the app if not."
	restartCopyAsleep       = "%s is asleep. it will pick up the new values when it wakes."
	restartCopyStarting     = "%s is not running. it will pick up the new values when it starts."
	restartCopyUnseen       = "could not tell whether %s got the new values. it is not listed on this machine."
	// The classifier's Unresolved bucket: a missing or unreadable bound
	// bundle, a config name another route owns, an overlay that will not
	// read. The page's "Couldn't check" in CLI words.
	restartCopyCouldNotWorkOut = "could not tell whether %s will get the new values. carlos could not work out the settings it would get."
)

const envUsage = `usage: carlos env <command>

commands:
  set           --app <a> [--environment <name>] [--if-version <v>] KEY=value [KEY2=value2 ...]   set one or more plain config vars
  unset         --app <a> [--environment <name>] [--if-version <v>] KEY [KEY2 ...]                remove config vars
  list          --app <a> [--environment <name>] [--digests] [--json]                            list an app's config vars and the bundle's version
  effective     --app <a> --host <h> [--json]                                                   show what one route gets from each config layer
  digest        --kind env --value <v>                                                          print a plain var's digest for comparison
  digest        --kind secret --envelope-file <path> [--sealed-to <fp>]                         print a secret's digest from the envelope that was sent
  environments  --app <a>                                                     list an app's named environment bundles
  exec-delivery --app <a> [--environment <name>] file|off|inherit             opt one bundle's TCP-addr exec routes into config delivery
  sync          --app <a>                                                    request immediate config convergence (issue #44)
  adopt         --app <a> --environment <e> --scope <s>                      mark an unbound environment as owned by a team scope
  release       --app <a> --environment <e>                                   clear an unbound environment's team scope
  fork          --app <a> --from <e> --to <n> --scope <s>                     copy an environment's own keys into a new one a team scope owns

--environment names a bundle at apps/<acct>/<app>/environments/<name>.json,
layered on top of the default bundle (config.json) at materialization time —
see LoadMerged. Omit --environment for the default bundle itself. The bundle
is created implicitly on its first "set", same as config.json today.

exec-delivery sets "exec_delivery" in ONE bundle. "file" makes SyncExec
write /data/<host>.config.env for the TCP-addr exec routes that resolve
through that bundle (routes carlos proxies to but does not spawn — e.g.
titogo's router fleet) exactly as it already does for socket-exec routes,
but those routes are NEVER bounced: carlos does not own the process, so the
app's own supervisor owns the restart.

Without --environment it is the app's default bundle, and "off" clears it.
With --environment it is that bundle alone, and "inherit" clears it — a
bundle that says nothing takes the app default's answer, so clearing there
is NOT the same as turning delivery off. To deliver to one service only:
turn the app default off, then set "file" on the bundle its route is bound
to (carlos route --host <h> --environment <name> binds it).

Turning the app default off does NOT delete files already written for
routes that lose the opt-in: they hold decrypted secrets, and carlos cannot
know when the app's own supervisor has stopped reading them. It names each
one in its log every pass until you delete it by hand.

sync touches apps/<acct>/<app>/config-gen.json — the agent's fast poll loop
(host package) notices within ~3s and re-renders exec-backed instances;
unit-backed routes converge in seconds on a box whose trigger unit
(carlos-adopt.path) is armed, and on the next hourly root pass otherwise —
the agent can only request that pass, not write /etc or restart units
itself. It never restarts a box's shared edge service, only the one app's
own delivery.

every bundle has a version, which changes whenever its contents change,
and every var has a digest, which changes whenever that var changes. list
shows the version, and --digests adds the digests. set and unset print a
receipt with what changed and the version after. --if-version <v> writes
only if the bundle is still at version v ("none" if it must not exist
yet). otherwise nothing is written, the current version is printed and
carlos exits with code 4. --if-version needs a console

effective shows, for one route, each key, the layer it comes from (default,
environment or overlay) and the lower layers it hides. it works through a
console only.

digest computes a digest locally. for a secret, pass the envelope that was
sent and, with --sealed-to, the fingerprint of the key it was sealed to.
both are part of the stored var, and secrets set fills in sealed_to

adopt, release and fork are an account owner's acts, through a logged-in
console only: an environment a team scope owns is standalone (it never
inherits the default bundle) and receives platform credentials minted for
it alone. adopt and release refuse while any instance is bound to the
environment; fork never copies the default bundle's keys or a
platform-managed one.

Every command above also works through a logged-in console
(carlos auth login) when CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR are
unset — [--console <origin>] picks which logged-in console when more than one
is configured; the store env vars win outright when set (direct-bucket
mode, unchanged).
`

// envCommand is `carlos env`: its sub-verbs, and envUsage (stderr, exit
// 1) bare or for any other word.
func envCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "env",
		Audience: cust,
		Children: []*clireg.Node{
			raw("set", cust, runEnvSet),
			raw("unset", cust, runEnvUnset),
			raw("list", cust, runEnvList),
			raw("effective", cust, runEnvEffective),
			raw("digest", cust, runEnvDigest),
			raw("environments", cust, runEnvEnvironments),
			raw("exec-delivery", cust, runEnvExecDelivery),
			raw("sync", cust, runEnvSync),
			raw("adopt", cust, runEnvAdopt),
			raw("release", cust, runEnvRelease),
			raw("fork", cust, runEnvFork),
		},
		Fallback: func(args, consumed []string) {
			fmt.Fprint(os.Stderr, envUsage)
			os.Exit(1)
		},
	}
}

// bundleLabel names the bundle a command is reading or writing, for a
// `list` header or a confirmation line: "default" reads better to a human
// than "", and matches ValidEnvironmentName's own vocabulary for the base
// bundle every route already gets when no --environment is bound.
func bundleLabel(environment string) string {
	if environment == "" {
		return "default"
	}
	return environment
}

// checkEnvironmentFlag refuses a bad --environment value before it reaches
// appconfig, with a reason a bare "invalid" wouldn't give. "" is not
// reserved — it is the flag's own way of saying "no --environment", i.e. the
// default bundle — but "default" IS reserved: it already names that same
// bundle (config.json), so naming it as an --environment value would either
// error confusingly deep in appconfig or, worse, look like a second bundle
// that happens to share a name. Every env/secrets subcommand that accepts
// --environment calls this right after fs.Parse.
func checkEnvironmentFlag(environment string) {
	if environment == "" {
		return
	}
	if environment == "default" {
		log.Fatal(`--environment default is refused: "default" already names the base bundle ` +
			"(config.json) that every route gets when no --environment is bound — omit --environment " +
			"to set/unset/list it directly, don't name it")
	}
	if !appconfig.ValidEnvironmentName(environment) {
		log.Fatalf("--environment %q is not a valid environment name — want [a-z0-9-]{1,32}", environment)
	}
}

// loadBundleLayer fetches the bundle a `list` command shows: the default
// bundle when environment=="", or the named environment's own bundle
// otherwise — never merged. LoadMerged is what a bound route actually gets
// at materialization time; `list` shows exactly one bundle, matching what
// `set`/`unset` write to for the same --environment value. One read gives
// both the manifest and its version, so the version printed is the version
// of exactly the vars printed.
func loadBundleLayer(ctx context.Context, s release.Store, acct, app, environment string) (appconfig.Layer, error) {
	if !release.ValidAccount(acct) {
		return appconfig.Layer{}, fmt.Errorf("config: invalid account %q", acct)
	}
	if !release.ValidApp(app) {
		return appconfig.Layer{}, fmt.Errorf("config: invalid app %q", app)
	}
	if environment != "" && !appconfig.ValidEnvironmentName(environment) {
		return appconfig.Layer{}, fmt.Errorf("config: invalid environment name %q", environment)
	}
	return appconfig.LoadLayer(ctx, s, appconfig.BundleKey(acct, app, environment), app)
}

// exitVersionMismatch is the process exit code when a set or unset is
// refused because the bundle is not at --if-version. A code of its own so a
// script can tell "re-read and decide" from every other failure, which
// exits 1.
const exitVersionMismatch = 4

// exitCodeFor maps a config write's error to the process exit code.
func exitCodeFor(err error) int {
	var vm *apiVersionMismatch
	if errors.As(err, &vm) {
		return exitVersionMismatch
	}
	return 1
}

// fatalConfigWrite is log.Fatal for a config write's error, with the exit
// code exitCodeFor picks.
func fatalConfigWrite(err error) {
	log.Print(err)
	os.Exit(exitCodeFor(err))
}

// ifVersionFlag registers --if-version on the four writing verbs.
func ifVersionFlag(fs *flag.FlagSet) *string {
	return fs.String("if-version", "", `write only if the bundle is at this version ("none": only if it does not exist yet). needs a console`)
}

// checkIfVersionGiven refuses an --if-version that was passed but names no
// version, as in --if-version "$V" with V unset. Read as absent it would turn
// a conditional write into an unconditional one, which is the one thing the
// flag exists to prevent. Called before anything is read or written.
func checkIfVersionGiven(fs *flag.FlagSet, ifVersion *string) {
	if err := ifVersionGiven(fs, ifVersion); err != nil {
		log.Fatal(err)
	}
}

// ifVersionGiven is checkIfVersionGiven without the exit, and trims the
// version it keeps.
func ifVersionGiven(fs *flag.FlagSet, ifVersion *string) error {
	given := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "if-version" {
			given = true
		}
	})
	*ifVersion = strings.TrimSpace(*ifVersion)
	if given && *ifVersion == "" {
		return errors.New(ifVersionCopyEmpty)
	}
	return nil
}

// checkIfVersionDirect refuses --if-version in direct bucket mode. The
// guarantee rests on the store refusing a write whose etag moved, whoever
// wrote in between, and a directory store only checks that inside one
// process (#522 §4.5); a console's store does it for every writer.
func checkIfVersionDirect(ifVersion string) error {
	if ifVersion == "" {
		return nil
	}
	return errors.New(ifVersionCopyDirect)
}

// The receipt and version lines, one block so they read as one voice.
const (
	ifVersionCopyDirect   = "--if-version works through a console only, so nothing was written. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR and run carlos auth login"
	receiptCopySet        = "set: %s"
	receiptCopyUnset      = "removed: %s"
	receiptCopyAbsent     = "not there: %s"
	receiptCopyVersion    = "version %s, was %s"
	receiptCopyUnchanged  = "nothing changed. the bundle is still at version %s"
	receiptCopyOtherMoved = "the default bundle changed while this was written. it is now at version %s, was %s"
	receiptCopyOtherGone  = "the default bundle could not be read before or after this write, so it is not known whether it changed"
	ifVersionCopyEmpty    = "--if-version is empty, so nothing was written. pass the version to write against, or omit the flag"
	effectiveCopyDirect   = "carlos env effective works through a console only. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR and run carlos auth login"
)

// printReceipt writes what a set or unset did, from the console's receipt:
// the exact names, and the version after (or that nothing changed). A nil
// receipt, from an older console, prints nothing: silence makes no claim,
// where a guess from the arguments would.
func printReceipt(w io.Writer, rc *apiConfigReceipt) {
	if rc == nil {
		return
	}
	c := colorFor(w)
	for _, l := range []struct {
		format string
		names  []string
	}{{receiptCopySet, rc.Set}, {receiptCopyUnset, rc.Unset}, {receiptCopyAbsent, rc.UnsetAbsent}} {
		if len(l.names) > 0 {
			fmt.Fprintf(w, "  %s\n", fmt.Sprintf(l.format, strings.Join(l.names, ", ")))
		}
	}
	if rc.Changed {
		fmt.Fprintf(w, "  %s\n", c.muted(fmt.Sprintf(receiptCopyVersion, rc.VersionAfter, rc.VersionBefore)))
	} else {
		fmt.Fprintf(w, "  %s\n", fmt.Sprintf(receiptCopyUnchanged, rc.VersionAfter))
	}
	// The two layers share no transaction, so the console can only report
	// that the default moved during the write; what that means is the
	// caller's call, and the line says no more than the receipt does. A
	// pair the console could not complete says so: silence there would read
	// as "the default did not move".
	p, ok := rc.Others["default"]
	switch {
	case !ok:
	case p.Unavailable:
		fmt.Fprintf(w, "%s %s\n", c.warn("note:"), receiptCopyOtherGone)
	case p.Before != p.After:
		fmt.Fprintf(w, "%s %s\n", c.warn("note:"), fmt.Sprintf(receiptCopyOtherMoved, p.After, p.Before))
	}
}

// saveEnvVars writes plain config vars to the default bundle when
// environment=="", or to the named environment's own bundle otherwise —
// the same CAS discipline either way (appconfig.SetEnv / SaveEnvironment).
func saveEnvVars(ctx context.Context, s release.Store, acct, app, environment string, kv map[string]string) error {
	if environment == "" {
		return appconfig.SetEnv(ctx, s, acct, app, kv)
	}
	sets := make(map[string]appconfig.Var, len(kv))
	for k, v := range kv {
		sets[k] = appconfig.Var{Kind: "env", Value: v}
	}
	return appconfig.SaveEnvironment(ctx, s, acct, app, environment, sets, nil)
}

// saveSecrets writes already-sealed secrets (each Var carries SealedTo) to
// the default bundle when environment=="", or to the named environment's own
// bundle otherwise, mirroring saveEnvVars (see its comment).
func saveSecrets(ctx context.Context, s release.Store, acct, app, environment string, sets map[string]appconfig.Var) error {
	if environment == "" {
		return appconfig.SetSecret(ctx, s, acct, app, sets)
	}
	return appconfig.SaveEnvironment(ctx, s, acct, app, environment, sets, nil)
}

// unsetVars removes vars (env or secret) by key from the default bundle
// when environment=="", or from the named environment's own bundle
// otherwise — shared by `env unset` and `secrets unset`, same as
// appconfig.Unset is shared by their non-environment paths today. It returns
// how many keys were ACTUALLY removed, which is what the caller prints: a
// count of arguments reads as success for a typo'd key or a typo'd
// --environment (2026-08-02 review, MINOR 9). Unsetting from a bundle that
// does not exist is an error from appconfig, not a create — see applyAt.
func unsetVars(ctx context.Context, s release.Store, acct, app, environment string, keys []string) (int, error) {
	if environment == "" {
		return appconfig.Unset(ctx, s, acct, app, keys)
	}
	return appconfig.UnsetEnvironment(ctx, s, acct, app, environment, keys)
}

// parseKV turns ["KEY=value", "KEY2=value2"] into a map, refusing anything
// without an "=" or with an empty key. `env set`'s parser; `secrets set`
// adds its stdin form and its variable-name refusal (parseSecretsArgs). An
// env value like FILTER=FILTER=active is plausible, so env set keeps it.
func parseKV(args []string) (map[string]string, error) {
	return parseSecretsArgs(args, nil, false)
}

// secretsStdin is where `secrets set KEY -` reads its value, and whether
// that is a terminal. A var so tests can stand a pipe in.
var secretsStdin = func() (io.Reader, bool) {
	return os.Stdin, stdinTerminal(os.Stdin.Fd(), isatty.IsTerminal, isatty.IsCygwinTerminal)
}

// stdinTerminal is go-isatty's answer, as `domains buy` uses, rather than
// color.go's char-device test: /dev/null is a char device, and a script
// running with stdin from it should get the empty-value refusal, not be
// told it is at a terminal. A Cygwin or MSYS2 terminal on Windows is a
// pipe to the console check, so it is asked separately (#1056 review R1):
// reading there would sit waiting and echo a typed secret.
func stdinTerminal(fd uintptr, console, cygwin func(uintptr) bool) bool {
	return console(fd) || cygwin(fd)
}

// secretsStdinMaxBytes caps what `secrets set KEY -` reads. No per-value
// limit exists for config values; the console takes 1 MiB per request
// (configPutMaxBytes) and sealing grows a value by about 4/3, so 64 KiB of
// plaintext is a generous single secret that still fits. Read as N+1 bytes
// so a wrong file or an unending producer costs bounded memory.
const secretsStdinMaxBytes = 64 << 10

// parseSecretsArgs is parseKV plus `secrets set`'s stdin form (#1056): a
// key followed by a lone "-" takes its value from stdin, read to EOF with
// exactly one trailing newline (\n or \r\n) taken off, so the value never
// sits in argv where a process list on a shared box shows it. Two separate
// arguments, so it cannot collide with a real value: "KEY=-" still sets
// "-". One such key per invocation, stdin read only after every argument
// parsed, and never when stdin is a terminal, where nobody would know the
// blinking cursor wants a secret. More than secretsStdinMaxBytes is refused
// unread past the cap. stdin nil (env set) leaves the form unrecognised,
// which is parseKV's old not-a-pair refusal. refuseNamed turns on
// checkValueNotNamed for every value; `secrets set --literal` turns it off.
//
// An empty value is returned as such: checkNoEmptyValues refuses it with
// the same words an empty KEY= gets.
func parseSecretsArgs(args []string, stdin func() (io.Reader, bool), refuseNamed bool) (map[string]string, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("at least one KEY=value pair is required")
	}
	out := map[string]string{}
	stdinKey := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		if stdin != nil && a != "" && a != "-" && !strings.Contains(a, "=") && i+1 < len(args) && args[i+1] == "-" {
			if stdinKey != "" {
				return nil, fmt.Errorf(secretsCopyStdinTwice, stdinKey, a)
			}
			stdinKey = a
			i++
			continue
		}
		k, v, ok := strings.Cut(a, "=")
		if !ok || k == "" {
			// Named by position, never echoed: a mistyped `secrets set`
			// argument IS a secret, and this message lands in stderr and
			// shell scrollback.
			return nil, fmt.Errorf("argument %d is not a KEY=value pair", i+1)
		}
		if refuseNamed {
			if err := checkValueNotNamed(k, v); err != nil {
				return nil, err
			}
		}
		out[k] = v
	}
	if stdinKey == "" {
		return out, nil
	}
	r, terminal := stdin()
	if terminal {
		return nil, fmt.Errorf(secretsCopyStdinTerminal, stdinKey, stdinKey)
	}
	b, err := io.ReadAll(io.LimitReader(r, secretsStdinMaxBytes+1))
	if err != nil {
		// The read's own error, never what was read before it failed.
		return nil, fmt.Errorf("%s: reading the value from stdin: %v", stdinKey, err)
	}
	if len(b) > secretsStdinMaxBytes {
		return nil, fmt.Errorf(secretsCopyStdinTooLarge, stdinKey)
	}
	v := string(b)
	if strings.HasSuffix(v, "\r\n") {
		v = v[:len(v)-2]
	} else if strings.HasSuffix(v, "\n") {
		v = v[:len(v)-1]
	}
	if refuseNamed {
		if err := checkValueNotNamed(stdinKey, v); err != nil {
			return nil, err
		}
	}
	out[stdinKey] = v
	return out, nil
}

// checkValueNotNamed refuses a value that starts with its own key and "=":
// CARLOS_SERVICE_TOKEN=CARLOS_SERVICE_TOKEN=<secret> is the variable's whole
// line pasted in as its value (#1056), and the app's every call then
// answers 401 with nothing to say why. The key is named, the value never.
func checkValueNotNamed(k, v string) error {
	if strings.HasPrefix(v, k+"=") {
		return fmt.Errorf(secretsCopyNamedValue, k, k)
	}
	return nil
}

// The words of #1056's refusals. The verb's own "secrets set:" prefix is
// added at the call site. The first three passed Luna's copy pass; the
// --literal clause and the size refusal (review R1) have not yet.
const (
	secretsCopyNamedValue    = "%s: the value starts with %s=, so it includes the variable name: nothing stored. Give the value on its own, or add --literal if it really starts that way."
	secretsCopyStdinTerminal = "%s: stdin is a terminal, so there is no value to read. Pipe the value in: ... | carlos secrets set --app <app> %s -"
	secretsCopyStdinTwice    = "%s and %s both read stdin: only one key can take its value from stdin."
	secretsCopyStdinTooLarge = "%s: the input on stdin is larger than 64 KiB: nothing stored."
)

func runEnvSet(args []string) {
	fs := flag.NewFlagSet("env set", flag.ExitOnError)
	messageFlags := addMutationMessageFlags(fs)
	app := appFlag(fs, "")
	environment := environmentFlag(fs, "named environment bundle to set in (omit for the default bundle)")
	ifVersion := ifVersionFlag(fs)
	acctRaw, acctIDRaw, regPath, acctOf := accountFlagsWithRegistry(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	checkIfVersionGiven(fs, ifVersion)
	usage := "usage: carlos env set --app <a> [--environment <name>] [--if-version <v>] [--console <origin>] KEY=value [KEY2=value2 ...]"
	checkEnvironmentFlag(*environment)
	kv, err := parseKV(fs.Args())
	if err != nil {
		log.Fatalf("env set: %v", err)
	}

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		printUsing(os.Stdout, sess)
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		app2 := resolvedApp(sess, acct, *app, usage)
		set := make(map[string]appconfig.Var, len(kv))
		for k, v := range kv {
			set[k] = appconfig.Var{Kind: "env", Value: v}
		}
		message, merr := resolveMutationMessage(fs, messageFlags)
		if merr != nil {
			log.Fatalf("env set: %v", merr)
		}
		res, err := sess.configApply(context.Background(), acct, app2,
			apiConfigApply{Environment: *environment, Set: set, Message: message, IfVersion: *ifVersion})
		if err != nil {
			fatalConfigWrite(err)
		}
		fmt.Printf("%s %d env var(s) for %s (%s)\n", colorFor(os.Stdout).ok("set"), len(kv), app2, bundleLabel(*environment))
		printReceipt(os.Stdout, res.Receipt)
		printRestartNotice(os.Stdout, app2, restartFromAPI(res.Restart))
		return
	}

	if *app == "" {
		log.Fatal(usage)
	}
	if err := checkIfVersionDirect(*ifVersion); err != nil {
		log.Fatal(err)
	}
	store := openStore()
	if err := saveEnvVars(context.Background(), store, acctOf(), *app, *environment, kv); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s %d env var(s) for %s (%s)\n", colorFor(os.Stdout).ok("set"), len(kv), *app, bundleLabel(*environment))
	printRestartNotice(os.Stdout, *app, localRestartAnswer(context.Background(), store, *regPath, acctOf(), *app, *environment, mapKeys(kv)))
}

// mapKeys is the key set of a KEY=value map, for the writtenKeys argument
// AwaitingRestart narrows on. Sorted, so a notice is deterministic across
// runs where Go's map order is not. Generic: config.go lists destination
// names with it too.
func mapKeys[V any](kv map[string]V) []string {
	out := make([]string, 0, len(kv))
	for k := range kv {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func runEnvUnset(args []string) {
	fs := flag.NewFlagSet("env unset", flag.ExitOnError)
	messageFlags := addMutationMessageFlags(fs)
	app := appFlag(fs, "")
	environment := environmentFlag(fs, "named environment bundle to remove from (omit for the default bundle)")
	ifVersion := ifVersionFlag(fs)
	acctRaw, acctIDRaw, regPath, acctOf := accountFlagsWithRegistry(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	checkIfVersionGiven(fs, ifVersion)
	usage := "usage: carlos env unset --app <a> [--environment <name>] [--if-version <v>] [--console <origin>] KEY [KEY2 ...]"
	if fs.NArg() == 0 {
		log.Fatal(usage)
	}
	checkEnvironmentFlag(*environment)

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		printUsing(os.Stdout, sess)
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		app2 := resolvedApp(sess, acct, *app, usage)
		message, merr := resolveMutationMessage(fs, messageFlags)
		if merr != nil {
			log.Fatalf("env unset: %v", merr)
		}
		res, err := sess.configApply(context.Background(), acct, app2,
			apiConfigApply{Environment: *environment, Unset: fs.Args(), Message: message, IfVersion: *ifVersion})
		if err != nil {
			fatalConfigWrite(err)
		}
		fmt.Printf("%s %d of %d var(s) for %s (%s)\n", colorFor(os.Stdout).ok("unset"), res.Removed, fs.NArg(), app2, bundleLabel(*environment))
		printReceipt(os.Stdout, res.Receipt)
		printRestartNotice(os.Stdout, app2, restartFromAPI(res.Restart))
		return
	}

	if *app == "" {
		log.Fatal(usage)
	}
	if err := checkIfVersionDirect(*ifVersion); err != nil {
		log.Fatal(err)
	}
	store := openStore()
	removed, err := unsetVars(context.Background(), store, acctOf(), *app, *environment, fs.Args())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s %d of %d var(s) for %s (%s)\n", colorFor(os.Stdout).ok("unset"), removed, fs.NArg(), *app, bundleLabel(*environment))
	// Gated on removed: an unset that removed nothing moved no file, so
	// there is nothing for anyone to restart over — the same test the
	// console door applies before it computes its own notice.
	if removed > 0 {
		printRestartNotice(os.Stdout, *app, localRestartAnswer(context.Background(), store, *regPath, acctOf(), *app, *environment, fs.Args()))
	}
}

func runEnvList(args []string) {
	fs := flag.NewFlagSet("env list", flag.ExitOnError)
	app := appFlag(fs, "")
	environment := environmentFlag(fs, "named environment bundle to list (omit for the default bundle)")
	digests := fs.Bool("digests", false, "add each var's digest")
	asJSON := fs.Bool("json", false, "print the bundle as JSON, including its version and every digest")
	acctRaw, acctIDRaw, acctOf := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	usage := "usage: carlos env list --app <a> [--environment <name>] [--digests] [--json] [--console <origin>]"
	checkEnvironmentFlag(*environment)
	// --json is the whole bundle, secrets included as digests: one read a
	// script can take its baseline from. The table stays plain vars only.
	kind := "env"
	if *asJSON {
		kind = ""
	}
	l := loadListing(*app, *environment, acctRaw, acctIDRaw, acctOf, *consoleFlag, usage, kind, !*asJSON)
	if *asJSON {
		printListingJSON(os.Stdout, l)
		return
	}
	printEnvList(os.Stdout, l, *digests)
}

// bundleListing is one bundle as `env list` and `secrets list` show it,
// the same whichever mode fetched it, and the shape of their --json.
// Version is "" from a console that predates #522, and the header then
// reads as it always did.
type bundleListing struct {
	App          string      `json:"app"`
	Bundle       string      `json:"bundle"`
	Version      string      `json:"version"`
	ExecDelivery string      `json:"exec_delivery,omitempty"`
	Vars         []listedVar `json:"vars"`
}

// listedVar is one row. Value is a pointer so a secret row has no value
// field at all, while a plain var's empty value still shows as "".
type listedVar struct {
	Key    string  `json:"key"`
	Kind   string  `json:"kind"`
	Value  *string `json:"value,omitempty"`
	Digest string  `json:"digest"`
	// MissingRegions is the regions with a secrets key of their own that
	// this secret is not sealed for, though the app names them (region
	// secrets key spec §6). API mode only: a direct read has no console
	// to say which regions those are.
	MissingRegions []string `json:"missing_regions,omitempty"`
}

// loadListing fetches one bundle's vars of one kind, through the console
// or straight from the bucket, sorted by key. kind "" keeps every var, of
// every kind: that is `env list --json`, the one read a script can take a
// whole bundle from, plain vars and secrets under one version (round 1,
// P2-5), where two listings could describe two different bundles. A secret
// row still carries no value and no envelope (listedVarOf). printUsing is
// skipped for --json, whose stdout must be one JSON document. exec_delivery
// belongs to the env listing only, as it always has.
func loadListing(app, environment string, acctRaw, acctIDRaw *string, acctOf func() string, consoleFlag, usage, kind string, announce bool) bundleListing {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	var l bundleListing
	if sess != nil {
		if announce {
			printUsing(os.Stdout, sess)
		}
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		app2 := resolvedApp(sess, acct, app, usage)
		cfg, err := sess.configGet(context.Background(), acct, app2, environment)
		if err != nil {
			log.Fatal(err)
		}
		l = bundleListing{App: app2, Version: cfg.Version, ExecDelivery: cfg.ExecDelivery}
		for _, v := range cfg.Vars {
			if kind == "" || v.Kind == kind {
				lv := listedVarOf(v.Key, v.Kind, v.Value, v.Digest)
				if v.MissingRegions != "" {
					lv.MissingRegions = strings.Split(v.MissingRegions, ",")
				}
				l.Vars = append(l.Vars, lv)
			}
		}
	} else {
		if app == "" {
			log.Fatal(usage)
		}
		layer, err := loadBundleLayer(context.Background(), openStore(), acctOf(), app, environment)
		if err != nil {
			log.Fatal(err)
		}
		l = bundleListing{App: app, Version: layer.Version, ExecDelivery: layer.Manifest.ExecDelivery}
		for k, v := range layer.Manifest.Vars {
			if kind == "" || v.Kind == kind {
				l.Vars = append(l.Vars, listedVarOf(k, v.Kind, v.Value, appconfig.Digest(v)))
			}
		}
	}
	l.Bundle = bundleLabel(environment)
	if kind == "secret" {
		l.ExecDelivery = ""
	}
	if l.Vars == nil {
		l.Vars = []listedVar{}
	}
	sort.Slice(l.Vars, func(i, j int) bool { return l.Vars[i].Key < l.Vars[j].Key })
	return l
}

func listedVarOf(key, kind, value, digest string) listedVar {
	r := listedVar{Key: key, Kind: kind, Digest: digest}
	if kind == "env" {
		r.Value = &value
	}
	return r
}

// listHeader is the line above a listing. The version sits in it (spec
// §4.9) so a copy of the listing always says which state it shows.
func listHeader(l bundleListing) string {
	if l.Version == "" {
		return fmt.Sprintf("%s (%s):", l.App, l.Bundle)
	}
	return fmt.Sprintf("%s (%s, version %s):", l.App, l.Bundle, l.Version)
}

func printListingJSON(w io.Writer, l bundleListing) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	if err := enc.Encode(l); err != nil {
		log.Fatal(err)
	}
}

// printEnvList renders `env list`'s output — header line, an exec-delivery
// line when the listed bundle sets one (see appconfig.Manifest.ExecDelivery),
// then a sorted KEY/VALUE table, with a DIGEST column for --digests —
// byte-identical between the direct and API branches of runEnvList, which
// differ only in HOW they fetch the listing.
func printEnvList(w io.Writer, l bundleListing, digests bool) {
	fmt.Fprintf(w, "%s\n", colorFor(w).head(listHeader(l)))
	// exec_delivery is printed for whichever bundle is being listed — since
	// issue #195 it can be set in a named one, where it means "routes bound
	// to this environment get files". A bundle SILENT on it prints nothing
	// rather than the value it inherits: the listing shows what this bundle
	// holds, and rendering an inherited value would make the bundle look
	// like it states something it does not.
	if l.ExecDelivery != "" {
		fmt.Fprintf(w, "exec-delivery: %s\n", l.ExecDelivery)
	}
	t := newTable(w)
	if digests {
		fmt.Fprintln(t, "KEY\tVALUE\tDIGEST")
	} else {
		fmt.Fprintln(t, "KEY\tVALUE")
	}
	for _, v := range l.Vars {
		if digests {
			fmt.Fprintf(t, "%s\t%s\t%s\n", v.Key, *v.Value, v.Digest)
		} else {
			fmt.Fprintf(t, "%s\t%s\n", v.Key, *v.Value)
		}
	}
	t.Flush()
}

// runEnvExecDelivery is `carlos env exec-delivery` — issue #18's opt-in
// verb, deliberately NOT `env set --app <a> EXEC_DELIVERY=...`: the field
// is not a config var (it's never rendered into an EnvironmentFile, never
// listed alongside KEY/VALUE pairs), it's a manifest-level flag with its
// own validation and its own bundle, so it gets its own verb surface
// instead of overloading env set's KEY=value parsing with a special-cased
// key name.
//
// --environment (issue #195) writes the flag into that bundle instead of
// the app default. The VOCABULARY changes with the scope, and that is the
// point: at app scope the second word is "off", because clearing the
// default bundle's field really does stop delivery; in a named bundle it
// is "inherit", because clearing it there hands the question back to the
// app default. Spelling the second case "off" would read as "stop
// delivering" while doing the opposite whenever the app default is on —
// exactly the kind of quiet lie this feature exists to avoid — so "off"
// is refused there, by name, rather than accepted as a synonym.
func runEnvExecDelivery(args []string) {
	fs := flag.NewFlagSet("env exec-delivery", flag.ExitOnError)
	messageFlags := addMutationMessageFlags(fs)
	app := appFlag(fs, "")
	environment := environmentFlag(fs,
		"named environment bundle to set the flag in (omit for the app's default bundle)")
	acctRaw, acctIDRaw, regPath, acctOf := accountFlagsWithRegistry(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	usage := "usage: carlos env exec-delivery --app <a> [--console <origin>] file|off\n" +
		"   or: carlos env exec-delivery --app <a> --environment <name> [--console <origin>] file|inherit"
	if fs.NArg() != 1 {
		log.Fatal(usage)
	}
	checkEnvironmentFlag(*environment)
	// One stored value either way — "" clears the field. What differs is
	// which SECOND WORD spells that clear, and which bundle it clears in.
	// cleared carries the operator's own word through to the wire and to
	// the confirmation line, so the two never paraphrase each other.
	var value, cleared string
	switch {
	case fs.Arg(0) == appconfig.ExecDeliveryFile:
		value = appconfig.ExecDeliveryFile
	case *environment == "" && fs.Arg(0) == "off":
		value, cleared = "", "off"
	case *environment != "" && fs.Arg(0) == "inherit":
		value, cleared = "", "inherit"
	case *environment != "" && fs.Arg(0) == "off":
		log.Fatalf(`carlos env exec-delivery: "off" is not a value for a named environment — say "inherit" instead. `+
			`Clearing exec_delivery in a bundle does not turn delivery off, it hands the question back to the app's `+
			`default bundle (config.json), so a route bound to %q keeps getting files whenever the app-level flag is `+
			`on. To stop delivery for the whole app: carlos env exec-delivery --app %s off`, *environment, bundleAppName(*app))
	default:
		want := `"off"`
		if *environment != "" {
			want = `"inherit"`
		}
		log.Fatalf("carlos env exec-delivery: %q is not a valid value — want %q or %s", fs.Arg(0), appconfig.ExecDeliveryFile, want)
	}

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	appName := *app
	// Turning delivery ON is the write that creates a route's file for the
	// first time, with the same never-bounced process on the other end of
	// it, so it carries the same notice as a var write. No keys are passed:
	// there is nothing to shadow here, and the file appears (or does not)
	// regardless of which vars the bundle happens to hold.
	var restart *restartAnswer
	if sess != nil {
		printUsing(os.Stdout, sess)
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		appName = resolvedApp(sess, acct, *app, usage)
		// The wire vocabulary is a WORD, never "" — the console's PUT
		// decodes ExecDelivery as a pointer where nil means "no change", so
		// clearing must still be spelled. The word sent is the operator's
		// own: the console refuses "off" for a named bundle exactly as this
		// function does, so relaying it verbatim keeps the two refusals
		// identical rather than letting one paraphrase the other.
		wire := cleared
		if value != "" {
			wire = value
		}
		message, merr := resolveMutationMessage(fs, messageFlags)
		if merr != nil {
			log.Fatalf("env exec-delivery: %v", merr)
		}
		res, err := sess.configApply(context.Background(), acct, appName,
			apiConfigApply{Environment: *environment, ExecDelivery: &wire, Message: message})
		if err != nil {
			log.Fatal(err)
		}
		restart = restartFromAPI(res.Restart)
	} else {
		if *app == "" {
			log.Fatal(usage)
		}
		store := openStore()
		if err := appconfig.SetExecDeliveryAt(context.Background(), store, acctOf(), *app, *environment, value); err != nil {
			log.Fatal(err)
		}
		restart = localRestartAnswer(context.Background(), store, *regPath, acctOf(), *app, *environment, nil)
	}
	word := value
	if value == "" {
		word = cleared
	}
	fmt.Printf("%s %s for %s (%s)\n", colorFor(os.Stdout).ok("exec-delivery"), word, appName, bundleLabel(*environment))
	printRestartNotice(os.Stdout, appName, restart)
}

// bundleAppName renders --app for a refusal printed BEFORE the app has been
// resolved (the refusals above run at flag-parse time, ahead of
// resolvedApp): an omitted --app must not turn the suggested command into
// one with an empty argument.
func bundleAppName(app string) string {
	if app == "" {
		return "<app>"
	}
	return app
}

func runEnvEnvironments(args []string) {
	fs := flag.NewFlagSet("env environments", flag.ExitOnError)
	app := appFlag(fs, "")
	acctRaw, acctIDRaw, acctOf := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	usage := "usage: carlos env environments --app <a> [--console <origin>]"

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		printUsing(os.Stdout, sess)
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		app2 := resolvedApp(sess, acct, *app, usage)
		cfg, err := sess.configGet(context.Background(), acct, app2, "")
		if err != nil {
			log.Fatal(err)
		}
		for _, n := range cfg.Environments {
			fmt.Println(n)
		}
		return
	}

	if *app == "" {
		log.Fatal(usage)
	}
	names, err := appconfig.ListEnvironments(context.Background(), openStore(), acctOf(), *app)
	if err != nil {
		log.Fatal(err)
	}
	for _, n := range names {
		fmt.Println(n)
	}
}

// runEnvSync is `carlos env sync` (issue #44) — the escape hatch for a
// config write that needs to reach a running instance faster than
// configSyncLoop's hourly floor: it touches apps/<acct>/<app>/config-gen.json
// (appconfig.GenKey), which the agent's configGenLoop polls every ~3s and
// treats a moved etag as "run SyncExec now" for the app's exec-backed
// instances and "ask the root config pass to run now" (the marker file
// carlos-adopt.path watches) for its unit-backed ones, so both shapes
// converge in seconds on a box whose path unit is armed — and the unit half
// falls back to the hourly pass on a box where it isn't, which is why the
// printed line says so rather than promising seconds outright. It never
// restarts a box's shared edge service and never targets a bundle directly
// — the generation
// object covers every bundle an app has (default plus every environment) in
// one touch, matching TouchGeneration's own "app granularity, not
// per-bundle" design (generation.go).
func runEnvSync(args []string) {
	fs := flag.NewFlagSet("env sync", flag.ExitOnError)
	app := appFlag(fs, "")
	acctRaw, acctIDRaw, acctOf := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	usage := "usage: carlos env sync --app <a> [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]"

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	appName := *app
	if sess != nil {
		printUsing(os.Stdout, sess)
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		appName = resolvedApp(sess, acct, *app, usage)
		if err := sess.configSync(context.Background(), acct, appName); err != nil {
			log.Fatal(err)
		}
	} else {
		if *app == "" {
			log.Fatal(usage)
		}
		if err := appconfig.TouchGeneration(context.Background(), openStore(), acctOf(), *app); err != nil {
			log.Fatal(err)
		}
	}
	// The files, not the processes. The old wording promised that
	// "exec-backed instances converge within seconds", which is true of the
	// file and false of the program reading it for exactly the route shape
	// discussion #16 was filed about — and this is the command people run
	// while waiting for a change to take effect, so overstating it sends
	// them off to debug the wrong thing.
	fmt.Printf("%s for %s the files land within seconds; programs carlos owns restart themselves, "+
		"and anything else keeps its old values until you restart it\n",
		colorFor(os.Stdout).ok("config sync requested"), appName)
}

// secretsUsage is carlos secrets' help. Its status line is copy id
// cli.usage.secrets_status (approved by Paul, review
// eqi3vvcitroy2gbx5rotjn7nee).
const secretsUsage = `usage: carlos secrets <command>

commands:
  set    --app <a> [--environment <name>] [--if-version <v>] KEY=value [KEY2=value2 ...]   seal and set one or more secrets
         --app <a> [--environment <name>] [--if-version <v>] KEY -                         the same, reading KEY's value from stdin
  unset  --app <a> [--environment <name>] [--if-version <v>] KEY [KEY2 ...]                remove secrets
  list   --app <a> [--environment <name>] [--digests] [--json]                            list a secret's key names only — never values
  genkey                                                              mint a CARLOS_SECRETS_KEY/PUBKEY pair
  fingerprint [--file <path>]   print the fingerprint of the key in a host.env, never the key
  status   count stored secrets by format (operators, direct bucket access)

--environment names a bundle at apps/<acct>/<app>/environments/<name>.json —
see "carlos env" for the full explanation; the same bundle backs both env
vars and secrets, sealed or not. "carlos env environments --app <a>" lists
an app's bundle names.

set/unset/list also work through a logged-in console (carlos auth login)
when CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR are unset —
[--console <origin>] picks which logged-in console when more than one is
configured; the store env vars win outright when set (direct-bucket mode,
unchanged). In that mode "secrets set" seals with CARLOS_SECRETS_PUBKEY if
it's set in this terminal's own environment, otherwise the console's own
served public key (Config.SecretsPub) if it has one — CARLOS_SECRETS_KEY
(the PRIVATE half) never leaves the box holding it either way.
genkey and fingerprint are always local, in both modes.

versions, digests and --if-version work as for "carlos env". a secret's
digest is computed from its sealed envelope, so it reveals nothing about the
value and changes every time the secret is set, even to the same value

for an app placed on a fleet the console serves the fleet's own key, so leave
CARLOS_SECRETS_PUBKEY unset. register that key with "carlos fleets secrets-key".
`

// RunSecrets runs `carlos secrets` from its subtree; tests call it
// directly.
func RunSecrets(args []string) {
	clireg.Dispatch(secretsCommand(), args)
}

// secretsCommand is `carlos secrets`: its sub-verbs, and secretsUsage
// (stderr, exit 1) bare or for any other word.
func secretsCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "secrets",
		Audience: cust,
		Children: []*clireg.Node{
			raw("set", cust, runSecretsSet),
			raw("unset", cust, runSecretsUnset),
			raw("list", cust, runSecretsList),
			skipGolden(raw("genkey", cust, runSecretsGenkey), "prints a freshly generated key pair: no two runs agree"),
			raw("fingerprint", cust, runSecretsFingerprint),
			skipGolden(rawErr("status", clireg.Operator, runSecretsStatus), "reads a deployment bucket: no two environments agree"),
		},
		Fallback: func(args, consumed []string) {
			fmt.Fprint(os.Stderr, secretsUsage)
			os.Exit(1)
		},
	}
}

// secretsPubKey reads CARLOS_SECRETS_PUBKEY — distinct from cli.go's
// publicKey()/signingKey(), which are the unrelated release signing pair.
func secretsPubKey() *ecdh.PublicKey {
	k, err := appconfig.ParsePublicKey(os.Getenv("CARLOS_SECRETS_PUBKEY"), "CARLOS_SECRETS_PUBKEY")
	if err != nil {
		log.Fatal(err)
	}
	return k
}

// secretsPubKeyAPI resolves the sealing key for API-mode `secrets set`.
// CARLOS_SECRETS_PUBKEY in THIS terminal's own environment wins, matching
// secretsPubKey's direct-mode rule exactly, so the same env var works
// whichever mode a script happens to run in. Otherwise it is the console's
// served public key (GET config's "secrets_pubkey" field): the fleet's own
// key for an app placed on a fleet, the deployment's otherwise. That
// fallback is what makes `carlos auth login` alone sufficient for `secrets
// set` (spec decision 2): public material by design, it only encrypts.
// Neither present: a fatal naming the fixes (secretsKeyFromConfig).
// CARLOS_SECRETS_KEY (the PRIVATE half) never leaves the box holding it, so
// there is no third way to get a key here.
//
// It also returns the account sqid to bind the envelopes to, which only the
// console can supply (the flag may be a name), so the GET is made even when
// the key comes from the environment. "" means the console does not write
// bound envelopes (switched off, or too old); the caller seals v1 then. And
// it returns the key's fingerprint, which the caller sends as each var's
// sealed_to, so the console can refuse a value sealed to a key the app's
// boxes do not hold (fleet secrets key spec §5.3), the terminal's override
// included.
//
// The GET names the bundle being written (environment), not the default
// bundle (team-scoped credentials §5): a team credential reaches only the
// environments its scope owns, and the default-bundle GET answers it 404;
// an owned environment's GET carries secrets_pubkey like any other.
//
// Last, it returns the region keys the console says a secret for this app
// is sealed to as well (region secrets key spec §5), whichever key the
// first envelope goes to: the terminal's override replaces the deployment
// key only.
func secretsPubKeyAPI(sess *apiSession, account apiAcct, app, environment string) (*ecdh.PublicKey, string, string, []sealRegionKey) {
	cfg, err := sess.configGet(context.Background(), account, app, environment)
	var regions []sealRegionKey
	if err == nil {
		regions, err = regionKeysFromConfig(cfg)
	}
	if err != nil {
		log.Fatal(err)
	}
	if raw := os.Getenv("CARLOS_SECRETS_PUBKEY"); raw != "" {
		k, err := appconfig.ParsePublicKey(raw, "CARLOS_SECRETS_PUBKEY")
		if err != nil {
			log.Fatal(err)
		}
		return k, cfg.SecretsAccount, appconfig.KeyFingerprint(k), regions
	}
	k, err := secretsKeyFromConfig(cfg, app)
	if err != nil {
		log.Fatal(err)
	}
	return k, cfg.SecretsAccount, appconfig.KeyFingerprint(k), regions
}

// sealRegionKey is one region key `secrets set` seals a further envelope
// to: the region's code, its key, and the fingerprint this CLI computed
// from that key (never one the console sent).
type sealRegionKey struct {
	region string
	pub    *ecdh.PublicKey
	fp     string
}

// regionKeysFromConfig parses a config GET's secrets_region_keys. A key
// that does not parse is an error: sealing a secret short of a region the
// app runs in would be refused by the console anyway, and by that region's
// box if it were not. A console that binds no account (one from before
// bound envelopes) serves none; if it did, they are an error too, because
// an unbound copy would open under any app's config on that region's boxes.
func regionKeysFromConfig(cfg apiConfig) ([]sealRegionKey, error) {
	if len(cfg.SecretsRegionKeys) == 0 {
		return nil, nil
	}
	if cfg.SecretsAccount == "" {
		return nil, errors.New("the console names region secrets keys but no account to bind them to, so nothing was sealed. upgrade the console")
	}
	out := make([]sealRegionKey, 0, len(cfg.SecretsRegionKeys))
	for _, rk := range cfg.SecretsRegionKeys {
		pub, err := appconfig.ParsePublicKey(rk.PubKey, "console secrets key for region "+rk.Region)
		if err != nil {
			return nil, err
		}
		out = append(out, sealRegionKey{region: rk.Region, pub: pub, fp: appconfig.KeyFingerprint(pub)})
	}
	return out, nil
}

// sealVarAPI seals one value for API-mode `secrets set`: the first envelope
// to pub (sealSecretAPI), and one more bound envelope for each region key,
// filed under that key's fingerprint (appconfig.Var.SealedAlso). A region
// key equal to pub gets no second envelope.
func sealVarAPI(pub *ecdh.PublicKey, account, app, sealedTo string, regions []sealRegionKey, v []byte) (appconfig.Var, error) {
	env, err := sealSecretAPI(pub, account, app, v)
	if err != nil {
		return appconfig.Var{}, err
	}
	out := appconfig.Var{Kind: "secret", Envelope: env, SealedTo: sealedTo}
	for _, rk := range regions {
		if rk.fp == sealedTo {
			continue
		}
		c, err := sealSecretAPI(rk.pub, account, app, v)
		if err != nil {
			return appconfig.Var{}, err
		}
		if out.SealedAlso == nil {
			out.SealedAlso = map[string]string{}
		}
		out.SealedAlso[rk.fp] = c
	}
	return out, nil
}

// alsoSealedLine is the line `secrets set` adds when the secrets were
// sealed for regions with a key of their own, "" when there were none.
// Copy: region secrets key spec §9, not yet through copy review.
func alsoSealedLine(regions []sealRegionKey) string {
	if len(regions) == 0 {
		return ""
	}
	names := make([]string, 0, len(regions))
	for _, rk := range regions {
		names = append(names, rk.region)
	}
	sort.Strings(names)
	word := "region"
	if len(names) > 1 {
		word = "regions"
	}
	return fmt.Sprintf("also sealed for %s %s, which %s its own secrets key", word, strings.Join(names, ", "), map[bool]string{true: "each have", false: "has"}[len(names) > 1])
}

// secretsKeyFromConfig is the console's served key out of a config GET, or
// the refusal when it serves none. A console that knows the app is on a
// keyless fleet names it (secrets_keyless_fleet); otherwise the fleet stays
// a placeholder for the caller to fill.
func secretsKeyFromConfig(cfg apiConfig, app string) (*ecdh.PublicKey, error) {
	if cfg.SecretsPubkey == "" {
		fleet := cfg.SecretsKeylessFleet
		if fleet == "" {
			fleet = "<fleet>"
		}
		return nil, fmt.Errorf("the console serves no secrets key for %s. if %s is placed on a fleet, run carlos fleets secrets-key %s <pubkey>. otherwise set CARLOS_SECRETS_PUBKEY in your terminal", app, app, fleet)
	}
	return appconfig.ParsePublicKey(cfg.SecretsPubkey, "console secrets_pubkey")
}

// sealSecretAPI seals one value for API-mode `secrets set`: bound to
// (account, app) when the console named the account, which a current
// console does for every app, and v1 otherwise. Only a console from before
// hunt H3-M3 leaves the account out, and that console takes v1; a current
// one refuses a new v1 envelope, because one opens in any tenant's config.
func sealSecretAPI(pub *ecdh.PublicKey, account, app string, v []byte) (string, error) {
	if account == "" {
		return appconfig.SealUnbound(pub, v)
	}
	return appconfig.SealBound(pub, appconfig.Binding{Account: account, App: app}, v)
}

func runSecretsSet(args []string) {
	fs := flag.NewFlagSet("secrets set", flag.ExitOnError)
	app := appFlag(fs, "")
	environment := environmentFlag(fs, "named environment bundle to set in (omit for the default bundle)")
	ifVersion := ifVersionFlag(fs)
	acctRaw, acctIDRaw, regPath, acctOf := accountFlagsWithRegistry(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (API mode only; default: the only logged-in one)")
	literal := fs.Bool("literal", false, "store a value that starts with its own key and = as it is")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	checkIfVersionGiven(fs, ifVersion)
	usage := "usage: carlos secrets set --app <a> [--environment <name>] [--if-version <v>] [--console <origin>] [--literal] KEY=value [KEY2=value2 ...] [KEY -]"
	checkEnvironmentFlag(*environment)
	kv, err := parseSecretsArgs(fs.Args(), secretsStdin, !*literal)
	if err != nil {
		log.Fatalf("secrets set: %v", err)
	}
	// Empty values first, and as a group: they are the likeliest thing to
	// be wrong about a `secrets set` invocation and the cheapest to catch,
	// and a caller who mistyped one field name has usually mistyped
	// several. Discussion #16 — values arrive as "$(op read ...)", `op
	// read` on a field that does not exist prints nothing and exits 0, so
	// the shell hands us an empty string, we seal it, store it, and report
	// success. The symptom lands hours later somewhere else entirely: with
	// both halves of a credential pair empty the app reads "not
	// configured" and silently offers no OAuth provider; with one empty it
	// refuses to boot.
	//
	// Keys only, never values — parseKV's rule above, for the same reason:
	// a mistyped `secrets set` argument IS a secret, and this text lands in
	// stderr and shell scrollback.
	//
	// The console door refuses these too (appconfig.CheckEnvelope, which
	// reads emptiness off the envelope's length). This check exists in
	// front of it because it is the ONLY one in direct mode, because it
	// fires before the network round-trip that fetches the sealing key,
	// and because it can name every offending key at once where the door,
	// which validates var by var, names the first.
	if err := checkNoEmptyValues(kv); err != nil {
		log.Fatal(err)
	}
	// Validate every value while the plaintext is still in hand, before
	// either branch below seals anything — after Seal the value is opaque
	// forever (`secrets list` never shows values), so a bad one would only
	// surface as a render failure in the hourly adopt log, stalling the
	// app's entire config with nothing for the operator to inspect.
	for k, v := range kv {
		if err := appconfig.ValidVarValue(v); err != nil {
			log.Fatalf("secrets set: %s: %v", k, err)
		}
	}

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		printUsing(os.Stdout, sess)
		// Resolved ONCE, used for both the seal key and the write: two
		// resolutions here could answer differently (the chooser asked
		// twice), sealing the value with one account's public key and
		// writing it into another's config — an undecryptable secret whose
		// only symptom is a render failure in the hourly adopt log.
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		app2 := resolvedApp(sess, acct, *app, usage)
		pub, sealAcct, sealedTo, regions := secretsPubKeyAPI(sess, acct, app2, *environment)
		set := make(map[string]appconfig.Var, len(kv))
		for k, v := range kv {
			sv, err := sealVarAPI(pub, sealAcct, app2, sealedTo, regions, []byte(v))
			if err != nil {
				log.Fatalf("seal %s: %v", k, err)
			}
			set[k] = sv
		}
		res, err := sess.configApply(context.Background(), acct, app2,
			apiConfigApply{Environment: *environment, Set: set, IfVersion: *ifVersion})
		if err != nil {
			fatalConfigWrite(err)
		}
		fmt.Printf("%s %d secret(s) for %s (%s)\n", colorFor(os.Stdout).ok("set"), len(kv), app2, bundleLabel(*environment))
		if line := alsoSealedLine(regions); line != "" {
			fmt.Println(line)
		}
		printReceipt(os.Stdout, res.Receipt)
		printRestartNotice(os.Stdout, app2, restartFromAPI(res.Restart))
		return
	}

	if *app == "" {
		log.Fatal(usage)
	}
	if err := checkIfVersionDirect(*ifVersion); err != nil {
		log.Fatal(err)
	}
	pub := secretsPubKey()
	acct := acctOf()
	store := openStore()
	// Direct mode cannot ask a console which key the app needs, so it
	// refuses wherever its key could be a fleet's (spec §5.3, I1) before
	// anything is sealed.
	// Nor can it seal for a region with a key of its own
	// (directRegionRefusal).
	err = directSealRefusal(context.Background(), store, acct, pub)
	if err == nil {
		err = directRegionRefusal(context.Background(), store, acct, *app)
	}
	if err != nil {
		log.Fatal(strings.ReplaceAll(err.Error(), "<app>", *app))
	}
	// Bound, as every seal is: the config store refuses a new v1 envelope.
	sealer := appconfig.NewSealer(pub, appconfig.Binding{Account: acct, App: *app}, true)
	sealed := make(map[string]appconfig.Var, len(kv))
	for k, v := range kv {
		sv, err := sealer.Seal(appconfig.Binding{Account: acct, App: *app}, []byte(v))
		if err != nil {
			log.Fatalf("seal %s: %v", k, err)
		}
		sealed[k] = sv
	}
	if err := saveSecrets(context.Background(), store, acct, *app, *environment, sealed); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s %d secret(s) for %s (%s)\n", colorFor(os.Stdout).ok("set"), len(kv), *app, bundleLabel(*environment))
	printRestartNotice(os.Stdout, *app, localRestartAnswer(context.Background(), store, *regPath, acctOf(), *app, *environment, mapKeys(kv)))
}

// directSealRefusal is direct-bucket `secrets set`'s check that sealing to
// pub for acct is safe (spec §5.3, I1). Nothing in this mode can say which
// fleet's key an app needs, so it refuses when acct owns a fleet at all, and
// refuses when pub is any key any fleet in the bucket has ever registered
// (the owner record's secrets_key_fps is append-only), whoever owns it. It
// refuses too when it cannot list the bucket or read a record: a check that
// did not run is not a pass. The refusal for an owning account carries the
// literal "<app>", which the caller fills in.
//
// Those two look for a fleet key, and a fleet can register pub after they
// read (branch review R1). So the check that decides is positive (Paul's
// ruling, 2026-10-29): pub must be the deployment's own secrets key, as the
// console publishes it at moves.ConsoleKey on every start, and fleet
// registration refuses that key. With no such record there is no console to
// name the key, so pub passes only while the bucket holds no fleet owner
// record at all; a console never wrote one.
func directSealRefusal(ctx context.Context, st release.Store, acct string, pub *ecdh.PublicKey) error {
	deploymentFP, err := directDeploymentFP(ctx, st)
	if err != nil {
		return errors.New(directRefuseNoCheck)
	}
	keys, err := st.List(ctx, "accounts/")
	if err != nil {
		return errors.New(directRefuseNoCheck)
	}
	var records []string
	for _, key := range keys {
		p := strings.Split(key, "/")
		if len(p) != 4 || p[0] != "accounts" || p[2] != "fleets" || p[1] == "" || !strings.HasSuffix(p[3], ".json") {
			continue
		}
		if p[1] == acct {
			return errors.New(directRefuseOwnsFleet)
		}
		records = append(records, key)
	}
	fp := appconfig.KeyFingerprint(pub)
	for _, key := range records {
		body, _, err := st.Get(ctx, key)
		if err != nil {
			return errors.New(directRefuseNoCheck)
		}
		var rec release.FleetOwner
		if err := json.Unmarshal(body, &rec); err != nil {
			return errors.New(directRefuseNoCheck)
		}
		if slices.Contains(rec.SecretsKeyFPs, fp) {
			return errors.New(directRefuseFleetKey)
		}
	}
	switch {
	case deploymentFP != "":
		if fp != deploymentFP {
			return errors.New(directRefuseNotDeploymentKey)
		}
	case len(records) > 0:
		return errors.New(directRefuseNoPublishedKey)
	}
	return nil
}

// directRegionRefusal is direct-bucket `secrets set`'s check that app's
// secrets need no further envelope (region secrets key spec §5). A direct
// write seals to the one key in the terminal, and only a console holds the
// regions' public keys. So it refuses when the console's record names a
// region with a secrets key of its own and app's instances manifest names
// that region: the secret would be stored short, and that region's box
// would refuse every instance of the app. A record or manifest that cannot
// be read refuses too; an absent one names nothing.
func directRegionRefusal(ctx context.Context, st release.Store, acct, app string) error {
	body, _, err := st.Get(ctx, moves.ConsoleKey)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New(directRefuseNoRegionCheck)
	}
	var rec moves.ConsoleRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return errors.New(directRefuseNoRegionCheck)
	}
	if len(rec.RegionSecretsKeyFPs) == 0 {
		return nil
	}
	m, err := provision.GetManifest(ctx, st, acct, app)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New(directRefuseNoRegionCheck)
	}
	for _, code := range m.Regions {
		if _, ok := rec.RegionSecretsKeyFPs[code]; ok {
			return fmt.Errorf(directRefuseRegionKey, app, code)
		}
	}
	return nil
}

// Region secrets key spec §9; not yet through copy review.
const (
	directRefuseRegionKey     = "%s can run in region %s, which has its own secrets key, and a direct write cannot seal for it. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR in your terminal and run carlos secrets set through a signed-in console"
	directRefuseNoRegionCheck = "cannot check this bucket for region secrets keys, so nothing was set. check your access to the bucket and run the command again"
)

// directDeploymentFP reads the deployment key's fingerprint from the record
// the console publishes at each start. An absent record, or one naming no
// key, is "" with no error; a record that cannot be read or parsed is an
// error.
func directDeploymentFP(ctx context.Context, st release.Store) (string, error) {
	body, _, err := st.Get(ctx, moves.ConsoleKey)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var rec moves.ConsoleRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return "", err
	}
	return rec.SecretsKeyFP, nil
}

// Fleet secrets key copy rows FSK-C48 to FSK-C50, FSK-C71 and FSK-C72.
const (
	directRefuseOwnsFleet = "this account owns a fleet, and a direct write cannot tell which key <app> needs. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR in your terminal and run carlos secrets set through a signed-in console"
	directRefuseFleetKey  = "the CARLOS_SECRETS_PUBKEY in your terminal is a fleet's key, and a direct write must not seal to one. set it to the deployment's public key and run the command again"
	directRefuseNoCheck   = "cannot check this bucket for fleet keys, so nothing was set. check your access to the bucket and run the command again"

	directRefuseNotDeploymentKey = "the CARLOS_SECRETS_PUBKEY in your terminal is not this deployment's secrets key, so nothing was set. set it to the deployment's public key and run carlos secrets set again, or unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR and run carlos secrets set through a signed-in console"
	directRefuseNoPublishedKey   = "this deployment has fleets, but its console has not published its secrets key yet, so nothing was set. run systemctl restart console.service, then run carlos secrets set again, or unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR and run carlos secrets set through a signed-in console"
)

func runSecretsUnset(args []string) {
	fs := flag.NewFlagSet("secrets unset", flag.ExitOnError)
	app := appFlag(fs, "")
	environment := environmentFlag(fs, "named environment bundle to remove from (omit for the default bundle)")
	ifVersion := ifVersionFlag(fs)
	acctRaw, acctIDRaw, regPath, acctOf := accountFlagsWithRegistry(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	checkIfVersionGiven(fs, ifVersion)
	usage := "usage: carlos secrets unset --app <a> [--environment <name>] [--if-version <v>] [--console <origin>] KEY [KEY2 ...]"
	if fs.NArg() == 0 {
		log.Fatal(usage)
	}
	checkEnvironmentFlag(*environment)

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		printUsing(os.Stdout, sess)
		acct := resolvedAccount(sess, acctRaw, acctIDRaw)
		app2 := resolvedApp(sess, acct, *app, usage)
		res, err := sess.configApply(context.Background(), acct, app2,
			apiConfigApply{Environment: *environment, Unset: fs.Args(), IfVersion: *ifVersion})
		if err != nil {
			fatalConfigWrite(err)
		}
		fmt.Printf("%s %d of %d secret(s) for %s (%s)\n", colorFor(os.Stdout).ok("unset"), res.Removed, fs.NArg(), app2, bundleLabel(*environment))
		printReceipt(os.Stdout, res.Receipt)
		printRestartNotice(os.Stdout, app2, restartFromAPI(res.Restart))
		return
	}

	if *app == "" {
		log.Fatal(usage)
	}
	if err := checkIfVersionDirect(*ifVersion); err != nil {
		log.Fatal(err)
	}
	store := openStore()
	removed, err := unsetVars(context.Background(), store, acctOf(), *app, *environment, fs.Args())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s %d of %d secret(s) for %s (%s)\n", colorFor(os.Stdout).ok("unset"), removed, fs.NArg(), *app, bundleLabel(*environment))
	// Gated on removed, exactly as `env unset`'s direct branch is.
	if removed > 0 {
		printRestartNotice(os.Stdout, *app, localRestartAnswer(context.Background(), store, *regPath, acctOf(), *app, *environment, fs.Args()))
	}
}

// printSecretsList renders `secrets list`'s output — header line, then
// sorted key names only, never values — byte-identical between the direct
// and API branches of runSecretsList, which differ only in HOW they fetch
// the listing. --digests turns the names into a KEY/DIGEST table: a
// secret's digest is over its envelope, so it says only "changed since".
func printSecretsList(w io.Writer, l bundleListing, digests bool) {
	fmt.Fprintf(w, "%s\n", colorFor(w).head(listHeader(l)))
	defer printMissingRegions(w, l)
	if !digests {
		for _, v := range l.Vars {
			fmt.Fprintln(w, v.Key)
		}
		return
	}
	t := newTable(w)
	fmt.Fprintln(t, "KEY\tDIGEST")
	for _, v := range l.Vars {
		fmt.Fprintf(t, "%s\t%s\n", v.Key, v.Digest)
	}
	t.Flush()
}

// printMissingRegions adds, under a secrets listing, one line per region
// with a secrets key of its own that some listed secret is not sealed for:
// the region, the secrets, and the fix. Nothing when every secret is sealed
// for every such region the app names, which is every listing on a
// deployment without region keys. Copy: region secrets key spec §9, not yet
// through copy review.
func printMissingRegions(w io.Writer, l bundleListing) {
	by := map[string][]string{}
	for _, v := range l.Vars {
		for _, r := range v.MissingRegions {
			by[r] = append(by[r], v.Key)
		}
	}
	regions := make([]string, 0, len(by))
	for r := range by {
		regions = append(regions, r)
	}
	sort.Strings(regions)
	for _, r := range regions {
		fmt.Fprintf(w, "%s not sealed for region %s: %s. set them again with carlos secrets set\n",
			colorFor(w).warn("!"), r, strings.Join(by[r], ", "))
	}
}

func runSecretsList(args []string) {
	fs := flag.NewFlagSet("secrets list", flag.ExitOnError)
	app := appFlag(fs, "")
	environment := environmentFlag(fs, "named environment bundle to list (omit for the default bundle)")
	digests := fs.Bool("digests", false, "add each secret's digest")
	asJSON := fs.Bool("json", false, "print the bundle's secrets as JSON, including its version and every digest")
	acctRaw, acctIDRaw, acctOf := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (API mode only; default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	usage := "usage: carlos secrets list --app <a> [--environment <name>] [--digests] [--json] [--console <origin>]"
	checkEnvironmentFlag(*environment)
	l := loadListing(*app, *environment, acctRaw, acctIDRaw, acctOf, *consoleFlag, usage, "secret", !*asJSON)
	if *asJSON {
		printListingJSON(os.Stdout, l)
		return
	}
	printSecretsList(os.Stdout, l, *digests)
}

func runSecretsGenkey(args []string) {
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("CARLOS_SECRETS_KEY=%s\nCARLOS_SECRETS_PUBKEY=%s\n", priv, pub)
	fmt.Fprintln(os.Stderr, "store the KEY in your secret manager and in every host's host.env; "+
		"the PUBKEY can be held widely — it only encrypts")
	fmt.Fprintln(os.Stderr, "note: config sync reaches unit-backed routes (carlos-app@) via the root adopt pass, "+
		"and exec-backed instance routes via the agent's in-process loop (materialized to /data/<host>.config.env; "+
		"the instance's own /data/<host>.env always wins conflicts)")
}

// hostEnvPath is where a box keeps its environment file, and so the default
// file `carlos secrets fingerprint` reads.
const hostEnvPath = "/etc/carlos/host.env"

// secretsKeyFingerprint is the fingerprint of the public half of the
// CARLOS_SECRETS_KEY set in the host.env-style file at path. The errors are
// the user-facing sentences: none of them carries any of the file's content.
func secretsKeyFingerprint(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("cannot read %s. run this as a user who can read it, or name another file with --file <path>", path)
	}
	val, ok := envFileValue(raw, "CARLOS_SECRETS_KEY")
	if !ok || val == "" {
		return "", fmt.Errorf("%s has no CARLOS_SECRETS_KEY. add the fleet's private key there as CARLOS_SECRETS_KEY=<key> and run carlos secrets fingerprint again", path)
	}
	priv, err := appconfig.ParsePrivateKey(val, "CARLOS_SECRETS_KEY")
	if err != nil {
		return "", fmt.Errorf("the CARLOS_SECRETS_KEY in %s is not a valid secrets key. make a new pair with carlos secrets genkey", path)
	}
	return appconfig.KeyFingerprint(priv.PublicKey()), nil
}

// runSecretsFingerprint is `carlos secrets fingerprint`: local in both modes,
// no console call. It prints the fingerprint of the key a box holds, never
// the key, so an owner can check it against what the fleet has registered.
func runSecretsFingerprint(args []string) {
	fs := flag.NewFlagSet("secrets fingerprint", flag.ExitOnError)
	file := fs.String("file", hostEnvPath, "the host.env-style file holding CARLOS_SECRETS_KEY")
	pubkey := fs.String("pubkey", "", "print the fingerprint of this public key (a CARLOS_SECRETS_PUBKEY value) and read no file")
	fs.Usage = flagUsage(fs, "usage: carlos secrets fingerprint [--file <path> | --pubkey <public key>]")
	fs.Parse(args)
	if fs.NArg() != 0 {
		log.Fatal("usage: carlos secrets fingerprint [--file <path> | --pubkey <public key>]")
	}
	// --pubkey: the same fingerprint, from the public half. It is how an
	// operator checks a box against the key the console holds for its
	// region (CONSOLE_REGION_SECRETS_PUBKEYS): run this with that value,
	// and carlos secrets fingerprint on the box, and compare.
	out, err := secretsFingerprintOutput(*file, *pubkey)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprint(stdout, out)
}

// secretsFingerprintOutput is what `carlos secrets fingerprint` prints: for
// a public key when pubkey is given, else for the private key in file.
func secretsFingerprintOutput(file, pubkey string) (string, error) {
	if pubkey != "" {
		fp, err := appconfig.PublicFingerprint(pubkey)
		if err != nil {
			return "", errors.New("that is not a valid secrets public key. it is the CARLOS_SECRETS_PUBKEY line carlos secrets genkey prints")
		}
		return fmt.Sprintf("that public key has fingerprint %s\n", fp), nil
	}
	fp, err := secretsKeyFingerprint(file)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("the secrets key in %s has fingerprint %s\n", file, fp) +
		fmt.Sprintln("carlos fleets ls shows the first 12 characters after sha256:"), nil
}

// runEnvAdopt is `carlos env adopt` (team-scoped credentials §5): an
// owner's act, through a console, marking an unbound environment as owned
// by a team scope.
func runEnvAdopt(args []string) {
	fs := flag.NewFlagSet("env adopt", flag.ExitOnError)
	app := appFlag(fs, "")
	environment := fs.String("environment", "", "the environment to adopt")
	scope := fs.String("scope", "", "the team scope that will own it")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	usage := "usage: carlos env adopt --app <a> --environment <e> --scope <s> [--console <origin>]"
	env, sc := strings.TrimSpace(*environment), strings.TrimSpace(*scope)
	if env == "" || sc == "" {
		log.Fatal(usage)
	}
	checkEnvironmentFlag(env)
	sess := requireEnvConsoleSession("adopt", *consoleFlag)
	printUsing(os.Stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, usage)
	out, err := sess.envAdopt(context.Background(), acct, app2, env, sc)
	if err != nil {
		log.Fatalf("env adopt: %v", err)
	}
	fmt.Fprintf(stdout, "%s environment %s is owned by team scope %s\n", colorFor(stdout).ok("adopted"), out.Environment, out.Scope)
	if len(out.Stripped) > 0 {
		mutedf(stdout, "  platform-managed keys left out, to be minted for this environment by the platform: %s\n", strings.Join(out.Stripped, ", "))
	}
}

// runEnvRelease is `carlos env release`: the mirror of adopt.
func runEnvRelease(args []string) {
	fs := flag.NewFlagSet("env release", flag.ExitOnError)
	app := appFlag(fs, "")
	environment := fs.String("environment", "", "the environment to release")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	usage := "usage: carlos env release --app <a> --environment <e> [--console <origin>]"
	env := strings.TrimSpace(*environment)
	if env == "" {
		log.Fatal(usage)
	}
	checkEnvironmentFlag(env)
	sess := requireEnvConsoleSession("release", *consoleFlag)
	printUsing(os.Stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, usage)
	out, err := sess.envRelease(context.Background(), acct, app2, env)
	if err != nil {
		log.Fatalf("env release: %v", err)
	}
	fmt.Fprintf(stdout, "%s environment %s from team scope %s; its platform credentials are revoked\n", colorFor(stdout).ok("released"), out.Environment, out.Scope)
}

// runEnvFork is `carlos env fork`: a new environment a team scope owns,
// holding the source's own keys.
func runEnvFork(args []string) {
	fs := flag.NewFlagSet("env fork", flag.ExitOnError)
	app := appFlag(fs, "")
	from := fs.String("from", "", "the environment to copy from (never the default bundle)")
	to := fs.String("to", "", "the environment to create")
	scope := fs.String("scope", "", "the team scope that will own it")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	usage := "usage: carlos env fork --app <a> --from <e> --to <n> --scope <s> [--console <origin>]"
	src, dst, sc := strings.TrimSpace(*from), strings.TrimSpace(*to), strings.TrimSpace(*scope)
	if src == "" || dst == "" || sc == "" {
		log.Fatal(usage)
	}
	checkEnvironmentFlag(src)
	checkEnvironmentFlag(dst)
	sess := requireEnvConsoleSession("fork", *consoleFlag)
	printUsing(os.Stdout, sess)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, usage)
	out, err := sess.envFork(context.Background(), acct, app2, src, dst, sc)
	if err != nil {
		log.Fatalf("env fork: %v", err)
	}
	fmt.Fprintf(stdout, "%s environment %s from %s, owned by team scope %s\n", colorFor(stdout).ok("forked"), out.To, out.From, out.Scope)
	if len(out.Stripped) > 0 {
		mutedf(stdout, "  platform-managed keys left out, to be minted for this environment by the platform: %s\n", strings.Join(out.Stripped, ", "))
	}
}

// requireEnvConsoleSession is requireAPISession for the env ownership
// verbs: they are console-authorized, owner-gated writes with no bucket
// form, because releasing an environment revokes the platform credentials
// minted for it, which only the console can do.
func requireEnvConsoleSession(verb, consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatalf("carlos env %s works through a console, and this shell is in direct bucket mode\n"+
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). An environment's team scope is an\n"+
			"owner's console-authorized write; unset the store env and run: carlos auth login --console <url>", verb)
	}
	return sess
}

// runEnvEffective is `carlos env effective`: for one route, every key it
// gets from the stored layers, which layer it comes from and which lower
// layers it hides (#522 §4.4). Console only: the route's environment comes
// from its instance record, which the console reads with the gate in front
// of it. Values set on the box itself (an exec route's own <host>.env, the
// agent's control vars) are not in the bucket and are not shown.
func runEnvEffective(args []string) {
	fs := flag.NewFlagSet("env effective", flag.ExitOnError)
	app := appFlag(fs, "")
	host := fs.String("host", "", "the route to show (one of the app's hosts)")
	asJSON := fs.Bool("json", false, "print the console's answer as JSON")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console origin to work through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	usage := "usage: carlos env effective --app <a> --host <h> [--json] [--console <origin>]"
	if *host == "" || fs.NArg() != 0 {
		log.Fatal(usage)
	}
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal(effectiveCopyDirect)
	}
	if !*asJSON {
		printUsing(os.Stdout, sess)
	}
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	app2 := resolvedApp(sess, acct, *app, usage)
	e, err := sess.configEffective(context.Background(), acct, app2, *host)
	if err != nil {
		log.Fatal(err)
	}
	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(e); err != nil {
			log.Fatal(err)
		}
		return
	}
	printEffective(os.Stdout, e)
}

// printEffective renders the effective view: a header naming the route and
// its environment, each layer's version, then one row per key. A layer that
// is no part of the merge is left out, as the console leaves it out.
func printEffective(w io.Writer, e apiConfigEffective) {
	c := colorFor(w)
	env := e.Environment
	if env == "" {
		env = "no environment"
	}
	if e.Owned {
		env += ", owned by a team"
	}
	fmt.Fprintf(w, "%s\n", c.head(fmt.Sprintf("%s (%s):", e.Host, env)))
	t := newTable(w)
	fmt.Fprintln(t, "LAYER\tVERSION")
	for _, l := range []struct {
		name string
		v    *apiLayerVersion
	}{{appconfig.FromDefault, e.Layers.Default}, {appconfig.FromEnvironment, e.Layers.Environment}, {appconfig.FromOverlay, e.Layers.Overlay}} {
		if l.v != nil {
			fmt.Fprintf(t, "%s\t%s\n", l.name, l.v.Version)
		}
	}
	t.Flush()
	fmt.Fprintln(w)
	t = newTable(w)
	fmt.Fprintln(t, "KEY\tKIND\tFROM\tHIDES\tVALUE")
	for _, v := range e.Vars {
		value := ""
		if v.Value != nil {
			value = *v.Value
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\n", v.Key, v.Kind, v.From, strings.Join(v.Shadows, ", "), value)
	}
	t.Flush()
}

// digestInput is `carlos env digest`'s flags, split out so the checks can be
// tested without a process exit.
type digestInput struct {
	kind, value  string
	valueSet     bool // --value given, so "" is a value rather than a missing flag
	envelopeFile string
	sealedTo     string
}

// The digest verb's refusals.
const (
	digestCopyKind          = `--kind must be "env" or "secret"`
	digestCopyNeedValue     = "--kind env needs --value"
	digestCopyEnvOnly       = "--envelope-file and --sealed-to are for --kind secret"
	digestCopyNeedEnvelope  = "--kind secret needs --envelope-file"
	digestCopySecretNoValue = "--value is for --kind env. for a secret, pass the sealed envelope with --envelope-file"
	digestCopyEmptyEnvelope = "%s is empty. it should contain the envelope that was sent"
)

// envDigest is appconfig.Digest of the var the flags describe: exactly the
// fields the console stores, so the answer matches the digest in a receipt
// or a listing for the same var (#522 §4.7 step 3). The envelope file is
// trimmed because a saved envelope usually ends in a newline that was never
// part of it.
func envDigest(in digestInput) (string, error) {
	switch in.kind {
	case "env":
		if in.envelopeFile != "" || in.sealedTo != "" {
			return "", errors.New(digestCopyEnvOnly)
		}
		if !in.valueSet {
			return "", errors.New(digestCopyNeedValue)
		}
		return appconfig.Digest(appconfig.Var{Kind: "env", Value: in.value}), nil
	case "secret":
		if in.valueSet {
			return "", errors.New(digestCopySecretNoValue)
		}
		if in.envelopeFile == "" {
			return "", errors.New(digestCopyNeedEnvelope)
		}
		raw, err := os.ReadFile(in.envelopeFile)
		if err != nil {
			return "", err
		}
		envelope := strings.TrimSpace(string(raw))
		if envelope == "" {
			return "", fmt.Errorf(digestCopyEmptyEnvelope, in.envelopeFile)
		}
		return appconfig.Digest(appconfig.Var{Kind: "secret", Envelope: envelope, SealedTo: in.sealedTo}), nil
	}
	return "", errors.New(digestCopyKind)
}

// runEnvDigest is `carlos env digest`. Local in both modes: it reads nothing
// but its own flags and the envelope file.
func runEnvDigest(args []string) {
	fs := flag.NewFlagSet("env digest", flag.ExitOnError)
	kind := fs.String("kind", "", `"env" for a plain var, "secret" for a sealed one`)
	value := fs.String("value", "", "the plain var's value (--kind env)")
	envelopeFile := fs.String("envelope-file", "", "a file containing the sealed envelope that was sent (--kind secret)")
	sealedTo := fs.String("sealed-to", "", "the fingerprint the secret was sealed to, as sent in sealed_to (--kind secret). carlos secrets set always sends one")
	fs.Usage = flagUsage(fs, "usage: carlos env digest --kind env --value <v>\n   or: carlos env digest --kind secret --envelope-file <path> [--sealed-to <fp>]")
	fs.Parse(args)
	if fs.NArg() != 0 {
		fs.Usage()
		os.Exit(2)
	}
	in := digestInput{kind: *kind, value: *value, envelopeFile: *envelopeFile, sealedTo: *sealedTo}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "value" {
			in.valueSet = true
		}
	})
	d, err := envDigest(in)
	if err != nil {
		log.Fatalf("env digest: %v", err)
	}
	fmt.Println(d)
}
