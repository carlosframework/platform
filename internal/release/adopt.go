// Adoption — one check-and-apply sweep over the registry, shaped after
// Eleven updater.go's updatePass, simplified: channel pointers replace the
// GitHub feed, the Store replaces HTTP downloads, and per-host update prefs
// are the registry row itself (Channel, Hibernate).
package release

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// adoptPlatform picks which manifest artifact a box installs — a var so
// tests can exercise resolution without faking runtime.GOOS/GOARCH.
var adoptPlatform = runtime.GOOS + "-" + runtime.GOARCH

// PassOption configures one call to Pass or PassFilter beyond their required
// arguments. Currently the only option is NagExpiredCanaries; the type
// exists so a call site opts in explicitly and a future option composes
// the same way, rather than every option becoming its own trailing
// parameter.
type PassOption func(*passConfig)

type passConfig struct {
	// nag is where the canary-TTL nag (spec §5) is printed; nil (the
	// default — every call site that does not pass NagExpiredCanaries)
	// means the nag never fires at all, not even to a discarded writer.
	nag io.Writer
	// bakeDir, when non-empty, is the directory holding the bake clock
	// (BakeDir option); empty keeps the legacy /opt-dir location.
	bakeDir string
}

// NagExpiredCanaries opts a Pass/PassFilter call into spec §5's nag: one
// line per expired canary/* route the call sees, written to w.
//
// DO NOT pass this to a fast/frequent adoption loop. It belongs to the
// HOURLY ROOT adopt pass ALONE — carlos-adopt.service's RunAdopt
// (internal/host/agent.go), the only caller that sets it (2026-08-03
// review), and every future caller must keep it that way. The same split
// PR #9's config sync uses, for the same reason: the in-process adoptLoop
// (hourly + jitter, inside the sandboxed carlos-edge.service) and
// canaryAdoptLoop (every 2-3 SECONDS, canary/* routes only — the whole
// point of which is fast pickup of a freshly-promoted canary) must NEVER
// set this. An expired canary sitting still on that fast loop would
// otherwise nag every 2-3 seconds forever, turning a visibility feature
// into a journal-flooding one; gating it to the hourly root pass keeps the
// nag journal-friendly — once an hour, not a poll-storm of log lines. This
// is enforced by convention (which call sites pass the option), not by the
// type system — see agent.go's adoptLoop/canaryAdoptLoop for the loud
// "never add this" comments at the two places it would be easiest to add
// by accident.
func NagExpiredCanaries(w io.Writer) PassOption {
	return func(c *passConfig) { c.nag = w }
}

// BakeDir moves this pass's bake clock into dir — in production the data
// dir (CARLOS_DATA_DIR, default /data), the one place both the sandboxed
// edge unit (ReadWritePaths=/data) and the root adopt one-shot can write.
// Reads migrate: a box whose clock still lives at the legacy
// /opt/carlos/channel-first-seen.json keeps every observation (issue #13).
// Unset, the clock stays at its legacy path — existing tests and callers
// are unaffected.
//
// The migration is durable after the FIRST pass this option is set on a box
// still on the legacy path: PassFilter forces a Save even when no new
// channel head was observed, so the new path is fully populated (and the
// legacy file provably safe to delete) one pass later, not whenever the
// fleet next happens to see a new head.
func BakeDir(dir string) PassOption {
	return func(c *passConfig) { c.bakeDir = dir }
}

// Pass is one full adoption sweep: group instance routes by (App, Channel),
// resolve each channel pointer once, verify signatures and artifact sha256s,
// download/stage missing versions, and repoint live/<host> symlinks.
//
// Die-free by design: per-host and per-channel problems log and continue —
// an unreachable channel or one broken host must not strand the rest of the
// fleet unchecked. Only foundation failures (registry unreadable, bake clock
// unwritable) fail the pass.
//
// restart cycles an awake host's process onto the new symlink target (the
// activator's proc converge); nil means symlink-only for every host. Hosts
// whose route has Hibernate=true always get symlink-only and are NEVER
// woken: an hourly wake would defeat hibernation, and the next wake execs
// the new binary anyway since the spawn resolves live/<host> at exec time.
// The trade (from Eleven): no health check for a sleeper — a bad build
// surfaces at wake, recovered by Rollback, which repoints back. Hibernating
// hosts are processed AFTER every awake host, so an awake host discovers a
// boot-broken build (and poisons it) before any sleeper is moved onto it.
func Pass(ctx context.Context, reg *registry.Registry, s Store, pub ed25519.PublicKey, optDir string, restart func(host string) error, opts ...PassOption) error {
	return PassFilter(ctx, reg, s, pub, optDir, restart, nil, opts...)
}

