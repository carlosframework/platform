// Operator CLI verbs: route management (add/remove/instances) and the
// release pipeline (ship/promote/channels/rollback). Route verbs adapted
// from titogo internal/carlos/cli.go — deliberately thin: a route is a row,
// and starting the process is the agent's job.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/ledger"
	"github.com/carlosframework/platform/internal/ledger/carbon"
	"github.com/carlosframework/platform/internal/ledger/check"
	"github.com/carlosframework/platform/internal/ledger/contributors"
	"github.com/carlosframework/platform/internal/ledger/milestones"
	"github.com/carlosframework/platform/internal/ledger/prompts"
	"github.com/carlosframework/platform/internal/ledger/prompts/control"
	"github.com/carlosframework/platform/internal/ledger/prompts/leakscan"
	"github.com/carlosframework/platform/internal/ledger/prompts/redact"
	"github.com/carlosframework/platform/internal/ledger/prompts/store"
	"github.com/carlosframework/platform/internal/ledger/prompts/summarise"
	"github.com/carlosframework/platform/internal/ledger/prompts/transcript"
	"github.com/carlosframework/platform/internal/ledger/roadmap"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/version"
)

// stdout is the print seam for the four release-pipeline verbs that now
// speak the console API (ship/promote/channels/rollback): a package-level
// var rather than an os.Stdout literal, so a test can swap it for a buffer
// and assert on it. Every OTHER verb in this file still writes straight to
// os.Stdout/fmt.Printf, unchanged — this seam exists only where Task 5 added
// behaviour worth pinning with an assertion; log.Fatal paths are untouched by
// it on purpose, exactly as they were before.
var stdout io.Writer = os.Stdout

func dataDir() string {
	if d := os.Getenv("CARLOS_DATA_DIR"); d != "" {
		return d
	}
	return "/data"
}

func defaultRegistry() string { return filepath.Join(dataDir(), "registry.db") }

// reservedSlugs comes from configuration, not a hardcoded list (titogo's
// lesson: its reserved list named Tito features).
func reservedSlugs() map[string]bool {
	out := map[string]bool{}
	for _, s := range strings.Split(os.Getenv("CARLOS_RESERVED_SLUGS"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out[s] = true
		}
	}
	return out
}

func runAdd(args []string) {
	fs := flag.NewFlagSet("add", flag.ExitOnError)
	reg := fs.String("registry", defaultRegistry(), "registry database")
	app := fs.String("app", "", "app whose releases this route runs")
	acct := fs.String("account", "ops", "account (sqid or name) the app belongs to")
	slug := fs.String("slug", "", "root-domain short name (optional)")
	kind := fs.String("kind", "instance", "instance | service | static")
	socket := fs.String("socket", "", "unix socket upstream")
	addr := fs.String("addr", "", "TCP upstream host:port (whole-app tenants)")
	channel := fs.String("channel", "stable", "release channel to follow")
	hibernate := fs.Bool("hibernate", false, "hibernate when idle")
	statusNamed := fs.Bool("status-named", false, "opt this app into being named on the public status page")
	backing := fs.String("backing", "", `process backing: "" (agent exec child) | "unit" (carlos-app@<host> systemd unit)`)
	dbPath := fs.String("db", "", "instance database path")
	fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: carlos add [flags] <host>")
	}
	host := fs.Arg(0)
	if reservedSlugs()[*slug] {
		log.Fatalf("slug %q is reserved", *slug)
	}
	if *backing != "" && *backing != registry.BackingUnit {
		log.Fatalf("backing %q: want \"\" or %q", *backing, registry.BackingUnit)
	}
	if *socket == "" && *addr == "" && *kind == "instance" {
		if *backing == registry.BackingUnit {
			// The carlos-app@<host>.socket unit's path — enable that unit
			// alongside this route (or use -addr for a TCP-only app).
			*socket = filepath.Join("/run/carlos/apps", host+".sock")
		} else {
			*socket = filepath.Join("/run/carlos", host+".sock")
		}
	}
	// No DB default for unit tenants: their data lives in the unit's
	// StateDirectory (/var/lib/carlos-app/<host>), under a filename the APP
	// chooses (no platform-wide convention the way dataDir/<host>.db is for
	// exec children) — so there is no honest path to default to. -db stays
	// an explicit operator choice there, and ops.FleetDBs (the box-wide
	// litestream unit's config generator) only learns a unit tenant's
	// database path from this flag; leave it unset and that tenant's data
	// is replicated by nobody.
	if *dbPath == "" && *kind == "instance" && *backing != registry.BackingUnit {
		*dbPath = filepath.Join(dataDir(), host+".db")
	}
	// A hibernating unit tenant stops and starts with systemd, not the
	// agent — box-wide litestream (root) is the ONLY thing that can
	// replicate it, so skipping -db here is a genuine data-loss risk
	// (not just a missed nicety) the moment the unit is ever stopped for
	// idleness. Require it. A non-hibernating unit tenant is always running
	// and so has no equivalent forced moment of data being unreachable if
	// unreplicated — -db is still strongly recommended there but stays the
	// operator's call, unenforced.
	if *backing == registry.BackingUnit && *hibernate && *dbPath == "" {
		log.Fatalf("add %s: -backing unit -hibernate requires -db <path> — the box-wide litestream unit can't find a unit tenant's database on its own (see ops.FleetDBs)", host)
	}
	r, err := registry.Open(*reg)
	if err != nil {
		log.Fatal(err)
	}
	// The account is stamped on the row: it is what adopt and the edge build
	// this app's bucket keys from. Reads still fall back to the legacy
	// unqualified keys, so an unmigrated app added here keeps working.
	if err := r.Upsert(registry.Route{
		Host: host, Slug: *slug, Kind: *kind, Socket: *socket, Addr: *addr,
		App: *app, Account: resolveAccount(*reg, *acct),
		Channel: *channel, Hibernate: *hibernate, StatusNamed: *statusNamed, Backing: *backing,
		DBPath: *dbPath, Status: "ready",
	}); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("added %s\n", host)
}

func runRemove(args []string) {
	fs := flag.NewFlagSet("remove", flag.ExitOnError)
	reg := fs.String("registry", defaultRegistry(), "registry database")
	fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: carlos remove <host>")
	}
	r, err := registry.Open(*reg)
	if err != nil {
		log.Fatal(err)
	}
	// Data-safe by contract: stops routing the host, never touches its DB.
	if err := r.Delete(fs.Arg(0)); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("removed %s\n", fs.Arg(0))
}

func runInstances(args []string) {
	fs := flag.NewFlagSet("instances", flag.ExitOnError)
	reg := fs.String("registry", defaultRegistry(), "registry database")
	fs.Parse(args)
	r, err := registry.Open(*reg)
	if err != nil {
		log.Fatal(err)
	}
	routes, err := r.List()
	if err != nil {
		log.Fatal(err)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "HOST\tAPP\tKIND\tCHANNEL\tSTATUS\tVERSION\tHIB\tBACKING")
	for _, t := range routes {
		hib := ""
		if t.Hibernate {
			hib = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			t.Host, t.App, t.Kind, t.Channel, t.Status, t.Version, hib, t.Backing)
	}
	w.Flush()
}

// runRoute changes which release channel and/or which named config
// environment a route follows — the verb that exists so "move keymail.dev
// off canary/keymail" or "bind demo.go.tito.io to the demo environment" is a
// command instead of raw sqlite against a production registry. The two axes
// are independent (2026-08-02-pipelines-design.md §2): -channel says how
// mature a build is, -environment says what glue it's wired to
// (internal/appconfig's config.json default bundle, optionally overlaid by
// a named apps/<acct>/<app>/environments/<name>.json bundle — see
// appconfig.LoadMerged). At least one of the two flags is required; either
// may be given alone, or both together.
//
// The channel safety rail is the whole point of that half: adoption reads a
// route's channel and converges it onto whatever version that channel
// currently points at, so repointing a route to a channel holding a
// DIFFERENT version than the route is actually serving changes what
// production serves on the next adopt/recheck pass. Before writing
// anything, this resolves what the TARGET channel's signed pointer says
// (same env/store plumbing as runAccountsMigrate/verifyMigratedPointers:
// CARLOS_RELEASE_PUBKEY, the deployment store) and compares it — see
// routeVersionCheck — against what the route is actually serving. Two
// outcomes can be written: the versions agree (proceed unconditionally), or
// they genuinely disagree and the operator passed -allow-version-change
// (the one thing that flag means). Anything that leaves the comparison
// UNPROVEN — no pubkey, an unresolvable channel, a bad signature — is
// refused with NO override: -allow-version-change means "I know it's
// different, do it anyway," never "skip finding out."
//
// The environment rail is simpler and has no override: -environment names a
// bundle that must already exist in the bucket for the route's app+account
// (checked via appconfig.ListEnvironments, the same Store the channel rail
// uses — unavailable store fails closed exactly like the channel rail's
// missing-pubkey/missing-store cases), or the write is refused, naming
// `carlos env set -app <a> -environment <name> ...` as the way to create
// it first. "-environment -" (a literal single dash) clears the binding
// back to the app's default bundle and needs no bucket check — there is
// nothing to prove exists.
//
// When BOTH flags are given, both rails must resolve cleanly before EITHER
// axis writes: a single combined transaction (SetChannelsAndEnvironments)
// commits both columns for every candidate together, so a combined move can
// never leave a route repointed on one axis but not the other.
//
// -app's bulk form is all-or-nothing (2026-08-02 review, CRITICAL 1): every
// matched route's rail(s) are resolved BEFORE any write, and a single
// refusal — on EITHER axis — aborts the whole batch with every failure
// printed — never a half-moved app. It also excludes Platform routes with a
// printed reason, since a bulk sweep touching every tenant's minted route in
// one command is a different, riskier operation than "move this app's
// ordinary routes" — Platform routes stay opt-in, one -host at a time.
//
// A Platform+Canary route's Channel is a harder boundary: the domains
// reconciler's canary-minting pass (internal/domains/reconcile.go) is
// idempotent via `followed`, a check computed from THAT ROUTE'S OWN Channel
// column — not from the `byHost` map the same loop also sets but never
// reads for that purpose (a claim this comment got wrong in an earlier
// revision; re-review NEW 1 caught it). So ANY change to a Platform+Canary
// route's channel — not only a move off canary/*, moving BETWEEN two
// canary/* channels is just as reachable — makes `followed` false for the
// channel it left, and the next reconcile pass re-Upserts the same host
// from `firstReadyUpstream`, silently reverting this verb's write and
// blanking version/status/dns/cert/ENVIRONMENT columns to mintedRoute's
// zero values (mintedRoute never sets Environment — see its doc comment).
// platformCanaryOwnedRow refuses this unconditionally, structurally, for
// every candidate route in pass 1 below — not only in the -host branch —
// so it holds even if a future change lets -app include Platform routes.
// The SAME function guards the -environment axis (2026-08-02 review,
// IMPORTANT 4): the re-mint above rebuilds the whole ROW from mintedRoute,
// not just the channel it derives, so an environment binding on a
// Platform+Canary route is a binding on a row this verb does not own.
// registry.Upsert now preserves a non-empty Environment, which makes such a
// binding survivable rather than silently reverted — but "survives the
// reconciler" is not the same as "is owned by the operator", and an earlier
// revision of this comment argued from "reconcile does not DERIVE
// Environment", which was true and not the point. A plain Platform apex
// (non-Canary) is still bindable via -host on either axis.
// (A static, non-Canary Platform apex has no such trap: its idempotency
// guard, `hasApex`, never reads Channel at all, so -host may freely repoint
// one — though doing so while it happens to sit on a canary/* channel does
// make that canary's own `followed` check false, which mints a fresh canary
// host next pass. Additive, not reverted, but worth knowing.)
func runRoute(args []string) {
	fs := flag.NewFlagSet("route", flag.ExitOnError)
	regPath := fs.String("registry", defaultRegistry(), "registry database")
	host := fs.String("host", "", "the one route to repoint")
	app := fs.String("app", "", "repoint every non-platform route of this app")
	acctFilter := fs.String("account", "ops", `account (sqid or name) to filter -app routes by; "all" for every account`)
	channel := fs.String("channel", "", "release channel to subscribe the route(s) to")
	environment := fs.String("environment", "",
		`named config environment to bind the route(s) to (must already exist in the bucket); "-" clears to default`)
	allowVersionChange := fs.Bool("allow-version-change", false,
		"allow repointing to a channel that RESOLVES but holds a different version than the route currently serves "+
			"(never overrides an unresolvable target, a bad signature, or a missing pubkey)")
	dryRun := fs.Bool("dry-run", false, "run the full safety-rail check and print the plan, but write nothing")
	fs.Parse(args)

	const usage = "usage: carlos route -host <host> [-channel <channel>] [-environment <name>] [-registry <db>] [-allow-version-change] [-dry-run]\n" +
		"   or: carlos route -app <app> [-channel <channel>] [-environment <name>] [-account <sqid|name|all>] [-registry <db>] [-allow-version-change] [-dry-run]"
	if *host == "" && *app == "" {
		log.Fatal(usage)
	}
	if *host != "" && *app != "" {
		log.Fatal("route: -host and -app are mutually exclusive — name the one route, or the app whose routes to move\n\n" + usage)
	}
	if *channel == "" && *environment == "" {
		log.Fatal(`route: at least one of -channel or -environment is required. "" only means stable-by-default at route CREATION (carlos add) — ` +
			"this verb sets an explicit binding, and needs an explicit target to set it to.")
	}
	if *channel != "" && !release.ValidChannel(*channel) {
		log.Fatalf("route: %q is not a valid channel", *channel)
	}
	// "-" is the CLI-level "clear to default" sentinel, checked before
	// ValidEnvironmentName (which would otherwise accept it — a bare hyphen
	// fits [a-z0-9-]{1,32} — and treat it as a real bundle name). A real
	// environment named "-" is unreachable through this verb as a result;
	// that's an accepted asymmetry, not a bug (matches "-" as a stdin/stdout
	// sentinel elsewhere in Unix tooling).
	envClear := *environment == "-"
	// "default" gets its own refusal rather than falling through to the
	// generic one (2026-08-02 review, MINOR 7): it is a well-formed name that
	// is reserved, not a malformed one, and the generic message sent the
	// operator looking for a typo. It also keeps this refusal pinned to the
	// RESERVATION — with the reservation gone, the existence rail below would
	// still refuse "default" for an unrelated reason and a test asserting
	// only "refused" would not notice. Same wording as checkEnvironmentFlag's
	// (appconfig_cli.go), which every `carlos env`/`secrets` verb uses.
	if *environment == "default" {
		log.Fatal(`route: -environment default is refused: "default" already names the base bundle ` +
			"(config.json) every route gets when nothing is bound — use \"-environment -\" to clear a binding back to it")
	}
	if *environment != "" && !envClear && !appconfig.ValidEnvironmentName(*environment) {
		log.Fatalf("route: %q is not a valid environment name — want [a-z0-9-]{1,32}", *environment)
	}
	// resolvedEnv is what actually lands in the registry column: "" either
	// because -environment was never given (untouched — see the write step)
	// or because it was explicitly cleared.
	resolvedEnv := *environment
	if envClear {
		resolvedEnv = ""
	}

	r, err := registry.Open(*regPath)
	if err != nil {
		log.Fatal(err)
	}
	defer r.Close()

	var candidates []registry.Route
	if *host != "" {
		rt, err := r.Get(*host)
		if err != nil {
			log.Fatal(err)
		}
		if rt == nil {
			log.Fatalf("route: no route for host %q", *host)
		}
		candidates = []registry.Route{*rt}
	} else {
		routes, err := r.List()
		if err != nil {
			log.Fatal(err)
		}
		var wantAcct string
		if !strings.EqualFold(*acctFilter, "all") {
			wantAcct = resolveAccount(*regPath, *acctFilter)
		}
		for _, rt := range routes {
			if rt.App != *app {
				continue
			}
			if wantAcct != "" && release.RouteAccount(rt) != wantAcct {
				continue
			}
			if rt.Platform {
				// A bulk sweep changing every tenant's platform-minted route
				// in one command is a different, riskier operation than
				// "move this app's ordinary routes" — Platform routes stay
				// opt-in, one -host at a time. (Platform+Canary routes are
				// refused even via -host — see platformCanaryOwnedRow,
				// applied structurally below for every candidate, not just
				// here — so this exclusion is belt-and-braces for those, but
				// load-bearing for a plain Platform apex.)
				fmt.Printf("%s: skipped — platform-minted route; use -host %s to change it explicitly\n", rt.Host, rt.Host)
				continue
			}
			candidates = append(candidates, rt)
		}
		if len(candidates) == 0 {
			log.Fatalf("route: no non-platform routes for app %q (with the given -account filter, if any)", *app)
		}
	}

	// Pass 1: resolve every candidate's rail(s) WITHOUT writing anything. A
	// check-then-write-per-route loop can leave an -app bulk half-repointed
	// if a later route fails after earlier ones already wrote (CRITICAL 1) —
	// so every route's verdict, on EVERY axis touched, is known before the
	// first write happens.
	//
	// The Platform+Canary refusal is decided HERE, for every candidate,
	// rather than only in the -host branch above — a shared function both
	// forms go through — so it holds structurally even though only -host can
	// reach a Platform+Canary route today (-app already excludes every
	// Platform route). See runRoute's doc comment for why this refusal has
	// no override and applies to ANY channel change, not only leaving
	// canary/* — and why it is Channel-specific, never blocking the
	// -environment axis.
	type verdictKind int
	const (
		vNeedsCheck    verdictKind = iota // routeVersionCheck resolves this below
		vNoop                             // already on the target channel
		vSafe                             // resolved: proceed unconditionally
		vVersionChange                    // resolved, differs: overridable
		vUnproven                         // resolved, but nothing proves what would change: never overridable
		vPlatformOwned                    // Platform+Canary: reconciler owns this column, never overridable
	)
	type verdict struct {
		rt   registry.Route
		from string
		kind verdictKind
		note string
	}
	// chanVerdicts stays nil (len 0) when -channel was not given, so every
	// loop below that ranges over it is naturally a no-op — that IS the
	// "channel axis untouched" state, not a special case to guard against.
	var chanVerdicts []verdict
	if *channel != "" {
		chanVerdicts = make([]verdict, len(candidates))
		anyNeedsCheck := false
		for i, rt := range candidates {
			from := rt.Channel
			if from == "" {
				from = "stable"
			}
			switch {
			case from == *channel:
				chanVerdicts[i] = verdict{rt: rt, from: from, kind: vNoop}
			case platformCanaryOwnedRow(rt):
				chanVerdicts[i] = verdict{rt: rt, from: from, kind: vPlatformOwned, note: fmt.Sprintf(
					"Platform+Canary route on %s — its channel is derived and re-asserted by the domains\n"+
						"reconciler's canary-minting pass (internal/domains/reconcile.go), which is idempotent via a\n"+
						"check on THIS route's own Channel column; any change here is silently reverted on the next\n"+
						"reconcile pass. This verb does not own this column", from)}
			default:
				chanVerdicts[i] = verdict{rt: rt, from: from, kind: vNeedsCheck}
				anyNeedsCheck = true
			}
		}
		if anyNeedsCheck {
			// Resolved once, the same way verifyMigratedPointers does:
			// byte/version comparison needs the public key, not the signing key
			// — this verb never writes a release object, only the registry row.
			// A run needing no check at all (every candidate a no-op or
			// Platform+Canary-refused) never reaches here, so it needs no
			// store/pubkey configured.
			var pub ed25519.PublicKey
			if b := strings.TrimSpace(os.Getenv("CARLOS_RELEASE_PUBKEY")); b != "" {
				if p, perr := release.ParsePublicKey(b, "CARLOS_RELEASE_PUBKEY"); perr == nil {
					pub = p
				}
			}
			var store release.Store
			if pub != nil {
				store = openStore()
			}
			ctx := context.Background()
			for i := range chanVerdicts {
				if chanVerdicts[i].kind != vNeedsCheck {
					continue
				}
				rt := chanVerdicts[i].rt
				note, safe, overridable := routeVersionCheck(ctx, store, pub, release.RouteAccount(rt), rt, chanVerdicts[i].from, *channel)
				chanVerdicts[i].note = note
				switch {
				case safe:
					chanVerdicts[i].kind = vSafe
				case overridable:
					chanVerdicts[i].kind = vVersionChange
				default:
					chanVerdicts[i].kind = vUnproven
				}
			}
		}
	}

	// The environment rail: an existence check against the bucket, via the
	// same Store the channel rail uses (unavailable store fails closed
	// exactly like the channel rail's missing-pubkey/missing-store cases —
	// openStore's own log.Fatal). No override exists for a missing bundle:
	// unlike a version mismatch, there is no "I know it's different, do it
	// anyway" reading of binding a route to config that isn't there.
	type envVerdictKind int
	const (
		eNoop          envVerdictKind = iota // already bound to the target
		eWillWrite                           // clearing, or the bundle exists — proceed
		eMissing                             // named but absent in the bucket — refuse, no override
		ePlatformOwned                       // Platform+Canary: the reconciler owns this row, never overridable
	)
	type envVerdict struct {
		rt   registry.Route
		from string
		kind envVerdictKind
		note string
	}
	var envVerdicts []envVerdict
	if *environment != "" {
		envVerdicts = make([]envVerdict, len(candidates))
		var store release.Store
		// existsByApp caches one ListEnvironments call per distinct
		// (account, app) among the candidates (an -app -account all sweep can
		// span several accounts), mirroring the channel rail's "resolve once"
		// pattern — never opened at all when every candidate is already bound
		// to the target or the operator is clearing (envClear needs no bucket
		// check per the doc comment above). The key is BOTH halves of the
		// query it caches: keyed on account alone (2026-08-02 review, MINOR
		// 6) it would approve a bundle that exists for a different app in the
		// same account. Unreachable today — -app fixes rt.App and -host has
		// one candidate — which is exactly why it is worth keying correctly
		// now rather than after a future widening.
		existsByApp := map[string]map[string]bool{}
		ctx := context.Background()
		for i, rt := range candidates {
			from := rt.Environment
			switch {
			case from == resolvedEnv:
				envVerdicts[i] = envVerdict{rt: rt, from: from, kind: eNoop}
			case platformCanaryOwnedRow(rt):
				// Refused on the same terms as the channel axis, and for the
				// same structural reason: the reconciler rebuilds this row.
				// Placed before envClear so CLEARING is refused too — a
				// half-owned column would be the worst of both.
				envVerdicts[i] = envVerdict{rt: rt, from: from, kind: ePlatformOwned, note: "Platform+Canary route — its whole row is rebuilt by the domains\n" +
					"reconciler's canary-minting pass (internal/domains/reconcile.go) whenever that pass's `followed`\n" +
					"check goes false, from values it derives itself. This verb does not own this row.\n" +
					"A binding already on such a route (made before this rail existed) survives re-mints and cannot be\n" +
					"cleared here either: `carlos remove " + rt.Host + "` and let the next reconcile pass re-mint it clean"}
			case envClear:
				envVerdicts[i] = envVerdict{rt: rt, from: from, kind: eWillWrite}
			default:
				acct := release.RouteAccount(rt)
				ck := acct + "/" + rt.App
				names, cached := existsByApp[ck]
				if !cached {
					if store == nil {
						store = openStore()
					}
					list, lerr := appconfig.ListEnvironments(ctx, store, acct, rt.App)
					if lerr != nil {
						log.Fatalf("route: list environments for %s/%s: %v", acct, rt.App, lerr)
					}
					names = make(map[string]bool, len(list))
					for _, n := range list {
						names[n] = true
					}
					existsByApp[ck] = names
				}
				if names[*environment] {
					envVerdicts[i] = envVerdict{rt: rt, from: from, kind: eWillWrite}
				} else {
					envVerdicts[i] = envVerdict{rt: rt, from: from, kind: eMissing, note: fmt.Sprintf(
						"environment %q does not exist for %s/%s — create it first with `carlos env set -app %s -environment %s ...`",
						*environment, acct, rt.App, rt.App, *environment)}
				}
			}
		}
	}

	// Pass 2: any refusal, on EITHER axis, aborts the WHOLE batch — print
	// every one, write nothing. This is what makes the combined
	// -channel/-environment invocation atomic: neither axis's write call
	// below is reached unless every candidate cleared both rails.
	var refusals []string
	var toWrite []string
	for _, v := range chanVerdicts {
		switch v.kind {
		case vNoop:
			// handled in the final print loop
		case vSafe:
			toWrite = append(toWrite, v.rt.Host)
		case vVersionChange:
			if *allowVersionChange {
				toWrite = append(toWrite, v.rt.Host)
			} else {
				refusals = append(refusals, fmt.Sprintf("%s: %s (use -allow-version-change to override)", v.rt.Host, v.note))
			}
		case vUnproven:
			refusals = append(refusals, fmt.Sprintf(
				"%s: %s — refusing regardless of -allow-version-change: the comparison itself is unproven", v.rt.Host, v.note))
		case vPlatformOwned:
			refusals = append(refusals, fmt.Sprintf(
				"%s: %s — refusing regardless of -allow-version-change: no flag overrides a column this verb does not own",
				v.rt.Host, v.note))
		}
	}
	var envToWrite []string
	for _, v := range envVerdicts {
		switch v.kind {
		case eNoop:
			// handled in the final print loop
		case eWillWrite:
			envToWrite = append(envToWrite, v.rt.Host)
		case eMissing:
			refusals = append(refusals, fmt.Sprintf("%s: %s", v.rt.Host, v.note))
		case ePlatformOwned:
			refusals = append(refusals, fmt.Sprintf(
				"%s: %s — no flag overrides a row this verb does not own", v.rt.Host, v.note))
		}
	}
	if len(refusals) > 0 {
		for _, msg := range refusals {
			fmt.Fprintln(os.Stderr, msg)
		}
		fmt.Fprintf(os.Stderr, "route: %d of %d route(s) refused — nothing written\n", len(refusals), len(candidates))
		os.Exit(1)
	}

	switch {
	case *channel != "" && *environment != "":
		// Combined: one transaction, both columns, for every candidate that
		// cleared both rails above — including per-axis no-ops, which is
		// harmless (an UPDATE to the value already there) and keeps this
		// branch from having to reconcile two possibly-different host lists
		// into one atomic write.
		if !*dryRun {
			hosts := make([]string, len(candidates))
			for i, rt := range candidates {
				hosts[i] = rt.Host
			}
			if err := r.SetChannelsAndEnvironments(hosts, *channel, resolvedEnv); err != nil {
				log.Fatalf("route: write: %v — nothing written; the batch is one transaction", err)
			}
		}
	case *channel != "":
		if len(toWrite) > 0 && !*dryRun {
			if err := r.SetChannels(toWrite, *channel); err != nil {
				log.Fatalf("route: write: %v — nothing written; the batch is one transaction", err)
			}
		}
	case *environment != "":
		if len(envToWrite) > 0 && !*dryRun {
			if err := r.SetEnvironments(envToWrite, resolvedEnv); err != nil {
				log.Fatalf("route: write: %v — nothing written; the batch is one transaction", err)
			}
		}
	}

	prefix := ""
	if *dryRun {
		prefix = "(dry run) "
	}
	envLabel := func(e string) string {
		if e == "" {
			return "default"
		}
		return e
	}
	for i := range candidates {
		if chanVerdicts != nil {
			v := chanVerdicts[i]
			if v.kind == vNoop {
				fmt.Printf("%s: already following %s — nothing to do\n", v.rt.Host, *channel)
			} else {
				fmt.Printf("%s%s: %s -> %s (%s)\n", prefix, v.rt.Host, v.from, *channel, v.note)
			}
		}
		if envVerdicts != nil {
			v := envVerdicts[i]
			if v.kind == eNoop {
				fmt.Printf("%s: environment already %s — nothing to do\n", v.rt.Host, envLabel(resolvedEnv))
			} else {
				fmt.Printf("%s%s: environment %s -> %s\n", prefix, v.rt.Host, envLabel(v.from), envLabel(resolvedEnv))
			}
		}
	}
}

