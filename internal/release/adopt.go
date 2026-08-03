// Adoption — one check-and-apply sweep over the registry, shaped after
// Eleven updater.go's updatePass, simplified: channel pointers replace the
// GitHub feed, the Store replaces HTTP downloads, and per-host update prefs
// are the registry row itself (Channel, Hibernate).
package release

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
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

	// Tick the bake clock: record every channel head this box hasn't seen at
	// that head before, so the supply-chain window is measured from the box's
	// own first sighting, never a feed timestamp (bake.go). The clock only
	// ever ticks for pointers that verified above.
	now := time.Now()
	bake := LoadFirstSeen(FirstSeenPath(optDir))
	changed := false
	for k, ptr := range pointers {
		if ptr != nil && bake.Observe(k.acct, k.app, k.channel, ptr.Version, now) {
			changed = true
		}
	}
	if changed {
		if err := bake.Save(); err != nil {
			return fmt.Errorf("record bake clock: %v", err)
		}
	}

	// A version that failed its restart on one host isn't tried on the next
	// this pass — one bad build shouldn't bounce every host in turn.
	poisoned := map[string]bool{}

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
		adoptHost(ctx, reg, s, optDir, bake, poisoned, rt, ptr, restart, now, cfg.nag)
	}
	for _, rt := range hibernating {
		ptr := pointers[groupKey{RouteAccount(rt), rt.App, routeChannel(rt)}]
		// restart=nil: hibernating hosts get the pure repoint — never woken.
		adoptHost(ctx, reg, s, optDir, bake, poisoned, rt, ptr, nil, now, cfg.nag)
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
func adoptHost(ctx context.Context, reg *registry.Registry, s Store, optDir string, bake *FirstSeen, poisoned map[string]bool, rt registry.Route, ptr *ChannelPointer, restart func(host string) error, now time.Time, nag io.Writer) {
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
	// Repair opportunity for the LIVE version's sibling, every pass, whether
	// or not this pass moves the symlink. C1 (2026-08-03 review):
	// ensureStaged's own back-fill only runs from the call below, which sits
	// behind the cur == ver short-circuit right after this — a version
	// that's already live never calls ensureStaged again, so a sibling write
	// that failed once (a full disk, a permissions hiccup) would otherwise
	// be stuck missing forever for exactly the version actually running.
	// This call never fails the pass: an absent or unreadable sibling is the
	// safe leave-alone state, so a repeated failure here is only a log line.
	if cur != "" {
		backfillManifest(ctx, s, optDir, RouteAccount(rt), rt.App, cur, rt.Host)
	}
	if cur == ver {
		return // up to date — stay quiet on the periodic tick
	}
	if hold := Hold(bake, RouteAccount(rt), rt.App, channel, ver, DefaultHolds, false, now); hold != "" {
		fmt.Printf("  %s: %s (%s) is %s\n", rt.Host, ver, channel, hold)
		return
	}
	if poisoned[ver] {
		fmt.Printf("  %s: skipping %s (failed on another host this pass)\n", rt.Host, ver)
		return
	}
	if err := ensureStaged(ctx, s, optDir, RouteAccount(rt), rt.App, ver, rt.Host); err != nil {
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
// trust chain from operator to disk. host is used only to prefix this
// function's own log lines, matching every other line this file prints.
//
// It also keeps the staged manifest sibling (versions.go's StageManifest)
// current: a fresh download writes the sibling alongside the binary, and a
// binary that is ALREADY staged but missing its sibling gets one written
// without a re-download — the back-fill for every version staged before this
// sibling existed. That sibling is a deliberately LOSSY re-marshal of the
// bucket's manifest (see StageManifest's doc); the bucket object stays
// canonical.
//
// The back-fill's own fetch failure is NOT fatal when the binary is already
// staged (2026-08-03 review, I2): this function's whole promise is "the
// binary is on disk", and a version already staged must not depend on the
// bucket answering for a sibling write that can be retried. Without this, a
// transient GetManifest failure would hard-fail adoption of a binary that
// needs no adoption at all — and on a canary route's 2-3-second fast loop,
// flood the journal every tick. adoptHost's backfillManifest (C1, same
// review) is what makes leaving this non-fatal safe: every subsequent pass
// gets another chance at the live version's sibling, so a transient failure
// here heals on its own instead of being permanently missed.
func ensureStaged(ctx context.Context, s Store, optDir, acct, app, ver, host string) error {
	staged := false
	if _, err := os.Stat(VersionPath(optDir, acct, ver, app)); err == nil {
		staged = true
		if _, err := os.Stat(StagedManifestPath(optDir, acct, ver, app)); err == nil {
			return nil // binary and sibling both present — nothing to do
		}
		// Binary staged, sibling missing: fall through to fetch the manifest
		// and write ONLY the sibling. This is the one path where an
		// already-staged version's manifest is re-fetched — kept cheap by
		// only ever taking it when the sibling itself is absent.
	}
	m, err := GetManifest(ctx, s, acct, app, ver)
	if err != nil {
		if staged {
			// The binary IS staged — this function's whole promise — so a
			// fetch failure here is only ever worth a log line; see the
			// doc comment above and backfillManifest's per-pass retry.
			fmt.Printf("  %s: back-fill manifest for %s: %v\n", host, ver, err)
			return nil
		}
		return fmt.Errorf("manifest for %s/%s: %w", app, ver, err)
	}
	if !staged {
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
		if err := StageArtifact(optDir, acct, ver, app, body); err != nil {
			return err
		}
	}
	// The sibling write is best-effort: a failure here is not fatal to
	// staging the binary — log and continue. A binary that runs with an
	// unreadable capability sibling is the leave-alone state, which is safe
	// (ReadStagedManifest's nil-nil-on-absence contract), and
	// backfillManifest gets another chance at it on every later pass.
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		fmt.Printf("  %s: marshal staged manifest for %s: %v\n", host, ver, err)
		return nil
	}
	if err := StageManifest(optDir, acct, ver, app, raw); err != nil {
		fmt.Printf("  %s: stage manifest sibling for %s: %v\n", host, ver, err)
	}
	return nil
}

// backfillManifest is adoptHost's per-pass repair for a LIVE version's
// staged sibling (2026-08-03 review, C1). ensureStaged's own back-fill only
// fires from the call inside adoptHost that sits behind the cur == ver
// short-circuit — so a version already live, once adopted, never calls
// ensureStaged again on its own account, and a sibling write that failed
// once would stay missing forever for exactly the version actually running.
// This gives every pass another shot at it: os.Stat first (the steady-state
// cost — one stat when the sibling is already there), fetch only when
// absent, and never return an error — an absent or unreadable sibling is
// the safe leave-alone state (ReadStagedManifest's nil-nil contract; the
// converge pass treats it as "unknown", never as "no capabilities"), so a
// repeated failure here is only ever worth a log line, host-prefixed like
// every other line adoptHost prints.
func backfillManifest(ctx context.Context, s Store, optDir, acct, app, ver, host string) {
	if _, err := os.Stat(StagedManifestPath(optDir, acct, ver, app)); err == nil {
		return
	}
	m, err := GetManifest(ctx, s, acct, app, ver)
	if err != nil {
		fmt.Printf("  %s: back-fill manifest for %s: %v\n", host, ver, err)
		return
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		fmt.Printf("  %s: marshal staged manifest for %s: %v\n", host, ver, err)
		return
	}
	if err := StageManifest(optDir, acct, ver, app, raw); err != nil {
		fmt.Printf("  %s: stage manifest sibling for %s: %v\n", host, ver, err)
	}
}