// PassFilter is Pass narrowed to the routes extra additionally accepts
// (nil extra makes it identical to Pass) — the seam a faster, narrower
// sweep composes on top of the full one without duplicating the group
// resolution, bake-clock, staging, or restart logic. Built for the
// canary-only fast-adopt loop (internal/host/agent.go): canary channels
// are individually created and inherently low-cardinality (one deliberate
// rollout at a time, never the whole fleet — see bake.go's "canary/* has
// no window"), so sweeping just them every few seconds instead of hourly
// can't turn into a fleet-wide poll storm the way sweeping every route
// that fast would.
func PassFilter(ctx context.Context, reg *registry.Registry, s Store, pub ed25519.PublicKey, optDir string, restart func(host string) error, extra func(registry.Route) bool, opts ...PassOption) error {
	var cfg passConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	routes, err := reg.List()
	if err != nil {
		return err
	}
	adopts := func(rt registry.Route) bool {
		return adoptable(rt) && (extra == nil || extra(rt))
	}

	// Resolve every distinct (Account, App, Channel) once. Verification
	// failures kill the group (nil entry), not the pass.
	//
	// The account is part of the group key, not just the app: app names are
	// unique WITHIN an account, so two routes named the same app in different
	// accounts are two different apps following two different channel
	// pointers. Grouping on (app, channel) alone would resolve one of them and
	// silently install it on both.
	type groupKey struct{ acct, app, channel string }
	pointers := map[groupKey]*ChannelPointer{}
	// Whether an app has anything under its qualified prefix, cached for the
	// pass: one listing per (account, app), not one per channel. It decides
	// which of the two missing-pointer lines below an app gets.
	type acctApp struct{ acct, app string }
	// migratedState caches one pass's answer to "has this app anything under
	// its qualified prefix", together with the listing failure when there was
	// one — a failed listing must neither invent the migrate advice nor claim
	// the healthy skip (2026-08-03 review).
	type migratedState struct {
		has     bool
		listErr error
	}
	migrated := map[acctApp]migratedState{}
	for _, rt := range routes {
		if !adopts(rt) {
			continue
		}
		k := groupKey{RouteAccount(rt), rt.App, routeChannel(rt)}
		if _, done := pointers[k]; done {
			continue
		}
		ptr, err := Channel(ctx, s, pub, k.acct, k.app, k.channel)
		if err != nil {
			pointers[k] = nil // resolved-and-failed: don't retry per host
			if errors.Is(err, os.ErrNotExist) {
				// SKIP, never abort: one app with no pointer must not stop
				// every other app on the box from installing.
				//
				// Two deployments produce a missing pointer, and only one of
				// them should be told to migrate. A channel with nothing
				// promoted yet is ordinary — a migrated app waiting on its
				// first stable promotion sits here for days — and gets the
				// plain line. An app with NOTHING under its qualified prefix
				// upgraded without migrating, and gets the store's error,
				// which names the verb. Advice that fires every hour on a
				// healthy fleet is advice nobody reads.
				ak := acctApp{k.acct, k.app}
				st, cached := migrated[ak]
				if !cached {
					has, lerr := AppHasQualifiedObjects(ctx, s, k.acct, k.app)
					// A listing we could not perform suppresses the advice
					// rather than inventing it: a bucket this box cannot list
					// is not evidence that an app never migrated. It is not
					// evidence of a healthy skip either, so the failure rides
					// along and is printed instead of a claim this box never
					// established (realistic trigger: GetObject IAM without
					// ListBucket).
					st = migratedState{has: has || lerr != nil, listErr: lerr}
					migrated[ak] = st
				}
				switch {
				case st.listErr != nil:
					fmt.Printf("  %s/%s/%s: channel state unknown (could not list the app's prefix: %v)\n", k.acct, k.app, k.channel, st.listErr)
				case st.has:
					fmt.Printf("  %s/%s/%s: channel has no release yet\n", k.acct, k.app, k.channel)
				default:
					fmt.Printf("  %s/%s/%s: channel has no release yet (%v)\n", k.acct, k.app, k.channel, err)
				}
			} else {
				fmt.Printf("  %s/%s/%s: channel pointer rejected: %v\n", k.acct, k.app, k.channel, err)
			}
			continue
		}
		pointers[k] = ptr
	}

	// Resolve each app's production flag once per pass — but ONLY for apps
	// with a HELD head resolved this pass (spec §6). That filter is a cost
	// property, not a nicety: the canary fast loop (PassFilter with a
	// canary/*-only extra, every 2-3 SECONDS) resolves nothing but channels
	// whose HoldFor is 0, so it never pays a production-flag bucket read at
	// all; the hourly pass pays exactly one read per (account, app) with a
	// held head, not one per channel and not one per route.
	type prodState struct {
		flag *ProductionFlag
		err  error // non-nil: the object exists but would not read or verify
	}
	bakeable := map[acctApp]bool{}
	for k, ptr := range pointers {
		if ptr != nil && HoldFor(DefaultHolds, k.channel) > 0 {
			bakeable[acctApp{k.acct, k.app}] = true
		}
	}
	prod := map[acctApp]prodState{}
	for ak := range bakeable {
		// A missing flag is (nil, nil) — the default, not production. Any
		// OTHER failure is kept as an error and fails toward baking in
		// ProductionBake: an attacker who can corrupt but not sign must not
		// be able to shorten a window by breaking the object.
		f, err := GetProduction(ctx, s, pub, ak.acct, ak.app)
		prod[ak] = prodState{flag: f, err: err}
		if err != nil {
			// SAY SO. This failure re-imposes the full window on every held
			// head of the app, and the most likely cause is not tampering at
			// all: on a GetObject-without-ListBucket fleet (the same IAM shape
			// the missing-pointer branch above already handles) a GET of an
			// ABSENT key answers 403, not 404 — so the spec's default-OFF
			// silently inverts to production for every app with no flag. A
			// 72h hold nobody can see the reason for is the worst version of
			// this feature; log it like every other per-app problem here and
			// carry on.
			fmt.Printf("  %s/%s: production flag unreadable (%v) — treating as production, holds apply\n", ak.acct, ak.app, err)
		}
	}

	// Tick the bake clock: record every channel head this box hasn't seen at
	// that head before, so the supply-chain window is measured from the box's
	// own first sighting, never a feed timestamp (bake.go). The clock only
	// ever ticks for pointers that verified above.
	now := time.Now()
	bake := LoadFirstSeen(FirstSeenPath(optDir))
	if cfg.bakeDir != "" {
		bake = LoadFirstSeenMigrating(FirstSeenPath(cfg.bakeDir), FirstSeenPath(optDir))
	}
	// bake.migrated forces this pass's Save even if nothing new is observed
	// below: otherwise a changed-gated Save could leave the new path absent
	// for days on a fleet that happens to see no new channel head, and the
	// legacy file would look safe to delete long before it actually is (see
	// LoadFirstSeenMigrating and BakeDir's doc comments, 2026-08-03 review).
	changed := bake.migrated
	for k, ptr := range pointers {
		if ptr != nil && bake.Observe(k.acct, k.app, k.channel, ptr.Version, now) {
			changed = true
		}
	}
	// ORDER IS LOAD-BEARING: fold this pass's verified flag reads into the
	// box's production memory HERE, before any bake verdict below is taken.
	// That is what makes prodMemory's "a mixed-version rollout costs at most
	// one pass of this memory" true — a binary that wiped the latch re-latches
	// it from the bucket and honors it in the SAME pass, never a pass later.
	//
	// The err == nil guard is the second lock on a door ObserveProduction's
	// own nil-check already holds (GetProduction returns a nil flag on every
	// error path, and a nil flag is a no-op there). It stays because the rule
	// it states — the memory only ever ticks for VERIFIED documents — is
	// worth being true at the call site too, not only at the callee.
	for ak, ps := range prod {
		if ps.err == nil && bake.ObserveProduction(ak.acct, ak.app, ps.flag, now) {
			changed = true
		}
	}
	// bake.tainted forces a Save for a different reason than migrated: the
	// clock file existed but did not read or parse, so every held head on
	// this box is failing toward baking until that file is replaced
	// (ProductionBake). Left alone, the corrupt file would survive every
	// changed-gated pass and the box would bake forever.
	//
	// But ONLY a full pass may perform that repair. A NARROWED pass
	// (extra != nil — the canary fast loop, every 2-3 seconds) resolves only
	// channels with no hold, so it fetched no production flags at all: its
	// in-memory Production map is EMPTY, not repaired. Letting it write would
	// overwrite the corrupt file with that emptiness AND clear the taint that
	// is currently failing closed, all before anything re-observed the flags
	// — and if the bucket flag had also been deleted, the latch would be gone
	// for good. So a tainted clock on a narrowed pass skips the Save entirely,
	// forced or ordinary: a pass that fetched no flags cannot repair what it
	// would overwrite. Nothing is lost — the canary observations it would
	// have recorded re-occur within seconds, and the hourly pass does the
	// repair with the flags actually in hand.
	//
	// Residual, accepted: even the full pass only re-observes flags for apps
	// with a currently-resolved HELD head, so an app whose channel pointer is
	// simultaneously unreadable keeps its latch out of the repaired file
	// until that pointer heals. That is triple-tamper territory (corrupt
	// clock file AND unreadable pointer AND deleted flag) and sits inside the
	// box-file trust boundary LoadFirstSeen already documents as accepted.
	switch {
	case bake.tainted && extra != nil:
		// skip: see above.
	case changed || bake.tainted:
		if err := bake.Save(); err != nil {
			return fmt.Errorf("record bake clock: %v", err)
		}
	}

	// A version that failed its restart on one host isn't tried on the next
	// this pass — one bad build shouldn't bounce every host in turn.
	poisoned := map[string]bool{}

	// One definition of "does the window apply here", shared by the awake and
	// hibernating loops below — the same question must not be able to be
	// answered two ways for the same app depending on whether it sleeps.
	//
	// RouteAccount(rt), never the raw rt.Account column: the group and
	// bakeable keys were built from RouteAccount output, and an unmigrated
	// row can still carry an account NAME there, which resolves to ops.
	bakeIgnore := func(rt registry.Route) bool {
		ak := acctApp{RouteAccount(rt), rt.App}
		return !bake.ProductionBake(ak.acct, ak.app, prod[ak].err, bakeable[ak], DefaultHolds, now)
	}

	// Awake hosts first, hibernating second: repoints have no health gate, so
	// let an awake host discover (and poison) a broken build before any
	// sleeper is moved onto it.
	var hibernating []registry.Route
	for _, rt := range routes {
		if !adopts(rt) {
			continue
		}
		if rt.Hibernate {
			hibernating = append(hibernating, rt)
			continue
		}
		ptr := pointers[groupKey{RouteAccount(rt), rt.App, routeChannel(rt)}]
		adoptHost(ctx, reg, s, optDir, bake, poisoned, rt, ptr, restart, now, cfg.nag, bakeIgnore(rt))
	}
	for _, rt := range hibernating {
		ptr := pointers[groupKey{RouteAccount(rt), rt.App, routeChannel(rt)}]
		// restart=nil: hibernating hosts get the pure repoint — never woken.
		adoptHost(ctx, reg, s, optDir, bake, poisoned, rt, ptr, nil, now, cfg.nag, bakeIgnore(rt))
	}
	return nil
}