// platformCanaryOwnedRow reports whether the domains reconciler, not this
// verb, owns rt's row: true for any Platform+Canary route. See runRoute's doc
// comment for why — the canary-minting pass in internal/domains/reconcile.go
// is idempotent via `followed`, a check computed from THAT ROUTE'S OWN
// Channel column, not from the `byHost` map the same loop also sets but never
// reads for that purpose. Any change to the channel (not only a move off
// canary/*) makes `followed` false, and the next pass re-Upserts the whole
// row from mintedRoute's derived values.
//
// One function, both axes: -channel because the reconciler re-derives that
// column, -environment because it rebuilds the row the column lives on
// (2026-08-02 review, IMPORTANT 4).
func platformCanaryOwnedRow(rt registry.Route) bool {
	return rt.Platform && rt.Canary
}

// routeVersionCheck resolves the rail for one route: does moving it from
// fromChannel to toChannel change what gets served?
//
//   - safe=true: the comparison resolved and the two sides agree — proceed
//     unconditionally, nothing changes.
//   - safe=false, overridable=true: the comparison resolved and the two
//     sides genuinely disagree — -allow-version-change is the intended door.
//   - safe=false, overridable=false: nothing here PROVES what would change
//     (no pubkey, an unresolvable channel, a bad signature) — never
//     overridable.
//
// rt.Version — stamped by the last adopt pass — is the honest "what is this
// route actually serving" for an instance route. SetVersions is only ever
// called for Kind == instance, though, so a static route (or an instance
// never yet adopted) always has Version == "" — comparing that against a
// resolved target would either garble the message or force
// -allow-version-change unconditionally. For those, the only available proxy
// is what the route's CURRENT channel resolves to, compared against the
// target — both sides read through the identical release.Channel path the
// runtime itself uses.
func routeVersionCheck(ctx context.Context, store release.Store, pub ed25519.PublicKey, acct string, rt registry.Route, fromChannel, toChannel string) (note string, safe, overridable bool) {
	if pub == nil {
		return "cannot verify what the target channel serves: CARLOS_RELEASE_PUBKEY is not set", false, false
	}
	target, err := release.Channel(ctx, store, pub, acct, rt.App, toChannel)
	if err != nil {
		return fmt.Sprintf("target channel %s (%s) does not resolve: %v",
			toChannel, release.ChannelKey(acct, rt.App, toChannel), err), false, false
	}
	if rt.Version != "" {
		if target.Version == rt.Version {
			return fmt.Sprintf("version unchanged: %s", target.Version), true, false
		}
		return fmt.Sprintf("version changing: %s -> %s (route is running %s, %s currently serves %s)",
			rt.Version, target.Version, rt.Version, toChannel, target.Version), false, true
	}
	current, err := release.Channel(ctx, store, pub, acct, rt.App, fromChannel)
	if err != nil {
		return fmt.Sprintf("route has no recorded version, and its current channel %s (%s) does not resolve\n"+
			"either, so there is nothing to compare against: %v",
			fromChannel, release.ChannelKey(acct, rt.App, fromChannel), err), false, false
	}
	if current.Version == target.Version {
		return fmt.Sprintf("version unchanged: %s (route has no adopted Version; compared %s's pointer against %s's)",
			target.Version, fromChannel, toChannel), true, false
	}
	return fmt.Sprintf("version changing: %s -> %s (route has no adopted Version; %s currently serves %s, %s currently serves %s)",
		current.Version, target.Version, fromChannel, current.Version, toChannel, target.Version), false, true
}

// accountFlags registers the -account (and its -registry seam) every app verb
// carries. -account takes a sqid OR a name, resolved against the registry's
// materialized accounts; it defaults to the built-in ops account, so a
// single-tenant deployment never types it. Reads fall back to the legacy
// unqualified keys either way, so an unmigrated app keeps working.
//
// Returns the raw flag value alongside a resolver thunk, rather than the
// resolved value alone, because resolution has to happen AFTER fs.Parse —
// and it opens the registry, which a verb that never uses the account should
// not pay for. The raw pointer exists for API mode (cli.go's four
// console-API verbs): they must send the -account value verbatim (a
// developer laptop has no local registry to resolve it against, and the
// console does its own resolution against the caller's memberships), and
// reading it straight off this return value keeps that path from being
// string-coupled to this function's internal flag name the way
// fs.Lookup("account") would be.
func accountFlags(fs *flag.FlagSet) (raw *string, resolve func() string) {
	acct := fs.String("account", "ops", "account (sqid or name) the app belongs to")
	regPath := fs.String("registry", defaultRegistry(), "registry database (resolves -account)")
	return acct, func() string { return resolveAccount(*regPath, *acct) }
}

func openStore() release.Store {
	if b := os.Getenv("CARLOS_DEPLOYMENT_BUCKET"); b != "" {
		s, err := release.NewS3Store(context.Background(), b)
		if err != nil {
			log.Fatal(err)
		}
		return s
	}
	if d := os.Getenv("CARLOS_DEPLOYMENT_DIR"); d != "" {
		return release.NewDirStore(d)
	}
	log.Fatal("set CARLOS_DEPLOYMENT_BUCKET (S3) or CARLOS_DEPLOYMENT_DIR (local)")
	return nil
}

func signingKey() ed25519.PrivateKey {
	k, err := release.ParseSigningKey(os.Getenv("CARLOS_RELEASE_KEY"), "CARLOS_RELEASE_KEY")
	if err != nil {
		log.Fatal(err)
	}
	return k
}

// releaseSigner is the identity the write verbs sign with: the root key, or a
// scoped key travelling with the grant that authorises it.
//
// The grant is discovered from CARLOS_RELEASE_GRANT, exactly as the key is
// discovered from CARLOS_RELEASE_KEY — secret manager to shell variable to
// process memory, never disk. A scoped key with no grant beside it is fatal
// here rather than three machines away: a scoped seed alone proves nothing,
// so it would sign pointers nothing in the fleet will ever accept, and the
// failure would surface as an unexplained signature error on a box.
//
// That check is only possible because a scoped seed is tagged (release's
// ScopedKeyPrefix). Both kinds of key are otherwise 32 random bytes.
func releaseSigner() release.Signer {
	raw := os.Getenv("CARLOS_RELEASE_KEY")
	key, err := release.ParseSigningKey(raw, "CARLOS_RELEASE_KEY")
	if err != nil {
		log.Fatal(err)
	}
	blob := strings.TrimSpace(os.Getenv("CARLOS_RELEASE_GRANT"))
	if blob == "" {
		if release.IsScopedSeed(raw) {
			log.Fatal("CARLOS_RELEASE_KEY holds a scoped key but CARLOS_RELEASE_GRANT is not set — a scoped key alone proves nothing; set the grant blob that was printed beside the key by `carlos release-keygen -scope`")
		}
		return release.RootSigner(key)
	}
	// A grant is only meaningful against the key the fleet trusts, so scoped
	// signing needs the deployment's public key too — the same value every box
	// is configured with, not a new secret.
	if strings.TrimSpace(os.Getenv("CARLOS_RELEASE_PUBKEY")) == "" {
		log.Fatal("CARLOS_RELEASE_GRANT is set, so this is a scoped key: signing also needs the deployment's root public key in CARLOS_RELEASE_PUBKEY, which is what the grant is checked against")
	}
	sg, err := release.ScopedSigner(key, blob, publicKey())
	if err != nil {
		log.Fatal(err)
	}
	return sg
}

func publicKey() ed25519.PublicKey {
	k, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		log.Fatal(err)
	}
	return k
}

func runShip(args []string) {
	fs := flag.NewFlagSet("ship", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw, acctOf := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to ship through (API mode only; default: the only logged-in one)")
	kind := fs.String("kind", "binary", "binary | static")
	ver := fs.String("version", "", "version (git short sha)")
	target := fs.String("target", "linux-arm64", "GOOS-GOARCH the binary was built for (binary kind, single file)")
	fs.Parse(args)
	if *app == "" || *ver == "" || fs.NArg() == 0 {
		log.Fatal("usage: carlos ship -app <a> -version <sha> [-kind binary|static] [-console <origin>] <files-or-site-dir>")
	}

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		if err := runShipAPI(sess, acctRaw, fs, *app, *ver, *kind, *target); err != nil {
			log.Fatal(err)
		}
		return
	}

	files := map[string][]byte{}
	arts := map[string]release.Artifact{}
	addFile := func(name string, data []byte) {
		files[name] = data
		sum := sha256.Sum256(data)
		arts[name] = release.Artifact{File: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	}
	if *kind == "static" {
		// A static release is one deterministic artifact: site.tar.gz of the
		// given directory, so re-shipping an unchanged tree is byte-identical.
		if fs.NArg() != 1 {
			log.Fatal("static ship takes exactly one site directory")
		}
		data, err := edge.PackDir(fs.Arg(0))
		if err != nil {
			log.Fatal(err)
		}
		addFile("site.tar.gz", data)
	} else if fs.NArg() == 1 {
		// The adopt pass looks artifacts up by GOOS-GOARCH, so a binary's
		// artifact key is its target, not its build filename (learned live
		// 2026-08-01: a basename-keyed artifact is invisible to every host).
		data, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			log.Fatal(err)
		}
		addFile(*target, data)
	} else {
		// Multiple files: pre-named per target (linux-arm64, linux-amd64, ...).
		for _, path := range fs.Args() {
			data, err := os.ReadFile(path)
			if err != nil {
				log.Fatal(err)
			}
			addFile(filepath.Base(path), data)
		}
	}
	m := release.Manifest{
		Schema: 1, App: *app, Version: *ver, Kind: *kind,
		BuiltBy: "carlos " + version.Build, BuiltAt: time.Now().UTC().Format(time.RFC3339),
		Artifacts: arts,
	}
	if err := release.Ship(context.Background(), openStore(), acctOf(), m, files); err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(stdout, "shipped %s %s (%d artifacts)\n", *app, *ver, len(files))
}

// shipTargetRe validates a binary artifact's part name client-side, against
// the exact shape the server enforces (targetRe, internal/console/apicli.go)
// — checked here too so a malformed name (a build filename shipped without
// -target, say) is refused before a single byte crosses the wire, rather
// than after paying for the whole upload and hitting the server's own 400.
var shipTargetRe = regexp.MustCompile(`^[a-z0-9]+-[a-z0-9]+$`)

// runShipAPI is runShip's API-mode body: the raw -account flag value goes
// straight to the console (never acctOf/resolveAccount — there is no local
// registry to resolve against on a developer laptop). Unlike the direct-mode
// body above, artifacts are streamed from disk by path (apiSession.ship
// reads them lazily) rather than buffered into memory here first — for a
// static release, whose bytes only exist in memory (edge.PackDir's tarball),
// that means writing them to a scratch temp file first so there is a path to
// hand over at all.
//
// Returns an error rather than calling log.Fatal itself (the caller does
// that): log.Fatal calls os.Exit immediately, which skips every deferred
// function — including the static kind's scratch temp file cleanup below,
// up to 256MiB per invocation. Returning lets that defer actually run on
// every exit path, fatal or not.
func runShipAPI(sess *apiSession, acctRaw *string, fs *flag.FlagSet, app, ver, kind, target string) error {
	acct := *acctRaw
	files := map[string]string{}
	if kind == "static" {
		if fs.NArg() != 1 {
			return errors.New("static ship takes exactly one site directory")
		}
		data, err := edge.PackDir(fs.Arg(0))
		if err != nil {
			return err
		}
		tmp, err := os.CreateTemp("", "carlos-ship-*.tar.gz")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		if _, err := tmp.Write(data); err != nil {
			tmp.Close()
			return err
		}
		if err := tmp.Close(); err != nil {
			return err
		}
		files["site.tar.gz"] = tmp.Name()
	} else if fs.NArg() == 1 {
		files[target] = fs.Arg(0)
	} else {
		// Multiple files: pre-named per target (linux-arm64, linux-amd64,
		// ...) by basename, exactly like the direct-mode body above.
		for _, path := range fs.Args() {
			files[filepath.Base(path)] = path
		}
	}

	// Client-side name check, binary kind only (a static release's one part
	// is always named "site.tar.gz" above, never a caller-supplied name) —
	// same shape the server enforces, checked here so a bad basename is
	// named and refused before anything is stat'd or dialed.
	if kind != "static" {
		for name, path := range files {
			if !shipTargetRe.MatchString(name) {
				return fmt.Errorf("ship: invalid artifact name %q (from %s) — want a GOOS-GOARCH shape like linux-arm64 "+
					"(pass -target to name a single file explicitly)", name, path)
			}
		}
	}

	// Pre-flight: every artifact path must exist before the console is ever
	// dialed or a byte moves — a typo'd path must fail clean here, not after
	// the "using ..." line already printed.
	for name, path := range files {
		if _, err := os.Stat(path); err != nil {
			return fmt.Errorf("ship: artifact %q: %w", name, err)
		}
	}

	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	res, err := sess.ship(context.Background(), acct, app, ver, kind, files)
	if err != nil {
		return err
	}
	if res.NoOp {
		fmt.Fprintf(stdout, "already shipped %s %s — identical content, nothing to do\n", app, ver)
	} else {
		fmt.Fprintf(stdout, "shipped %s %s\n", app, ver)
	}
	return nil
}

// runPromote points a channel at a shipped version, with the ladder enforced:
// beta is entered from edge and stable from beta, so "it was signed off on
// beta" means something. Canary channels are never refused (the fleet runs on
// them), a repeated command is a no-op success, and -hotfix is the one
// bypass — explicit, so it can be seen.
func runPromote(args []string) {
	fs := flag.NewFlagSet("promote", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	hotfix := fs.Bool("hotfix", false, "bypass the channel ladder (recorded as a hotfix)")
	acctRaw, acctOf := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to promote through (API mode only; default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" || fs.NArg() != 2 {
		log.Fatal("usage: carlos promote -app <a> [-hotfix] [-console <origin>] <version> <channel>")
	}
	version, channel := fs.Arg(0), fs.Arg(1)

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		if *hotfix {
			// A hotfix bypasses the signed ladder's ordering check entirely —
			// an operator act, recorded as such (spec §3). The console's own
			// promote door (handleAPIPromote) has no hotfix field at all, so
			// there is no way to express this through the API even in
			// principle; refuse before ever dialing out, rather than let the
			// flag silently do nothing.
			log.Fatal("hotfix is an operator act — use the direct path (CARLOS_DEPLOYMENT_BUCKET) or the console")
		}
		acct := *acctRaw
		fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
		res, err := sess.promote(context.Background(), acct, *app, version, channel)
		if err != nil {
			log.Fatal(err)
		}
		if res.NoOp {
			fmt.Fprintf(stdout, "%s %s is already on %s — nothing to do\n", *app, version, channel)
		} else {
			fmt.Fprintf(stdout, "promoted %s %s -> %s\n", *app, version, channel)
		}
		return
	}

	res, err := releaseSigner().PromoteOnLadder(context.Background(), openStore(),
		acctOf(), *app, channel, version,
		release.PromoteOptions{Hotfix: *hotfix, Actor: promoteActor()})
	if err != nil {
		log.Fatal(err)
	}
	switch {
	case res.NoOp:
		fmt.Fprintf(stdout, "%s %s is already on %s — nothing to do\n", *app, version, channel)
	case res.Hotfix:
		fmt.Fprintf(stdout, "promoted %s %s -> %s (HOTFIX: ladder bypassed, recorded)\n", *app, version, channel)
	default:
		fmt.Fprintf(stdout, "promoted %s %s -> %s\n", *app, version, channel)
	}
}

// promoteActor names who is promoting, for the pointer's audit trail: the
// logged-in console identity when this terminal has one, and otherwise the
// operator's user@host. Never fatal and never blocking — a release verb runs
// from CI as often as from a laptop, and "we don't know who" is a worse
// answer than "someone on this machine", but neither is worth refusing a
// promotion over.
func promoteActor() string {
	if c, err := loggedInCredential(""); err == nil && c.Address != "" {
		return c.Address
	}
	return defaultLabel()
}

func runChannels(args []string) {
	fs := flag.NewFlagSet("channels", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw, acctOf := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to read through (API mode only; default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos channels -app <a> [-account <sqid-or-name>] [-console <origin>]")
	}

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		acct := *acctRaw
		fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
		chans, err := sess.channels(context.Background(), acct, *app)
		if err != nil {
			log.Fatal(err)
		}
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "CHANNEL\tVERSION\tPROMOTED")
		for _, ch := range chans {
			if ch.Err != "" {
				fmt.Fprintf(w, "%s\tERROR: %s\t\n", ch.Channel, ch.Err)
				continue
			}
			fmt.Fprintf(w, "%s\t%s\t%s\n", ch.Channel, ch.Version, ch.PromotedAt)
		}
		w.Flush()
		return
	}

	acct := acctOf()
	s := openStore()
	prefix := release.ChannelsPrefix(acct, *app)
	keys, err := s.List(context.Background(), prefix)
	if err != nil {
		log.Fatal(err)
	}
	pub := publicKey()
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "CHANNEL\tVERSION\tPROMOTED")
	for _, k := range keys {
		name := strings.TrimSuffix(strings.TrimPrefix(k, prefix), ".json")
		cp, err := release.Channel(context.Background(), s, pub, acct, *app, name)
		if err != nil {
			fmt.Fprintf(w, "%s\tERROR: %v\t\n", name, err)
			continue
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", name, cp.Version, cp.PromotedAt.Format(time.RFC3339))
	}
	w.Flush()
}

