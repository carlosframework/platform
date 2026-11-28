// The relay's write side (relay spec §5): the writer lease that makes one
// console the only process writing relay state, the operations that turn it
// on and off for an app, the etag-first publish of the authority record every
// relay box reads, and the five-minute reconcile that converges both derived
// artefacts from the records whatever happened in between.
//
// THREE OBJECTS, ONE SOURCE OF TRUTH. `apps/<acct>/<app>/relay.json` (the
// relay.Record) is the truth for an app. `control/relay.json` (the
// relay.Authority) is DERIVED from every record and never patched:
// publishing it is read-the-etag-first, list, build, CAS, and start over on
// conflict, so a disable that lands during the listing makes the write fail
// rather than quietly restore the app. `control/relay-issuer.json` is the
// unsealed pointer saying WHICH staged master a region issues from; adding a
// master to the console's secret issues nothing until that pointer moves.
//
// ONE WRITER, ENFORCED, AND THE WALK IS RESUMABLE. Every operation here
// writes its intent to the record first (`op` bumped, `phase` set), then
// writes config, then publishes, advancing `phase` after each step. That is
// what makes an interrupted operation finishable: the reconcile does not look
// for unfinished records, it re-derives what every record implies and fixes
// whatever disagrees. The lease is the fence around all of it — a process
// that loses a renewal stops before its next bucket write and abandons the
// operation, and the next holder's reconcile finishes it.
//
// THE CONSOLE HOLDS MASTERS BUT OPENS NOTHING. relayMasters reads the
// region's masters out of this console's OWN environment
// (CARLOS_RELAY_MASTERS_<REGION>, delivered like every other console
// variable) and derives an app key from them; the value it delivers is
// SEALED with CARLOS_SECRETS_PUBKEY, which this console cannot open — the
// same one-way street apiconfig.go's package comment describes, and the
// reason a console with no sealing key refuses to enable rather than mint a
// key it could never deliver.
//
// Spec: docs/superpowers/specs/2026-09-07-relay-stun-turn-design.md §4, §5.
package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/relay"
	"github.com/carlosframework/platform/internal/release"
)

const (
	// relayWriterKey is the writer lease: {holder, expires_at}, CAS-written.
	relayWriterKey = "control/relay-writer.json"
	// relayIssuerKey is the issuer pointer: {"<region>": "<kid>"}. Unsealed
	// on purpose — it names a key, it is not one.
	relayIssuerKey = "control/relay-issuer.json"
	// relayAckPrefix is where each armed relay writes its heartbeat.
	relayAckPrefix = "control/relay-ack/"
	// configAckPrefix is where each box's config sync writes a per-route
	// config-adoption acknowledgement (spec §5, internal/appconfig/
	// configack.go): configAckPrefix + "<box>/<route host>.json".
	configAckPrefix = "control/config-ack/"

	// The lease's two numbers, from spec §5: sixty seconds of validity,
	// renewed every twenty. Three renewals inside one TTL means a single
	// slow bucket round trip costs nothing, while a console that dies is
	// replaced within a minute.
	relayLeaseTTL   = 60 * time.Second
	relayLeaseRenew = 20 * time.Second
	// relayLeaseWait bounds how long StartRelay waits for the lease before
	// its first reconcile. A console that does not get it simply reconciles
	// nothing — the holder is doing it.
	relayLeaseWait = 5 * time.Second

	// relayReconcileInterval is the convergence floor from spec §5: a stale
	// config write is undone, an interrupted enable delivered, and a
	// half-done deletion repaired, within this.
	relayReconcileInterval = 5 * time.Minute

	// relayHeartbeatFresh is how recent a relay's last SUCCESSFUL authority
	// read must be for its heartbeat to count as a live answer — the same
	// five minutes `carlos relay status` calls "stale" past.
	relayHeartbeatFresh = 5 * time.Minute
	// relayRetireAfter is the earliest a rotated-away master may be retired
	// (spec §5, step 4): 28 hours, comfortably past the four-hour ceiling on
	// any credential minted just before the pointer moved.
	relayRetireAfter = 28 * time.Hour

	// relayRouteMax caps the instance records one delivery check reads. An
	// app with more routes than this has bigger questions than the relay.
	relayRouteMax = 500

	// relayVar is the one variable this whole file exists to deliver.
	relayVar = "CARLOS_RELAY"
)

// The three phases of an operation's walk (spec §5). `done` is the only one
// that means "nothing is owed".
const (
	relayPhaseConfig    = "config"
	relayPhaseAggregate = "aggregate"
	relayPhaseDone      = "done"
)

// The refusals callers (and, in Task 11, doors) match on. Each is a
// configuration fact rather than a failure of the request, which is why they
// are sentinels rather than sentences built at the call site: the door turns
// them into a 503 naming the variable, and the CLI prints them verbatim.
var (
	errRelayNoBucket  = errors.New("no deployment bucket on this host — this console cannot serve the relay")
	errRelayNoRegions = errors.New(
		"this deployment runs no relay (CARLOS_RELAY_REGIONS is empty) — ask the operator to arm a region before enabling it for an app")
	errRelayNoSealKey = errors.New(
		"this console has no secrets key (CARLOS_SECRETS_PUBKEY) — it cannot deliver a relay key, so it will not issue one")
	// The commonest cause is not another console at all: it is THIS console
	// having just restarted, leaving its own previous process's lease to
	// expire. That takes up to relayLeaseTTL, so the message says to retry
	// and names the wait rather than leaving an operator to guess whether
	// the deployment is wedged (discussion #120).
	errRelayNotHeld = errors.New(
		"this console does not hold the relay writer lease. another console is driving the relay, " +
			"or this one restarted and its previous lease has not expired yet. the operation was not started, " +
			"so retry in up to a minute")
	errRelayNotEnabled  = errors.New("the relay is not enabled for this app")
	errRelayUndelivered = errors.New("a route has no config delivery")
	// errRelayUnknownHost is `carlos relay adopted --host` naming something
	// that is not a route of this app — the door's 404.
	errRelayUnknownHost = errors.New("no such route on this app")
	// errRelayNotMemberRoute is `carlos relay adopted --host` naming a route
	// the config sync restarts itself. Spec §5, step 5 gives a route exactly
	// one way to establish its cutover, decided by shape: a unit or
	// socket-exec route's cutover is the ack the config sync writes after it
	// restarted the process, and a member's word would override an observed
	// fact with a claim.
	errRelayNotMemberRoute = errors.New("this route's cutover is observed, not declared")
)

// relayLease is control/relay-writer.json.
type relayLease struct {
	Holder    string    `json:"holder"`
	ExpiresAt time.Time `json:"expires_at"`
}

// relayHolderID draws this process's lease identity: 16 random hex
// characters, like an incarnation and for the same reason — two consoles
// must never collide, and a counter or a hostname can.
func relayHolderID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("console: crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// relayTime is every relay path's clock, seamed for the lease tests.
func (s *Server) relayTime() time.Time {
	if s.relayNow != nil {
		return s.relayNow()
	}
	return time.Now()
}

// relayHold reports whether this process currently holds the writer lease.
func (s *Server) relayHold() bool { return s.relayHeld.Load() }

// requireRelayLease is the check every relay bucket write makes FIRST. A
// process that lost its renewal stops here rather than completing a walk
// whose next step another console has already started — spec §5's "stops
// every relay write in flight before its next bucket write".
func (s *Server) requireRelayLease() error {
	if !s.relayHold() {
		return errRelayNotHeld
	}
	return nil
}

// relayAcquire is one acquire-or-renew attempt, by CAS on the lease object.
// Absent, expired, or already ours means we take it; anyone else's live lease
// means we do not, and — this is the load-bearing half — we drop `held` so
// any operation in flight in this process fails its next check.
func (s *Server) relayAcquire(ctx context.Context) error {
	if s.cfg.Releases == nil {
		return errRelayNoBucket
	}
	now := s.relayTime()
	body, etag, err := s.cfg.Releases.Get(ctx, relayWriterKey)
	switch {
	case errors.Is(err, os.ErrNotExist):
		body, etag = nil, ""
	case err != nil:
		s.relayHeld.Store(false)
		return err
	}
	var cur relayLease
	if len(body) > 0 {
		if err := json.Unmarshal(body, &cur); err != nil {
			// An unparseable lease is not a live one: it names nobody this
			// process can defer to. Taking it over with the etag we read is
			// still a CAS, so a concurrent repair wins the race, not us.
			log.Printf("console: relay writer lease is unreadable, taking it over: %v", err)
			cur = relayLease{}
		}
	}
	if cur.Holder != "" && cur.Holder != s.relayHolder && now.Before(cur.ExpiresAt) {
		s.relayHeld.Store(false)
		return fmt.Errorf("relay writer lease is held by %s until %s: %w",
			cur.Holder, cur.ExpiresAt.UTC().Format(time.RFC3339), errRelayNotHeld)
	}
	next, err := json.Marshal(relayLease{Holder: s.relayHolder, ExpiresAt: now.Add(relayLeaseTTL)})
	if err != nil {
		s.relayHeld.Store(false)
		return err
	}
	if _, err := s.cfg.Releases.Put(ctx, relayWriterKey, next, etag); err != nil {
		// A lost CAS is another console taking the same lapsed lease. Held
		// goes false either way: a write we did not land is a lease we do
		// not hold.
		s.relayHeld.Store(false)
		return err
	}
	// An uninterrupted renewal is one whose record, read before the CAS,
	// still named this process and had not expired, while this process
	// believed it held the lease. Anything else is an acquisition: at start,
	// or back after another console held it and may have left operations
	// half done where the change index never saw them. The local flag alone
	// cannot tell: a process that paused through another console's whole
	// tenure never saw that console's live lease, so its flag stayed true.
	renewal := cur.Holder == s.relayHolder && now.Before(cur.ExpiresAt)
	if wasHeld := s.relayHeld.Swap(true); !wasHeld || !renewal {
		// Only this process's gate needs telling.
		s.relayEpoch.Add(1)
	}
	return nil
}

// relayInputsScope is the change-index scope that stands for the relay
// reconcile's inputs outside apps/. No key maps to it (release.ChangeScope
// reports none), so only relayInputsMoved bumps it and no listing walks it.
const relayInputsScope = "control/relay-inputs"

// relayInputsBumpBudget bounds relayInputsMoved's index bump, retries
// included, as the stores bound their own post-mutation bumps.
const relayInputsBumpBudget = 2 * time.Second

// relayInputsMoved tells the background reconcile that a console writer
// changed one of its inputs outside apps/, where no store write moves a
// change scope (S3 polling part 3 A4, #336): a fleet's secrets key
// (registerFleetSecretsKey), an app's placement (placeAppTarget, and
// claimAppWith's create onto a placement), an app's live row when a create
// adopts existing objects (claimAppWith: a relay record skipped while the
// app had no row converges now), or the issuer pointer (relayRotate).
//
// Two signals, so the next tick of whichever console holds the writer
// lease runs a full reconcile. relayEpoch moves at once in this process.
// relayInputsScope's generation moves in the change index, for a lease
// holder in another process; relayObserveApps watches it beside the apps/*
// scopes. A bump that fails is logged; that holder's backstop covers it, as
// for every bump.
//
// Writers that need no call: backfillApp writes into the column the
// placement appPlacement already reads from the app's routes, so what the
// reconcile sees is unchanged; the claim placement coordinator runs only on
// a host-claim console, which never arms the change index (cmd/console
// armChangeIndex), so every tick there is a full reconcile; a demo app's
// creation (demo_store.go) inserts a fresh identity with no objects; and a
// create with no placement and nothing to adopt has no relay record.
//
// Call it AFTER the write has landed. The tick reads the epoch and the
// index before its pass, so a pass that started before the write records
// the old ones and the tick after it runs in full again; a call before the
// write could let a pass record the new ones and miss the write.
func (s *Server) relayInputsMoved(ctx context.Context) {
	s.relayEpoch.Add(1)
	if s.cfg.Releases == nil {
		return
	}
	bctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), relayInputsBumpBudget)
	defer cancel()
	if err := release.BumpChangeIndexScope(bctx, s.cfg.Releases, relayInputsScope); err != nil {
		log.Printf("console: relay inputs moved: change index bump (the relay lease holder's backstop covers it): %v", err)
	}
}