// adoptable filters the routes a Pass moves: lifecycle-managed instances of
// a known app that are ready (an app-less or mid-provision route has nothing
// to adopt or must not be disturbed), excluding platform-minted routes.
//
// A platform domain (internal/domains) is an ALIAS for an app's canonical
// route — a second name pointing at the same backend — not a host with a
// lifecycle of its own. Adopting one would stage a redundant copy of the
// artifacts, mint a live/<alias> symlink nothing ever execs, try-restart a
// carlos-app@<alias> unit that does not exist, and stamp Version onto a row
// the console then renders as though it were a real instance. The canonical
// route it aliases is adopted normally — that IS the deploy, and the alias
// serves the new version the moment it lands.
func adoptable(rt registry.Route) bool {
	return rt.Kind == "instance" && rt.App != "" && !rt.Platform &&
		(rt.Status == "" || rt.Status == "ready")
}

// routeChannel is the channel a route follows; "" means stable.
func routeChannel(rt registry.Route) string {
	if rt.Channel == "" {
		return "stable"
	}
	return rt.Channel
}

// RouteAccount is the account whose bucket keys a route's app lives under:
// the sqid stamped on the row, else the built-in ops.
//
// The ValidAccount gate is doing migration work, not paranoia. Before the
// multi-account change the account column held an account NAME ("ops",
// "paul@keymail.dev"), and a box can be running this code against a registry
// still carrying those. A name is not a sqid, so it reads as ops — whose keys
// are tried qualified first and then fall back to the legacy unqualified
// shape, which is exactly where an unmigrated app's objects still are.
func RouteAccount(rt registry.Route) string {
	if ValidAccount(rt.Account) {
		return rt.Account
	}
	return OpsAccount
}