func runRollback(args []string) {
	fs := flag.NewFlagSet("rollback", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw, acctOf := accountFlags(fs)
	consoleFlag := fs.String("console", "", "console origin to roll back through (API mode only; default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" || fs.NArg() != 1 {
		log.Fatal("usage: carlos rollback -app <a> [-console <origin>] <channel>")
	}

	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess != nil {
		acct := *acctRaw
		fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
		if err := sess.rollback(context.Background(), acct, *app, fs.Arg(0)); err != nil {
			log.Fatal(err)
		}
		fmt.Fprintf(stdout, "rolled back %s %s\n", *app, fs.Arg(0))
		return
	}

	if err := releaseSigner().Rollback(context.Background(), openStore(), acctOf(), *app, fs.Arg(0)); err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(stdout, "rolled back %s %s\n", *app, fs.Arg(0))
}

// ledgerUsage lists every `carlos ledger` sub-verb — printed for a bare
// `carlos ledger`, an unrecognized sub, and `-h`, matching RunAuth/
// RunAccounts/RunEnv's own bare/unknown/-h behaviour (auth.go, accounts.go,
// appconfig_cli.go): "-h" is never special-cased inside a sub's own
// flag.FlagSet, it just isn't a recognized args[0] here either, so it falls
// through to this same text.
const ledgerUsage = `usage: carlos ledger <command>

commands:
  append  -app <a> [-account <acct>] <ledger> <entry.json|->
                                       append one JSON entry to the chain —
                                       reads the file, or stdin with "-";
                                       validated as JSON before it is sent
  head    -app <a> [-account <acct>] <ledger>
                                       print the chain's HEAD.json verbatim
  log     -app <a> [-account <acct>] [-n 20] [-json] <ledger>
                                       print the chain newest first, one line
                                       per entry (ts, writer, key, payload) —
                                       every entry re-hashed on the way out,
                                       so what you read is what was stored;
                                       -json emits the raw page objects
  list    -app <a> [-account <acct>]
                                       list this app's ledger names and its
                                       publish manifest (what's public, if
                                       anything)
  publish -app <a> [-account <acct>] [-public=true|false] [-title <t>] <ledger>...
                                       add these ledgers to what this app
                                       serves publicly (additive: the ones
                                       already public stay public, and an
                                       omitted -title keeps the stored one);
                                       -public=false removes just these,
                                       taking the app private only when
                                       nothing is left
  blob    -app <a> [-account <acct>] <ledger> <file>...
                                       upload one or more content-addressed
                                       blobs (create-only; re-upload of
                                       identical bytes is a no-op)
  roadmap publish -app <a> [-account <acct>] [-file docs/ledgers/roadmap.json]
                  [-note <s>] [-dry-run] [-force]
                                       publish docs/ledgers/roadmap.json: the
                                       file's bytes go up as a blob, and one
                                       chain entry records that blob's hash
                                       plus the item counts. A publish whose
                                       sha matches the chain's current head
                                       is a no-op unless -force is set.
                                       -dry-run prints the payload and its
                                       sha and touches nothing — no console
                                       session, no network call.
  milestones accrue -app <a> [-account <acct>] [-repos <owner/repo,...>]
                     [-overlay docs/ledgers/milestones.json]
                     [-since YYYY-MM-DD] [-max 200] [-tags-only]
                     [-dry-run] [-yes]
                                       collect git tags and merged PRs across
                                       -repos (via gh, on THIS machine) plus
                                       the curated overlay file, and append
                                       only what the chain doesn't already
                                       have — idempotent: a re-run over
                                       unchanged history appends nothing.
                                       -dry-run reads the chain and prints
                                       what would be appended but writes
                                       nothing; without -yes, confirms
                                       interactively before appending.
  carbon accrue -app <a> [-account <acct>] [-transcripts <dir>]
                [-from YYYY-MM-DD] [-to YYYY-MM-DD] [-source <label>]
                [-note <s>] [-dry-run] [-yes]
                carbon accrue -extrapolated <row.json> -app <a>
                [-account <acct>] [-note <s>] [-dry-run] [-yes]
                                       accrue THIS machine's local Claude
                                       transcript token usage (never web/app
                                       sessions) into one day-aligned period
                                       per run. Dedup is per-source interval
                                       overlap, not an id: re-running with
                                       nothing new since this source's last
                                       period says so and appends nothing;
                                       a period intersecting one already
                                       published is refused, naming both.
                                       -extrapolated hand-writes a row
                                       (basis=extrapolated, note required)
                                       for a window local transcripts have
                                       already been pruned from — it ignores
                                       -from/-to/-transcripts entirely; the
                                       row file names its own period.
  contributors accrue -app <a> [-account <acct>] [-repos <owner/repo,...>]
                       [-overlay docs/ledgers/contributors.json]
                       [-since YYYY-MM-DD] [-dry-run] [-yes] [-force]
                                       collect commits and public profiles
                                       (via gh, on THIS machine) across
                                       -repos, apply the curated overlay,
                                       and publish the current contributor
                                       snapshot as one full-replacement
                                       entry — idempotent: a re-run whose
                                       snapshot is unchanged from the head
                                       entry appends nothing. -force appends
                                       even when unchanged. -dry-run reads
                                       the head entry and prints the
                                       snapshot but writes nothing; without
                                       -yes, confirms interactively before
                                       appending.
  prompts sweep [-transcripts <dir>] [-terms <file>] [-threshold 3]
                 [-sessions <file>]
  prompts build -contributor <name> [-transcripts <dir>] [-personal <file>]
                 [-sessions <file>] [-terms <file>] [-threshold 3]
                 [-source <label>] [-no-summaries] [-max-calls N] [-dry-run]
                                       the prompt registry's two OFFLINE verbs
                                       (§3.3), run on the machine the
                                       transcripts are on and nowhere else.
                                       sweep scores every raw transcript
                                       against the crown-jewel term list and
                                       prints proposed sessions-file lines; it
                                       appends nothing itself. build redacts,
                                       summarises, re-scans its own output with
                                       an independently written scanner and
                                       promotes — writing local state only.
                                       Neither verb publishes anything: that is
                                       the third verb below, and there is no
                                       --force and no --skip-scan on any side
                                       of it.
  prompts publish -app <a> [-account <acct>] [-yes] [-dry-run]
                                       the registry's one NETWORKED verb: it
                                       re-scans the built corpus with the same
                                       scanner the build used — the pass that
                                       gates the bytes actually going up —
                                       uploads every blob this machine has not
                                       already put up, then appends ONE entry
                                       carrying the manifest's hash and the
                                       aggregate counts. It never builds; a
                                       publish whose manifest matches the
                                       chain's head appends nothing; blobs go
                                       up before the entry that names them, so
                                       a failure leaves orphan blobs rather
                                       than an entry pointing at nothing.
                                       -dry-run reads the head and prints what
                                       it would spend, sending nothing; without
                                       -yes, confirms interactively.
  check   -app <a> [-account <acct>] [-transcripts <dir>] [-horizon 7]
                   [-timeout 10s] [-json]
                                       §5.3's freshness verb: one line per
                                       ledger this binary knows how to check
                                       — owed work, not file age. Exits 1
                                       only when a line is genuinely owed or
                                       warn; an unreachable console or a
                                       chain that failed verification renders
                                       that line unknown and NEVER sets the
                                       exit code (a nag that fires on a
                                       flaky console trains people to ignore
                                       it). -horizon is the local transcript
                                       prune horizon in days, past which an
                                       unaccrued carbon day warns rather than
                                       just owes; -json prints
                                       {"lines":[{"ledger","state","detail"}]}
                                       instead of the table.
  verify  -app <a> -account <sqid> -url <https://status-host> <ledger>
                                       walk a PUBLISHED chain over plain
                                       HTTPS and re-hash every entry — needs
                                       NO credentials, so anyone can check a
                                       published ledger. -account here is the
                                       account SQID, not a name: the public
                                       status-host path is keyed by sqid.

Every sub above except "verify -url" goes through the console API — this
terminal never touches bucket credentials directly (spec §2.3,
docs/superpowers/specs/2026-08-03-open-ledgers-design.md). [-console
<origin>] picks which logged-in console when more than one is configured.
`

// RunLedger dispatches the ledger sub-verbs.
func RunLedger(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, ledgerUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "append":
		runLedgerAppend(args[1:])
	case "head":
		runLedgerHead(args[1:])
	case "log":
		runLedgerLog(args[1:])
	case "list":
		runLedgerList(args[1:])
	case "publish":
		runLedgerPublish(args[1:])
	case "blob":
		runLedgerBlob(args[1:])
	case "roadmap":
		RunLedgerRoadmap(args[1:])
	case "milestones":
		RunLedgerMilestones(args[1:])
	case "carbon":
		RunLedgerCarbon(args[1:])
	case "contributors":
		RunLedgerContributors(args[1:])
	case "prompts":
		RunLedgerPrompts(args[1:])
	case "check":
		runLedgerCheck(args[1:])
	case "verify":
		runLedgerVerify(args[1:])
	default:
		fmt.Fprint(os.Stderr, ledgerUsage)
		os.Exit(1)
	}
}

// ledgerAPISession resolves this terminal's console session for a ledger
// sub-verb that writes or reads through the console (every sub except
// `verify -url`, which never calls this at all). Unlike promote/channels/
// rollback/ship, ledgers have no direct-bucket mode to fall back to — spec
// §2.3 is unconditional: a contributor machine gets no bucket credentials,
// full stop. resolveMode returning (nil, nil) means CARLOS_DEPLOYMENT_BUCKET
// or _DIR is set, i.e. direct mode is what this terminal is configured for —
// which for every OTHER release verb is a valid path to take, but for ledger
// is refused here rather than silently reinterpreted or left for a caller
// to nil-dereference.
func ledgerAPISession(consoleFlag string) *apiSession {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal("carlos ledger always goes through the console API — no bucket credentials in a terminal " +
			"(spec §2.3); run carlos auth login -console <url>, or unset CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR")
	}
	return sess
}

// ledgerAccountFlag registers the ONE account flag a ledger verb has, in
// place of accountFlags. accountFlags also registers -registry, the local
// registry database that resolves an account name in DIRECT-bucket mode —
// and ledgerAPISession refuses direct mode outright (spec §2.3: no bucket
// credentials in a terminal). A -registry flag on these verbs is therefore
// dead: nothing here ever opens a registry, and offering the flag advertises
// a mode that does not exist. The account is resolved server-side, by the
// console, against the caller's own memberships — which is why -account
// takes a sqid OR a name here and needs no local database to do it.
func ledgerAccountFlag(fs *flag.FlagSet) *string {
	return fs.String("account", "ops", "account (sqid or name) the app belongs to — resolved by the console")
}