// relayWriterLoop acquires the lease now and renews it every twenty seconds
// until ctx ends. It is the ONLY writer of s.relayHeld outside a test.
//
// A failed attempt is logged at most as a line, never fatal: the ordinary
// steady state of a two-console deployment is one process failing this call
// forever while the other holds the lease, and a deployment overlap must not
// fill a log with alarm.
func (s *Server) relayWriterLoop(ctx context.Context) {
	t := time.NewTicker(relayLeaseRenew)
	defer t.Stop()
	held := false
	for {
		err := s.relayAcquire(ctx)
		switch {
		case err == nil && !held:
			log.Printf("console: relay writer lease acquired (holder %s)", s.relayHolder)
			held = true
		case err != nil && held:
			log.Printf("console: relay writer lease lost: %v", err)
			held = false
		case err != nil && !errors.Is(err, errRelayNotHeld) && !errors.Is(err, release.ErrCASConflict):
			log.Printf("console: relay writer lease: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// StartRelay runs the relay's two background loops: the writer lease, and the
// converging reconcile every five minutes and once at start (with the change
// index armed, a five-minute tick with nothing moved under apps/ reads only
// the index: relayReconcileTick). Started from
// cmd/console beside the other passes — never from NewServer, which stays
// goroutine-free so constructing a Server in a test starts nothing. It
// returns only once both loops have, so the console's stop, which waits for
// its workers, waits for the lease loop too and names this worker if that
// loop is stuck.
//
// Gated on a configured region list rather than on holding the lease: a
// deployment with no relay has nothing to converge and should not be reading
// a lease object every twenty seconds forever.
func (s *Server) StartRelay(ctx context.Context) {
	if s.cfg.Releases == nil || len(s.relayRegions()) == 0 {
		return
	}
	var writer sync.WaitGroup
	writer.Add(1)
	go func() {
		defer writer.Done()
		s.relayWriterLoop(ctx)
	}()
	defer writer.Wait()
	// The first reconcile is the one that finishes whatever the previous
	// holder abandoned, so it is worth a short wait for the lease rather
	// than five minutes of drift.
	s.relayAwaitLease(ctx, relayLeaseWait)
	t := time.NewTicker(relayReconcileInterval)
	defer t.Stop()
	for {
		if s.relayHold() {
			if err := s.jobs.Run(ctx, "StartRelay", s.relayReconcileTick); err != nil {
				log.Printf("console: relay reconcile: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// relayAwaitLease waits up to d for the writer loop's first acquire.
func (s *Server) relayAwaitLease(ctx context.Context, d time.Duration) {
	deadline := time.Now().Add(d)
	for !s.relayHold() && time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// ---- masters and the issuer pointer -----------------------------------------

// relayMastersEnv is the console variable holding one region's masters:
// CARLOS_RELAY_MASTERS_EU_WEST_1 for eu-west-1 (uppercased, hyphens to
// underscores, since variable names refuse hyphens — spec §4).
func relayMastersEnv(region string) string {
	return "CARLOS_RELAY_MASTERS_" + strings.ToUpper(strings.ReplaceAll(region, "-", "_"))
}

// relayStagedMaster is one `kid:key` pair out of that variable, in the order
// the operator wrote them.
type relayStagedMaster struct {
	Kid string
	Key []byte
}

// relayStagedMasters parses CARLOS_RELAY_MASTERS_<REGION> — read from the
// process environment AT USE TIME rather than cached at boot, so an operator
// who stages a master and restarts nothing still has it available to the next
// rotate.
//
// Every defect is a refusal naming the variable: this is key material, and a
// half-parsed list would silently issue from the wrong master.
func relayStagedMasters(region string) ([]relayStagedMaster, error) {
	name := relayMastersEnv(region)
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return nil, fmt.Errorf("this console holds no master for region %s (%s is unset) — ask the operator to stage one", region, name)
	}
	var out []relayStagedMaster
	for _, pair := range strings.Split(raw, ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		kid, keyB64, ok := strings.Cut(pair, ":")
		if !ok {
			return nil, fmt.Errorf("%s holds an entry that is not <kid>:<base64 key>", name)
		}
		kid = strings.TrimSpace(kid)
		if !relay.ValidKid(kid) {
			return nil, fmt.Errorf("%s holds an invalid kid %q (1-8 lowercase letters or digits)", name, kid)
		}
		key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(keyB64))
		if err != nil || len(key) != relay.MasterKeyLen {
			return nil, fmt.Errorf("%s: master %s must be base64 of %d bytes", name, kid, relay.MasterKeyLen)
		}
		if slices.ContainsFunc(out, func(m relayStagedMaster) bool { return m.Kid == kid }) {
			return nil, fmt.Errorf("%s names kid %s twice", name, kid)
		}
		out = append(out, relayStagedMaster{Kid: kid, Key: key})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s is set but holds no <kid>:<base64 key> entry", name)
	}
	return out, nil
}

// relayIssuers reads the issuer pointer with its etag. Absent is an empty
// map, not an error: a deployment that has never rotated has never written
// one, and the fallback below (the first staged master) is what it means.
func (s *Server) relayIssuers(ctx context.Context) (map[string]string, string, error) {
	body, etag, err := s.cfg.Releases.Get(ctx, relayIssuerKey)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	out := map[string]string{}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, "", fmt.Errorf("console: %s: %w", relayIssuerKey, err)
	}
	return out, etag, nil
}

// relayMasters answers which master a region ISSUES from right now: the kid
// the issuer pointer names, or — when the pointer says nothing about this
// region — the FIRST entry in the console's variable, which is what a
// deployment that has never rotated has.
//
// A pointer naming a kid this console does not hold is an error rather than a
// fallback. It means the operator moved the pointer without staging the key
// here (or removed the key too early), and issuing from a different master
// than the pointer names would mint credentials every relay refuses.
func (s *Server) relayMasters(ctx context.Context, region string) (string, []byte, error) {
	staged, err := relayStagedMasters(region)
	if err != nil {
		return "", nil, err
	}
	issuers, _, err := s.relayIssuers(ctx)
	if err != nil {
		return "", nil, err
	}
	kid, ok := issuers[region]
	if !ok || kid == "" {
		return staged[0].Kid, staged[0].Key, nil
	}
	for _, m := range staged {
		if m.Kid == kid {
			return m.Kid, m.Key, nil
		}
	}
	return "", nil, fmt.Errorf("%s names kid %s as region %s's issuer, but %s does not hold it",
		relayIssuerKey, kid, region, relayMastersEnv(region))
}

// relayRegionMasters gathers the issuing master for each of an app's regions
// — everything relay.BuildConfig needs, and nothing it does not.
func (s *Server) relayRegionMasters(ctx context.Context, regions []string) ([]relay.RegionMaster, error) {
	out := make([]relay.RegionMaster, 0, len(regions))
	for _, r := range regions {
		kid, master, err := s.relayMasters(ctx, r)
		if err != nil {
			return nil, err
		}
		out = append(out, relay.RegionMaster{Region: r, Kid: kid, Master: master})
	}
	return out, nil
}

// ---- regions, hostnames, and the config value -------------------------------

// relayRegions is the deployment's region list, normalized and deduped, in
// the operator's order.
func (s *Server) relayRegions() []string {
	var out []string
	for _, r := range s.cfg.RelayRegions {
		r = strings.ToLower(strings.TrimSpace(r))
		if r != "" && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

// relayDomain is the domain relay hostnames hang off. CARLOS_PLATFORM_DOMAIN
// when the operator set it; otherwise the apps domain with a leading "apps."
// label stripped, which is the one shape this console can derive safely
// (apps.oncarlos.com -> oncarlos.com; oncarlos.com -> oncarlos.com).
func (s *Server) relayDomain() string {
	if d := strings.ToLower(strings.TrimSpace(s.cfg.PlatformDomain)); d != "" {
		return d
	}
	d := strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))
	if label, rest, ok := strings.Cut(d, "."); ok && label == "apps" {
		return rest
	}
	return d
}

// relayURLs is the ICE server list for one region (spec §2): the STUN
// listener and its two TURN transports, all on one port.
func (s *Server) relayURLs(region string) []string {
	host := "relay." + region + "." + s.relayDomain() + ":3478"
	return []string{
		"stun:" + host,
		"turn:" + host + "?transport=udp",
		"turn:" + host + "?transport=tcp",
	}
}

// relayReady is the two deployment facts every operation needs before it
// touches anything: a bucket to write and a region to issue for. The third,
// a key to seal with, is the app's own (relaySealKey), so each operation
// asks for it per app, right after this and BEFORE the first write, for
// storeSealKey's reason: a key minted without delivery is worse than no key
// at all.
func (s *Server) relayReady() error {
	if s.cfg.Releases == nil {
		return errRelayNoBucket
	}
	if len(s.relayRegions()) == 0 {
		return errRelayNoRegions
	}
	return nil
}

// errRelayKeylessFleet is the relay's answer for an app placed on a fleet
// with no secrets key (FSK-C46): the door's 409.
type errRelayKeylessFleet struct{ Fleet, App string }

func (e errRelayKeylessFleet) Error() string {
	return fmt.Sprintf("%s has no secrets key, so the console cannot deliver a relay key to %s and will not issue one. run carlos fleets secrets-key %s <pubkey>", e.Fleet, e.App, e.Fleet)
}

// errRelaySealKey is relaySealKey's refusal for an app whose key is absent
// by design (sealKeyAbsent): nothing was sealed or written for it. The
// reconcile reads it as "skip this app until its key is right", not as a
// failed pass. Any other failure to choose the key comes back unwrapped and
// fails the pass. It says what the error it carries says.
type errRelaySealKey struct{ err error }

func (e errRelaySealKey) Error() string { return e.err.Error() }
func (e errRelaySealKey) Unwrap() error { return e.err }

// relaySealKey is sealKeyFor for the relay: the sealer for acct/app's relay
// credentials, the app's and every owned environment's. sealKeyFor's two
// configuration refusals become the relay's own answers: errRelayNoSealKey
// for an app placed nowhere on a console with no CARLOS_SECRETS_PUBKEY, and
// errRelayKeylessFleet for an app on a fleet with no key. Those, and an app
// with no live row, come back as errRelaySealKey; every other error (a read
// that failed, a placement naming a fleet not the account's) as it is.
//
// It takes no lock (sealKeyFor's rule). Its callers hold the account lock
// from here through their write: relayEnable, relayReissue and
// relayConverge take it; relayEnvironmentHook runs under its caller's.
func (s *Server) relaySealKey(ctx context.Context, acct, app string) (appconfig.Sealer, error) {
	sealer, err := s.sealKeyFor(ctx, acct, app)
	if err == nil {
		return sealer, nil
	}
	if !sealKeyAbsent(err) {
		return appconfig.Sealer{}, err
	}
	var keyless errFleetNoSecretsKey
	switch {
	case errors.Is(err, errNoDeploymentKey):
		err = errRelayNoSealKey
	case errors.As(err, &keyless):
		err = errRelayKeylessFleet{Fleet: keyless.Fleet, App: app}
	}
	return appconfig.Sealer{}, errRelaySealKey{err}
}

// relaySealedToCurrent is whether v was sealed to sealer's key, the half of
// "current" the suffixes and the digest cannot see: an envelope the relay
// wrote before the app's key changed (a fleet app's, sealed to the
// deployment key before its fleet had one) matches both and opens on none of
// the app's boxes. A value written before sealed_to existed names no key;
// the relay sealed every such value to the deployment key, so that is the
// key it is read as, and a platform app's legacy envelope stays current.
func (s *Server) relaySealedToCurrent(v appconfig.Var, sealer appconfig.Sealer) bool {
	to := v.SealedTo
	if to == "" {
		pub, err := s.deploymentSealKey()
		if err != nil {
			return false
		}
		to = appconfig.KeyFingerprint(pub)
	}
	return to == sealer.Fingerprint()
}

// relayResolveRegions turns an app's request into the region list its record
// carries: every armed region in the CONSOLE's order when the caller named
// none, or the named subset — still in the console's order, since that order
// is the one every browser tries them in.
func (s *Server) relayResolveRegions(want []string) ([]string, error) {
	armed := s.relayRegions()
	if len(armed) == 0 {
		return nil, errRelayNoRegions
	}
	var asked []string
	for _, r := range want {
		if r = strings.ToLower(strings.TrimSpace(r)); r != "" {
			asked = append(asked, r)
		}
	}
	if len(asked) == 0 {
		return armed, nil
	}
	for _, r := range asked {
		if !slices.Contains(armed, r) {
			return nil, fmt.Errorf("this deployment runs no relay in %s — armed regions are %s",
				r, strings.Join(armed, ", "))
		}
	}
	out := make([]string, 0, len(asked))
	for _, r := range armed {
		if slices.Contains(asked, r) {
			out = append(out, r)
		}
	}
	return out, nil
}

// relayConfigValue builds the CARLOS_RELAY value for a record and the
// username suffixes it issues, from the masters each region issues from now.
func (s *Server) relayConfigValue(ctx context.Context, acct, app string, rec *relay.Record) (string, map[string]string, error) {
	masters, err := s.relayRegionMasters(ctx, rec.Regions)
	if err != nil {
		return "", nil, err
	}
	return relay.BuildConfig(acct, app, rec, masters, s.relayURLs)
}

// relayExpectedSuffixes is what an enabled record SHOULD have issued, given
// the masters in force right now — the reconcile's comparison value.
//
// Suffixes, not the sealed value: the console cannot open an envelope it
// wrote, and two seals of identical plaintext differ anyway (each carries a
// fresh ephemeral key). The suffix carries account, app, incarnation and kid
// — every identity the value derives from — so a suffix set that matches is
// a value that matches, and a rotation, a re-enable or a region change all
// move it.
func (s *Server) relayExpectedSuffixes(ctx context.Context, acct, app string, rec *relay.Record) (map[string]string, error) {
	masters, err := s.relayRegionMasters(ctx, rec.Regions)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(masters))
	for _, m := range masters {
		out[m.Region] = relay.Suffix(acct, app, rec.Incarnation, m.Kid)
	}
	return out, nil
}

// relayEnvelopeDigest identifies a sealed envelope without opening it:
// hex(sha256) of the envelope string as it sits in the bundle. It is what
// makes "the bundle still holds exactly what we wrote" checkable by a console
// that holds no decryption key — see relay.Record.IssuedDigest.
func relayEnvelopeDigest(envelope string) string {
	sum := sha256.Sum256([]byte(envelope))
	return hex.EncodeToString(sum[:])
}

// relayConfigVar reads the app's delivered CARLOS_RELAY entry, if any.
func (s *Server) relayConfigVar(ctx context.Context, acct, app string) (appconfig.Var, bool, error) {
	m, err := appconfig.Get(ctx, s.cfg.Releases, acct, app)
	if err != nil {
		return appconfig.Var{}, false, err
	}
	v, ok := m.Vars[relayVar]
	return v, ok, nil
}

// relayApplyConfig derives the app's key, seals it with the app's own sealer
// (relaySealKey) and writes it into the DEFAULT config bundle, recording on
// the record which identities it just issued. It mutates rec.IssuedSuffixes;
// the caller writes the record.
func (s *Server) relayApplyConfig(ctx context.Context, sealer appconfig.Sealer, acct, app string, rec *relay.Record) error {
	if err := s.requireRelayLease(); err != nil {
		return err
	}
	value, suffixes, err := s.relayConfigValue(ctx, acct, app, rec)
	if err != nil {
		return err
	}
	v, err := sealer.Seal(appconfig.Binding{Account: acct, App: app}, []byte(value))
	if err != nil {
		return err
	}
	if err := s.requireRelayLease(); err != nil {
		return err
	}
	if _, err := appconfig.Apply(ctx, s.cfg.Releases, acct, app,
		map[string]appconfig.Var{relayVar: v}, nil); err != nil {
		return err
	}
	rec.IssuedSuffixes = suffixes
	rec.IssuedDigest = relayEnvelopeDigest(v.Envelope)
	return nil
}

// relayUnsetConfig removes CARLOS_RELAY from the app's default bundle, and
// reports whether there was anything to remove. It READS first because an
// unset-only Apply against an app with no bundle at all is an error
// (appconfig.applyAt), and "this app has no config" is not a failed disable.
func (s *Server) relayUnsetConfig(ctx context.Context, acct, app string) (bool, error) {
	if err := s.requireRelayLease(); err != nil {
		return false, err
	}
	_, present, err := s.relayConfigVar(ctx, acct, app)
	if err != nil || !present {
		return false, err
	}
	if err := s.requireRelayLease(); err != nil {
		return false, err
	}
	n, err := appconfig.Apply(ctx, s.cfg.Releases, acct, app, nil, []string{relayVar})
	return n > 0, err
}

// ---- the record walk --------------------------------------------------------

// relayAppLock is the per-app mutex every operation and the reconcile's
// per-record work takes. The lease keeps two CONSOLES apart; this keeps two
// handlers inside one console apart, which the lease says nothing about.
func (s *Server) relayAppLock(acct, app string) *sync.Mutex {
	v, _ := s.relayAppLocks.LoadOrStore(acct+"/"+app, &sync.Mutex{})
	return v.(*sync.Mutex)
}

// relayPutRecord is relay.PutRecord behind the lease check. EVERY record
// write in this file goes through it rather than calling PutRecord directly:
// a walk is several writes long, the lease can lapse between any two of them,
// and spec §5's rule is a check before each bucket write, not one per
// operation.
func (s *Server) relayPutRecord(ctx context.Context, acct, app string, rec *relay.Record, etag string) (string, error) {
	if err := s.requireRelayLease(); err != nil {
		return "", err
	}
	return relay.PutRecord(ctx, s.cfg.Releases, acct, app, rec, etag)
}

// relayAppRecord is one app's record with the coordinates that name it and
// the etag it was read at — the unit both the publish listing and the
// reconcile walk over.
type relayAppRecord struct {
	Account string
	App     string
	Record  *relay.Record
	Etag    string
}

// relayListRecords walks every app in the bucket and returns the ones that
// have a relay record. Two delimiter-aware listings (accounts, then their
// apps) rather than one flat List of the whole `apps/` prefix: a deployment's
// object count is dominated by releases, and this must not read them.
//
// A record that will not parse is logged and skipped, not fatal. The
// alternative is one corrupt object stopping the aggregate from being
// published for every other app in the deployment.
func (s *Server) relayListRecords(ctx context.Context) ([]relayAppRecord, error) {
	recs, _, err := s.relayListRecordsChecked(ctx)
	return recs, err
}

// relayListRecordsChecked is relayListRecords that also returns why each
// record it could not read and skipped failed (none when it read them all),
// so the reconcile can tell a clean pass from one that left an app
// unexamined.
func (s *Server) relayListRecordsChecked(ctx context.Context) (out []relayAppRecord, unreadable []error, err error) {
	accts, err := s.cfg.Releases.ListDirs(ctx, "apps/")
	if err != nil {
		return nil, nil, err
	}
	for _, acctPrefix := range accts {
		acct := strings.Trim(strings.TrimPrefix(acctPrefix, "apps/"), "/")
		if !release.ValidAccount(acct) {
			continue
		}
		apps, err := s.cfg.Releases.ListDirs(ctx, acctPrefix)
		if err != nil {
			return nil, nil, err
		}
		for _, appPrefix := range apps {
			app := strings.Trim(strings.TrimPrefix(appPrefix, acctPrefix), "/")
			if !release.ValidApp(app) {
				continue
			}
			rec, etag, err := relay.GetRecord(ctx, s.cfg.Releases, acct, app)
			if err != nil {
				log.Printf("console: relay record %s/%s: %v", acct, app, err)
				failed := fmt.Errorf("relay record %s/%s: %w", acct, app, err)
				jobFailed(ctx, failed)
				unreadable = append(unreadable, failed)
				continue
			}
			if rec == nil {
				continue
			}
			out = append(out, relayAppRecord{Account: acct, App: app, Record: rec, Etag: etag})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Account != out[j].Account {
			return out[i].Account < out[j].Account
		}
		return out[i].App < out[j].App
	})
	return out, unreadable, nil
}

// relayPublishOnce is ONE attempt at spec §5's publish sequence, from an etag
// the CALLER read before it did anything else: list every record, build the
// authority from the enabled ones whatever their phase, and write with that
// etag. A conflict comes straight back — this is the function the retry loop
// wraps, and the function a test can hand a deliberately stale etag.
//
// The etag being an argument is the whole design. Read after the listing, it
// would let a disable that landed mid-listing be overwritten by an aggregate
// built before it; read before, that same disable makes this write fail.
func (s *Server) relayPublishOnce(ctx context.Context, etag string) error {
	_, _, err := s.relayPublishOnceIf(ctx, etag, nil, true)
	return err
}

// relayPublishOnceIf is relayPublishOnce that may decline to write (#336).
// cur is the authority body the caller read WITH etag (nil when absent).
// Unless force, an aggregate whose apps equal cur's, WrittenAt aside
// (relayAuthorityUnchanged), is not written and wrote is false. The sequence
// is unchanged: the caller's etag first, then every record read live, then
// the decision, then the CAS.
//
// unreadable is why each record the listing could not read failed: those
// apps are missing from the aggregate built here (relayListRecords' rule),
// so a background pass must not count itself settled.
func (s *Server) relayPublishOnceIf(ctx context.Context, etag string, cur []byte, force bool) (wrote bool, unreadable []error, err error) {
	if err := s.requireRelayLease(); err != nil {
		return false, nil, err
	}
	recs, unreadable, err := s.relayListRecordsChecked(ctx)
	if err != nil {
		return false, nil, err
	}
	a := relay.Authority{WrittenAt: s.relayTime().UTC()}
	for _, r := range recs {
		if !r.Record.Enabled {
			continue
		}
		a.Apps = append(a.Apps, relay.AuthorityApp{
			Account:     r.Account,
			App:         r.App,
			Incarnation: r.Record.Incarnation,
			Regions:     r.Record.Regions,
		})
		// One entry per owned environment, at its own incarnation
		// (team-scoped credentials §3a), in a stable order.
		envs := make([]string, 0, len(r.Record.Environments))
		for env := range r.Record.Environments {
			envs = append(envs, env)
		}
		sort.Strings(envs)
		for _, env := range envs {
			a.Apps = append(a.Apps, relay.AuthorityApp{
				Account:     r.Account,
				App:         r.App,
				Incarnation: r.Record.Environments[env].Incarnation,
				Regions:     r.Record.Regions,
				Environment: env,
			})
		}
	}
	if !force && relayAuthorityUnchanged(cur, a.Apps) {
		return false, unreadable, nil
	}
	body, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return false, nil, err
	}
	if s.relayGated() {
		if err := s.relayPublishGated(ctx, etag, append(body, '\n')); err != nil {
			return false, nil, err
		}
		return true, unreadable, nil
	}
	if err := s.requireRelayLease(); err != nil {
		return false, nil, err
	}
	if _, err := s.cfg.Releases.Put(ctx, relay.AuthorityKey, append(body, '\n'), etag); err != nil {
		return false, nil, err
	}
	return true, unreadable, nil
}

// relayAuthorityUnchanged reports whether the published authority body cur
// names exactly apps: the same entries, each the same account, app,
// environment, incarnation and regions, compared after sorting both sides by
// account, app and environment. WrittenAt is ignored: no reader treats it as
// freshness (apirelay.go compares a heartbeat's copy of it with the
// published one, which an unwritten aggregate leaves equal; a relay's
// freshness is its heartbeat's ReadAt). Regions compare in order, as the
// record holds them. An absent or unparseable body is never unchanged, so
// it is rewritten.
func relayAuthorityUnchanged(cur []byte, apps []relay.AuthorityApp) bool {
	if cur == nil {
		return false
	}
	var prev relay.Authority
	if err := json.Unmarshal(cur, &prev); err != nil {
		return false
	}
	sorted := func(in []relay.AuthorityApp) []relay.AuthorityApp {
		out := slices.Clone(in)
		slices.SortFunc(out, func(x, y relay.AuthorityApp) int {
			if c := strings.Compare(x.Account, y.Account); c != 0 {
				return c
			}
			if c := strings.Compare(x.App, y.App); c != 0 {
				return c
			}
			return strings.Compare(x.Environment, y.Environment)
		})
		return out
	}
	return slices.EqualFunc(sorted(prev.Apps), sorted(apps), func(x, y relay.AuthorityApp) bool {
		return x.Account == y.Account && x.App == y.App && x.Environment == y.Environment &&
			x.Incarnation == y.Incarnation && slices.Equal(x.Regions, y.Regions)
	})
}

// relayPublishAggregate is relayPublishAggregateIf(ctx, true): the forced
// publish every inline operation makes (enable, disable, reissue, the
// environment hook in relayenv.go, the purge in ownership.go). Only the
// background reconcile may decline to write.
func (s *Server) relayPublishAggregate(ctx context.Context) error {
	_, err := s.relayPublishAggregateIf(ctx, true)
	return err
}

// relayPublishAggregateIf is relayPublishAggregateChecked for a caller that
// keeps relayListRecords' rule: an unreadable record is logged, recorded on
// the job run and left out of the aggregate.
func (s *Server) relayPublishAggregateIf(ctx context.Context, force bool) (wrote bool, err error) {
	wrote, _, err = s.relayPublishAggregateChecked(ctx, force)
	return wrote, err
}

// relayPublishAggregateChecked publishes control/relay.json: read the etag FIRST,
// then the whole sequence, restarting it on conflict, four attempts. Then a
// serial bump so relays notice in seconds.
//
// force is true for every inline publication and for a background reconcile
// that completes an authority mutation: those always write, even an
// unchanged aggregate, because the write moves the etag before the
// operation is marked done, and that is what fails any publisher still
// holding the older etag (codex R2-1, R3-1). Only a background reconcile
// that completes nothing passes false, and then an aggregate whose apps are
// unchanged (relayAuthorityUnchanged) is neither written nor bumped, so the
// serial every box polls moves only for real changes (#336). wrote reports
// whether this call wrote; unreadable is why each record the attempt that
// decided could not read failed, its app left out of what was (or was not)
// written. The background reconcile counts them as failures, so a pass
// whose publication missed an app is retried rather than acknowledged.
//
// The bump is a LATENCY HINT, not the lease (spec §5): a relay that never
// sees it still re-reads on its own timer, so a failed bump is a log line and
// a successful publish, never a failed operation.
func (s *Server) relayPublishAggregateChecked(ctx context.Context, force bool) (wrote bool, unreadable []error, err error) {
	if err := s.requireRelayLease(); err != nil {
		return false, nil, err
	}
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		cur, etag, err := s.cfg.Releases.Get(ctx, relay.AuthorityKey)
		switch {
		case errors.Is(err, os.ErrNotExist):
			cur, etag = nil, ""
		case err != nil:
			return false, nil, err
		}
		wrote, unreadable, err := s.relayPublishOnceIf(ctx, etag, cur, force)
		if err == nil {
			if !wrote {
				return false, unreadable, nil
			}
			if err := release.BumpSerial(ctx, s.cfg.Releases, s.relayTime()); err != nil {
				log.Printf("console: relay serial bump (relays converge on their own timer anyway): %v", err)
				jobFailed(ctx, fmt.Errorf("relay serial bump (relays converge on their own timer anyway): %w", err))
			}
			return true, unreadable, nil
		}
		if !errors.Is(err, release.ErrCASConflict) {
			return false, nil, err
		}
		lastErr = err
	}
	return false, nil, fmt.Errorf("publishing %s: %w", relay.AuthorityKey, lastErr)
}

// ---- route delivery ---------------------------------------------------------

// relayRoute is one of an app's routes as the delivery check sees it: enough
// to say which of spec §5's three shapes it is, and nothing else.
type relayRoute struct {
	Host        string
	Kind        string // instance | service | static ("" reads as instance)
	Addr        string // a TCP upstream this platform does not own
	Socket      string
	Unit        string
	Environment string
	Region      string // the listing's region: the record's, else the registry row's
}

// relayAppRoutes enumerates an app's routes from both places the console can
// see them: the instance records it writes itself, and — for routes an
// operator added directly on a box — the platform registry.
//
// Records first, registry second, deduped on host: a route that exists in
// both is one route, and the record is the authority on its shape.
func (s *Server) relayAppRoutes(ctx context.Context, acct, app string) ([]relayRoute, error) {
	recs, truncated, err := s.listRecords(ctx, acct, app, relayRouteMax)
	if err != nil {
		return nil, err
	}
	// A truncated listing is a REFUSAL, not a partial answer. The one caller
	// that matters is the delivery check, and a check that only saw the first
	// 500 routes would enable the relay over an undeliverable route it never
	// read — the exact state spec §5 refuses because it blocks retirement
	// forever, arrived at silently.
	if truncated {
		return nil, fmt.Errorf("%s/%s has more than %d instance records — the relay cannot check them all, so it will not act on a partial list",
			acct, app, relayRouteMax)
	}
	var out []relayRoute
	seen := map[string]bool{}
	for _, rec := range recs {
		seen[rec.Host] = true
		// Fold Addrs the way the registry branch does (routeAddr, below). A
		// record picks ONE upstream shape — the legacy Addr or the Addrs set,
		// never both (provision.ValidateShape) — so a multi-upstream external
		// route carries Addr == "", and "no address" is exactly what the
		// delivery check reads as deliverable. Left unfolded, such a route
		// slips past the refusal enable exists to make, shows as shape
		// "unknown" in status, and can be acknowledged with `carlos relay
		// adopted`. What every caller here asks is "is there a process at the
		// far end this platform never spawned", and the first upstream
		// answers that as well as five.
		addr := rec.Addr
		if all := rec.AddrsOrDefault(); len(all) > 0 {
			addr = all[0]
		}
		out = append(out, relayRoute{Host: rec.Host, Kind: rec.Kind, Addr: addr,
			Unit: rec.Unit, Environment: rec.Environment, Region: rec.Region})
	}
	if s.cfg.Registry == "" {
		return out, nil
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		// A registry this console cannot open is not a reason to refuse an
		// enable: the records above are the platform's own writing, and the
		// registry copy is the belt to their braces.
		log.Printf("console: relay routes %s/%s: registry: %v", acct, app, err)
		return out, nil
	}
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: relay routes %s/%s: registry list: %v", acct, app, err)
		return out, nil
	}
	for _, rt := range routes {
		if rt.App != app || release.RouteAccount(rt) != acct || seen[rt.Host] {
			continue
		}
		seen[rt.Host] = true
		out = append(out, relayRoute{Host: rt.Host, Kind: rt.Kind, Addr: routeAddr(rt),
			Socket: rt.Socket, Unit: rt.Unit, Environment: rt.Environment, Region: rt.Region})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out, nil
}

// routeAddr folds a route's two upstream shapes into "does it have one".
func routeAddr(rt registry.Route) string {
	if rt.Addr != "" {
		return rt.Addr
	}
	return rt.Addrs
}

// relayExecDelivery answers whether a route's BOUND bundle opts into file
// delivery, applying the same precedence appconfig's own resolver does
// (#195): the route's named bundle when it states something, the app default
// otherwise. Absence is inheritance, never "off".
func (s *Server) relayExecDelivery(ctx context.Context, acct, app, envName string) (bool, error) {
	if envName != "" && appconfig.ValidEnvironmentName(envName) {
		m, err := appconfig.LoadEnvironment(ctx, s.cfg.Releases, acct, app, envName)
		if err != nil {
			return false, err
		}
		if m.ExecDelivery != "" {
			return m.ExecDelivery == appconfig.ExecDeliveryFile, nil
		}
		// An owned environment inherits nothing (team-scoped credentials
		// §3): silent means off, not the app default.
		if m.Owned() {
			return false, nil
		}
	}
	m, err := appconfig.Get(ctx, s.cfg.Releases, acct, app)
	if err != nil {
		return false, err
	}
	return m.ExecDelivery == appconfig.ExecDeliveryFile, nil
}

// relayNoDelivery answers the ONE question three callers need about a route:
// can the config sync put a relay key in front of its process at all?
//
// The three shapes: an `instance` route is the platform's own — it has a
// socket or a unit and the config sync restarts it, so it is deliverable. A
// `static` route runs no process at all and is ignored. Everything else is
// deliverable only if it has a socket or a unit to bounce, or its bundle opts
// into file delivery — a bare TCP address whose process this platform never
// spawned is exactly the route the spec refuses.
//
// It lives in one function because the three callers must agree: enable
// REFUSES such a route (below), `carlos relay status` NAMES it (relayReply,
// apirelay.go), and `carlos relay adopted` refuses to record a cutover for
// one (relayAdopted). Three copies of this switch would eventually let a
// member acknowledge a key that had never been written for them.
func (s *Server) relayNoDelivery(ctx context.Context, acct, app string, rt relayRoute) (bool, error) {
	switch {
	case rt.Kind == "static",
		rt.Kind == "" || rt.Kind == "instance",
		rt.Socket != "" || rt.Unit != "",
		rt.Addr == "":
		return false, nil
	}
	on, err := s.relayExecDelivery(ctx, acct, app, rt.Environment)
	return !on, err
}

// relayDeliverable is enable's second refusal (spec §5, step 2): a route that
// could never receive a rotated key must not be enabled, because it would
// block every future retirement forever and nobody would find out until the
// rotation stalled.
func (s *Server) relayDeliverable(ctx context.Context, acct, app string) error {
	routes, err := s.relayAppRoutes(ctx, acct, app)
	if err != nil {
		return err
	}
	for _, rt := range routes {
		none, err := s.relayNoDelivery(ctx, acct, app, rt)
		if err != nil {
			return err
		}
		if none {
			return fmt.Errorf("route %s is a TCP address this platform does not own and its config bundle does not opt into file delivery, "+
				"so it could never pick up a rotated relay key — set it with `carlos env exec-delivery file` first: %w", rt.Host, errRelayUndelivered)
		}
	}
	return nil
}

// ---- the operations ---------------------------------------------------------

// relayEnable turns the relay on for one app and delivers its key (spec §5,
// steps 3-7). The transition table decides what happens to the record; the
// walk after it is always the same three steps, each recorded in `phase` so
// the reconcile can finish it.
//
// A repeat enable of a FINISHED, identically-configured record is the one
// path that writes nothing at all: no op bump, no config write, no new
// envelope. Anything else — an unfinished operation, a region change, a
// re-enable after a disable — walks.
func (s *Server) relayEnable(ctx context.Context, acct *Account, app string, regions []string, by string) (*relay.Record, error) {
	if err := s.relayReady(); err != nil {
		return nil, err
	}
	want, err := s.relayResolveRegions(regions)
	if err != nil {
		return nil, err
	}
	// The account lock from the key choice through the last write (fleet
	// secrets key spec §5.2.1), before the relay's app lock. The only caller
	// is the enable door, which holds no lock.
	defer s.lockAccount(acct.Sqid)()
	sealer, err := s.relaySealKey(ctx, acct.Sqid, app)
	if err != nil {
		return nil, err
	}
	mu := s.relayAppLock(acct.Sqid, app)
	mu.Lock()
	defer mu.Unlock()
	var out *relay.Record
	err = s.relayAppMutation(ctx, acct.Sqid, app, "relay-enable", func(ctx context.Context) error {
		var err error
		out, err = s.relayEnableWalk(ctx, sealer, acct, app, want, by)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// relayEnableWalk is relayEnable's body under the app's lock and permit.
func (s *Server) relayEnableWalk(ctx context.Context, sealer appconfig.Sealer, acct *Account, app string, want []string, by string) (*relay.Record, error) {
	if err := s.requireRelayLease(); err != nil {
		return nil, err
	}
	if err := s.relayDeliverable(ctx, acct.Sqid, app); err != nil {
		return nil, err
	}
	rec, etag, err := relay.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		return nil, err
	}
	now := s.relayTime().UTC()
	switch {
	case rec != nil && rec.Enabled && rec.Phase == relayPhaseDone && slices.Equal(rec.Regions, want):
		return rec, nil
	case rec != nil && rec.Enabled && slices.Equal(rec.Regions, want):
		// An unfinished operation RESUMES rather than starting a new one:
		// same incarnation, same op, and the walk below repeats the steps it
		// may already have done, all of which are idempotent.
	case rec != nil && rec.Enabled:
		// A region change keeps the incarnation — the app's identity did not
		// move, only where it may connect (spec §5's transition table).
		rec.Regions = want
		rec.Op++
		rec.Phase = relayPhaseConfig
	default:
		op := int64(0)
		if rec != nil {
			op = rec.Op
		}
		// A NEW incarnation for a first enable and for every re-enable after
		// a disable, so a key from before the disable can never be mistaken
		// for a live one. Cutovers go with it: they acknowledged identities
		// that no longer exist.
		rec = &relay.Record{
			Enabled: true, Incarnation: relay.NewIncarnation(), Regions: want,
			Op: op + 1, Phase: relayPhaseConfig, EnabledAt: now,
		}
	}
	if etag, err = s.relayPutRecord(ctx, acct.Sqid, app, rec, etag); err != nil {
		return nil, err
	}
	if err := s.relayApplyConfig(ctx, sealer, acct.Sqid, app, rec); err != nil {
		return nil, err
	}
	// Every owned environment gets its own identity beside the app's
	// (relayenv.go, team-scoped credentials §3a).
	if _, err := s.relayConvergeEnvironments(ctx, sealer, acct.Sqid, app, rec); err != nil {
		return nil, err
	}
	rec.Phase = relayPhaseAggregate
	if etag, err = s.relayPutRecord(ctx, acct.Sqid, app, rec, etag); err != nil {
		return nil, err
	}
	if err := s.relayPublishAggregate(ctx); err != nil {
		return nil, err
	}
	rec.Phase = relayPhaseDone
	if _, err = s.relayPutRecord(ctx, acct.Sqid, app, rec, etag); err != nil {
		return nil, err
	}
	log.Printf("console: relay enabled %s/%s in %s by %s (incarnation %s, op %d)",
		acct.Sqid, app, strings.Join(rec.Regions, ","), by, rec.Incarnation, rec.Op)
	return rec, nil
}

// relayDisable is the same walk in reverse (spec §5): record the intent,
// remove the variable, publish an aggregate without the app, mark done. The
// incarnation stays in the record — it is what `status` reports the pending
// disable against — and a later enable draws a new one.
func (s *Server) relayDisable(ctx context.Context, acct *Account, app string, by string) (*relay.Record, error) {
	if s.cfg.Releases == nil {
		return nil, errRelayNoBucket
	}
	mu := s.relayAppLock(acct.Sqid, app)
	mu.Lock()
	defer mu.Unlock()
	var out *relay.Record
	err := s.relayAppMutation(ctx, acct.Sqid, app, "relay-disable", func(ctx context.Context) error {
		var err error
		out, err = s.relayDisableWalk(ctx, acct, app, by)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// relayDisableWalk is relayDisable's body under the app's lock and permit.
func (s *Server) relayDisableWalk(ctx context.Context, acct *Account, app string, by string) (*relay.Record, error) {
	if err := s.requireRelayLease(); err != nil {
		return nil, err
	}
	rec, etag, err := relay.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		return nil, err
	}
	if rec == nil {
		return nil, errRelayNotEnabled
	}
	if !rec.Enabled && rec.Phase == relayPhaseDone {
		return rec, nil // already off and finished: nothing owed
	}
	if rec.Enabled {
		rec.Enabled = false
		rec.Op++
		rec.Phase = relayPhaseConfig
		rec.DisabledAt = s.relayTime().UTC()
		// Nothing is issued any more. Cutovers stay: they are a historical
		// record of what a member acknowledged, and a re-enable clears them.
		rec.IssuedSuffixes = nil
		rec.IssuedDigest = ""
		if etag, err = s.relayPutRecord(ctx, acct.Sqid, app, rec, etag); err != nil {
			return nil, err
		}
	}
	if _, err := s.relayUnsetConfig(ctx, acct.Sqid, app); err != nil {
		return nil, err
	}
	// Disabling the app's relay reaps every environment's identity too
	// (team-scoped credentials §3a, revocation).
	if err := s.relayWithdrawEnvironments(ctx, acct.Sqid, app, rec); err != nil {
		return nil, err
	}
	rec.Phase = relayPhaseAggregate
	if etag, err = s.relayPutRecord(ctx, acct.Sqid, app, rec, etag); err != nil {
		return nil, err
	}
	if err := s.relayPublishAggregate(ctx); err != nil {
		return nil, err
	}
	rec.Phase = relayPhaseDone
	if _, err = s.relayPutRecord(ctx, acct.Sqid, app, rec, etag); err != nil {
		return nil, err
	}
	log.Printf("console: relay disabled %s/%s by %s (op %d)", acct.Sqid, app, by, rec.Op)
	return rec, nil
}

// relayAdopted records a member's acknowledgement that a TCP-address route
// they restarted by hand now runs the identities the console last issued
// (spec §5, step 5).
//
// The identities are stamped from the record AT THIS MOMENT, not named by the
// caller, and they are what makes the ack meaningful: an acknowledgement
// given before a later rotation names the older suffixes and so does not
// count for the newer ones. One cutover per host — a second ack for the same
// route replaces the first.
func (s *Server) relayAdopted(ctx context.Context, acct *Account, app, host, by string) (*relay.Record, error) {
	if s.cfg.Releases == nil {
		return nil, errRelayNoBucket
	}
	mu := s.relayAppLock(acct.Sqid, app)
	mu.Lock()
	defer mu.Unlock()
	var out *relay.Record
	err := s.relayAppMutation(ctx, acct.Sqid, app, "relay-adopted", func(ctx context.Context) error {
		var err error
		out, err = s.relayAdoptedWalk(ctx, acct, app, host, by)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// relayAdoptedWalk is relayAdopted's body under the app's lock and permit.
func (s *Server) relayAdoptedWalk(ctx context.Context, acct *Account, app, host, by string) (*relay.Record, error) {
	if err := s.requireRelayLease(); err != nil {
		return nil, err
	}
	rec, etag, err := relay.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		return nil, err
	}
	if rec == nil || !rec.Enabled {
		return nil, errRelayNotEnabled
	}
	// The host must be one of the app's own routes. Cheap, and it is what
	// keeps the record bounded: without it, an ack naming anything at all
	// appends a cutover forever, and `status` would report identities against
	// routes that do not exist.
	routes, err := s.relayAppRoutes(ctx, acct.Sqid, app)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(routes, func(rt relayRoute) bool { return rt.Host == host })
	if i < 0 {
		return nil, fmt.Errorf("%s is not a route of this app: %w", host, errRelayUnknownHost)
	}
	// A route the config sync cannot reach has been sent NOTHING to adopt, so
	// an acknowledgement of it would be false — and worse than merely false:
	// a cutover is what the retirement of an old master is eventually checked
	// against, and one recorded here would say a process has a key it has
	// never seen. Such a route can only appear after an enable (enable itself
	// refuses it), which is exactly when a member might reach for this verb
	// to make the warning go away.
	if none, err := s.relayNoDelivery(ctx, acct.Sqid, app, routes[i]); err != nil {
		return nil, err
	} else if none {
		return nil, fmt.Errorf("%s has no config delivery, so no relay key has been written for it to adopt — "+
			"opt it into file delivery with `carlos env exec-delivery file` or move it to a unit: %w", host, errRelayUndelivered)
	}
	// And the route must be the ONE shape whose cutover a member establishes.
	// Spec §5, step 5: a unit or socket-exec route is restarted by the config
	// sync, so its cutover is the ack that sync writes — an observed fact,
	// with the identities the host actually rendered. Accepting a member's
	// word for such a route would stamp the identities the console ISSUED
	// over that observation, and a route whose restart silently failed would
	// read as cut over. The member verb exists only for the process this
	// platform cannot restart.
	switch shape := relayRouteShape(routes[i]); shape {
	case relayShapeFile: // the one shape a member acknowledges
	case relayShapeUnit, relayShapeSocket:
		return nil, fmt.Errorf("%s is a %s route: the platform restarts this route itself; its adoption is observed, not declared — "+
			"`carlos relay status` reports it as adopted once the config sync acknowledges the write: %w",
			host, shape, errRelayNotMemberRoute)
	default:
		return nil, fmt.Errorf("%s has no unit, no socket and no address, so this console cannot say what would run a relay key, "+
			"let alone that it has: %w", host, errRelayNotMemberRoute)
	}
	cut := relay.RouteCutover{
		Host:     host,
		Suffixes: maps.Clone(rec.IssuedSuffixes),
		At:       s.relayTime().UTC(),
		By:       by,
	}
	replaced := false
	for i := range rec.Cutovers {
		if rec.Cutovers[i].Host == host {
			rec.Cutovers[i] = cut
			replaced = true
			break
		}
	}
	if !replaced {
		rec.Cutovers = append(rec.Cutovers, cut)
	}
	if _, err := s.relayPutRecord(ctx, acct.Sqid, app, rec, etag); err != nil {
		return nil, err
	}
	return rec, nil
}

// ---- rotation ---------------------------------------------------------------

// relayRotateResult is what `carlos relay rotate` prints: which kid the
// region now issues from, how many apps were re-issued, and the earliest the
// old master may be retired.
type relayRotateResult struct {
	Region              string
	Kid                 string
	Apps                int
	RetireNoEarlierThan time.Time
}

// relayHeartbeats reads every armed relay's heartbeat.
func (s *Server) relayHeartbeats(ctx context.Context) ([]relay.Heartbeat, error) {
	keys, err := s.cfg.Releases.List(ctx, relayAckPrefix)
	if err != nil {
		return nil, err
	}
	var out []relay.Heartbeat
	for _, key := range keys {
		if !strings.HasSuffix(key, ".json") {
			continue
		}
		body, _, err := s.cfg.Releases.Get(ctx, key)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		var hb relay.Heartbeat
		if err := json.Unmarshal(body, &hb); err != nil {
			log.Printf("console: relay heartbeat %s: %v", key, err)
			continue
		}
		out = append(out, hb)
	}
	return out, nil
}

// relayConfigAcks reads every per-route config-adoption acknowledgement
// for acct/app's route hosts. hosts maps each host to the fleet its
// registry row places it on ("" for none; relayAckHosts).
//
// Two places hold acks. A box with a bucket writes the platform-root
// configAckPrefix, which no fleet credential can write, so an ack there is
// read for any of hosts. A door box (a bucketless fleet box, #966) cannot
// write the root and writes fleets/<its fleet>/ + configAckPrefix instead.
// Any box of that fleet can write any key in that corner, so it is read
// only for the fleet the app is placed on (placedFleet: refused unless it
// is acct's own, the same fleet whose key seals the app's secrets), and an
// ack there counts only for a host whose own placement is that fleet. The
// ack body's Box and Host never choose the fleet.
//
// There is no per-host box list to narrow the LISTING by, the same limit
// relayHeartbeats accepts for control/relay-ack/, so each place is listed
// whole; but hosts filters the listing down to this app's own routes
// before a single Get is issued, so a status call costs a List per place
// plus a Get per THIS APP's route, never a Get per ack in the whole fleet
// (review finding 2026-09-07). The fleet corner is fleet-writable, so its
// read is bounded besides (relayFleetAcksUnder): it is read only through a
// store that lists in truly bounded pages (fleetAckPager), lists at most
// fleetAckListMax keys, not the whole corner, and bounds objects read,
// bytes per object and the free text an ack keeps.
func (s *Server) relayConfigAcks(ctx context.Context, acct, app string, hosts map[string]string) ([]appconfig.ConfigAck, error) {
	out, err := s.relayAcksUnder(ctx, configAckPrefix, func(host string) bool {
		_, ok := hosts[host]
		return ok
	})
	if err != nil {
		return nil, err
	}
	onFleet := false
	for _, f := range hosts {
		onFleet = onFleet || f != ""
	}
	if !onFleet {
		return out, nil
	}
	pager, ok := fleetAckPager(s.cfg.Releases)
	if !ok {
		// Only a store that lists in truly bounded pages may list the
		// fleet-writable corner (Astra final re-review): its routes read
		// as awaiting delivery, as before #966.
		return out, nil
	}
	fleet, err := s.relayAckFleet(acct, app)
	if err != nil {
		// Fail closed: the fleet corner is unread, so its routes read as
		// awaiting delivery, never as adopted on an unchecked fleet.
		log.Printf("console: relay config acks %s/%s: %v", acct, app, err)
		return out, nil
	}
	if fleet == "" {
		return out, nil
	}
	eligible := 0
	for _, f := range hosts {
		if f == fleet {
			eligible++
		}
	}
	if eligible == 0 {
		return out, nil
	}
	more, err := s.relayFleetAcksUnder(ctx, pager, "fleets/"+fleet+"/"+configAckPrefix, func(host string) bool {
		return hosts[host] == fleet
	}, s.fleetAckReadCap(fleet, eligible))
	if err != nil {
		return nil, err
	}
	return append(out, more...), nil
}

// The fleet corner is written by fleet boxes, so what one holds is bounded
// here, not by the writer (Astra final review, #966): a compromised box can
// write any number of keys, each up to the door's upload limit.
const (
	// fleetAckMaxBytes bounds one fleet-corner ack. A real ack is a few
	// hundred bytes; a bigger object is skipped unread past this limit.
	fleetAckMaxBytes = 16 << 10
	// fleetAckListMax bounds the keys one status call lists in the corner.
	fleetAckListMax = 10000
	// fleetAckListPage is the page size for a store that lists by page.
	fleetAckListPage = 1000
	// fleetAckReadsPerBox scales the per-request read cap: a host has one
	// ack per fleet box that ever served it, so eligible hosts times fleet
	// boxes is the most a real fleet holds, and this leaves room for
	// stale acks of boxes since removed.
	fleetAckReadsPerBox = 2
	// fleetAckTextMax bounds the free-text field (RestartError) a
	// fleet-corner ack keeps once decoded.
	fleetAckTextMax = 512
)

// fleetAckReadCap is the most fleet-corner acks one status call reads for
// eligible hosts on fleet: fleetAckReadsPerBox x eligible x the fleet's
// registered boxes (one when the registry cannot say).
func (s *Server) fleetAckReadCap(fleet string, eligible int) int {
	boxes := 1
	if s.cfg.Registry != "" {
		if reg, err := openRegistry(s.cfg.Registry); err == nil {
			if listed, err := reg.ListFleetBoxes(fleet); err == nil && len(listed) > boxes {
				boxes = len(listed)
			}
		}
	}
	return fleetAckReadsPerBox * eligible * boxes
}

// relayFleetAcksUnder is relayAcksUnder for the fleet-writable corner, with
// every cost bounded: at most fleetAckListMax keys are listed, at most
// maxReads matching objects are read (the rest are left unread), each
// through a fleetAckMaxBytes limit (a bigger one is skipped, not an error),
// and the free text an ack keeps is cut to fleetAckTextMax bytes.
func (s *Server) relayFleetAcksUnder(ctx context.Context, pager release.PageLister, prefix string, want func(host string) bool, maxReads int) ([]appconfig.ConfigAck, error) {
	keys, err := listBounded(ctx, pager, prefix, fleetAckListMax)
	if err != nil {
		return nil, err
	}
	var out []appconfig.ConfigAck
	reads := 0
	for _, key := range keys {
		host, ok := configAckKeyHost(key)
		if !ok || !want(host) {
			continue
		}
		if reads >= maxReads {
			log.Printf("console: relay config acks under %s: read cap %d reached, the rest unread", prefix, maxReads)
			break
		}
		reads++
		body, err := readAckLimited(ctx, s.cfg.Releases, key)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if errors.Is(err, release.ErrTooLarge) {
				log.Printf("console: relay config ack %s: over %d bytes, ignored", key, fleetAckMaxBytes)
				continue
			}
			return nil, err
		}
		var a appconfig.ConfigAck
		if err := json.Unmarshal(body, &a); err != nil {
			log.Printf("console: relay config ack %s: %v", key, err)
			continue
		}
		if a.Host != host {
			continue
		}
		a.RestartError = cutText(a.RestartError, fleetAckTextMax)
		out = append(out, a)
	}
	return out, nil
}

// boundedPager marks a store whose ListPage with a limit costs one bounded
// request, whatever the prefix holds. *release.S3Store is the production
// one (ListObjectsV2 with MaxKeys); a test fake opts in by implementing it.
// DirStore does not: its ListPage reads and sorts every key under the
// prefix before it slices a page, and a store with no ListPage at all
// lists whole.
type boundedPager interface {
	release.PageLister
	boundedPages()
}

// fleetAckPager is st's truly bounded page lister, and false for any store
// that cannot list one page without enumerating the prefix. The fleet
// corner is read only through one (relayConfigAcks): any fleet box can
// fill that prefix with keys.
func fleetAckPager(st release.Store) (release.PageLister, bool) {
	switch p := st.(type) {
	case *release.S3Store:
		return p, true
	case boundedPager:
		return p, true
	}
	return nil, false
}

// listBounded lists at most limit keys under prefix through pl, a truly
// bounded page lister (fleetAckPager), one page at a time.
func listBounded(ctx context.Context, pl release.PageLister, prefix string, limit int) ([]string, error) {
	var keys []string
	after := ""
	for len(keys) < limit {
		want := min(fleetAckListPage, limit-len(keys))
		page, err := pl.ListPage(ctx, prefix, after, want)
		if err != nil {
			return nil, err
		}
		keys = append(keys, page...)
		if len(page) < want {
			break
		}
		after = page[len(page)-1]
	}
	return keys, nil
}

// readAckLimited reads key through a fleetAckMaxBytes limit, streaming where
// the store can, so an oversized object costs at most the limit plus one
// byte. release.ErrTooLarge marks one over the limit.
func readAckLimited(ctx context.Context, st release.Store, key string) ([]byte, error) {
	rc, _, err := release.OpenObject(ctx, st, key)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	body, err := io.ReadAll(io.LimitReader(rc, fleetAckMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > fleetAckMaxBytes {
		return nil, release.ErrTooLarge
	}
	return body, nil
}

// cutText cuts s to at most n bytes on a rune boundary.
func cutText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// configAckKeyHost is the host a config-ack key names (its basename,
// ConfigAckKey's "<box>/<host>.json"), and false for a key of another shape.
func configAckKeyHost(key string) (string, bool) {
	if !strings.HasSuffix(key, ".json") {
		return "", false
	}
	host := strings.TrimSuffix(key, ".json")
	if idx := strings.LastIndexByte(host, '/'); idx >= 0 {
		host = host[idx+1:]
	}
	return host, true
}

// relayAckHosts maps each of acct/app's route hosts to the fleet a
// fleet-corner ack may be read from for it ("" for none: such a host takes
// root acks only). The fleet comes from the console's own registry row for
// the host, never from an instance record: records are bucket objects, not a
// tenancy boundary (AGENTS.md). A host gets a fleet only when its registry
// row is this account's and this app's, names a fleet, and agrees with the
// region the route listing carried (a record's, when one exists); any
// disagreement, a missing row, or a registry this console cannot read fails
// closed to "".
func (s *Server) relayAckHosts(acct, app string, routes []relayRoute) map[string]string {
	hosts := make(map[string]string, len(routes))
	for _, rt := range routes {
		hosts[rt.Host] = ""
	}
	if s.cfg.Registry == "" {
		return hosts
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: relay config acks %s/%s: registry: %v", acct, app, err)
		return hosts
	}
	for _, rt := range routes {
		row, err := reg.Get(rt.Host)
		if err != nil {
			log.Printf("console: relay config acks %s/%s: registry %s: %v", acct, app, rt.Host, err)
			continue
		}
		if row == nil || row.App != app || release.RouteAccount(*row) != acct || row.Region != rt.Region {
			continue
		}
		if fleet, ok := registry.FleetPlacement(row.Region); ok {
			hosts[rt.Host] = fleet
		}
	}
	return hosts
}

// relayAckFleet is the fleet acct/app is placed on, checked to be acct's own
// (placedFleet), or "" for an app placed nowhere.
func (s *Server) relayAckFleet(acctSqid, app string) (string, error) {
	acct, err := s.store.AccountBySqid(acctSqid)
	if err != nil {
		return "", err
	}
	if acct == nil {
		return "", errUnknownAccount
	}
	fleet, _, err := s.placedFleet(acct, app)
	return fleet, err
}

// relayAcksUnder reads every ack under prefix whose HOST (a key's basename,
// ConfigAckKey's own "<box>/<host>.json" shape) want admits.
func (s *Server) relayAcksUnder(ctx context.Context, prefix string, want func(host string) bool) ([]appconfig.ConfigAck, error) {
	keys, err := s.cfg.Releases.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	var out []appconfig.ConfigAck
	for _, key := range keys {
		if !strings.HasSuffix(key, ".json") {
			continue
		}
		host := strings.TrimSuffix(key, ".json")
		if idx := strings.LastIndexByte(host, '/'); idx >= 0 {
			host = host[idx+1:]
		}
		if !want(host) {
			continue
		}
		body, _, err := s.cfg.Releases.Get(ctx, key)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		var a appconfig.ConfigAck
		if err := json.Unmarshal(body, &a); err != nil {
			log.Printf("console: relay config ack %s: %v", key, err)
			continue
		}
		if a.Host != host {
			// The key names the host the box wrote it for; a body naming
			// another is not this host's ack.
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

// relayRotate moves a region's issuer pointer to the master the operator
// staged, then re-issues every app enabled in that region (spec §5, step 4).
//
// IT REFUSES UNTIL EVERY LIVE RELAY IN THE REGION HAS THE NEW KID. That gate
// is the whole safety of a rotation: issuing from a master a box has not
// loaded mints credentials that box refuses, and every call in the region
// fails until it catches up. A heartbeat older than five minutes is not an
// answer — a dead relay must not be able to consent by silence — so a region
// with no fresh heartbeat at all refuses too.
//
// The new kid is the LAST staged entry that is not the current issuer, which
// is where an operator following the runbook appends it.
func (s *Server) relayRotate(ctx context.Context, region string) (relayRotateResult, error) {
	var res relayRotateResult
	if err := s.relayReady(); err != nil {
		return res, err
	}
	region = strings.ToLower(strings.TrimSpace(region))
	if !slices.Contains(s.relayRegions(), region) {
		return res, fmt.Errorf("this deployment runs no relay in %s — armed regions are %s",
			region, strings.Join(s.relayRegions(), ", "))
	}
	if err := s.requireRelayLease(); err != nil {
		return res, err
	}
	staged, err := relayStagedMasters(region)
	if err != nil {
		return res, err
	}
	current, issuerEtag, err := s.relayIssuers(ctx)
	if err != nil {
		return res, err
	}
	curKid := current[region]
	if curKid == "" {
		curKid = staged[0].Kid
	}
	// The new kid is the LAST staged entry, full stop — never "the last one
	// that is not the issuer". After a rotation the variable holds
	// "<old>,<new>" with the pointer on <new> for the 28 hours before the old
	// one may be retired, and a second rotate in that window must refuse, not
	// walk the pointer BACK onto the master about to be retired and re-issue
	// every app under it.
	next := staged[len(staged)-1].Kid
	if next == curKid {
		return res, fmt.Errorf("no new master is staged for %s: the last entry in %s is already the issuer",
			region, relayMastersEnv(region))
	}
	hbs, err := s.relayHeartbeats(ctx)
	if err != nil {
		return res, err
	}
	now := s.relayTime()
	live := 0
	for _, hb := range hbs {
		if hb.Region != region || now.Sub(hb.ReadAt) > relayHeartbeatFresh {
			continue
		}
		live++
		if !slices.Contains(hb.Kids, next) {
			return res, fmt.Errorf("relay %s in %s has not loaded kid %s yet (it has %s) — add the line to /etc/carlos/relay-masters there and try again",
				hb.Box, region, next, strings.Join(hb.Kids, ","))
		}
	}
	if live == 0 {
		return res, fmt.Errorf("no relay in %s has heartbeated in the last %s — rotating now would issue keys nothing can verify",
			region, relayHeartbeatFresh)
	}
	// The pointer moves FIRST, under CAS, and every key derived after this
	// line uses the new master. An interrupted rotation therefore leaves a
	// moved pointer and some apps still on the old kid, which is exactly what
	// the reconcile converges — and why the old kid stays accepted for 28
	// hours.
	current[region] = next
	body, err := json.MarshalIndent(current, "", "  ")
	if err != nil {
		return res, err
	}
	if err := s.requireRelayLease(); err != nil {
		return res, err
	}
	_, err = s.cfg.Releases.Put(ctx, relayIssuerKey, append(body, '\n'), issuerEtag)
	// The pointer has no change scope: an app whose re-issue below fails is
	// the next tick's to converge, not the backstop's. The signal follows
	// the pointer's write whatever it answered (a PUT can land and still
	// fail to answer); the re-issues after it write under apps/ and move
	// their own scopes.
	s.relayInputsMoved(ctx)
	if err != nil {
		return res, err
	}
	recs, err := s.relayListRecords(ctx)
	if err != nil {
		return res, err
	}
	reissued := 0
	for _, r := range recs {
		if !r.Record.Enabled || !slices.Contains(r.Record.Regions, region) {
			continue
		}
		if err := s.relayReissue(ctx, r); err != nil {
			// One app that cannot be re-issued must not stop the rest: the
			// pointer has already moved, so every remaining app is one the
			// reconcile would otherwise have to catch five minutes later.
			log.Printf("console: relay rotate %s: %s/%s: %v", region, r.Account, r.App, err)
			continue
		}
		reissued++
	}
	log.Printf("console: relay rotated %s to kid %s, re-issued %d app(s)", region, next, reissued)
	return relayRotateResult{Region: region, Kid: next, Apps: reissued,
		RetireNoEarlierThan: now.Add(relayRetireAfter).UTC()}, nil
}

// relayReissue is a rotation's per-app operation: op bumped, config
// re-applied from the master in force now, aggregate published, done. The
// aggregate does not CHANGE on a rotation (the incarnation is untouched), but
// it is published anyway because the phase walk is what makes the operation
// resumable, and a publish is cheap next to a half-recorded rotation.
//
// Each app's own key (relaySealKey), chosen under the account lock, which is
// held through the app's last write (fleet secrets key spec §5.2.1). The
// rotation holds no lock between apps.
func (s *Server) relayReissue(ctx context.Context, r relayAppRecord) error {
	defer s.lockAccount(r.Account)()
	sealer, err := s.relaySealKey(ctx, r.Account, r.App)
	if err != nil {
		return err
	}
	mu := s.relayAppLock(r.Account, r.App)
	mu.Lock()
	defer mu.Unlock()
	return s.relayAppMutation(ctx, r.Account, r.App, "relay-reissue", func(ctx context.Context) error {
		return s.relayReissueWalk(ctx, sealer, r)
	})
}

// relayReissueWalk is relayReissue's body under the app's lock and permit.
func (s *Server) relayReissueWalk(ctx context.Context, sealer appconfig.Sealer, r relayAppRecord) error {
	if err := s.requireRelayLease(); err != nil {
		return err
	}
	rec, etag, err := relay.GetRecord(ctx, s.cfg.Releases, r.Account, r.App)
	if err != nil {
		return err
	}
	if rec == nil || !rec.Enabled {
		return nil // disabled under us: the reconcile owns it now
	}
	rec.Op++
	rec.Phase = relayPhaseConfig
	if etag, err = s.relayPutRecord(ctx, r.Account, r.App, rec, etag); err != nil {
		return err
	}
	if err := s.relayApplyConfig(ctx, sealer, r.Account, r.App, rec); err != nil {
		return err
	}
	// The environments' identities re-issue from the master in force now
	// as the app's does.
	if _, err := s.relayConvergeEnvironments(ctx, sealer, r.Account, r.App, rec); err != nil {
		return err
	}
	rec.Phase = relayPhaseAggregate
	if etag, err = s.relayPutRecord(ctx, r.Account, r.App, rec, etag); err != nil {
		return err
	}
	if err := s.relayPublishAggregate(ctx); err != nil {
		return err
	}
	rec.Phase = relayPhaseDone
	_, err = s.relayPutRecord(ctx, r.Account, r.App, rec, etag)
	return err
}

// ---- the reconcile ----------------------------------------------------------

// relayRetryKey is the background reconcile's one key in its RetryBackoff:
// the pass is all-app, so one failing app retries the whole pass.
const relayRetryKey = "relay"

// relayReconcileGate is the background reconcile's memory of its last full
// pass (S3 polling part 2 §3.2, #336): when it started, the epoch it ran
// under (relayEpoch: a lease regain or relayInputsMoved in this process),
// the generations of the apps/* scopes and relayInputsScope observed before
// it began, and whether it settled. The zero value is "no full pass since this
// console started", so the first tick is always a full one.
type relayReconcileGate struct {
	mu    sync.Mutex
	at    time.Time
	epoch uint64
	// gens is nil when the pass had no usable observation of the index (the
	// watch disarmed, unpolled or failing): nothing then vouches for
	// "nothing moved since", so the next tick runs in full.
	gens map[string]uint64
	// unsettled is true when that pass left an app for a retry: a failure,
	// a completion another walk superseded, or an app skipped for want of a
	// key. It is not acknowledged: the next tick runs in full when retry
	// says it is due (§3.8), as well as on a scope move or at the backstop.
	unsettled bool
	// failure is that pass's first failure, nil when it had none (an app
	// skipped for want of a key is not one). A tick that waits out the
	// retry records it on its job run again, so the operator pages do not
	// read a skipped retry as a recovery.
	failure error
	// retry paces an unsettled pass's retries, first at the reconcile's own
	// cadence. Created on first use, so the zero gate works.
	retry *release.RetryBackoff
}

// backoff returns g.retry, creating it. g.mu must be held.
func (g *relayReconcileGate) backoff() *release.RetryBackoff {
	if g.retry == nil {
		g.retry = release.NewRetryBackoff(relayReconcileInterval)
	}
	return g.retry
}

// relayReconcileTick is one turn of StartRelay's timer. With the change watch
// armed, it reconciles in full only when the console just started, regained
// the writer lease or moved an input outside apps/ itself (a new
// relayEpoch), when an apps/* scope's generation or relayInputsScope's (an
// input moved by any console: relayInputsMoved) differs from the ones
// observed before the last full pass, when the index cannot be read, or
// when that pass started
// release.ChangeIndexBackstop ago or more. After a pass that did not settle
// it also runs when the retry backoff is due: the next tick, then at
// doubling waits up to the backstop (§3.8), so a failure that persists does
// not cost a full reconcile every five minutes. Otherwise the tick costs one
// conditional read of the index and nothing else. Disarmed, every tick is a
// full reconcile, as before the index.
//
// A write the index never saw (a failed bump) waits for the backstop: the
// change index's accepted exposure (R3). Inline operations write their app's
// relay.json, which moves its scope, so the tick after one runs in full.
func (s *Server) relayReconcileTick(ctx context.Context) error {
	epoch := s.relayEpoch.Load()
	pre := s.relayObserveApps(ctx)
	due, failure := s.relayReconcileDue(pre, epoch)
	if !due {
		if failure != nil {
			jobFailed(ctx, fmt.Errorf("the last relay reconcile, retried under backoff: %w", failure))
		}
		return nil
	}
	return s.relayReconcileFrom(ctx, pre, epoch)
}

// relayObserveApps polls the change watch (one conditional GET) and returns
// the generations of every apps/* scope it lists and of relayInputsScope
// (relayInputsMoved), or nil when the console is disarmed or the watch
// cannot vouch: never "empty and unchanged". An
// unreadable index is a condition the tick works around by reconciling in
// full, so it is a note on the job's run, not a failure of it.
func (s *Server) relayObserveApps(ctx context.Context) map[string]uint64 {
	w := s.changeWatch
	if w == nil {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, release.ChangeIndexPollTimeout)
	_, err := w.Poll(pctx)
	cancel()
	if err != nil {
		log.Printf("console: relay reconcile: change index unreadable, reconciling in full: %v", err)
		jobNoteOn(ctx, "change index unreadable, reconciled in full")
		return nil
	}
	obs, ok := w.Observed()
	if !ok {
		return nil
	}
	apps := map[string]uint64{}
	for scope, gen := range obs {
		if strings.HasPrefix(scope, "apps/") || scope == relayInputsScope {
			apps[scope] = gen
		}
	}
	return apps
}

// relayReconcileDue decides a tick from its observation pre, taken under
// input epoch epoch (see relayReconcileTick). When the tick is not due, failure is
// the last pass's failure still waiting for its retry, else nil.
func (s *Server) relayReconcileDue(pre map[string]uint64, epoch uint64) (due bool, failure error) {
	if s.changeWatch == nil || pre == nil {
		return true, nil
	}
	g := &s.relayGate
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.at.IsZero() || g.gens == nil {
		return true, nil
	}
	if g.epoch != epoch || !maps.Equal(g.gens, pre) {
		// The lease came back, an input outside apps/ moved, or a scope
		// moved: run at once, and a failure
		// of this pass starts the backoff again at the cadence.
		g.backoff().Reset(relayRetryKey)
		return true, nil
	}
	// Half a tick's slack: a tick that lands a hair before the backstop or
	// the backoff's time (ticker jitter, a quicker index poll than last
	// time) is still the tick it meant, so the backstop is never overrun
	// by a whole tick.
	now := s.relayTime().Add(relayReconcileInterval / 2)
	if now.Sub(g.at) >= release.ChangeIndexBackstop {
		return true, nil
	}
	if g.unsettled && g.backoff().Due(relayRetryKey, now) {
		return true, nil
	}
	return false, g.failure
}

// relayReconcile converges BOTH derived artefacts from every record (spec
// §5): a full pass, whatever the change index says. StartRelay's ticks call
// it through relayReconcileTick, which skips the ones with nothing moved.
//
// It deliberately does not look for unfinished records. For each enabled
// record it derives what the config should hold from the record and the
// masters in force, and re-applies when the config holds anything else; for
// each disabled record it removes the variable if present; and it ALWAYS
// rebuilds the aggregate from every record read live, which is what repairs
// a deletion that removed a record but died before publishing.
//
// It writes that aggregate (and bumps the serial) only when it differs from
// the published one or when this pass completes an authority mutation (a
// record it advanced to `aggregate` and marks done below). In the second
// case the write is owed even with unchanged apps: it moves the etag before
// the operation reads as done, so a stalled publisher holding the older etag
// fails (codex R3-1). A pass that writes nothing marks nothing done (#336).
//
// One app's failure is logged and skipped, never fatal. The aggregate publish
// is the last step and the only one whose failure is returned, because it is
// the one that speaks for every app at once.
func (s *Server) relayReconcile(ctx context.Context) error {
	epoch := s.relayEpoch.Load()
	return s.relayReconcileFrom(ctx, s.relayObserveApps(ctx), epoch)
}

// relayReconcileFrom is relayReconcile from the observation pre and input
// epoch, both taken before anything was listed. Every pass is recorded for
// relayReconcileDue (its start, epoch and pre, so a scope move, a lease
// regain, an input moved outside apps/ and the backstop are measured from it, and the backoff below paces
// an unsettled one), but only a pass that settled acknowledges pre: a tick
// after it stays quiet while nothing has moved.
//
// Either way the record is pre, never generations read after the pass: a
// write that lands while the pass runs (an operation on an app the pass
// already finished included) must make the next tick run in full, so the
// gate acknowledges only what was observed before the pass began. The cost
// is one extra full reconcile after any pass that wrote, since its own
// record writes move their scopes; that extra pass writes nothing and is
// acknowledged (plan R1-1).
//
// A pass that failed, or that left any app unread, unconverged or not
// marked done, is not acknowledged: it is recorded as unsettled and counted
// as a failure in the gate's retry backoff. The next tick retries it at the
// reconcile's own cadence rather than at the backstop; each further
// unsettled pass doubles the wait, up to the backstop (§3.8). A settled
// pass, or a scope move, lease regain or input move seen by
// relayReconcileDue, resets the backoff. Inline operations never pass through here, so they are never
// held back.
func (s *Server) relayReconcileFrom(ctx context.Context, pre map[string]uint64, epoch uint64) error {
	start := s.relayTime()
	unsettled, failure, err := s.relayReconcilePass(ctx)
	if err != nil {
		unsettled, failure = true, err
	}
	g := &s.relayGate
	g.mu.Lock()
	defer g.mu.Unlock()
	g.at, g.epoch, g.gens = start, epoch, pre
	g.unsettled, g.failure = unsettled, failure
	if unsettled {
		g.backoff().Failed(relayRetryKey, start)
	} else {
		g.backoff().Reset(relayRetryKey)
	}
	return err
}

// relayReconcilePass is one full reconcile (relayReconcile). One app's
// failure is logged, recorded on the job run and stepped over, and the pass
// carries on with the rest; unsettled then reports that an app is left for a
// retry, and failure the first such failure. A record it could not read, a
// convergence or completion that failed, a completion another walk
// superseded (relayMarkDone's done false) and an app skipped for want of a
// key all leave the pass unsettled; only the failures are failures.
func (s *Server) relayReconcilePass(ctx context.Context) (unsettled bool, failure, err error) {
	if s.cfg.Releases == nil {
		return true, nil, errRelayNoBucket
	}
	if err := s.requireRelayLease(); err != nil {
		return true, nil, err
	}
	recs, unreadable, err := s.relayListRecordsChecked(ctx)
	if err != nil {
		return true, nil, err
	}
	failed := func(e error) {
		unsettled = true
		if failure == nil {
			failure = e
		}
	}
	for _, e := range unreadable {
		failed(e)
	}
	// Records whose walk reached `aggregate` in this pass, with the etag to
	// mark them done once the publish below has landed.
	type pending struct {
		rec  relayAppRecord
		etag string
	}
	var advanced []pending
	for _, r := range recs {
		etag, changed, err := s.relayConverge(ctx, r)
		var noKey errRelaySealKey
		if errors.As(err, &noKey) {
			// The app's key is absent by design (a keyless fleet, say):
			// nothing was written for it, and the next due retry tries
			// again. The app's state, not a failure of the pass. Any other
			// failure to choose the key falls through to the failure path.
			log.Printf("console: relay reconcile %s/%s: skipped, no key to seal to: %v", r.Account, r.App, noKey.err)
			unsettled = true
			continue
		}
		if err != nil {
			log.Printf("console: relay reconcile %s/%s: %v", r.Account, r.App, err)
			e := fmt.Errorf("relay reconcile %s/%s: %w", r.Account, r.App, err)
			jobFailed(ctx, e)
			failed(e)
			continue
		}
		if changed {
			advanced = append(advanced, pending{rec: r, etag: etag})
		}
	}
	_, missed, err := s.relayPublishAggregateChecked(ctx, len(advanced) > 0)
	if err != nil {
		return true, failure, err
	}
	// An app the publication could not read is missing from what it wrote
	// (or from what it compared): a failure of this pass, already logged
	// and recorded on the job run by the listing.
	for _, e := range missed {
		failed(e)
	}
	for _, p := range advanced {
		done, err := s.relayMarkDone(ctx, p.rec, p.etag)
		if err != nil {
			log.Printf("console: relay reconcile %s/%s: marking done: %v", p.rec.Account, p.rec.App, err)
			e := fmt.Errorf("relay reconcile %s/%s: marking done: %w", p.rec.Account, p.rec.App, err)
			jobFailed(ctx, e)
			failed(e)
			continue
		}
		if !done {
			unsettled = true
		}
	}
	return unsettled, failure, nil
}

// relayConverge brings ONE record's config into agreement with it, returning
// the etag it left the record at and whether the record still needs marking
// done after the publish.
//
// Under the account lock (fleet secrets key spec §5.2.1), taken here per
// app before the relay's app lock: the reconcile holds no lock between
// apps, and the walk chooses the app's key under it.
func (s *Server) relayConverge(ctx context.Context, r relayAppRecord) (string, bool, error) {
	defer s.lockAccount(r.Account)()
	mu := s.relayAppLock(r.Account, r.App)
	mu.Lock()
	defer mu.Unlock()
	var (
		etag    string
		changed bool
	)
	err := s.relayAppMutation(ctx, r.Account, r.App, "relay-converge", func(ctx context.Context) error {
		var err error
		etag, changed, err = s.relayConvergeWalk(ctx, r)
		return err
	})
	if err != nil {
		return "", false, err
	}
	return etag, changed, nil
}

// relayConvergeWalk is relayConverge's body under the app's lock and permit.
func (s *Server) relayConvergeWalk(ctx context.Context, r relayAppRecord) (string, bool, error) {
	if err := s.requireRelayLease(); err != nil {
		return "", false, err
	}
	// Re-read under the lock: the listing is a snapshot, and an operation may
	// have moved this record between it and here.
	rec, etag, err := relay.GetRecord(ctx, s.cfg.Releases, r.Account, r.App)
	if err != nil || rec == nil {
		return "", false, err
	}
	if rec.Enabled {
		// The app's own key, chosen before anything is written for it. An
		// app whose key is absent by design (errRelaySealKey) is skipped by
		// the reconcile and tried again on the next pass; any other failure
		// fails the pass.
		sealer, err := s.relaySealKey(ctx, r.Account, r.App)
		if err != nil {
			return "", false, err
		}
		want, err := s.relayExpectedSuffixes(ctx, r.Account, r.App, rec)
		if err != nil {
			return "", false, err
		}
		v, present, err := s.relayConfigVar(ctx, r.Account, r.App)
		if err != nil {
			return "", false, err
		}
		// Current means BOTH halves agree: the identities the record says it
		// issued are the ones the masters in force imply (a rotation,
		// re-enable or region change moves those), AND the bundle still holds
		// the exact envelope this console last wrote (a straggler write from
		// a superseded console, or a member setting CARLOS_RELAY themselves,
		// moves that). A record from before IssuedDigest existed has none, so
		// it re-applies once and then carries one. And the envelope is sealed
		// to the key the app's boxes hold now (relaySealedToCurrent): one
		// sealed before the app's fleet had a key is re-sealed, same value,
		// once the key is registered.
		current := present && v.Kind == "secret" && v.Envelope != "" &&
			maps.Equal(rec.IssuedSuffixes, want) &&
			rec.IssuedDigest != "" && relayEnvelopeDigest(v.Envelope) == rec.IssuedDigest &&
			s.relaySealedToCurrent(v, sealer)
		// The environment set converges with the app's own config
		// (relayenv.go): an owned environment with no current identity
		// gets one, a released one loses its own.
		envChanged, err := s.relayConvergeEnvironments(ctx, sealer, r.Account, r.App, rec)
		if err != nil {
			return "", false, err
		}
		if current && !envChanged && rec.Phase == relayPhaseDone {
			return etag, false, nil
		}
		if !current {
			if err := s.relayApplyConfig(ctx, sealer, r.Account, r.App, rec); err != nil {
				return "", false, err
			}
		}
	} else {
		// A removal is a completed repair (a straggler restored the
		// variable after the disable): like a re-apply above, it walks the
		// record through aggregate and done, so the pass publishes by force
		// and the serial moves even with an unchanged aggregate. The config
		// write's own generation touch is best effort, so the serial may be
		// the only notice the app's boxes get.
		removed, err := s.relayUnsetConfig(ctx, r.Account, r.App)
		if err != nil {
			return "", false, err
		}
		if !removed && rec.Phase == relayPhaseDone {
			return etag, false, nil
		}
	}
	rec.Phase = relayPhaseAggregate
	etag, err = s.relayPutRecord(ctx, r.Account, r.App, rec, etag)
	if err != nil {
		return "", false, err
	}
	return etag, true, nil
}

// relayMarkDone is the last step of a reconciled record's walk, after the
// aggregate that carries it has been published.
//
// done is true only when this call wrote phase done. A record that moved on
// under it (another operation's walk owns the phase now) or vanished is not
// an error, but it is not a completion either.
func (s *Server) relayMarkDone(ctx context.Context, r relayAppRecord, etag string) (done bool, err error) {
	mu := s.relayAppLock(r.Account, r.App)
	mu.Lock()
	defer mu.Unlock()
	err = s.relayAppMutation(ctx, r.Account, r.App, "relay-mark-done", func(ctx context.Context) error {
		var err error
		done, err = s.relayMarkDoneWalk(ctx, r, etag)
		return err
	})
	return done && err == nil, err
}

// relayMarkDoneWalk is relayMarkDone's body under the app's lock and permit.
func (s *Server) relayMarkDoneWalk(ctx context.Context, r relayAppRecord, etag string) (bool, error) {
	if err := s.requireRelayLease(); err != nil {
		return false, err
	}
	rec, cur, err := relay.GetRecord(ctx, s.cfg.Releases, r.Account, r.App)
	if err != nil || rec == nil {
		return false, err
	}
	if cur != etag {
		return false, nil // moved on under us; its own walk owns the phase now
	}
	rec.Phase = relayPhaseDone
	if _, err = s.relayPutRecord(ctx, r.Account, r.App, rec, etag); err != nil {
		return false, err
	}
	return true, nil
}