// adoptHost converges one host onto its channel head ptr (nil = the group's
// pointer didn't resolve; skip quietly, the group phase already logged).
// restart==nil is the symlink-only path (hibernating hosts, or a caller with
// no proc manager): repoint and record, never wake, never health-gate.
// nag is passConfig.nag from the call's PassOptions — nil (the ordinary
// case) means the canary-TTL nag below never fires, never even builds its
// string; see NagExpiredCanaries for who sets it and why.
//
// ignore is the app-level bake verdict from ProductionBake — the production
// flag's doing, never a publisher field. True means the supply-chain window
// does not CURRENTLY apply to this app on this box (not declared production,
// or declared off and past the ratchet); the caller computes it once per
// route from the flag it read this pass.
func adoptHost(ctx context.Context, reg *registry.Registry, s Store, optDir string, bake *FirstSeen, poisoned map[string]bool, rt registry.Route, ptr *ChannelPointer, restart func(host string) error, now time.Time, nag io.Writer, ignore bool) {
	if ptr == nil {
		return
	}
	// The nag (spec §5 "Canaries expire"): visibility only, and deliberately
	// BEFORE the up-to-date short-circuit below — an expired canary that
	// isn't moving (the common case: the branch shipped once and nobody
	// touched it since) must still be seen every pass it's part of, not just
	// the passes that happen to change something. Nothing here blocks adopt,
	// restart or promote; it only (optionally) prints. Gated on nag != nil
	// rather than always printing to os.Stdout: see NagExpiredCanaries — this
	// must stay silent on the 2-3-second canary fast loop and speak only on
	// the hourly root adopt pass, or an expired canary sitting still would
	// nag every few seconds forever instead of once an hour.
	if nag != nil && CanaryExpired(ptr, now) {
		// FormatCanaryAge(CanaryAge(...)), NOT a raw now.Sub(ptr.PromotedAt):
		// that would print the pointer's TOTAL age (CanaryAge + CanaryTTL),
		// overstating how long it's been expired by exactly one lease length
		// (2026-08-03 review, IMPORTANT 2) — and disagreeing with the
		// console's badge, which renders the same CanaryAge/FormatCanaryAge
		// pair (internal/console/ladder.go's canaryExpiry). One formatter,
		// shared, so the two operator-facing surfaces of this feature cannot
		// drift apart on what a duration means.
		fmt.Fprintf(nag, "  %s: canary %s (%s) has been expired %s — still serving, nothing blocked\n",
			rt.Host, ptr.Channel, ptr.Version, FormatCanaryAge(CanaryAge(ptr, now)))
	}
	channel := routeChannel(rt)
	ver := ptr.Version
	cur, err := LiveVersion(optDir, rt.Host)
	if err != nil {
		fmt.Printf("  %s: read live link: %v — skipped\n", rt.Host, err)
		return
	}
	if cur == ver {
		return // up to date — stay quiet on the periodic tick
	}
	// Two independent waivers, both root-signed in origin: ignore is the
	// app's production verdict (§2/§4), ptr.FastTrack is this ONE pointer's
	// per-promotion waiver (§5). Either one alone releases the head.
	if hold := Hold(bake, RouteAccount(rt), rt.App, channel, ver, DefaultHolds, ignore || ptr.FastTrack, now); hold != "" {
		fmt.Printf("  %s: %s (%s) is %s\n", rt.Host, ver, channel, hold)
		return
	}
	if poisoned[ver] {
		fmt.Printf("  %s: skipping %s (failed on another host this pass)\n", rt.Host, ver)
		return
	}
	if err := ensureStaged(ctx, s, optDir, RouteAccount(rt), rt.App, ver); err != nil {
		fmt.Printf("  %s: %v\n", rt.Host, err)
		return
	}
	if err := PointLive(optDir, rt.Host, RouteAccount(rt), ver, rt.App); err != nil {
		fmt.Printf("  %s: repoint failed: %v\n", rt.Host, err)
		return
	}
	if restart != nil {
		if err := restart(rt.Host); err != nil {
			// Poison the build for the rest of the pass and repoint back —
			// the host keeps running what it ran.
			poisoned[ver] = true
			if cur != "" {
				_ = PointLive(optDir, rt.Host, RouteAccount(rt), cur, rt.App)
			}
			fmt.Printf("  %s: update to %s failed: %v — rolled the symlink back\n", rt.Host, ver, err)
			return
		}
	}
	if err := reg.SetVersions(rt.Host, ver, cur); err != nil {
		fmt.Printf("  %s: repointed but recording the version failed: %v\n", rt.Host, err)
		return
	}
	if rt.Hibernate {
		fmt.Printf("  %s: repointed %s -> %s (%s; hibernating — runs it on next wake)\n", rt.Host, cur, ver, channel)
	} else {
		fmt.Printf("  %s: updated %s -> %s (%s)\n", rt.Host, cur, ver, channel)
	}
}