func runLedgerAppend(args []string) {
	fs := flag.NewFlagSet("ledger append", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	consoleFlag := fs.String("console", "", "console origin to append through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" || fs.NArg() != 2 {
		log.Fatal("usage: carlos ledger append -app <a> [-account <acct>] <ledger> <entry.json|->")
	}
	name, src := fs.Arg(0), fs.Arg(1)
	if !ledger.ValidName(name) {
		log.Fatalf("ledger append: invalid ledger name %q", name)
	}

	// Read and validate the payload BEFORE ever dialing the console — a
	// malformed entry is the caller's mistake to see immediately, not a
	// round trip and a server-side 400.
	var raw []byte
	var err error
	if src == "-" {
		raw, err = io.ReadAll(os.Stdin)
	} else {
		raw, err = os.ReadFile(src)
	}
	if err != nil {
		log.Fatalf("ledger append: %v", err)
	}
	if !json.Valid(raw) {
		log.Fatalf("ledger append: %s is not valid JSON", src)
	}

	sess := ledgerAPISession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	a, err := sess.ledgerAppend(context.Background(), *acctRaw, *app, name, json.RawMessage(raw))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(stdout, "appended to %s: entry #%d (sha %s)\n", name, a.Count, a.SHA256[:12])
}

// runLedgerHead prints HEAD.json verbatim — no "using ... as ..." banner
// line first, unlike every other sub here, so the output stays valid JSON a
// script can pipe straight into `jq` rather than a human-readable line plus
// a JSON blob.
func runLedgerHead(args []string) {
	fs := flag.NewFlagSet("ledger head", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	consoleFlag := fs.String("console", "", "console origin to read through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" || fs.NArg() != 1 {
		log.Fatal("usage: carlos ledger head -app <a> [-account <acct>] <ledger>")
	}
	name := fs.Arg(0)
	if !ledger.ValidName(name) {
		log.Fatalf("ledger head: invalid ledger name %q", name)
	}

	sess := ledgerAPISession(*consoleFlag)
	h, err := sess.ledgerHead(context.Background(), *acctRaw, *app, name)
	if err != nil {
		log.Fatal(err)
	}
	b, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprintln(stdout, string(b))
}

// runLedgerLog walks the chain backwards through the console's read door,
// newest first. It is the human (and script) end of the same door accrual
// tools dedup against, so it inherits the property that matters: every entry
// printed here was re-hashed against what the chain claims for it before the
// console handed it over.
//
// -n larger than one page is not one big request — MaxWalk bounds a page,
// and this follows the cursor it is handed, which is exactly how a chain is
// meant to be read.
func runLedgerLog(args []string) {
	fs := flag.NewFlagSet("ledger log", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	n := fs.Int("n", 20, "how many entries to print, newest first")
	asJSON := fs.Bool("json", false, "print the console's raw page objects instead of one line per entry")
	consoleFlag := fs.String("console", "", "console origin to read through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" || fs.NArg() != 1 {
		log.Fatal("usage: carlos ledger log -app <a> [-account <acct>] [-n 20] [-json] <ledger>")
	}
	name := fs.Arg(0)
	if !ledger.ValidName(name) {
		log.Fatalf("ledger log: invalid ledger name %q", name)
	}
	if *n < 1 {
		log.Fatalf("ledger log: -n must be at least 1, got %d", *n)
	}

	sess := ledgerAPISession(*consoleFlag)
	// No banner in -json mode, for head's reason: the output is something a
	// script pipes into jq, and a human-readable line would break it.
	if !*asJSON {
		fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	}

	var cur ledger.Cursor
	left := *n
	for left > 0 {
		limit := left
		if limit > ledger.MaxWalk {
			limit = ledger.MaxWalk
		}
		page, err := sess.ledgerEntries(context.Background(), *acctRaw, *app, name, cur, limit)
		if err != nil {
			log.Fatal(err)
		}
		if *asJSON {
			fmt.Fprintln(stdout, strings.TrimRight(string(page.raw), "\n"))
		} else {
			for _, s := range page.Entries {
				fmt.Fprintf(stdout, "%s  %s  %s  %s\n",
					s.Entry.TS, s.Entry.Writer, s.Key, ledgerPayloadLine(s.Entry.Payload))
			}
		}
		left -= len(page.Entries)
		// A page with no entries would otherwise spin this loop forever
		// against a console that keeps handing back the same cursor.
		if page.Next == nil || len(page.Entries) == 0 {
			return
		}
		cur = *page.Next
	}
}

// ledgerPayloadLine compacts a payload onto the single line the log prints.
// A payload is arbitrary tenant JSON that may well have been appended
// pretty-printed; one entry per line is what makes the output greppable.
// Compaction only removes insignificant whitespace — a newline INSIDE a JSON
// string is already escaped, so nothing here can break the line.
func ledgerPayloadLine(p json.RawMessage) string {
	var b bytes.Buffer
	if err := json.Compact(&b, p); err != nil {
		return string(p)
	}
	return b.String()
}

func runLedgerList(args []string) {
	fs := flag.NewFlagSet("ledger list", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	consoleFlag := fs.String("console", "", "console origin to read through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos ledger list -app <a> [-account <acct>]")
	}

	sess := ledgerAPISession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	body, err := sess.ledgerList(context.Background(), *acctRaw, *app)
	if err != nil {
		log.Fatal(err)
	}
	var res struct {
		Manifest *ledger.Manifest `json:"manifest"`
		Ledgers  []string         `json:"ledgers"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		log.Fatalf("ledger list: unreadable response: %v", err)
	}

	switch {
	case res.Manifest == nil:
		fmt.Fprintln(stdout, "not published — nothing is public for this app yet")
	case res.Manifest.Public:
		title := res.Manifest.Title
		if title == "" {
			title = *app
		}
		fmt.Fprintf(stdout, "published %q: %s\n", title, strings.Join(res.Manifest.Ledgers, ", "))
	default:
		fmt.Fprintln(stdout, "unpublished (public=false)")
	}
	if len(res.Ledgers) == 0 {
		fmt.Fprintln(stdout, "no ledgers yet")
		return
	}
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "LEDGER")
	for _, n := range res.Ledgers {
		fmt.Fprintln(w, n)
	}
	w.Flush()
}

func runLedgerPublish(args []string) {
	fs := flag.NewFlagSet("ledger publish", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	public := fs.Bool("public", true, "serve these ledgers publicly (-public=false unpublishes)")
	title := fs.String("title", "", "display title for the published set")
	consoleFlag := fs.String("console", "", "console origin to publish through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" || fs.NArg() == 0 {
		log.Fatal("usage: carlos ledger publish -app <a> [-account <acct>] [-public=true|false] [-title <t>] <ledger>...")
	}
	names := fs.Args()
	for _, n := range names {
		if !ledger.ValidName(n) {
			log.Fatalf("ledger publish: invalid ledger name %q", n)
		}
	}

	sess := ledgerAPISession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	m := ledger.Manifest{Public: *public, Ledgers: names, Title: *title}
	got, err := sess.ledgerPublish(context.Background(), *acctRaw, *app, m)
	if err != nil {
		log.Fatal(err)
	}
	// Report the RESULTING public set, never the argument: publish is
	// additive and unpublish removes by name, so the app's public set after
	// this call is something only the server can say. Echoing `names` here
	// would tell a caller who published `prompts` that prompts is what is
	// public — when carbon is public too, or, on an unpublish, when carbon is
	// what is left.
	verb := "published"
	if !*public {
		verb = "unpublished"
	}
	if len(got.Ledgers) == 0 {
		fmt.Fprintf(stdout, "%s %s: no public ledgers\n", verb, *app)
		return
	}
	fmt.Fprintf(stdout, "%s %s: public ledgers now [%s]\n", verb, *app, strings.Join(got.Ledgers, " "))
}

func runLedgerBlob(args []string) {
	fs := flag.NewFlagSet("ledger blob", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	consoleFlag := fs.String("console", "", "console origin to upload through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" || fs.NArg() < 2 {
		log.Fatal("usage: carlos ledger blob -app <a> [-account <acct>] <ledger> <file>...")
	}
	name := fs.Arg(0)
	if !ledger.ValidName(name) {
		log.Fatalf("ledger blob: invalid ledger name %q", name)
	}
	files := fs.Args()[1:]

	sess := ledgerAPISession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			log.Fatalf("ledger blob: %v", err)
		}
		if len(data) > ledger.MaxBlob {
			log.Fatalf("ledger blob: %s is %d bytes, exceeds the %d byte cap", path, len(data), ledger.MaxBlob)
		}
		sha, err := sess.ledgerBlob(context.Background(), *acctRaw, *app, name, data)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Fprintf(stdout, "%s: %s\n", path, sha)
	}
}

// roadmapLedgerName is the one ledger name this sub-verb ever writes to —
// hardcoded rather than taken as an argument, because "roadmap" is the
// ledger's identity, not a caller choice (unlike append/blob/publish, which
// are generic over any ledger name).
const roadmapLedgerName = "roadmap"

// roadmapLedgerUsage is RunLedgerRoadmap's own usage line, printed for a
// bare "carlos ledger roadmap", an unrecognized sub, and "-h" — the same
// bare/unknown/-h convention ledgerUsage itself follows.
const roadmapLedgerUsage = `usage: carlos ledger roadmap <command>

commands:
  publish -app <a> [-account <acct>] [-file docs/ledgers/roadmap.json]
          [-note <s>] [-dry-run] [-force]
                                       publish the curated roadmap file (see
                                       carlos ledger -h)
`

// RunLedgerRoadmap dispatches the roadmap sub-verb group under "ledger".
func RunLedgerRoadmap(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, roadmapLedgerUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "publish":
		runLedgerRoadmapPublish(args[1:])
	default:
		fmt.Fprint(os.Stderr, roadmapLedgerUsage)
		os.Exit(1)
	}
}

// runLedgerRoadmapPublish is the CLI end of §3.5's roadmap chain: the file's
// bytes go up as a content-addressed blob, and one entry records that blob's
// hash plus a summary of its items — never the file's bytes twice.
//
// Order matters and is fixed: parse+validate the file (so a malformed input
// is the caller's mistake to see immediately, matching append's own
// before-dialing check) → BuildPayload → (unless -dry-run) read the current
// head → blob upload → append. Blob before append, never the other way
// round: the chain must only ever commit to a blob that is already stored.
func runLedgerRoadmapPublish(args []string) {
	fs := flag.NewFlagSet("ledger roadmap publish", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	file := fs.String("file", "docs/ledgers/roadmap.json", "path to the curated roadmap file (repo-relative)")
	note := fs.String("note", "", "override the published entry's note (defaults to the file's own note)")
	dryRun := fs.Bool("dry-run", false, "print the payload and its sha; touch nothing — no console session, no network call")
	force := fs.Bool("force", false, "append even if the published sha is unchanged")
	consoleFlag := fs.String("console", "", "console origin to publish through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos ledger roadmap publish -app <a> [-account <acct>] [-file docs/ledgers/roadmap.json] [-note <s>] [-dry-run] [-force]")
	}

	raw, err := os.ReadFile(*file)
	if err != nil {
		log.Fatalf("ledger roadmap publish: %v", err)
	}
	if _, err := roadmap.Parse(raw); err != nil {
		log.Fatalf("ledger roadmap publish: %v", err)
	}
	payload, err := roadmap.BuildPayload(raw, *file)
	if err != nil {
		log.Fatalf("ledger roadmap publish: %v", err)
	}
	if *note != "" {
		payload.Note = *note
	}

	if *dryRun {
		pretty, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Fprintln(stdout, string(pretty))
		return
	}

	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		log.Fatal(err)
	}

	sess := ledgerAPISession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)

	if !*force {
		page, err := sess.ledgerEntries(context.Background(), *acctRaw, *app, roadmapLedgerName, ledger.Cursor{}, 1)
		if err != nil && !errors.Is(err, errNoLedgerHead) {
			log.Fatal(err)
		}
		if err == nil && len(page.Entries) > 0 {
			var head struct {
				BlobSHA256 string `json:"blob_sha256"`
			}
			if uerr := json.Unmarshal(page.Entries[0].Entry.Payload, &head); uerr == nil &&
				head.BlobSHA256 != "" && head.BlobSHA256 == payload.BlobSHA256 {
				fmt.Fprintf(stdout, "roadmap unchanged (sha256 %s) — nothing appended\n", payload.BlobSHA256[:12])
				return
			}
		}
	}

	if _, err := sess.ledgerBlob(context.Background(), *acctRaw, *app, roadmapLedgerName, raw); err != nil {
		log.Fatal(err)
	}
	a, err := sess.ledgerAppend(context.Background(), *acctRaw, *app, roadmapLedgerName, json.RawMessage(payloadJSON))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(stdout, "published roadmap: entry #%d (sha %s), blob %s\n",
		a.Count, a.SHA256[:12], payload.BlobSHA256[:12])
}

// ---- carlos ledger milestones ----

// milestonesLedgerName is the one ledger name this sub-verb ever writes to
// — hardcoded rather than taken as an argument, for roadmapLedgerName's own
// reason: "milestones" is the ledger's identity, not a caller choice.
const milestonesLedgerName = "milestones"

// defaultMilestoneRepos is -repos' default: the four carlosframework repos
// with public GitHub history worth collecting from at the time this task
// was written. An operator naming a different set on the command line
// entirely replaces this list — it is a default, not a floor.
var defaultMilestoneRepos = []string{
	"carlosframework/platform",
	"carlosframework/rastrillo",
	"carlosframework/website",
	"carlosframework/skills",
}

// milestonesLedgerUsage is RunLedgerMilestones' own usage line, printed for
// a bare "carlos ledger milestones", an unrecognized sub, and "-h" — the
// same bare/unknown/-h convention ledgerUsage and roadmapLedgerUsage follow.
var milestonesLedgerUsage = "usage: carlos ledger milestones <command>\n\n" +
	"commands:\n" +
	"  accrue -app <a> [-account <acct>] [-repos " + strings.Join(defaultMilestoneRepos, ",") + "]\n" +
	"         [-overlay docs/ledgers/milestones.json] [-since YYYY-MM-DD] [-max 200]\n" +
	"         [-tags-only] [-dry-run] [-yes]\n" +
	"                                       collect and append new milestones (see carlos ledger -h)\n"

// RunLedgerMilestones dispatches the milestones sub-verb group under
// "ledger".
func RunLedgerMilestones(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, milestonesLedgerUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "accrue":
		runLedgerMilestonesAccrue(args[1:])
	default:
		fmt.Fprint(os.Stderr, milestonesLedgerUsage)
		os.Exit(1)
	}
}

// newMilestonesGH is the seam runLedgerMilestonesAccrue calls through
// instead of milestones.NewGH directly, so a test can substitute a *GH
// whose Run reads fixtures instead of shelling out to a real `gh` (which
// this sandbox — and most CI — has neither installed nor authenticated).
var newMilestonesGH = milestones.NewGH

// milestonesTagsOnlySource wraps a milestones.Source so -tags-only skips
// the merged-PRs gh call ENTIRELY, rather than fetching PRs and discarding
// them — the whole point of the flag is to spend fewer gh calls.
type milestonesTagsOnlySource struct {
	milestones.Source
}

func (milestonesTagsOnlySource) MergedPRs(ctx context.Context, repo string, since time.Time) ([]milestones.Milestone, error) {
	return nil, nil
}

// confirmYes reads one line from stdin and reports whether the operator
// answered yes ("y" or "yes", case-insensitive) — the interactive
// confirmation runLedgerMilestonesAccrue uses when -yes is not set
// (Idempotency #6).
func confirmYes() bool {
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "y" || line == "yes"
}

// splitCommaList splits a comma-separated flag value into its trimmed,
// non-empty parts — the same convention runReleaseKeygen's -scope parsing
// uses.
func splitCommaList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// runLedgerMilestonesAccrue is the CLI end of §3.6's milestones chain — see
// the plan's "Idempotency, exactly" subsection, which this implements
// step by step:
//
//  1. Walk the WHOLE chain (SeenIDs, through the console's read door) to
//     collect what's already appended, before collecting anything new.
//  2. A chain that outgrew MaxChainWalk, or that has an entry with no id,
//     is a hard error — never a partial scan, never a partial dedup.
//  3. Collect candidates (tags, merged PRs, curated overlay); assign ids;
//     Pending drops seen ids and within-run duplicates (first wins).
//  4. Pending sorts ascending by (date, id).
//  5. More than -max pending refuses, naming the count.
//  6. Print the table; append in order unless -dry-run; confirm unless -yes.
//  7. A failure mid-run reports exactly how many landed — safe to re-run,
//     because step 1 always re-reads the chain from scratch.
func runLedgerMilestonesAccrue(args []string) {
	fs := flag.NewFlagSet("ledger milestones accrue", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	repos := fs.String("repos", strings.Join(defaultMilestoneRepos, ","), "comma-separated owner/repo list to collect tags and merged PRs from")
	overlayPath := fs.String("overlay", "docs/ledgers/milestones.json", "path to the curated milestones overlay file (repo-relative); empty to skip it")
	since := fs.String("since", "", "only collect merged PRs merged on/after this date (YYYY-MM-DD); default 730 days back")
	max := fs.Int("max", milestones.DefaultMax, "refuse to append more than this many pending milestones in one run")
	tagsOnly := fs.Bool("tags-only", false, "skip merged PRs; collect tags and the curated overlay only")
	dryRun := fs.Bool("dry-run", false, "read the chain and print what would be appended; append nothing")
	yes := fs.Bool("yes", false, "append without an interactive confirmation")
	consoleFlag := fs.String("console", "", "console origin to accrue through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos ledger milestones accrue -app <a> [-account <acct>] [-repos <owner/repo,...>] " +
			"[-overlay docs/ledgers/milestones.json] [-since YYYY-MM-DD] [-max 200] [-tags-only] [-dry-run] [-yes]")
	}
	repoList := splitCommaList(*repos)

	sinceTime := time.Now().UTC().AddDate(0, 0, -730)
	if *since != "" {
		t, err := time.Parse("2006-01-02", *since)
		if err != nil {
			log.Fatalf("ledger milestones accrue: -since: %v", err)
		}
		sinceTime = t
	}

	// The overlay file is read and validated BEFORE ever dialing the
	// console — a malformed curated file is the operator's mistake to see
	// immediately, matching roadmap publish's own before-dialing check.
	var overlay []milestones.Milestone
	if *overlayPath != "" {
		raw, err := os.ReadFile(*overlayPath)
		if err != nil {
			log.Fatalf("ledger milestones accrue: %v", err)
		}
		overlay, err = milestones.ParseOverlay(raw)
		if err != nil {
			log.Fatalf("ledger milestones accrue: %v", err)
		}
	}

	sess := ledgerAPISession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	ctx := context.Background()

	// Idempotency #1-2: the whole chain, every time, before collecting
	// anything new — including under -dry-run, which reads HEAD+entries and
	// only skips the WRITE at the end.
	seen, err := sess.ledgerSeenIDs(ctx, *acctRaw, *app, milestonesLedgerName, milestones.MaxChainWalk)
	if err != nil {
		log.Fatal(err)
	}

	var src milestones.Source = newMilestonesGH()
	if *tagsOnly {
		src = milestonesTagsOnlySource{src}
	}
	all, err := milestones.Collect(ctx, src, repoList, overlay, sinceTime, seen)
	if err != nil {
		log.Fatal(err)
	}
	pending := milestones.Pending(all, seen)

	// Validate the WHOLE pending slice before anything is written — a
	// locally-detectable invalid milestone must never land a partial write.
	// The run is refused entirely here, before the table is even printed,
	// rather than failing partway through the append loop after some
	// milestones have already landed.
	for i, m := range pending {
		if err := m.Valid(); err != nil {
			log.Fatalf("ledger milestones accrue: pending milestone %d of %d (%q) is invalid, refusing the whole run before appending anything: %v", i+1, len(pending), m.ID, err)
		}
	}

	if len(pending) > *max {
		log.Fatalf("ledger milestones accrue: %d pending milestones exceeds -max %d — raise -max or narrow -since", len(pending), *max)
	}

	if len(pending) > 0 {
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "DATE\tKIND\tREPO\tTITLE")
		for _, m := range pending {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", m.Date, m.Kind, m.Repo, m.Title)
		}
		w.Flush()
	}

	if len(pending) == 0 {
		fmt.Fprintln(stdout, "nothing pending — the chain already has everything collected")
		return
	}
	if *dryRun {
		fmt.Fprintf(stdout, "-dry-run: %d milestone(s) would be appended; nothing written\n", len(pending))
		return
	}
	if !*yes {
		fmt.Fprintf(stdout, "append %d milestone(s) to %q? [y/N] ", len(pending), milestonesLedgerName)
		if !confirmYes() {
			fmt.Fprintln(stdout, "aborted — nothing appended")
			return
		}
	}

	landed := 0
	for _, m := range pending {
		// m.Valid() was already checked for every item in `pending` above,
		// before the table was even printed — nothing here re-checks it.
		payload, err := json.Marshal(m)
		if err != nil {
			log.Fatalf("ledger milestones accrue: appended %d of %d before failing: %v", landed, len(pending), err)
		}
		if _, err := sess.ledgerAppend(ctx, *acctRaw, *app, milestonesLedgerName, json.RawMessage(payload)); err != nil {
			log.Fatalf("ledger milestones accrue: appended %d of %d before failing: %v", landed, len(pending), err)
		}
		landed++
	}
	fmt.Fprintf(stdout, "appended %d milestone(s)\n", landed)
}

// ---- carlos ledger carbon ----

// carbonLedgerName is the one ledger name this sub-verb ever writes to —
// hardcoded for milestonesLedgerName's own reason: "carbon" is the ledger's
// identity, not a caller choice.
const carbonLedgerName = "carbon"

// carbonLedgerUsage is RunLedgerCarbon's own usage line, printed for a bare
// "carlos ledger carbon", an unrecognized sub, and "-h" — the same
// bare/unknown/-h convention every other ledger usage constant follows.
var carbonLedgerUsage = "usage: carlos ledger carbon <command>\n\n" +
	"commands:\n" +
	"  accrue -app <a> [-account <acct>] [-transcripts <dir>] [-from YYYY-MM-DD]\n" +
	"         [-to YYYY-MM-DD] [-source <label>] [-note <s>] [-dry-run] [-yes]\n" +
	"  accrue -extrapolated <row.json> -app <a> [-account <acct>] [-note <s>]\n" +
	"         [-dry-run] [-yes]\n" +
	"                                       accrue local transcript usage or\n" +
	"                                       hand-write a pruned window (see\n" +
	"                                       carlos ledger -h). -extrapolated\n" +
	"                                       ignores -from/-to/-transcripts —\n" +
	"                                       the row file names its own period\n" +
	"                                       and reads no local transcripts.\n"

// RunLedgerCarbon dispatches the carbon sub-verb group under "ledger".
func RunLedgerCarbon(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, carbonLedgerUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "accrue":
		runLedgerCarbonAccrue(args[1:])
	default:
		fmt.Fprint(os.Stderr, carbonLedgerUsage)
		os.Exit(1)
	}
}

// carbonExtrapolatedRow is the hand-written shape "-extrapolated <file>"
// reads: Eleven's row minus everything this tool derives itself (source,
// basis, the kg figures, factors, not_counted). Parsed strict
// (DisallowUnknownFields, plan §Task 3) so a typo'd key is the operator's
// mistake to see immediately rather than a silently-ignored field.
type carbonExtrapolatedRow struct {
	PeriodStart      string `json:"period_start"`
	PeriodEnd        string `json:"period_end"`
	Sessions         int    `json:"sessions"`
	OutputTokens     int64  `json:"output_tokens"`
	FreshInputTokens int64  `json:"fresh_input_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	Note             string `json:"note"`
}

// parseCarbonExtrapolatedRow strictly parses an -extrapolated file and
// requires a non-empty note BEFORE carbon.BuildPayload ever sees it — the
// same reason BuildPayload's own basis-conditional check exists, checked
// here too so the operator sees it as the very first thing wrong with the
// file, before period or token fields are even considered.
func parseCarbonExtrapolatedRow(raw []byte) (carbonExtrapolatedRow, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var row carbonExtrapolatedRow
	if err := dec.Decode(&row); err != nil {
		return carbonExtrapolatedRow{}, fmt.Errorf("not a valid extrapolated row: %w", err)
	}
	if strings.TrimSpace(row.Note) == "" {
		return carbonExtrapolatedRow{}, fmt.Errorf("note is required and must be non-empty for an extrapolated row — an estimate with no stated method is a number pretending to be a measurement")
	}
	return row, nil
}

// carbonDayEnd is the last instant of a YYYY-MM-DD UTC day, inclusive — the
// upper bound ScanTranscripts' [from,to] window needs to count every message
// written on period_end without reaching into the next day.
func carbonDayEnd(day string) (time.Time, error) {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is not a YYYY-MM-DD UTC day", day)
	}
	return t.UTC().Add(24*time.Hour - time.Nanosecond), nil
}

// carbonDayStart is the first instant of a YYYY-MM-DD UTC day — the lower
// bound a scan uses once period_start is already known (every case except
// genesis, which has nothing to bound by yet and passes the zero Time
// instead). ScanTranscripts skips a file by mtime before ever reading it, so
// bounding this tightly is what keeps a routine watermark-continuation run
// from re-reading a machine's entire local archive every time.
func carbonDayStart(day string) (time.Time, error) {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return time.Time{}, fmt.Errorf("%q is not a YYYY-MM-DD UTC day", day)
	}
	return t.UTC(), nil
}

// runLedgerCarbonAccrue is the CLI end of §3.1's carbon chain. The steps
// below are the plan's "Flow, exactly", numbered to match:
//
//  1. Resolve the source label — -source, else $CARLOS_LEDGER_SOURCE, else
//     the salt file (generated on first use) — BEFORE dialing the console,
//     so a first run's file creation is visible in its own right.
//  2. Walk the WHOLE chain (ledgerScan, cross-checked against HEAD's own
//     count) and turn it into THIS source's periods (carbon.Periods) — an
//     entry that doesn't parse as a carbon row is a hard error naming the
//     key, no matter which source it belongs to (all-or-nothing accounting).
//  3. Resolve period_end (-to, else yesterday UTC) and period_start (-from,
//     else the day after this source's newest period, else — at genesis —
//     the earliest local transcript day, which is the one case that forces
//     a transcript scan before the period is even known).
//  4. period_start > period_end: nothing to accrue, exit clean.
//  5. Refuse a period that intersects any of THIS source's existing
//     periods, naming both.
//  6. Scan transcripts over the period (reusing genesis's scan if one
//     already happened); build and validate the payload.
//  7. Warn if this source's watermark is older than the oldest local
//     transcript day — a gap only -extrapolated can fill.
//  8. Print the row; -dry-run stops here having written nothing but the
//     salt file; confirm unless -yes.
//  9. Append one entry.
//
// -extrapolated replaces steps 3, 6 and 7 with a strict parse of a
// hand-written row: basis is forced to "extrapolated", note is required
// (parseCarbonExtrapolatedRow), and the same overlap refusal (step 5)
// applies against the period the file itself names. -from, -to and
// -transcripts are all ignored with -extrapolated — the row file names its
// own period and carries its own numbers, and there is no local transcript
// scan on this path at all.
func runLedgerCarbonAccrue(args []string) {
	fs := flag.NewFlagSet("ledger carbon accrue", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	transcripts := fs.String("transcripts", "", "local transcript root (default: $CLAUDE_PROJECTS_DIR, else ~/.claude/projects); ignored with -extrapolated, which reads no local transcripts at all")
	from := fs.String("from", "", "period_start override (YYYY-MM-DD UTC); default: the day after this source's newest period, or the earliest local transcript day at genesis; ignored with -extrapolated, whose period comes from the row file")
	to := fs.String("to", "", "period_end override (YYYY-MM-DD UTC); default: yesterday (UTC); ignored with -extrapolated, whose period comes from the row file")
	sourceFlag := fs.String("source", "", "override the source label (default: $CARLOS_LEDGER_SOURCE, else the salt file, generated on first use)")
	note := fs.String("note", "", "optional note carried on a measured row (ignored with -extrapolated, whose note comes from the row file and is required there)")
	extrapolatedPath := fs.String("extrapolated", "", "path to a hand-written {period_start,period_end,sessions,output_tokens,fresh_input_tokens,cache_read_tokens,note} row — publishes basis=extrapolated for a window local transcripts no longer cover")
	dryRun := fs.Bool("dry-run", false, "print what would be appended; append nothing")
	yes := fs.Bool("yes", false, "append without an interactive confirmation")
	consoleFlag := fs.String("console", "", "console origin to accrue through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos ledger carbon accrue -app <a> [-account <acct>] [-transcripts <dir>] " +
			"[-from YYYY-MM-DD] [-to YYYY-MM-DD] [-source <label>] [-note <s>] [-dry-run] [-yes]\n" +
			"   or: carlos ledger carbon accrue -extrapolated <row.json> -app <a> [-account <acct>] [-note <s>] [-dry-run] [-yes]")
	}

	// Step 1. -source is checked against the SAME shape SourceLabel already
	// holds $CARLOS_LEDGER_SOURCE to — a typo'd flag value must be refused
	// here, not silently accepted as a brand-new source with no overlap
	// protection of its own (it would still pass Payload's laxer wire-shape
	// allowlist, which exists to accept ANY future SourceLabel output, not
	// to validate an operator's typing).
	src := *sourceFlag
	if src != "" {
		if !carbon.ValidSourceLabel(src) {
			log.Fatalf("ledger carbon accrue: -source %q is not a name-pair label like ada-stargazing", src)
		}
	} else {
		var err error
		src, err = carbon.SourceLabel()
		if err != nil {
			log.Fatalf("ledger carbon accrue: %v", err)
		}
	}
	fmt.Fprintf(stdout, "source: %s\n", src)

	// -extrapolated's file is read and strictly parsed before dialing too —
	// a malformed hand-written row is the operator's mistake to see
	// immediately, matching every other before-dialing check in this file.
	var extraRow *carbonExtrapolatedRow
	if *extrapolatedPath != "" {
		raw, err := os.ReadFile(*extrapolatedPath)
		if err != nil {
			log.Fatalf("ledger carbon accrue: %v", err)
		}
		row, err := parseCarbonExtrapolatedRow(raw)
		if err != nil {
			log.Fatalf("ledger carbon accrue: -extrapolated %s: %v", *extrapolatedPath, err)
		}
		extraRow = &row
	}

	sess := ledgerAPISession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	ctx := context.Background()

	// Step 2.
	var steps []ledger.Step
	if err := sess.ledgerScan(ctx, *acctRaw, *app, carbonLedgerName, carbon.MaxChainWalk, func(s ledger.Step) error {
		steps = append(steps, s)
		return nil
	}); err != nil {
		log.Fatalf("ledger carbon accrue: %v", err)
	}
	covered, err := carbon.Periods(steps, src)
	if err != nil {
		log.Fatalf("ledger carbon accrue: %v", err)
	}

	var payload carbon.Payload
	var skippedLines int

	if extraRow != nil {
		proposed := carbon.Period{Start: extraRow.PeriodStart, End: extraRow.PeriodEnd}
		if err := proposed.Valid(); err != nil {
			log.Fatalf("ledger carbon accrue: -extrapolated %s: %v", *extrapolatedPath, err)
		}
		for _, c := range covered {
			if proposed.Overlaps(c) {
				log.Fatalf("ledger carbon accrue: refusing to append %s: it overlaps %s already published by this source (%s) — narrow -from, or publish a correction as a new period",
					proposed, c, src)
			}
		}
		u := carbon.Usage{
			Sessions: extraRow.Sessions, OutputTokens: extraRow.OutputTokens,
			FreshInputTokens: extraRow.FreshInputTokens, CacheReadTokens: extraRow.CacheReadTokens,
		}
		payload, err = carbon.BuildPayload(u, proposed, src, carbon.BasisExtrapolated, extraRow.Note)
		if err != nil {
			log.Fatalf("ledger carbon accrue: %v", err)
		}
	} else {
		// Step 3 (period_end half) — independent of transcripts.
		periodEnd := *to
		if periodEnd == "" {
			periodEnd = time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
		}

		root := *transcripts
		if root == "" {
			var err error
			root, err = carbon.DefaultRoot()
			if err != nil {
				log.Fatalf("ledger carbon accrue: %v", err)
			}
		}

		// doScan runs ScanTranscripts at most once, ignoring `from` on any
		// call after the first (the memoized cache): the common re-accrual
		// case (period_start known from the watermark) calls it exactly
		// once, at step 6, bounded from period_start's own day — reading
		// this machine's whole local archive every routine run is what
		// made MaxTranscriptFiles reachable by archive size rather than by
		// anything the accrual actually needed. Genesis is the one caller
		// that must pass the zero Time: it doesn't know period_start yet,
		// because ITS scan is how that day gets found — and the same scan
		// then answers Sum() below without walking the tree twice.
		var scan *carbon.Scan
		doScan := func(from time.Time) *carbon.Scan {
			if scan != nil {
				return scan
			}
			toTime, err := carbonDayEnd(periodEnd)
			if err != nil {
				log.Fatalf("ledger carbon accrue: -to %q: %v", periodEnd, err)
			}
			s, err := carbon.ScanTranscripts(ctx, root, from, toTime)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					log.Fatalf("ledger carbon accrue: no transcript directory at %s — point -transcripts at this machine's ~/.claude/projects, or set $CLAUDE_PROJECTS_DIR", root)
				}
				log.Fatalf("ledger carbon accrue: %v", err)
			}
			scan = s
			return scan
		}

		// Step 3 (period_start half).
		periodStart := *from
		if periodStart == "" {
			if len(covered) > 0 {
				periodStart = carbon.NextStart(covered[len(covered)-1])
			} else {
				days := doScan(time.Time{}).DaysWithUsage()
				if len(days) == 0 {
					fmt.Fprintln(stdout, "nothing to accrue — no local transcript usage found")
					return
				}
				periodStart = days[0]
			}
		}

		// Each bound is checked as its OWN one-day period — format only,
		// not ordering — before step 4's comparison: a malformed -from
		// that happens to sort lexicographically after periodEnd must
		// still be refused as malformed, not misreported as "nothing to
		// accrue".
		for _, d := range []string{periodStart, periodEnd} {
			if err := (carbon.Period{Start: d, End: d}).Valid(); err != nil {
				log.Fatalf("ledger carbon accrue: %v", err)
			}
		}

		// Step 4. periodStart > periodEnd is the ordinary "already caught
		// up" case (e.g. re-running against a watermark with nothing new
		// since) — checked AFTER the format-only check above, but before
		// the full proposed.Valid() below, which would otherwise reject
		// this same, perfectly legitimate, reversed pair as "ends before
		// it starts".
		if periodStart > periodEnd {
			currentThrough := periodEnd
			if len(covered) > 0 {
				currentThrough = covered[len(covered)-1].End
			}
			fmt.Fprintf(stdout, "nothing to accrue — this source's chain is current through %s\n", currentThrough)
			return
		}

		// Step 5. Validated here — before the overlap check and before
		// Scan.Sum below, which does not validate its argument itself —
		// so a malformed -from/-to (not just a reversed one, already ruled
		// out above) is refused on its own terms.
		proposed := carbon.Period{Start: periodStart, End: periodEnd}
		if err := proposed.Valid(); err != nil {
			log.Fatalf("ledger carbon accrue: %v", err)
		}
		for _, c := range covered {
			if proposed.Overlaps(c) {
				log.Fatalf("ledger carbon accrue: refusing to append %s: it overlaps %s already published by this source (%s) — narrow -from, or publish a correction as a new period",
					proposed, c, src)
			}
		}

		// Step 6. scanFrom only matters if doScan hasn't already run at
		// genesis above (the memoized cache ignores it otherwise) — it is
		// periodStart's own day, already format-validated above, so the
		// parse here cannot fail.
		scanFrom, err := carbonDayStart(periodStart)
		if err != nil {
			log.Fatalf("ledger carbon accrue: %v", err)
		}
		s := doScan(scanFrom)

		// Step 7.
		if len(covered) > 0 {
			last := covered[len(covered)-1]
			resume := carbon.NextStart(last)
			if s.OldestFileDay != "" && resume < s.OldestFileDay {
				fmt.Fprintf(stdout, "warning: this source's chain is current through %s, but the oldest transcript still on this machine is %s — the days between are gone from here and can only be published with -extrapolated\n",
					last.End, s.OldestFileDay)
			}
		}

		u := s.Sum(proposed)
		skippedLines = u.SkippedLines
		payload, err = carbon.BuildPayload(u, proposed, src, carbon.BasisMeasured, *note)
		if err != nil {
			log.Fatalf("ledger carbon accrue: %v", err)
		}
	}

	// Step 8.
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "PERIOD\tSOURCE\tBASIS\tSESSIONS\tOUTPUT\tFRESH-INPUT\tCACHE-READ\tKG-LOW\tKG-CENTRAL\tKG-HIGH")
	fmt.Fprintf(w, "%s..%s\t%s\t%s\t%d\t%d\t%d\t%d\t%v\t%v\t%v\n",
		payload.PeriodStart, payload.PeriodEnd, payload.Source, payload.Basis, payload.Sessions,
		payload.OutputTokens, payload.FreshInputTokens, payload.CacheReadTokens,
		payload.KgLow, payload.KgCentral, payload.KgHigh)
	w.Flush()
	if skippedLines > 0 {
		fmt.Fprintf(stdout, "%d overlong transcript line(s) skipped during the scan — their usage is not in this row\n", skippedLines)
	}

	if *dryRun {
		fmt.Fprintf(stdout, "-dry-run: carbon %s..%s would be appended; nothing written\n", payload.PeriodStart, payload.PeriodEnd)
		return
	}
	if !*yes {
		fmt.Fprintf(stdout, "append carbon %s..%s to %q? [y/N] ", payload.PeriodStart, payload.PeriodEnd, carbonLedgerName)
		if !confirmYes() {
			fmt.Fprintln(stdout, "aborted — nothing appended")
			return
		}
	}

	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		log.Fatalf("ledger carbon accrue: %v", err)
	}
	if _, err := sess.ledgerAppend(ctx, *acctRaw, *app, carbonLedgerName, json.RawMessage(payloadJSON)); err != nil {
		log.Fatalf("ledger carbon accrue: %v", err)
	}
	fmt.Fprintf(stdout, "appended carbon %s..%s (%d sessions, %d output tokens, %v kg central)\n",
		payload.PeriodStart, payload.PeriodEnd, payload.Sessions, payload.OutputTokens, payload.KgCentral)
}

// ---- carlos ledger contributors ----

// contributorsLedgerName is the one ledger name this sub-verb ever writes
// to — hardcoded for carbonLedgerName's own reason: "contributors" is the
// ledger's identity, not a caller choice.
const contributorsLedgerName = "contributors"

// contributorsAIDomain is the email domain Aggregate treats as this
// project's own AI trailers (spec §6.1, plan ruling #15) — Anthropic's,
// verbatim.
const contributorsAIDomain = "anthropic.com"

// defaultContributorsRepos is -repos' default — the same four
// carlosframework repos milestones accrues from by default, named again
// here rather than shared: each verb owns its own default list, matching
// defaultMilestoneRepos' own convention, so one verb's default can move
// without silently moving the other's.
var defaultContributorsRepos = []string{
	"carlosframework/platform",
	"carlosframework/rastrillo",
	"carlosframework/website",
	"carlosframework/skills",
}

// contributorsLedgerUsage is RunLedgerContributors' own usage line, printed
// for a bare "carlos ledger contributors", an unrecognized sub, and "-h" —
// the same bare/unknown/-h convention every other ledger usage constant
// follows.
var contributorsLedgerUsage = "usage: carlos ledger contributors <command>\n\n" +
	"commands:\n" +
	"  accrue -app <a> [-account <acct>] [-repos " + strings.Join(defaultContributorsRepos, ",") + "]\n" +
	"         [-overlay docs/ledgers/contributors.json] [-since YYYY-MM-DD]\n" +
	"         [-dry-run] [-yes] [-force]\n" +
	"                                       collect and publish the current\n" +
	"                                       contributor snapshot (see carlos\n" +
	"                                       ledger -h)\n"

// RunLedgerContributors dispatches the contributors sub-verb group under
// "ledger".
func RunLedgerContributors(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, contributorsLedgerUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "accrue":
		runLedgerContributorsAccrue(args[1:])
	default:
		fmt.Fprint(os.Stderr, contributorsLedgerUsage)
		os.Exit(1)
	}
}

// newContributorsGH is the seam runLedgerContributorsAccrue calls through
// instead of contributors.NewGH directly — newMilestonesGH's own reason: a
// test substitutes a *GH whose Run reads fixtures instead of shelling out
// to a real `gh` binary (which this sandbox, and most CI, has neither
// installed nor authenticated).
var newContributorsGH = contributors.NewGH

// runLedgerContributorsAccrue is the CLI end of §3.2's contributors chain.
// Unlike milestones and carbon, this feed's idempotency is not a chain
// scan: it is a full-replacement snapshot, so the only entry that can ever
// differ from a fresh collect is the newest one (Architecture: "contributors
// dedups on 'is this snapshot different from the head one'"). The steps,
// in order:
//
//  1. Parse the overlay file BEFORE dialing the console — a malformed
//     curated file is the operator's mistake to see immediately, matching
//     roadmap publish's and milestones accrue's own before-dialing checks.
//  2. Resolve the console session.
//  3. Unless -force: read the HEAD entry only, through ledgerEntries with
//     limit=1 (never a whole-chain walk — there is nothing to dedup against
//     but the newest entry). errNoLedgerHead means genesis: no head to
//     compare against. This whole peek is SKIPPED under -force, not just
//     its result ignored: a head entry that doesn't parse as this
//     package's own Payload shape (a foreign payload appended to this
//     ledger name via generic `carlos ledger append`, or a later binary's
//     stricter-shaped payload) would otherwise Fatal here unconditionally,
//     and -force could never rescue an accrual that a broken head entry
//     had permanently bricked (review fix).
//  4. Collect commits per repo, then public profiles for every surviving
//     human login, through the injected Source.
//  5. Aggregate, then apply the overlay.
//  6. BuildPayload — which is also where the payload-size refusal lives
//     (Task 4 review: the budget is BuildPayload's own job, not re-derived
//     here). Its error is surfaced with the operator's levers: narrow the
//     window with -since, or hide someone in the overlay who genuinely
//     asked — never as a size tool.
//  7. Same(new, head): nothing appended, exit clean. Always false under
//     -force, since step 3 left head nil.
//  8. Print the table; -dry-run stops here; confirm unless -yes.
//  9. One append.
func runLedgerContributorsAccrue(args []string) {
	fs := flag.NewFlagSet("ledger contributors accrue", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	repos := fs.String("repos", strings.Join(defaultContributorsRepos, ","), "comma-separated owner/repo list to collect commits and profiles from")
	overlayPath := fs.String("overlay", "docs/ledgers/contributors.json", "path to the curated contributors overlay file (repo-relative); empty to skip it")
	since := fs.String("since", "", "only count commits on/after this date (YYYY-MM-DD); default: full history")
	dryRun := fs.Bool("dry-run", false, "read the head entry and collect the current snapshot; append nothing")
	yes := fs.Bool("yes", false, "append without an interactive confirmation")
	force := fs.Bool("force", false, "skip the head-entry check entirely and always append — the only way to accrue past a head entry that doesn't parse as a contributors snapshot")
	consoleFlag := fs.String("console", "", "console origin to accrue through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos ledger contributors accrue -app <a> [-account <acct>] [-repos <owner/repo,...>] " +
			"[-overlay docs/ledgers/contributors.json] [-since YYYY-MM-DD] [-dry-run] [-yes] [-force]")
	}
	repoList := splitCommaList(*repos)

	var sinceTime time.Time
	if *since != "" {
		t, err := time.Parse("2006-01-02", *since)
		if err != nil {
			log.Fatalf("ledger contributors accrue: -since: %v", err)
		}
		sinceTime = t
	}

	// Step 1.
	var overlay contributors.Overlay
	if *overlayPath != "" {
		raw, err := os.ReadFile(*overlayPath)
		if err != nil {
			log.Fatalf("ledger contributors accrue: %v", err)
		}
		overlay, err = contributors.ParseOverlay(raw)
		if err != nil {
			log.Fatalf("ledger contributors accrue: %v", err)
		}
	}

	// Step 2.
	sess := ledgerAPISession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	ctx := context.Background()

	// Step 3. The whole peek — not just its result — is skipped under
	// -force: see the function doc's step 3 for why.
	var head *contributors.Payload
	if !*force {
		page, err := sess.ledgerEntries(ctx, *acctRaw, *app, contributorsLedgerName, ledger.Cursor{}, 1)
		if err != nil && !errors.Is(err, errNoLedgerHead) {
			log.Fatalf("ledger contributors accrue: %v", err)
		}
		if err == nil && len(page.Entries) > 0 {
			h, perr := contributors.ParsePayload(page.Entries[0].Entry.Payload)
			if perr != nil {
				log.Fatalf("ledger contributors accrue: head entry: %v", perr)
			}
			head = &h
		}
	}

	// Step 4.
	src := contributors.Source(newContributorsGH())
	commitsByRepo := make(map[string][]contributors.Commit, len(repoList))
	for _, r := range repoList {
		cs, err := src.Commits(ctx, r, sinceTime)
		if err != nil {
			log.Fatalf("ledger contributors accrue: %v", err)
		}
		commitsByRepo[r] = cs
	}

	logins := map[string]bool{}
	for _, cs := range commitsByRepo {
		for _, c := range cs {
			if c.IsBot || c.Login == "" {
				continue
			}
			logins[c.Login] = true
		}
	}
	loginList := make([]string, 0, len(logins))
	for l := range logins {
		loginList = append(loginList, l)
	}
	sort.Strings(loginList)

	profiles := make(map[string]contributors.Profile, len(loginList))
	for _, l := range loginList {
		p, err := src.User(ctx, l)
		if err != nil {
			log.Fatalf("ledger contributors accrue: %v", err)
		}
		profiles[l] = p
	}

	// Step 5.
	rows, err := contributors.Aggregate(commitsByRepo, profiles, contributorsAIDomain)
	if err != nil {
		log.Fatalf("ledger contributors accrue: %v", err)
	}
	rows = overlay.Apply(rows)

	// Step 6. BuildPayload's own error already names the measured size, the
	// cap and the row count (Task 4 review fix) — this wraps it with the
	// levers an operator actually has, rather than re-deriving the check.
	payload, err := contributors.BuildPayload(rows, repoList, sinceTime, time.Now())
	if err != nil {
		log.Fatalf("ledger contributors accrue: %v — narrow the window with -since (the metric label follows), "+
			"or set \"hidden\" in the overlay ONLY for someone who genuinely asked to be removed (never as a size lever); "+
			"if this fires on real data, the payload-vs-blob design decision is what gets revisited, not the list — truncation is not an option", err)
	}

	// Step 7.
	if head != nil && !*force && contributors.Same(payload, *head) {
		fmt.Fprintf(stdout, "contributors unchanged (%d contributors) — nothing appended\n", len(payload.Contributors))
		return
	}

	// Step 8.
	if len(payload.Contributors) > 0 {
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "ID\tKIND\tNAME\tCOMMITS")
		for _, c := range payload.Contributors {
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\n", c.ID, c.Kind, c.Name, c.Commits)
		}
		w.Flush()
	}

	if *dryRun {
		fmt.Fprintf(stdout, "-dry-run: %d contributor(s) would be appended; nothing written\n", len(payload.Contributors))
		return
	}
	if !*yes {
		fmt.Fprintf(stdout, "append %d contributor(s) to %q? [y/N] ", len(payload.Contributors), contributorsLedgerName)
		if !confirmYes() {
			fmt.Fprintln(stdout, "aborted — nothing appended")
			return
		}
	}

	// Step 9.
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		log.Fatalf("ledger contributors accrue: %v", err)
	}
	if _, err := sess.ledgerAppend(ctx, *acctRaw, *app, contributorsLedgerName, json.RawMessage(payloadJSON)); err != nil {
		log.Fatalf("ledger contributors accrue: %v", err)
	}
	fmt.Fprintf(stdout, "appended %d contributor(s)\n", len(payload.Contributors))
}

// ---- carlos ledger prompts ----

// defaultCrownJewelsFile is the committed, PR-reviewed §6.3 term list. It is a
// repo-relative default for the same reason -overlay's is: the file is part of
// the project's reviewed surface, and changing what counts as a crown jewel is
// a pull request rather than a flag value someone types once.
const defaultCrownJewelsFile = "docs/ledgers/prompts-crownjewels.txt"

// promptsNow is the build clock as a seam. A corpus is content-addressed, so
// two builds over identical inputs must produce a byte-identical manifest —
// generated_at is the one field that moves on its own, and a test that asserts
// "an unchanged tree promotes the same manifest sha" has to be able to hold it
// still.
var promptsNow = time.Now

// The two Summariser interfaces in this tree are declared INDEPENDENTLY:
// internal/ledger/prompts declares its own so it never imports the package that
// dials the network, and internal/ledger/prompts/summarise declares its own so
// its client is checkable against its own seam. Go's structural typing is what
// lets both be true — and this line is what makes it a compile error rather
// than a runtime surprise the first time one of them gains a method or changes
// a signature.
var _ prompts.Summariser = (*summarise.Haiku)(nil)

// newPromptsSummariser is the §8 seam. summarise.NewHaiku returns a TYPED nil
// when there is no ANTHROPIC_API_KEY, and assigning that straight into an
// interface variable would produce a NON-nil interface holding a nil pointer —
// which BuildCorpus's `Summariser != nil` no-key gate would then happily call
// through, panicking on a box that simply has no key. The explicit conversion
// below is the whole reason this is a function rather than an expression, and
// the reason it is a var is so a test can substitute a summariser with no
// network behind it.
var newPromptsSummariser = func() prompts.Summariser {
	if h := summarise.NewHaiku(); h != nil {
		return h
	}
	return nil
}

// promptsLedgerUsage is RunLedgerPrompts' own usage line, printed for a bare
// "carlos ledger prompts", an unrecognized sub, and "-h" — the same
// bare/unknown/-h convention every other ledger usage constant follows.
const promptsLedgerUsage = `usage: carlos ledger prompts <command>

commands:
  sweep [-transcripts <dir>] [-terms ` + defaultCrownJewelsFile + `]
        [-threshold 3] [-sessions <file>]
                                       §6.3's mandatory centralised-service
                                       sweep: score every RAW transcript
                                       against the crown-jewel term list and
                                       print one proposed sessions-file line
                                       per flagged session. It appends NOTHING
                                       itself — ">>" into your sessions file is
                                       your own act. With -sessions it prints
                                       only flags that carry no disposition
                                       yet, so a second sweep after review is
                                       silent.
  build -contributor <name> [-transcripts <dir>] [-personal <file>]
        [-sessions <file>] [-terms <file>] [-threshold 3] [-source <label>]
        [-no-summaries] [-max-calls N] [-dry-run]
                                       redact this machine's sessions, merge
                                       them into the retained corpus, summarise
                                       (cache-first), re-scan the finished
                                       bytes with an independently written
                                       scanner, and promote — writing LOCAL
                                       STATE ONLY. This verb never publishes
                                       and never touches the network except to
                                       summarise; "carlos ledger prompts
                                       publish" is the verb that uploads.
                                       -dry-run stages and scans and promotes
                                       nothing. -contributor is required on a
                                       first build and remembered afterwards.
  publish -app <a> [-account <acct>] [-yes] [-dry-run]
                                       the registry's ONE networked verb:
                                       re-scan the built corpus, upload every
                                       blob it does not already have up, then
                                       append one entry carrying the manifest's
                                       hash. It never builds — a corpus that is
                                       not there is "run build first", and the
                                       bytes that go up are the bytes leakscan
                                       just passed, not the ones it passed an
                                       hour ago. A publish whose manifest sha
                                       matches the chain's head appends
                                       nothing. -dry-run stops before the first
                                       upload; without -yes, confirms.
`

// RunLedgerPrompts dispatches the prompts sub-verb group under "ledger".
func RunLedgerPrompts(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, promptsLedgerUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "sweep":
		runLedgerPromptsSweep(args[1:])
	case "build":
		runLedgerPromptsBuild(args[1:])
	case "publish":
		runLedgerPromptsPublish(args[1:])
	default:
		fmt.Fprint(os.Stderr, promptsLedgerUsage)
		os.Exit(1)
	}
}

// promptsSweepHeader is every line of it a `#` comment, deliberately: the whole
// point of this verb's output is that an operator can review it and then append
// it verbatim, and control.ParseSessions is STRICT — a bare header line would
// make `carlos ledger prompts sweep >> ~/.carlos/prompts-sessions.txt` produce
// a file the next build refuses to parse.
const promptsSweepHeader = `# carlos ledger prompts sweep — spec §6.3's mandatory centralised-service check.
#
# Each session below has at least the threshold number of DISTINCT crown-jewel
# terms in its RAW transcript and carries no disposition yet, so
# "carlos ledger prompts build" refuses until it does. Nothing has been written
# to any file: review each one, keep or change the proposed line, then append
# them yourself —
#
#   carlos ledger prompts sweep >> ~/.carlos/prompts-sessions.txt
#
# The three dispositions:
#
#   withhold <id> <personal-safety|security|third-party|beyond-intent>
#                          publish a tombstone: date, prompt count and reason,
#                          no content
#   omit <id>              publish nothing at all; only the omitted count moves
#   reviewed <id> <note>   publish it; the count publishes too, as
#                          security_reviewed
#
# The proposal below is always "withhold ... security", because over-withholding
# is recoverable and publication is not (§6). "reviewed" is the one you will
# most often want, and deciding that is a judgment this tool will not make for
# you.
#
`

func runLedgerPromptsSweep(args []string) {
	if err := ledgerPromptsSweep(args); err != nil {
		log.Fatalf("ledger prompts sweep: %v", err)
	}
}

// ledgerPromptsSweep is the sweep with its failures RETURNED rather than
// Fatal-ed, so the tests can assert on them in-process; runLedgerPromptsSweep
// is the thin process-exiting wrapper, matching runShipAPI's own split.
func ledgerPromptsSweep(args []string) error {
	fs := flag.NewFlagSet("ledger prompts sweep", flag.ExitOnError)
	transcripts := fs.String("transcripts", "", "local transcript root (default: $CLAUDE_PROJECTS_DIR, else ~/.claude/projects)")
	termsPath := fs.String("terms", defaultCrownJewelsFile, "crown-jewel term list (one term per line; #-comments and blanks skipped)")
	threshold := fs.Int("threshold", control.DefaultThreshold, "flag a session at this many DISTINCT terms")
	sessionsPath := fs.String("sessions", "", "sessions file to read dispositions from — a flag that already carries one is not printed")
	fs.Parse(args)

	terms, err := readCrownJewels(*termsPath)
	if err != nil {
		return err
	}
	ctl, err := readPromptsSessions(*sessionsPath)
	if err != nil {
		return err
	}
	root, err := promptsTranscriptRoot(*transcripts)
	if err != nil {
		return err
	}
	paths, err := promptsSessionPaths(root)
	if err != nil {
		return err
	}
	flags, err := control.Sweep(terms, paths, *threshold)
	if err != nil {
		return err
	}
	undisposed := control.Undisposed(flags, ctl)
	if len(undisposed) == 0 {
		// Silence, not "nothing to do": this output is appended, and a
		// reassuring line would be appended too.
		return nil
	}

	fmt.Fprint(stdout, promptsSweepHeader)
	for _, f := range undisposed {
		// The terms go on their OWN line rather than trailing the disposition.
		// control.ParseSessions refuses any field after a withhold's reason
		// (a run-on line silently drops a second disposition), so a same-line
		// comment would make this output unappendable — which would defeat the
		// only reason it is shaped like a sessions file at all.
		fmt.Fprintf(stdout, "# %s — %d distinct crown-jewel term(s): %s\n", f.SessionID, len(f.Terms), strings.Join(f.Terms, ", "))
		fmt.Fprintf(stdout, "withhold %s %s\n", f.SessionID, control.Security)
	}
	return nil
}

func runLedgerPromptsBuild(args []string) {
	if err := ledgerPromptsBuild(args); err != nil {
		log.Fatalf("ledger prompts build: %v", err)
	}
}