// ensureStaged makes ver's build of app available in the version store,
// downloading and sha256-verifying it if needed. Idempotent across hosts in
// one pass. The manifest supplies the sha; the bytes are refused unless they
// hash to it — the channel pointer's signature plus this gate is the whole
// trust chain from operator to disk.
func ensureStaged(ctx context.Context, s Store, optDir, acct, app, ver string) error {
	if _, err := os.Stat(VersionPath(optDir, acct, ver, app)); err == nil {
		return nil
	}
	m, err := GetManifest(ctx, s, acct, app, ver)
	if err != nil {
		return fmt.Errorf("manifest for %s/%s: %w", app, ver, err)
	}
	art, ok := m.Artifacts[adoptPlatform]
	if !ok {
		// A box facing a release with no build for its platform: skip, never
		// install the wrong arch. The next release ships it and the box
		// catches up.
		return fmt.Errorf("release %s has no %s build — skipping", ver, adoptPlatform)
	}
	body, _, err := GetQualified(ctx, s, ArtifactKey(acct, app, ver, art.File))
	if err != nil {
		return fmt.Errorf("download %s: %w", ver, err)
	}
	if got := etagOf(body); got != art.SHA256 {
		return fmt.Errorf("download %s: sha256 mismatch (refusing to stage)", ver)
	}
	return StageArtifact(optDir, acct, ver, app, body)
}