// ledgerPromptsBuild is §5.2's offline verb. The steps below are the plan's
// "build flow, exactly", numbered to match:
//
//  1. Resolve the source label and the contributor slug BEFORE anything else.
//     -contributor is required on a first build and remembered in state.json
//     after; a -contributor that drifts from the recorded one is store.Open's
//     hard error, never a second empty corpus beside the real one.
//  2. Parse -personal, -sessions and -terms BEFORE any transcript is opened.
//     A malformed control file must not be discovered halfway through a
//     redaction pass (Plan 2's before-dialing convention, applied to
//     before-reading).
//  3. Discover + the crown-jewel sweep + the undisposed refusal, all of which
//     BuildCorpus does before it reads a single line of content into a corpus.
//  4. BuildCorpus: redact, merge, re-pass, summarise (cache-first, skipped
//     entirely under -no-summaries or with no key — a keyless run still carries
//     every CACHED summary and gist forward through today's rules), stage.
//  5. leakscan over the staged bytes. Any hit and BuildCorpus returns an error
//     naming each hit's rule, file and MASKED path, leaves staging in place for
//     inspection, and promotes nothing; this function's job is to surface that
//     verbatim and exit non-zero.
//  6. Print the table. -dry-run stops here, having written nothing outside
//     staging.
//  7. Promote (BuildCorpus's own last step) and print the summary line, plus —
//     when anything is unsummarised — the exact re-run line that would fill
//     them in.
func ledgerPromptsBuild(args []string) error {
	fs := flag.NewFlagSet("ledger prompts build", flag.ExitOnError)
	contributor := fs.String("contributor", "", "who is publishing this corpus — required on a first build, remembered in state.json afterwards")
	transcripts := fs.String("transcripts", "", "local transcript root (default: $CLAUDE_PROJECTS_DIR, else ~/.claude/projects)")
	personalPath := fs.String("personal", "", "personal redaction budget file (§6.3) — one literal or /regexp/ per line")
	sessionsPath := fs.String("sessions", "", "sessions file: withhold/omit/reviewed dispositions, one per line")
	termsPath := fs.String("terms", defaultCrownJewelsFile, "crown-jewel term list (one term per line; #-comments and blanks skipped)")
	threshold := fs.Int("threshold", control.DefaultThreshold, "flag a session at this many DISTINCT crown-jewel terms")
	sourceFlag := fs.String("source", "", "override the source label (default: $CARLOS_LEDGER_SOURCE, else the salt file)")
	noSummaries := fs.Bool("no-summaries", false, "make no Haiku calls at all; cached summaries and gists are still carried forward")
	maxCalls := fs.Int("max-calls", 0, "cap the number of Haiku calls this run may make (0: no cap)")
	dryRun := fs.Bool("dry-run", false, "build and scan into staging, print the table, and promote nothing")
	fs.Parse(args)

	// Step 1. -source is checked against the same shape carbon.SourceLabel
	// holds $CARLOS_LEDGER_SOURCE to: prompts and carbon share one label space
	// per machine, so a typo'd label here would publish a corpus attributed to
	// a machine that has never published a carbon row.
	src := *sourceFlag
	if src != "" {
		if !carbon.ValidSourceLabel(src) {
			return fmt.Errorf("-source %q is not a name-pair label like ada-stargazing", src)
		}
	} else {
		var err error
		if src, err = carbon.SourceLabel(); err != nil {
			return err
		}
	}

	if *maxCalls < 0 {
		return fmt.Errorf("-max-calls %d is negative — 0 means no cap, and a negative budget would silently read as one", *maxCalls)
	}

	dir, err := store.DefaultDir()
	if err != nil {
		return err
	}
	// RESOLVING the contributor is step 1; CREATING the store is not. This read
	// is what makes "-contributor is required on a first build" a step-1
	// refusal, and store.Contributor mutates nothing — so a run that is about
	// to fail on a malformed control file fails without having permanently
	// recorded a typo'd -contributor in state.json, which store.Open would then
	// refuse to let the operator correct.
	name := strings.TrimSpace(*contributor)
	if name == "" {
		recorded, cerr := store.Contributor(dir)
		if os.IsNotExist(cerr) {
			return fmt.Errorf("-contributor is required on this machine's first build: it names who is publishing and fixes the slug the corpus lives under, and there is no safe default for either. It is remembered in %s afterwards, so this is the only run that needs it", filepath.Join(dir, "state.json"))
		}
		if cerr != nil {
			return cerr
		}
		name = recorded
	}
	fmt.Fprintf(stdout, "source: %s\ncontributor: %s\n", src, name)

	// Step 2 — every control file, parsed, before a transcript is opened.
	personal, err := readPromptsPersonal(*personalPath)
	if err != nil {
		return err
	}
	ctl, err := readPromptsSessions(*sessionsPath)
	if err != nil {
		return err
	}
	terms, err := readCrownJewels(*termsPath)
	if err != nil {
		return err
	}
	root, err := promptsTranscriptRoot(*transcripts)
	if err != nil {
		return err
	}

	// Only now is anything created on disk. A -contributor that drifts from the
	// recorded one is store.Open's hard error, never a second empty corpus
	// beside the real one.
	st, err := store.Open(dir, name)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "slug: %s\n", st.Slug)
	// Steps 3-5, all inside BuildCorpus: the sweep and its undisposed refusal
	// come before any content is read, and the post-build scan comes before
	// anything is promoted.
	var summariser prompts.Summariser
	var budget *promptsCallCap
	if !*noSummaries {
		summariser = newPromptsSummariser()
		if summariser != nil && *maxCalls > 0 {
			budget = &promptsCallCap{inner: summariser, left: *maxCalls}
			summariser = budget
		}
	}
	res, err := prompts.BuildCorpus(context.Background(), st, prompts.BuildOpts{
		Root:        root,
		Contributor: name,
		Source:      src,
		Personal:    personal,
		Controls:    ctl,
		CrownJewels: terms,
		// Naming a crown-jewel term back to the operator is safe only when the
		// list is the repo's own reviewed, committed file. A custom -terms list
		// is the contributor's, may hold their own strings, and is masked.
		NameCrownJewels: *termsPath == defaultCrownJewelsFile,
		Threshold:       *threshold,
		Summariser:      summariser,
		Now:             promptsNow,
		DryRun:          *dryRun,
	})
	if err != nil {
		return err
	}

	// Step 6.
	printPromptsTable(res.Index, res.Payload, res.Dir)
	if budget != nil && budget.refused > 0 {
		fmt.Fprintf(stdout, "-max-calls %d: %d further summary call(s) were not made — re-run to fill in the rest; a cached summary or gist is never paid for twice\n", *maxCalls, budget.refused)
	}
	if *dryRun {
		fmt.Fprintf(stdout, "-dry-run: nothing promoted and nothing retained; the staged, scanned corpus is at %s — read it, then re-run without -dry-run\n", res.Dir)
		return nil
	}

	// Step 7. The inputs are recorded BEFORE the summary line and only on a
	// run that promoted: `carlos ledger prompts publish` re-runs this build's
	// scan over the bytes it uploads, and three of leakscan's classes are
	// literal sets that live in these files rather than in the corpus. A
	// promoted corpus with no record is one the publish will refuse, which is
	// why a failure here is an error and not a warning.
	if err := promptsRecordBuildInputs(st, *personalPath, *termsPath, *threshold); err != nil {
		return fmt.Errorf("%w — the corpus IS built and promoted; `carlos ledger prompts publish` will refuse until a rebuild records what it was scanned against", err)
	}

	t := res.Index.Totals
	fmt.Fprintf(stdout, "built corpus %s: %d sessions, %d prompts, %d summarised, %d redactions — manifest %s\n",
		st.Slug, t.Sessions, t.Prompts, t.Summarised, t.Redactions, res.Payload.ManifestSHA256[:12])
	// A tombstone has no summary by design (§6.3 publishes its date, prompt
	// count and reason and nothing else), so it is not a gap to nag about.
	if missing := t.Sessions - t.Withheld - t.Summarised; missing > 0 {
		fmt.Fprintf(stdout, "%d session(s) carry no summary — set ANTHROPIC_API_KEY and re-run:\n  %s\n", missing, promptsRebuildLine(fs, name))
	}
	return nil
}

// promptsNothingToPublish is step 1's whole answer. A machine that has not
// built is not a machine in trouble — it is one that has not run the offline
// verb yet — so this exits 0 naming the verb that fixes it. The publish never
// builds (ruling 12): building here would make a networked verb read
// transcripts and call Haiku as a side effect of an operator asking to upload.
const promptsNothingToPublish = "nothing to publish — run carlos ledger prompts build first"

func runLedgerPromptsPublish(args []string) {
	if err := ledgerPromptsPublish(args); err != nil {
		log.Fatalf("ledger prompts publish: %v", err)
	}
}

// ledgerPromptsPublish is the registry's one networked verb, and the last gate
// before a contributor's corpus is permanently public. The steps below are the
// plan's "flow, exactly", numbered to match:
//
//  1. Open the store; no built corpus → say so and exit 0.
//  2. RE-RUN leakscan over the LIVE corpus, before dialing anything. This is
//     the plan's one deliberately duplicated check (ruling 11): the build gated
//     what it produced, and this gates the bytes actually going up. A hand-
//     edited corpus, a partially restored backup and a build from a stale
//     binary all fail here and nowhere else.
//  3. Session; head entry via ledgerEntries limit 1 (errNoLedgerHead is
//     genesis). A head whose manifest_sha256 is this corpus's means nothing
//     changed: say so and append nothing. Roadmap's precedent, one field over
//     — and it only works because neither the manifest nor index.json carries
//     a clock, so a rebuild over an unchanged tree re-produces the same sha.
//  4. Diff this corpus's file shas against published.json's last entry FOR
//     THIS TARGET to get the upload set, and say what it is about to spend.
//  5. The row, then -dry-run's stop (having sent nothing), then confirmYes
//     unless -yes.
//  6. Blobs first, every one, then the manifest blob, then the append. The
//     chain must only ever commit to objects that are already stored, so a
//     partial publish leaves orphan blobs — harmless, unreferenced,
//     content-addressed — rather than an entry pointing at nothing.
//  7. RecordPublish, then the summary line.
func ledgerPromptsPublish(args []string) error {
	fs := flag.NewFlagSet("ledger prompts publish", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	yes := fs.Bool("yes", false, "skip the confirmation prompt")
	dryRun := fs.Bool("dry-run", false, "read the chain, print what would be uploaded and appended, and send nothing")
	consoleFlag := fs.String("console", "", "console origin to publish through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" {
		return fmt.Errorf("usage: carlos ledger prompts publish -app <a> [-account <acct>] [-yes] [-dry-run]")
	}

	// Step 1.
	dir, err := store.DefaultDir()
	if err != nil {
		return err
	}
	contributor, err := store.Contributor(dir)
	if os.IsNotExist(err) {
		fmt.Fprintln(stdout, promptsNothingToPublish)
		return nil
	}
	if err != nil {
		return err
	}
	st, err := store.Open(dir, contributor)
	if err != nil {
		return err
	}
	// The RESOLVED build directory, not the symlink: leakscan.ScanDir walks
	// with filepath.WalkDir, which reads a symlinked root as a single file
	// rather than descending into it — a scan that silently examined nothing
	// is worse than no scan at all.
	corpusDir, err := st.Build()
	if os.IsNotExist(err) {
		fmt.Fprintln(stdout, promptsNothingToPublish)
		return nil
	}
	if err != nil {
		return err
	}

	// Step 2, before a session is resolved and before a socket is opened. The
	// scan is run with the configuration the BUILD used, rebuilt from the
	// control files it recorded — see promptsRecordedLeakConfig.
	cfg, inputs, err := promptsRecordedLeakConfig(st)
	if err != nil {
		return err
	}
	if err := promptsRescan(cfg, corpusDir); err != nil {
		return err
	}
	c, err := prompts.LoadCorpus(corpusDir)
	if err != nil {
		return err
	}
	// And again over the bytes actually held for upload. The walk above is what
	// catches a stray file the manifest never named (and runs first, so that is
	// the diagnostic an operator sees); this is what guarantees the SCANNED
	// bytes and the SENT bytes are the same bytes rather than two reads of the
	// same paths.
	if err := promptsRescanBytes(cfg, c); err != nil {
		return err
	}
	// A corpus that publishes under a different slug than this machine's own
	// state records is a restored or copied one. Left alone, the confirmation
	// below would name this machine's contributor while the manifest published
	// somebody else's.
	if c.Manifest.Slug != st.Slug {
		return fmt.Errorf("the corpus at %s publishes as slug %q and this machine's state records %q — a copied or restored corpus is the likely cause. Move it aside and rebuild rather than publish one contributor's corpus under another's confirmation", corpusDir, c.Manifest.Slug, st.Slug)
	}
	payload := c.Payload(promptsNow().UTC().Format(time.RFC3339))
	// Validated here, before dialing, for roadmap publish's own reason: a
	// payload the write door would refuse is the caller's problem to see
	// immediately, not after k blobs have been uploaded.
	if err := payload.Valid(); err != nil {
		return err
	}
	payloadJSON, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	// Step 3.
	sess := ledgerAPISession(*consoleFlag)
	fmt.Fprintf(stdout, "using %s as %s\n", sess.console, sess.address)
	ctx := context.Background()
	page, err := sess.ledgerEntries(ctx, *acctRaw, *app, prompts.LedgerName, ledger.Cursor{}, 1)
	if err != nil && !errors.Is(err, errNoLedgerHead) {
		return err
	}
	if err == nil && len(page.Entries) > 0 {
		// An unreadable or invalid head is NOT evidence that nothing changed,
		// so it falls through to a normal publish rather than short-circuiting
		// — the same shape runLedgerRoadmapPublish's own head peek has.
		if head, perr := prompts.ParsePayload(page.Entries[0].Entry.Payload); perr == nil &&
			head.ManifestSHA256 == c.ManifestSHA256 {
			fmt.Fprintf(stdout, "prompts unchanged (manifest %s) — nothing appended\n", c.ManifestSHA256[:12])
			return nil
		}
	}

	// Step 4. A publish record this verb cannot read is NOT a reason to refuse:
	// its own doc calls it an optimisation and never a source of truth, and the
	// safe direction is to upload everything — a create-only blob PUT of bytes
	// that are already stored is a no-op at the door.
	pub, err := st.Published()
	if err != nil {
		fmt.Fprintf(stdout, "warning: %v\n  treating the publish record as empty and re-uploading every blob; it is an optimisation, never a source of truth, and re-uploading identical bytes is a no-op at the write door\n", err)
		pub = store.Published{}
	}
	upload, spend := promptsUploadSet(c, pub.LastFor(*acctRaw, *app, prompts.LedgerName))
	// +1 on both sides: the manifest is a blob like any other and is uploaded
	// on every publish, so counting it in the total and not in the spend would
	// make the line read as if something were being skipped that is not.
	fmt.Fprintf(stdout, "uploading %d of %d blobs (%d bytes)\n", len(upload)+1, len(c.Names)+1, spend)

	// Step 5. Whose corpus this is comes FIRST and unconditionally: -dry-run
	// and -yes both skip the confirmation line, so without this the review path
	// — the one the runbook tells an operator to read before publishing — never
	// says which contributor, which machine, or which slug is going public.
	fmt.Fprintf(stdout, "slug: %s\ncontributor: %s\nsource: %s\n",
		c.Manifest.Slug, c.Manifest.Contributor, c.Manifest.Source)
	printPromptsScannedAgainst(inputs)
	printPromptsTable(c.Index, payload, c.Dir)
	if *dryRun {
		fmt.Fprintf(stdout, "-dry-run: nothing uploaded and nothing appended; re-run without -dry-run to publish manifest %s\n", c.ManifestSHA256[:12])
		return nil
	}
	if !*yes {
		fmt.Fprintf(stdout, "publish %s's corpus to %s/%s as %s? This is permanent: the bucket has no delete verb. [y/N] ",
			st.Slug, *acctRaw, *app, prompts.LedgerName)
		if !confirmYes() {
			fmt.Fprintln(stdout, "aborted — nothing uploaded and nothing appended")
			return nil
		}
	}

	// Step 6. Every corpus blob, THEN the manifest, THEN the append.
	for _, name := range upload {
		if err := promptsUploadBlob(ctx, sess, *acctRaw, *app, name, c.Files[name], c.SHAs[name]); err != nil {
			return err
		}
	}
	// The manifest is uploaded on EVERY publish, never skipped by the diff: it
	// is the one object the chain itself commits to, and a create-only blob PUT
	// of bytes that are already stored is a no-op at the door. The publish
	// record is an optimisation, and this is the one place where its being
	// wrong would not be recoverable.
	if err := promptsUploadBlob(ctx, sess, *acctRaw, *app, prompts.ManifestFile,
		c.Files[prompts.ManifestFile], c.ManifestSHA256); err != nil {
		return err
	}
	a, err := sess.ledgerAppend(ctx, *acctRaw, *app, prompts.LedgerName, json.RawMessage(payloadJSON))
	if err != nil {
		return fmt.Errorf("appending the entry: %w — every blob is already stored and, with no entry naming them, unreferenced; re-running this publish is safe and re-uploads nothing", err)
	}

	// Step 7. The record is written AFTER the append, and its loss costs the
	// next publish some re-uploaded bandwidth and nothing else.
	files := make(map[string]string, len(c.SHAs))
	for name, sha := range c.SHAs {
		files[name] = sha
	}
	if rerr := st.RecordPublish(store.PublishedEntry{
		TS:             promptsNow().UTC().Format(time.RFC3339),
		Account:        *acctRaw,
		App:            *app,
		Ledger:         prompts.LedgerName,
		ManifestSHA256: c.ManifestSHA256,
		Files:          files,
	}); rerr != nil {
		// The entry LANDED. Saying so matters: this failure costs the next
		// publish some re-uploaded bandwidth and nothing else, and an operator
		// who reads it as "the publish failed" will go looking for a way to
		// undo a chain that has no delete verb.
		return fmt.Errorf("the entry landed (entry #%d, manifest %s) and recording it locally failed: %w — the published chain is correct; the next publish will re-upload blobs it need not",
			a.Count, c.ManifestSHA256[:12], rerr)
	}
	fmt.Fprintf(stdout, "published prompts: entry #%d (sha %s), manifest %s, %d new blobs\n",
		a.Count, a.SHA256[:12], c.ManifestSHA256[:12], len(upload)+1)
	return nil
}

// promptsRecordedLeakConfig rebuilds the EXACT scanner configuration the build
// that promoted this corpus used, from the control files it recorded
// (store.BuildInputs).
//
// Three of leakscan's classes are literal sets no pattern rule can be trusted
// with — the contributor's personal budget, the CLAUDE.local.md sentinels and
// the crown-jewel terms (rules.go's literalFindings, blind-spot #3, one of the
// four legs the scanner's independence stands on). Dropping them at the last
// gate before irreversible publication would leave that gate weaker than the
// first one, and the case is ordinary workflow rather than an adversary: a
// corpus built on Monday, a crown-jewel term merged by PR on Wednesday, a
// publish on Friday — and nothing objects.
//
// Every failure here is a REFUSAL, and every refusal's remedy is a rebuild:
//
//   - no record at all → the corpus predates it;
//   - a recorded file that no longer reads, or reads empty → readCrownJewels'
//     and readPromptsPersonal's own wording, which already names the remedy;
//   - a file whose CONTENT has changed → drift, converted into a rebuild
//     rather than a publish. This is the live case, and refusing is the strong
//     direction: today's term list is the one the operator means.
//
// This is why the publish takes no -personal and no -terms of its own. A
// forgotten flag would hand this pass a silently empty literal set, which is
// exactly the failure the recorded hashes exist to make impossible.
func promptsRecordedLeakConfig(st *store.Store) (leakscan.Config, store.BuildInputs, error) {
	in, err := st.BuildInputs()
	if os.IsNotExist(err) {
		return leakscan.Config{}, in, fmt.Errorf("this corpus predates the recorded build inputs, so there is no way to re-scan it with the rules it was built under — run `carlos ledger prompts build` to rebuild and record them. The publish will not scan with a weaker configuration than the build did")
	}
	if err != nil {
		return leakscan.Config{}, in, err
	}

	var personal control.Personal
	if in.Personal.Path != "" {
		if personal, err = readPromptsPersonal(in.Personal.Path); err != nil {
			return leakscan.Config{}, in, err
		}
		if err := promptsInputUnchanged(in.Personal); err != nil {
			return leakscan.Config{}, in, err
		}
	}
	if in.Terms.Path == "" {
		return leakscan.Config{}, in, fmt.Errorf("the recorded build inputs name no crown-jewel term list, which §6.3 makes mandatory — run `carlos ledger prompts build` to rebuild and record one")
	}
	// Read FIRST, hash second: a term list that has gone missing or gone empty
	// deserves readCrownJewels' own wording, which names the remedy, rather
	// than a hash mismatch that reads as a content change.
	terms, err := readCrownJewels(in.Terms.Path)
	if err != nil {
		return leakscan.Config{}, in, err
	}
	if err := promptsInputUnchanged(in.Terms); err != nil {
		return leakscan.Config{}, in, err
	}
	// The build records the sentinel list's hash from the same expression this
	// compares against, so the day a -sentinels flag exists the two ends move
	// together or this refuses.
	if got := promptsSentinelsSHA(nil); got != in.Sentinels {
		return leakscan.Config{}, in, fmt.Errorf("the sentinel list changed since this corpus was built; re-run `carlos ledger prompts build`")
	}
	return prompts.LeakConfig(personal, terms, nil), in, nil
}

// printPromptsScannedAgainst names the recorded build inputs at the last human
// gate. The corpus's counts say what the rules FOUND; these three lines say
// what the rules WERE, and without them the ordinary sequence — build on
// Monday without -personal, write a budget on Tuesday, publish on Wednesday —
// publishes a corpus with zero personal redactions and nothing objects.
//
// The no-budget case gets a sentence rather than a blank, because the table
// below suppresses a zero `personal` row: "I forgot -personal" and "my budget
// matched nothing" would otherwise render identically, and they are opposite
// facts about how much of this corpus a contributor actually reviewed.
func printPromptsScannedAgainst(in store.BuildInputs) {
	if in.Personal.Path == "" {
		fmt.Fprintln(stdout, "personal budget: none — this corpus was built with no -personal file, so a zero personal count is an empty rule set and not a budget that matched nothing")
	} else {
		fmt.Fprintf(stdout, "personal budget: %s\n", in.Personal.Path)
	}
	fmt.Fprintf(stdout, "crown-jewel terms: %s\n", in.Terms.Path)
	fmt.Fprintf(stdout, "sweep threshold: %d\n", in.Threshold)
}

// promptsInputUnchanged is the drift check: a control file that still reads but
// no longer hashes to what the build recorded.
func promptsInputUnchanged(f store.InputFile) error {
	data, err := os.ReadFile(f.Path)
	if err != nil {
		return fmt.Errorf("%s was read by the build that produced this corpus and cannot be read now: %w — re-run `carlos ledger prompts build`", f.Path, err)
	}
	if got := ledger.SHA256Hex(data); got != f.SHA256 {
		return fmt.Errorf("the control files changed since this corpus was built (%s); re-run `carlos ledger prompts build`", f.Path)
	}
	return nil
}

// promptsRescan is the plan's step 2 — §6.5's scanner, run a second time, over
// the corpus that is about to be uploaded rather than over the one a build
// staged. cfg is the build's own configuration, rebuilt above, so this is the
// same scan at a later moment rather than a second, weaker one (ruling 11).
//
// The walk runs before anything parses the corpus, so a stray file the
// manifest never named is scanned and reported as a scanner finding rather
// than as a structural complaint from prompts.LoadCorpus.
func promptsRescan(cfg leakscan.Config, dir string) error {
	hits, err := leakscan.ScanDir(cfg, dir)
	if err != nil {
		return fmt.Errorf("re-scanning the corpus at %s: %w", dir, err)
	}
	return promptsScanRefusal(dir, hits)
}

// promptsRescanBytes scans the bytes held for upload rather than the paths they
// came from. It is not a duplicate of the walk: what the door receives is this
// map, and a scan of the same files read twice is a scan of two reads.
func promptsRescanBytes(cfg leakscan.Config, c *prompts.Corpus) error {
	var hits []leakscan.Hit
	names := append([]string{prompts.ManifestFile}, c.Names...)
	sort.Strings(names)
	for _, name := range names {
		hits = append(hits, leakscan.Scan(cfg, name, c.Files[name])...)
	}
	return promptsScanRefusal(c.Dir, hits)
}

// promptsScanRefusal renders a publish-time scanner refusal: each hit's rule,
// file and MASKED path, never the matched bytes — a verifier that echoes a
// credential into a terminal is its own leak.
func promptsScanRefusal(dir string, hits []leakscan.Hit) error {
	if len(hits) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "the corpus at %s does not pass the scanner, so NOTHING was uploaded and nothing was appended. %d finding(s), each with its rule, file and masked path — never the matched bytes:\n", dir, len(hits))
	for _, h := range hits {
		fmt.Fprintf(&b, "  %s\n", h.String())
	}
	b.WriteString("This is the second leakscan pass, run with the same configuration the build used, and it is the one that gates the bytes going up: the corpus on disk has changed since the build that promoted it, or it was built by a binary older than these rules. Re-run `carlos ledger prompts build` and read the refusal it gives.\n")
	b.WriteString("There is no --force and no --skip-scan: over-withholding is recoverable, publication is not (§6).")
	return fmt.Errorf("%s", b.String())
}

// promptsUploadSet is the plan's step 4: every corpus file whose sha is not
// already recorded as uploaded TO THIS TARGET, in sorted order, plus the bytes
// they add up to. The manifest is not in it — it is uploaded unconditionally
// (see the call site).
//
// Skipping is safe in exactly one direction. A blob PUT is create-only and
// content-addressed, so re-uploading one this machine already sent is a no-op
// at the door, while skipping one it did not send would leave the manifest
// naming an object nobody has.
func promptsUploadSet(c *prompts.Corpus, last store.PublishedEntry) ([]string, int) {
	var names []string
	spend := len(c.Files[prompts.ManifestFile])
	for _, name := range c.Names {
		if last.Files[name] == c.SHAs[name] {
			continue
		}
		names = append(names, name)
		spend += len(c.Files[name])
	}
	return names, spend
}

// promptsUploadBlob puts one corpus file up and checks the door's own answer
// against the sha this machine computed. They can only disagree if the bytes
// on the wire were not the bytes read off disk, and the manifest that is about
// to be committed to names the local one.
func promptsUploadBlob(ctx context.Context, sess *apiSession, account, app, name string, body []byte, want string) error {
	got, err := sess.ledgerBlob(ctx, account, app, prompts.LedgerName, body)
	if err != nil {
		return fmt.Errorf("uploading %s: %w — no entry was appended, so whatever did go up is unreferenced; fix the cause and re-run, which re-uploads nothing that already landed", name, err)
	}
	if got != want {
		return fmt.Errorf("uploading %s: the console stored sha %s and these bytes hash to %s — nothing further was uploaded and no entry was appended", name, got, want)
	}
	return nil
}

// promptsRecordBuildInputs writes down what this build was scanned against —
// paths and content hashes, never content (store.BuildInputs' doc has the
// argument). It is the whole mechanism behind the publish being able to run
// the SAME scan the build ran: leakscan's personal, sentinel and crown-jewel
// classes are literal sets no pattern rule can stand in for, and they come
// from files on this machine rather than from the corpus.
//
// Paths are recorded ABSOLUTE. The default -terms path is repo-relative and a
// publish is routinely run from somewhere else; a relative path recorded here
// would resolve to a different file, or to none, on the next invocation.
func promptsRecordBuildInputs(st *store.Store, personalPath, termsPath string, threshold int) error {
	personal, err := promptsInputFile(personalPath)
	if err != nil {
		return err
	}
	terms, err := promptsInputFile(termsPath)
	if err != nil {
		return err
	}
	return st.SaveBuildInputs(store.BuildInputs{
		Personal: personal,
		Terms:    terms,
		// Recorded from the same expression the publish compares against, so
		// the day -sentinels exists the two ends move together or the publish
		// refuses. It is empty from every caller today (BuildOpts.Sentinels'
		// own doc says so and why).
		Sentinels: promptsSentinelsSHA(nil),
		Threshold: threshold,
	})
}

// promptsInputFile is one control file as this build read it. An empty path
// records an empty InputFile — the build was given no such file, which is a
// recorded fact and not a gap: only a recorded value can tell it apart from a
// file that has since been deleted.
func promptsInputFile(path string) (store.InputFile, error) {
	if strings.TrimSpace(path) == "" {
		return store.InputFile{}, nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return store.InputFile{}, err
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return store.InputFile{}, fmt.Errorf("recording the build's inputs: %w", err)
	}
	return store.InputFile{Path: abs, SHA256: ledger.SHA256Hex(data)}, nil
}

// promptsSentinelsSHA hashes a sentinel list. One expression, called from both
// ends, so "the same list" is a comparison rather than a claim.
func promptsSentinelsSHA(sentinels []string) string {
	return ledger.SHA256Hex([]byte(strings.Join(sentinels, "\n")))
}

// promptsCallCap enforces -max-calls. It refuses rather than fails: a
// summariser error is never a build failure (a row with no line falls back to
// its first prompt), so exhausting the budget leaves an honest, unsummarised
// corpus and a count of what was skipped — which is what makes -max-calls a
// cost lever rather than a way to break a build halfway.
type promptsCallCap struct {
	inner   prompts.Summariser
	left    int
	refused int
}

// errPromptsCallCap is deliberately swallowed by BuildCorpus like any other
// summariser failure. It exists to be counted here, not to be surfaced there.
var errPromptsCallCap = errors.New("ledger prompts build: -max-calls budget spent")

func (c *promptsCallCap) take() bool {
	if c.left <= 0 {
		c.refused++
		return false
	}
	c.left--
	return true
}

func (c *promptsCallCap) Session(ctx context.Context, p []string) (string, error) {
	if !c.take() {
		return "", errPromptsCallCap
	}
	return c.inner.Session(ctx, p)
}

func (c *promptsCallCap) Gists(ctx context.Context, replies []string) ([]string, error) {
	if !c.take() {
		return nil, errPromptsCallCap
	}
	return c.inner.Gists(ctx, replies)
}

// printPromptsTable is the plan's step 6. The per-category breakdown prints
// only the categories that actually fired: the PUBLISHED payload carries all
// fourteen with their zeros (an aggregate is a statement about the whole
// vocabulary), but fourteen mostly-zero rows in a terminal is noise an operator
// stops reading, and the corpus itself is where the honest full vocabulary
// lives.
// It takes the three things it reads rather than a *BuildResult, because the
// publish prints the same row from a corpus it loaded off disk and a row that
// disagreed between the two verbs would be a row an operator learns to
// distrust.
func printPromptsTable(idx prompts.Index, payload prompts.Payload, dir string) {
	t := idx.Totals
	w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintf(w, "sessions\t%d\n", t.Sessions)
	fmt.Fprintf(w, "prompts\t%d\n", t.Prompts)
	fmt.Fprintf(w, "summarised\t%d\n", t.Summarised)
	fmt.Fprintf(w, "redactions\t%d\n", t.Redactions)
	for _, cat := range sortedNonZeroKeys(payload.Redacted) {
		// session-withheld's unit is a SESSION, not a marker, so it is the one
		// category that does not add into the redactions total above it. Said
		// plainly here, because a breakdown that sums to more than its own
		// heading reads as an arithmetic bug rather than as two units.
		unit := ""
		if cat == string(redact.SessionWithheld) {
			unit = " (whole sessions, not in-line markers)"
		}
		fmt.Fprintf(w, "  %s\t%d%s\n", cat, payload.Redacted[cat], unit)
	}
	fmt.Fprintf(w, "withheld\t%d\n", t.Withheld)
	fmt.Fprintf(w, "omitted\t%d\n", t.Omitted)
	fmt.Fprintf(w, "security-reviewed\t%d\n", t.SecurityReviewed)
	fmt.Fprintf(w, "corpus bytes\t%d in %d file(s)\n", payload.Bytes, payload.Files)
	if name, size := largestCorpusFile(dir); name != "" {
		fmt.Fprintf(w, "largest file\t%s (%d bytes)\n", name, size)
	}
	// The reader's refusals, by reason. A corpus that silently drops lines is
	// not a working record; these are the lines it dropped and why.
	skipped := map[string]int{}
	for _, row := range idx.Sessions {
		for reason, n := range row.Skipped {
			skipped[reason] += n
		}
	}
	for _, reason := range sortedNonZeroKeys(skipped) {
		fmt.Fprintf(w, "  skipped %s\t%d\n", reason, skipped[reason])
	}
	w.Flush()
}

func sortedNonZeroKeys(m map[string]int) []string {
	var out []string
	for k, v := range m {
		if v > 0 {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// largestCorpusFile is the number the blob cap is about
// — an operator watching it climb toward 4 MiB is an operator who finds out
// before the write door does.
func largestCorpusFile(dir string) (string, int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", 0
	}
	var name string
	var size int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if name == "" || fi.Size() > size || (fi.Size() == size && e.Name() < name) {
			name, size = e.Name(), fi.Size()
		}
	}
	return name, size
}

// promptsRebuildLine reconstructs the invocation that would fill the missing
// summaries in, from the flags this run was actually given (flag.Visit reports
// only the ones the operator set, in name order). The three flags that CAUSE
// unsummarised rows are dropped from it — printing "re-run with -no-summaries"
// as the remedy for having no summaries would be a joke at the operator's
// expense — and -contributor is always spelled out even when it came from
// state.json, so the line can be pasted onto any machine.
func promptsRebuildLine(fs *flag.FlagSet, contributor string) string {
	skip := map[string]bool{"contributor": true, "no-summaries": true, "max-calls": true, "dry-run": true}
	parts := []string{"carlos", "ledger", "prompts", "build", "-contributor", strconv.Quote(contributor)}
	fs.Visit(func(f *flag.Flag) {
		if skip[f.Name] {
			return
		}
		v := f.Value.String()
		if strings.ContainsAny(v, " \t\"'") {
			v = strconv.Quote(v)
		}
		parts = append(parts, "-"+f.Name, v)
	})
	return strings.Join(parts, " ")
}

// promptsTranscriptRoot resolves -transcripts (else this machine's default) AND
// checks the directory is there, because both prompts verbs need both and the
// guard belongs with the resolution rather than beside one caller.
//
// The stat is the whole point of the pairing: the sweep is the FIRST command a
// new contributor runs, and the raw walk error it would otherwise surface names
// a path the operator never typed and no way to fix it. It is a stat, not a
// read, so it does not violate the build's parse-control-files-before-touching-
// transcripts ordering — the caller still runs this after the control files
// have parsed.
func promptsTranscriptRoot(flagValue string) (string, error) {
	root := strings.TrimSpace(flagValue)
	if root == "" {
		var err error
		if root, err = transcript.DefaultRoot(); err != nil {
			return "", err
		}
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("no transcript directory at %s — point -transcripts at this machine's ~/.claude/projects, or set $CLAUDE_PROJECTS_DIR", root)
	}
	return root, nil
}

// promptsSessionPaths is Discover filtered to files whose basename is actually
// a session id. A stray .jsonl under the transcript root — an export, an
// editor's droppings — is walked past for the same reason BuildCorpus walks
// past it: flagging one would propose a sessions-file line whose id
// control.ParseSessions refuses, leaving the operator with a refusal whose own
// remedy the parser rejects. Sweep and build must agree about what a session
// is, or the sweep proposes work the build will not accept.
func promptsSessionPaths(root string) ([]string, error) {
	paths, err := transcript.Discover(root, 0)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		base := filepath.Base(p)
		if promptsSessionIDRe.MatchString(strings.TrimSuffix(base, filepath.Ext(base))) {
			out = append(out, p)
		}
	}
	return out, nil
}

// promptsSessionIDRe is the same shape store, control and prompts each pin for
// themselves, duplicated here for the same reason they duplicate it from each
// other: this is a fourth question ("would the build treat this file as a
// session?"), and a shared constant would tie four independent decisions to one
// definition.
var promptsSessionIDRe = regexp.MustCompile(`^(?:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|agent-[0-9a-f]{6,64})$`)

// readCrownJewels reads the §6.3 term list. An unreadable or EMPTY list is a
// hard error here as well as inside BuildCorpus: the sweep is mandatory in
// code, and zero terms is the state a forgotten flag produces — the one state
// that must never read as "no crown jewels to worry about".
func readCrownJewels(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		if path == defaultCrownJewelsFile {
			// The default is repo-relative, so the overwhelmingly likely cause
			// is a working directory outside a platform checkout — and naming
			// the file the operator already knows is missing is no help at all.
			return nil, fmt.Errorf("no crown-jewel term list at %s — run this from a platform checkout, or pass -terms <path to %s>. §6.3's centralised-service sweep is mandatory, so there is no building without one", path, defaultCrownJewelsFile)
		}
		return nil, fmt.Errorf("crown-jewel term list %s: %w — §6.3's centralised-service sweep is mandatory, so there is no building without one", path, err)
	}
	defer f.Close()
	terms, err := control.ParseTerms(f)
	if err != nil {
		return nil, fmt.Errorf("crown-jewel term list %s: %w", path, err)
	}
	if len(terms) == 0 {
		return nil, fmt.Errorf("%s holds no terms — an empty list would silently disable both §6.3's mandatory sweep and the post-build scanner's literal check", path)
	}
	return terms, nil
}

// readPromptsSessions parses the dispositions file. No -sessions means no
// dispositions, which is a normal first run — not an empty file to complain
// about.
func readPromptsSessions(path string) (map[string]control.Control, error) {
	if strings.TrimSpace(path) == "" {
		return map[string]control.Control{}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("sessions file: %w", err)
	}
	defer f.Close()
	ctl, err := control.ParseSessions(f)
	if err != nil {
		// The parser numbers the line; only this layer knows the file. A
		// contributor with more than one sessions file (per-machine, or a
		// staging copy mid-review) otherwise gets a line number and no file.
		return nil, fmt.Errorf("sessions file %s: %w", path, err)
	}
	return ctl, nil
}

// readPromptsPersonal parses the personal redaction budget (§6.3). Its count
// publishes, which is what keeps it a budget rather than a hole.
func readPromptsPersonal(path string) (control.Personal, error) {
	if strings.TrimSpace(path) == "" {
		return control.Personal{}, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return control.Personal{}, fmt.Errorf("personal budget file: %w", err)
	}
	defer f.Close()
	p, err := control.ParsePersonal(f)
	if err != nil {
		return control.Personal{}, fmt.Errorf("personal budget file %s: %w", path, err)
	}
	return p, nil
}

// ---- carlos ledger check ----

// checkLedgerUsage is runLedgerCheck's own usage line — printed on a missing
// -app, matching every other ledger verb's before-dialing usage refusal.
const checkLedgerUsage = "usage: carlos ledger check -app <a> [-account <acct>] [-transcripts <dir>] " +
	"[-horizon 7] [-timeout 10s] [-source <label>] [-sessions <file>] [-json]"

// carbonLocalScanTimeout bounds ONLY the local transcript disk walk
// checkCarbonLine runs, on its own context — deliberately not the same
// context -timeout builds for the console round trip. The two are unrelated
// clocks: a slow console must not eat into the local scan's budget, and a
// slow local scan (a machine with an unusually large archive, or one still
// being written to) must not present as a slow console either. Longer than
// -timeout's own 10s default because a bounded local disk walk (Task 6's
// fix: from the watermark, not the zero Time) is ordinarily fast, but a
// cold read of a genesis machine's whole archive is real work worth a
// longer allowance before it gives up.
//
// A var, not a const, matching carbon.ScanTranscripts' own
// maxLineBytes/maxTranscriptFiles convention: a test overrides it to
// something tiny to exercise the expiry path without needing an archive
// large enough to actually take 30 real seconds to read.
var carbonLocalScanTimeout = 30 * time.Second

// ledgerCheckExit is the process-exit seam runLedgerCheck calls through
// instead of os.Exit directly, matching the stdout seam above: an in-process
// test (TestRunLedgerCheckJSONShape) swaps this to inspect the report's
// exit-worthy shape without killing the test binary. Every subprocess-based
// test still observes the real process exit code, because the real binary
// never overrides this var.
var ledgerCheckExit = os.Exit

// checkUnknownDetail turns a console-API error into the wording the plan's
// carried review note asks for: a chain that answered and answered wrong
// reads differently from a console this terminal simply could not reach.
// errors.Is(err, ledger.ErrChain) works here because apiErrorFromBody
// re-wraps the console's one known "chain failed verification" message with
// ledger.ErrChain on the way in (apimode.go) — the one place that
// server/client boundary is bridged.
func checkUnknownDetail(err error) string {
	if errors.Is(err, ledger.ErrChain) {
		return "chain failed verification — see console logs"
	}
	return "console unreachable: " + err.Error()
}

// ledgerCheckSession resolves this terminal's console session the same way
// ledgerAPISession does, but RETURNS a failure instead of log.Fatal-ing on
// one. check's whole point is to report what it knows, and a console this
// terminal cannot reach is not a reason to demand a login before it can even
// say "unknown" — every other ledger verb writes, and a write with no
// session is meaningless; check only reads, and "no session" is itself an
// answerable line.
func ledgerCheckSession(consoleFlag string) (*apiSession, error) {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, errors.New("carlos ledger always goes through the console API — no bucket credentials in a terminal " +
			"(spec §2.3); run carlos auth login -console <url>, or unset CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR")
	}
	return sess, nil
}

// carbonCheckScanFrom is the lower bound checkCarbonLine passes to
// carbon.ScanTranscripts: the day AFTER this source's newest published
// period — mirroring accrue's own watermark-continuation default — or the
// zero Time at genesis (nothing published yet for this source, so there is
// no watermark to bound from; matches accrue's own genesis case, which pays
// the same archive-size cost but only ever once).
//
// Extracted to its own function so the bound is directly testable without
// needing an archive large enough to actually trip carbon's
// MaxTranscriptFiles cap: old, already-covered transcript days are exactly
// what accrue's own watermark skips by mtime, and scanning them again here
// on every check run is what turns a machine with a long archive into a
// hard error every single time — ScanTranscripts' cap counts every file
// whose mtime is at or after `from`, and from the zero Time that is the
// WHOLE archive.
func carbonCheckScanFrom(covered []carbon.Period) (time.Time, error) {
	if len(covered) == 0 {
		return time.Time{}, nil
	}
	next := carbon.NextStart(covered[len(covered)-1])
	return carbonDayStart(next)
}

// checkCarbonLine is check's carbon check.Line producer: resolve the source
// label READ-ONLY (carbon.PeekSourceLabel, never carbon.SourceLabel — check
// reports and never mutates; generating a salt file just because someone ran
// `check` would be a side effect nobody asked for), scan the whole chain the
// same way accrue does, scan local transcripts for usage days, and hand
// everything to check.Carbon. Any failure along the way becomes
// check.StateUnknown — check.Carbon itself is only ever reached once every
// input it needs is known good, so it can never itself return unknown.
//
// sourceOverride is the Plan-3 carry (design decision 11 / ruling 16):
// -source on `carlos ledger check`, matching `carlos ledger carbon accrue
// -source` exactly — same shape check (carbon.ValidSourceLabel), same
// skip-the-salt-file behaviour. Empty means "read the salt file", the
// existing default; a non-empty value is validated and used as-is, so a
// machine carrying its label elsewhere (moved, cloned, restored) reports a
// truthful carbon line instead of a spurious owed against a label nothing
// here ever published under.
func checkCarbonLine(ctx context.Context, sess *apiSession, sessErr error, account, app, transcriptsFlag string, horizonDays int, sourceOverride string) check.Line {
	if sessErr != nil {
		return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown, Detail: sessErr.Error()}
	}

	src := sourceOverride
	if src != "" {
		if !carbon.ValidSourceLabel(src) {
			return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown,
				Detail: fmt.Sprintf("-source %q is not a name-pair label like ada-stargazing", src)}
		}
	} else {
		var err error
		src, err = carbon.PeekSourceLabel()
		if err != nil {
			if errors.Is(err, carbon.ErrNoSourceLabel) {
				return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown,
					Detail: "no source label yet — run carlos ledger carbon accrue once"}
			}
			return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown, Detail: err.Error()}
		}
	}

	var steps []ledger.Step
	if err := sess.ledgerScan(ctx, account, app, carbonLedgerName, carbon.MaxChainWalk, func(s ledger.Step) error {
		steps = append(steps, s)
		return nil
	}); err != nil {
		return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown, Detail: checkUnknownDetail(err)}
	}
	covered, err := carbon.Periods(steps, src)
	if err != nil {
		return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown, Detail: checkUnknownDetail(err)}
	}

	root := transcriptsFlag
	if root == "" {
		r, err := carbon.DefaultRoot()
		if err != nil {
			return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown, Detail: err.Error()}
		}
		root = r
	}
	today := time.Now().UTC().Format("2006-01-02")
	todayEnd, err := carbonDayEnd(today)
	if err != nil {
		return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown, Detail: err.Error()}
	}

	scanFrom, err := carbonCheckScanFrom(covered)
	if err != nil {
		return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown, Detail: err.Error()}
	}

	// The local disk walk gets its OWN budget, separate from -timeout
	// (which paces the console round trip only): the two are unrelated
	// clocks, and a slow local scan must never masquerade as a slow
	// console, or burn the console's own deadline before a single console
	// call has even happened. On expiry this says so in words an operator
	// can act on, rather than surfacing a bare "context deadline exceeded"
	// that reads like a network problem.
	scanCtx, scanCancel := context.WithTimeout(context.Background(), carbonLocalScanTimeout)
	defer scanCancel()
	scan, err := carbon.ScanTranscripts(scanCtx, root, scanFrom, todayEnd)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown,
				Detail: fmt.Sprintf("no transcript directory at %s — point -transcripts at this machine's ~/.claude/projects, or set $CLAUDE_PROJECTS_DIR", root)}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown,
				Detail: fmt.Sprintf("local transcript scan did not finish within %s — narrow -transcripts, or this machine's archive may need pruning", carbonLocalScanTimeout)}
		}
		return check.Line{Ledger: carbonLedgerName, State: check.StateUnknown, Detail: err.Error()}
	}

	return check.Carbon(src, scan.DaysWithUsage(), covered, today, horizonDays)
}

// checkContributorsLine is check's contributors check.Line producer: peek
// the head entry only (limit=1 — the same shape runLedgerContributorsAccrue
// itself reads, never a whole-chain walk) and hand its updated_at to
// check.Contributors, which never returns owed or warn (§3.2). Genesis (no
// head yet) and any read/parse failure both reach a Line — genesis through
// check.Contributors' own zero-Time case (StateNA, not unknown: "nothing
// published yet" is a known, answerable fact), everything else as
// StateUnknown.
func checkContributorsLine(ctx context.Context, sess *apiSession, sessErr error, account, app string) check.Line {
	if sessErr != nil {
		return check.Line{Ledger: contributorsLedgerName, State: check.StateUnknown, Detail: sessErr.Error()}
	}

	page, err := sess.ledgerEntries(ctx, account, app, contributorsLedgerName, ledger.Cursor{}, 1)
	if err != nil {
		if errors.Is(err, errNoLedgerHead) {
			return check.Contributors(time.Time{}, time.Now())
		}
		return check.Line{Ledger: contributorsLedgerName, State: check.StateUnknown, Detail: checkUnknownDetail(err)}
	}
	if len(page.Entries) == 0 {
		return check.Contributors(time.Time{}, time.Now())
	}
	payload, err := contributors.ParsePayload(page.Entries[0].Entry.Payload)
	if err != nil {
		return check.Line{Ledger: contributorsLedgerName, State: check.StateUnknown, Detail: err.Error()}
	}
	updatedAt, err := time.Parse(time.RFC3339, payload.UpdatedAt)
	if err != nil {
		return check.Line{Ledger: contributorsLedgerName, State: check.StateUnknown, Detail: err.Error()}
	}
	return check.Contributors(updatedAt, time.Now())
}

// checkPromptsActiveWindow excludes a DISCOVERED-but-not-yet-retained
// session from the local set when its transcript file was modified more
// recently than this — check.Carbon's own "a day still being lived in is
// not owed work" (check.Carbon excludes today from unaccrued days by
// construction), restated at session grain rather than day grain. Without
// it, the very session `carlos ledger check` is being run from (most
// commonly a SessionStart/end-of-session hook) is on disk and unretained BY
// CONSTRUCTION — no finished build could ever have captured it — and the
// line would read owed the instant a session starts, no matter how recently
// the contributor last published. A var, not a const, so a test can shrink
// it rather than needing a real 10-minute-old fixture file.
var checkPromptsActiveWindow = 10 * time.Minute

// promptsLocalScanTimeout bounds ONLY checkPromptsLocalIDs' own disk walk,
// on its own clock — carbonLocalScanTimeout's reasoning, restated: -timeout
// paces the console round trip alone, and a slow local walk (an unusually
// large local transcript archive) must not consume that budget before a
// single console call has even happened, nor read as a slow console when it
// is not one.
var promptsLocalScanTimeout = 30 * time.Second

// checkPromptsLine is check's prompts check.Line producer (§5.3, design
// decision 10, ruling 12). A machine with no ~/.carlos/prompts state hears
// NOTHING at all — §3.3 makes publishing a contributor's own choice, and the
// nudge must never precede it — checked with a plain, read-only store.Peek
// that needs no console session at all and, unlike store.Open, can never
// create a salt file or a directory: the same posture carbon.PeekSourceLabel
// takes for exactly the same reason.
//
// Once a registry machine is confirmed, everything else needs the console:
// the local id set (store.SessionIDs, the retained corpus, plus a bounded
// transcript.Discover via promptsSessionPaths for sessions not yet
// retained — no content read, either way) and — ONLY once a local build
// exists to cross-check against — this contributor's own newest entry on
// the shared prompts ledger, found via checkPromptsHeadForSlug rather than
// the raw HEAD: the ledger is multi-contributor by design (any
// contributor's `prompts publish` appends to the SAME chain), so the raw
// HEAD can belong to someone else entirely, and comparing this machine's
// local index against a stranger's counts is not a comparison that means
// anything. An entry that IS this contributor's own but disagrees with the
// local index (a stale local build, or a corpus last published from a
// DIFFERENT machine sharing this slug) renders owed naming the drift
// directly, rather than handing check.Prompts numbers this line already
// knows cannot be trusted. Everything else funnels into check.Prompts,
// which is pure and never itself returns unknown.
func checkPromptsLine(ctx context.Context, sess *apiSession, sessErr error, account, app, transcriptsFlag, sessionsFlag string) check.Line {
	dir, err := store.DefaultDir()
	if err != nil {
		return check.Line{Ledger: prompts.LedgerName, State: check.StateUnknown, Detail: err.Error()}
	}
	_, slug, err := store.Peek(dir) // the contributor name is not this line's business, only the slug
	if os.IsNotExist(err) {
		return check.Prompts(false, nil, nil, 0)
	}
	if err != nil {
		return check.Line{Ledger: prompts.LedgerName, State: check.StateUnknown, Detail: err.Error()}
	}
	// hasStore is true from here on: every remaining input needs either a
	// console session or a local build, so a session failure now DOES belong
	// to this line — unlike the n/a case above, which needs neither.
	if sessErr != nil {
		return check.Line{Ledger: prompts.LedgerName, State: check.StateUnknown, Detail: sessErr.Error()}
	}

	st := &store.Store{Root: dir, Slug: slug}
	localIDs, err := checkPromptsLocalIDs(st, transcriptsFlag, sessionsFlag)
	if err != nil {
		return check.Line{Ledger: prompts.LedgerName, State: check.StateUnknown, Detail: err.Error()}
	}

	corpusDir, err := st.Build()
	if os.IsNotExist(err) {
		// Nothing promoted locally to cross-check against — every local
		// session reads as unpublished, with no need to touch the console
		// at all to say so.
		return check.Prompts(true, localIDs, nil, 0)
	}
	if err != nil {
		return check.Line{Ledger: prompts.LedgerName, State: check.StateUnknown, Detail: err.Error()}
	}
	idx, err := checkPromptsReadIndex(corpusDir)
	if err != nil {
		return check.Line{Ledger: prompts.LedgerName, State: check.StateUnknown, Detail: err.Error()}
	}

	head, ok, err := checkPromptsHeadForSlug(ctx, sess, account, app, slug)
	if err != nil {
		return check.Line{Ledger: prompts.LedgerName, State: check.StateUnknown, Detail: checkUnknownDetail(err)}
	}
	if !ok {
		// This contributor has never published to this ledger, as far as
		// the chain can say — every local session reads as unpublished.
		return check.Prompts(true, localIDs, nil, 0)
	}

	if idx.Totals.Sessions != head.Sessions || idx.Totals.Summarised != head.Summarised {
		return check.Line{Ledger: prompts.LedgerName, State: check.StateOwed, Detail: fmt.Sprintf(
			"the published corpus reports %d session(s)/%d summarised but this machine's local index reports %d/%d — republish from this machine, or the last publish came from a different one",
			head.Sessions, head.Summarised, idx.Totals.Sessions, idx.Totals.Summarised)}
	}

	publishedIDs := make([]string, 0, len(idx.Sessions))
	for _, row := range idx.Sessions {
		publishedIDs = append(publishedIDs, row.ID)
	}
	// Withheld sessions are tombstones — §6.3's rows with no summary field at
	// all, never counted against "no summary yet".
	unsummarised := idx.Totals.Sessions - idx.Totals.Withheld - idx.Totals.Summarised
	if unsummarised < 0 {
		unsummarised = 0
	}
	return check.Prompts(true, localIDs, publishedIDs, unsummarised)
}

// checkPromptsHeadForSlug walks the prompts ledger — bounded by
// carbon.MaxChainWalk, the same all-or-nothing precedent checkCarbonLine's
// own scan already uses for the carbon ledger — and returns the NEWEST
// entry whose own Payload.Slug names this contributor. The prompts ledger
// is one chain shared by every contributor of an app (any contributor's
// `carlos ledger prompts publish` appends to it), so its raw HEAD is
// whoever published most recently, not necessarily this contributor — a
// foreign entry is skipped rather than compared against. ok is false when
// no entry names this slug at all (an empty chain, or one holding only
// other contributors' entries): this contributor has never published here,
// as far as the console can say.
func checkPromptsHeadForSlug(ctx context.Context, sess *apiSession, account, app, slug string) (prompts.Payload, bool, error) {
	var found prompts.Payload
	var ok bool
	err := sess.ledgerScan(ctx, account, app, prompts.LedgerName, carbon.MaxChainWalk, func(s ledger.Step) error {
		if ok {
			return nil // already have the newest match; visit order is newest-first
		}
		p, perr := prompts.ParsePayload(s.Entry.Payload)
		if perr != nil {
			return nil // a foreign or unparseable entry is not this contributor's own
		}
		if p.Slug == slug {
			found, ok = p, true
		}
		return nil
	})
	if err != nil {
		return prompts.Payload{}, false, err
	}
	return found, ok, nil
}

// checkPromptsLocalIDs is checkPromptsLine's local id set: every session
// this machine has already retained (store.SessionIDs) unioned with every
// session a bounded, timed transcript.Discover can still see on disk
// (promptsSessionPaths, which filters to files that look like session ids —
// the same filter the build itself uses). Neither reads a file's content —
// only its path — matching the "no transcript content" constraint the whole
// prompts check line is held to.
//
// Two things are excluded from the DISCOVERED half on purpose (retained ids
// need neither: an omitted session is never retained — corpus.go's builder
// treats ModeOmit as "not read, not retained" — and a retained id was, by
// definition, already captured by a finished build, so it cannot be "still
// being lived in"):
//
//   - an id the sessions file (sessionsFlag, same shape and parser as
//     `prompts build -sessions`) disposes of as `omit` — an operator's
//     deliberate, permanent withholding is not owed work no rebuild will
//     ever clear;
//   - an id whose transcript file's mtime is within checkPromptsActiveWindow
//     of now — see that var's own doc.
func checkPromptsLocalIDs(st *store.Store, transcriptsFlag, sessionsFlag string) ([]string, error) {
	retained, err := st.SessionIDs()
	if err != nil {
		return nil, err
	}
	root, err := promptsTranscriptRoot(transcriptsFlag)
	if err != nil {
		return nil, err
	}
	omitted, err := checkPromptsOmittedIDs(sessionsFlag)
	if err != nil {
		return nil, err
	}
	paths, err := checkPromptsDiscoverWithTimeout(root, promptsLocalScanTimeout)
	if err != nil {
		return nil, err
	}

	now := promptsNow()
	set := make(map[string]bool, len(retained)+len(paths))
	for _, id := range retained {
		set[id] = true
	}
	for _, p := range paths {
		base := filepath.Base(p)
		id := strings.TrimSuffix(base, filepath.Ext(base))
		if omitted[id] {
			continue
		}
		if fi, statErr := os.Stat(p); statErr == nil && now.Sub(fi.ModTime()) < checkPromptsActiveWindow {
			continue // still being lived in — no finished build could have this yet
		}
		set[id] = true
	}
	ids := make([]string, 0, len(set))
	for id := range set {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}

// checkPromptsOmittedIDs reads sessionsFlag (empty means no dispositions
// file, matching readPromptsSessions' own default) and returns the set of
// ids disposed of as `omit`. Withheld ids are deliberately NOT included
// here: a withheld session still gets a tombstone ROW in the index (an id
// with no content, but an id), so it already surfaces correctly through
// publishedIDs without needing a second exclusion path.
func checkPromptsOmittedIDs(sessionsFlag string) (map[string]bool, error) {
	ctl, err := readPromptsSessions(sessionsFlag)
	if err != nil {
		return nil, err
	}
	omitted := make(map[string]bool, len(ctl))
	for id, c := range ctl {
		if c.Mode == control.ModeOmit {
			omitted[id] = true
		}
	}
	return omitted, nil
}

// checkPromptsDiscoverWithTimeout runs promptsSessionPaths on its own clock
// (promptsLocalScanTimeout), separate from -timeout's console budget —
// carbonLocalScanTimeout's own reasoning. transcript.Discover takes no
// context, so the walk itself cannot be cancelled; a timeout here bounds
// how long THIS call waits on it, the same shape a context-less library
// gets wrapped in anywhere else in this tree.
func checkPromptsDiscoverWithTimeout(root string, timeout time.Duration) ([]string, error) {
	type result struct {
		paths []string
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		paths, err := promptsSessionPaths(root)
		ch <- result{paths, err}
	}()
	select {
	case r := <-ch:
		return r.paths, r.err
	case <-time.After(timeout):
		return nil, fmt.Errorf("local transcript scan did not finish within %s — narrow -transcripts, or this machine's archive may need pruning", timeout)
	}
}

// checkPromptsReadIndex reads a promoted corpus's index.json directly — not
// prompts.LoadCorpus, which hashes and holds every corpus file (every
// session included) in memory to verify manifest/file agreement. check only
// needs the totals and the row ids, and this line's whole point is to stay
// as fast as carbon's (no content read, no redaction pass, no Haiku call).
func checkPromptsReadIndex(corpusDir string) (prompts.Index, error) {
	path := filepath.Join(corpusDir, prompts.IndexFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		return prompts.Index{}, err
	}
	var idx prompts.Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		return prompts.Index{}, fmt.Errorf("prompts: decoding %s: %w", path, err)
	}
	return idx, nil
}

// runLedgerCheck is §5.3's freshness verb: one line per ledger this binary
// knows how to check, exit 1 only when a line names REAL owed work. Unlike
// every other ledger verb, a console session failure here is not fatal — it
// renders both lines unknown, with the reason, and check still exits 0
// (ruling 21: unknown is never owed, so a flaky console must never train an
// operator to ignore the exit code).
func runLedgerCheck(args []string) {
	fs := flag.NewFlagSet("ledger check", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctRaw := ledgerAccountFlag(fs)
	transcripts := fs.String("transcripts", "", "local transcript root (default: $CLAUDE_PROJECTS_DIR, else ~/.claude/projects)")
	horizon := fs.Int("horizon", carbon.PruneHorizonDays, "days before the oldest unaccrued carbon day counts as past the local prune horizon (warn, not just owed)")
	timeout := fs.Duration("timeout", 10*time.Second, "how long to wait on the console before rendering a line unknown")
	sourceFlag := fs.String("source", "", "override the carbon source label this check reports and scans against (default: $CARLOS_LEDGER_SOURCE, else the salt file) — matches carlos ledger carbon accrue -source")
	sessionsFlag := fs.String("sessions", "", "prompts sessions file: withhold/omit/reviewed dispositions, one per line — same file `prompts build -sessions` reads; an omitted id is excluded from the prompts line's owed count rather than nagging forever")
	jsonOut := fs.Bool("json", false, `print the report as JSON ({"lines":[{"ledger","state","detail"}]}) instead of a table`)
	consoleFlag := fs.String("console", "", "console origin to check through (default: the only logged-in one)")
	fs.Parse(args)
	if *app == "" {
		// Not ledgerCheckExit(1): check's exit code has exactly one meaning
		// — "real owed work" — and an operator mistake (no -app) must never
		// share it, or a script that greps the exit code alone could read a
		// forgotten flag as "you owe carbon". 2 matches flag.ExitOnError's
		// own convention for a bad invocation (see flag.FlagSet).
		fmt.Fprintln(os.Stderr, checkLedgerUsage)
		ledgerCheckExit(2)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	sess, sessErr := ledgerCheckSession(*consoleFlag)

	var report check.Report
	report.Add(checkCarbonLine(ctx, sess, sessErr, *acctRaw, *app, *transcripts, *horizon, *sourceFlag))
	report.Add(checkContributorsLine(ctx, sess, sessErr, *acctRaw, *app))
	report.Add(checkPromptsLine(ctx, sess, sessErr, *acctRaw, *app, *transcripts, *sessionsFlag))

	var werr error
	if *jsonOut {
		werr = report.WriteJSON(stdout)
	} else {
		werr = report.Write(stdout)
	}
	if werr != nil {
		// Same reasoning as the -app refusal above: a broken pipe or a full
		// disk on the way out is a tool failure, not owed work, so it must
		// not exit 1 either.
		fmt.Fprintf(os.Stderr, "ledger check: %v\n", werr)
		ledgerCheckExit(2)
		return
	}

	if report.Owed() {
		ledgerCheckExit(1)
	}
}

// runLedgerVerify never calls resolveMode/ledgerAPISession — verifying a
// published chain needs no console session and no credential at all (spec
// §2.5): it is a plain HTTPS walk against the public status-host, which is
// the entire point of publishing one. -account here is the account SQID,
// not a name — the public path is keyed by sqid (apimode.go's apiPath, by
// contrast, accepts either, because the console resolves a name against the
// caller's own memberships; there is no caller and no membership check
// here).
func runLedgerVerify(args []string) {
	fs := flag.NewFlagSet("ledger verify", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	account := fs.String("account", "", "account SQID (not name) — the public status-host path is keyed by sqid")
	urlBase := fs.String("url", "", "public status-host base URL, e.g. https://status.example.com — no credentials needed")
	fs.Parse(args)
	if *app == "" || *account == "" || *urlBase == "" || fs.NArg() != 1 {
		log.Fatal("usage: carlos ledger verify -app <a> -account <sqid> -url <https://status-host> <ledger>")
	}
	name := fs.Arg(0)
	if !ledger.ValidName(name) {
		log.Fatalf("ledger verify: invalid ledger name %q", name)
	}

	g := ledger.HTTPGetter(http.DefaultClient, strings.TrimRight(*urlBase, "/"))
	res, err := ledger.Verify(context.Background(), g, *account, *app, name)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(stdout, "verified: %d entries, head %s\n", res.Count, res.HeadSHA256[:12])
}

// defaultGrantTTL is how long a scoped key lives when the operator does not
// say: a quarter. Short enough that a forgotten builder key stops working
// while someone still remembers what it was for, long enough that rotating it
// is a calendar item rather than a chore.
const defaultGrantTTL = 90 * 24 * time.Hour

// runKeygen has two modes in one verb, because they mint the same kind of
// thing for the same deployment.
//
// Without -scope it is what it has always been: a fresh root pair, printed as
// the two variables a deployment is configured with. Nothing about that
// output or its meaning changes.
//
// With -scope it mints a SCOPED key: a fresh pair plus a grant signed by the
// root key read from CARLOS_RELEASE_KEY (same env discipline as promote — the
// root key is read, never printed, never written). What comes out is the
// scoped seed and the grant blob, which travel together. The deployment's
// CARLOS_RELEASE_PUBKEY does NOT change and is deliberately not reprinted
// here: the fleet's trust anchor stays exactly one key, and a second pubkey
// in this output would invite someone to install it on a box.
func runKeygen(args []string) {
	fs := flag.NewFlagSet("release-keygen", flag.ExitOnError)
	scope := fs.String("scope", "", "mint a SCOPED key for these rungs, comma separated (canary,edge,beta) — stable is never delegable")
	name := fs.String("name", "", "label for the scoped key; it appears in every refusal it causes")
	expires := fs.Duration("expires", defaultGrantTTL, "how long the scoped key may sign for (max 8760h)")
	fs.Parse(args)

	if *scope == "" {
		var stray []string
		fs.Visit(func(f *flag.Flag) { stray = append(stray, "-"+f.Name) })
		if len(stray) > 0 {
			log.Fatalf("%s only apply with -scope; without it this mints the deployment's ROOT key", strings.Join(stray, " and "))
		}
		seed, pub, err := release.GenerateKey()
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("CARLOS_RELEASE_KEY=%s\nCARLOS_RELEASE_PUBKEY=%s\n", seed, pub)
		fmt.Fprintln(os.Stderr, "store the KEY in your secret manager; the PUBKEY goes in host config")
		return
	}

	if *name == "" {
		log.Fatal("usage: carlos release-keygen -scope <rungs> -name <label> [-expires <dur>]")
	}
	if release.IsScopedSeed(os.Getenv("CARLOS_RELEASE_KEY")) {
		log.Fatal("CARLOS_RELEASE_KEY holds a scoped key: only the ROOT key can mint a grant, which is what makes a scoped key unable to widen itself")
	}
	var rungs []string
	for _, r := range strings.Split(*scope, ",") {
		if r = strings.TrimSpace(r); r != "" {
			rungs = append(rungs, r)
		}
	}
	seed, grant, err := release.MintKeyGrant(signingKey(), *name, rungs, *expires)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("CARLOS_RELEASE_KEY=%s\nCARLOS_RELEASE_GRANT=%s\n", seed, grant)
	fmt.Fprintf(os.Stderr, `scoped key %q for %s, expiring %s

  The KEY is the secret — store it wherever the builder's secrets live.
  The GRANT is not secret (public material only) but must travel WITH the
  key: a scoped key alone signs pointers nothing will accept.
  CARLOS_RELEASE_PUBKEY does not change; the fleet still trusts one key.

  Deploy order: fleet binaries that understand grants FIRST, this key
  second. An older binary reads a grant-signed pointer as a bad signature,
  which is the right way round to fail but will stop that box adopting.
`, *name, strings.Join(rungs, ", "), time.Now().UTC().Add(*expires).Format(time.RFC3339))
}

// statusUsage is shared between "no flag given" and "-h/--help" so an
// operator gets the same explanation either way: this verb only has a
// dry-run mode. The fleet status page's LIVE publish loop (CollectBox ->
// WriteBox on every box, BuildFleet -> PublishFleet on the lease holder)
// runs inside the box agent's own 5-minute tick, not from a one-shot CLI
// invocation — there is deliberately no "carlos status publish" here.
const statusUsage = `usage: carlos status -dry-run <dir>

  -dry-run <dir>  build a throwaway fleet stuffed with fixture secrets
                   (hostnames, a machine id, mid-band fractions), run it
                   through the real CollectBox/WriteBox/BuildFleet/
                   PublishFleet path into <dir> (plus BuildLedgerIndex/
                   PublishLedgers, the ledger viewer that publishes beside
                   it), then read every published object back and fail if
                   any fixture leaked. The self-
                   hoster's "what would I publish?" check, run against a
                   scratch directory before ever pointing this binary at a
                   real bucket.

carlos status has no live mode: the fleet status page is published every 5
minutes by the box agent's own status lease holder (see "carlos agent"),
never by a one-shot CLI invocation.
`

// RunStatus is the "carlos status" verb: dry-run only. Modeled on ops.Run's
// FlagSet shape (main.go's "ops" case), but flatter — status has exactly one
// mode today, so there is no sub-verb dispatch to build out yet.
func RunStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	dryRunDir := fs.String("dry-run", "", "build a fixture fleet, publish it into this directory, and verify no leaks")
	fs.Parse(args)

	if *dryRunDir == "" {
		fmt.Fprint(os.Stderr, statusUsage)
		os.Exit(1)
	}
	if err := status.DryRun(*dryRunDir, os.Stdout); err != nil {
		log.Fatal(err)
	}
}
