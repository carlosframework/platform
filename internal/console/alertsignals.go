package console

// The alert engine's reads and signals (fleet alerts spec §7, §9). Alert
// source reads go through engineReads, its own ETag cache:
// after an object's first read, each read is a conditional GET, so an
// unchanged object costs a 304. LIST calls are alerts/boxes/ every pass and
// status/boxes/ every 5th pass, plus, on that 5th pass and only while some
// fresh box is unarmed, each mail-switched app's instances/ (mailer_unarmed),
// nothing else (spec §9). The heartbeat pass
// also checks retained group rows against identity and edges records through
// the bounded HA reader before deriving signals.
//
// A pass turns what it read into alertSignals: one signal per (scope, rule,
// subject) a source reported this pass, and, for each source it read, which
// subjects it could not read. A member of an open incident whose source was
// read but no longer reports it (a box's alert object gone, a rule dropped
// from it, a service gone from fleet.json, a host no longer served, a
// heartbeat object gone) gets a Gone signal, so no incident stays open
// forever on a subject nothing reports. A subject whose read failed keeps
// its state.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

const (
	alertStatusBoxesPrefix = "status/boxes/"
	alertFleetKey          = "status/fleet.json"
	// The engine's bounds on status/boxes/, the same as status.LoadBoxes':
	// those objects are written by boxes, so neither their number nor
	// their size is trusted.
	engineBoxKeys      = 200
	engineBoxBodyBytes = 1 << 20
	// engineListingHorizon drops heartbeat objects not written for a day
	// before any read, as status.LoadBoxes does (ruling R-25): those objects
	// are never deleted, one piles up per replaced box, and kept they would
	// be box_silent members for ever and crowd real boxes out of the key
	// cap. A box that drops out is gone: its heartbeat incidents close as
	// "no further reports", after a day of silence and its reminders.
	engineListingHorizon = 24 * time.Hour
)

// engineRead is one cached object: the ETag it was read under and its body.
type engineRead struct {
	etag string
	body []byte
}

// engineReads is the engine's ETag cache, kept across passes.
type engineReads struct {
	cache map[string]engineRead
	// listedBoxes is every box with a status/boxes/ object at the last
	// boxes call, by label; unreadBoxes the ones among them whose object
	// could not be read or decoded.
	listedBoxes, unreadBoxes map[string]bool
	// fleetSeen is the last fleet.json decoded, reused while it is
	// unchanged.
	fleetSeen *status.Fleet
	// senderAbsent is each app sender found missing, and when: a missing
	// object has no ETag to read it conditionally under, so it is not read
	// again until engineAbsentRecheck has passed (mailer_unarmed).
	senderAbsent map[string]time.Time
	// passReports is each box report read this heartbeat pass, by key,
	// failure included, so that the mailer pass and demo_sandbox, which can
	// both need a demo box's report, read it once a pass. nil between
	// passes.
	passReports map[string]boxRead
}

// boxRead is one box report's read: the report, or why it could not be
// read.
type boxRead struct {
	box status.Box
	err error
}

// get reads key, conditionally once it has been read before: an unchanged
// object answers from the cache with changed false. A store without the
// conditional read is read plainly, as is one that answers
// errors.ErrUnsupported (a wrapper over a store without it): that is a
// capability, not a failure. A conditional read that fails returns
// its error, which the caller treats as the source unread, and is not
// tried again plainly (ruling R-41): a failure must not cost a second
// request every pass. A gone object leaves the cache and returns an
// os.ErrNotExist error.
func (r *engineReads) get(ctx context.Context, store release.Store, key string) (body []byte, changed bool, err error) {
	prev, cached := r.cache[key]
	if g, ok := store.(release.ConditionalGetter); ok {
		b, etag, ch, err := g.GetIfChanged(ctx, key, prev.etag)
		switch {
		case err == nil && !ch && cached && prev.etag != "":
			return prev.body, false, nil
		case err == nil && ch:
			r.keep(key, etag, b)
			return b, true, nil
		case errors.Is(err, os.ErrNotExist):
			delete(r.cache, key)
			return nil, false, err
		case err != nil && !errors.Is(err, errors.ErrUnsupported):
			return nil, false, err
		}
		// Unsupported, or unchanged with nothing cached to answer from:
		// read it plainly.
	}
	b, etag, err := store.Get(ctx, key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			delete(r.cache, key)
		}
		return nil, false, err
	}
	changed = !cached || etag == "" || etag != prev.etag
	r.keep(key, etag, b)
	return b, changed, nil
}

func (r *engineReads) keep(key, etag string, body []byte) {
	if r.cache == nil {
		r.cache = map[string]engineRead{}
	}
	r.cache[key] = engineRead{etag: etag, body: body}
}

// forget drops the cached objects under prefix that keys no longer lists.
func (r *engineReads) forget(prefix string, keys []string) {
	for key := range r.cache {
		if strings.HasPrefix(key, prefix) && !slices.Contains(keys, key) {
			delete(r.cache, key)
		}
	}
}

// boxReport reads one box report at key conditionally and decodes it, as
// boxesUnder does each it lists: an object over the size cap or that does
// not parse is an error. A missing object is an os.ErrNotExist error. In a
// heartbeat pass a report is read once: a second call answers the first
// call's outcome, error and all.
func (r *engineReads) boxReport(ctx context.Context, store release.Store, key string) (status.Box, error) {
	if got, ok := r.passReports[key]; ok {
		return got.box, got.err
	}
	b, err := r.readBoxReport(ctx, store, key)
	if r.passReports != nil {
		r.passReports[key] = boxRead{box: b, err: err}
	}
	return b, err
}

func (r *engineReads) readBoxReport(ctx context.Context, store release.Store, key string) (status.Box, error) {
	var b status.Box
	body, _, err := r.get(ctx, store, key)
	if err != nil {
		return b, fmt.Errorf("read %s: %w", key, err)
	}
	if len(body) > engineBoxBodyBytes {
		return b, fmt.Errorf("%s: body %d bytes exceeds %d", key, len(body), engineBoxBodyBytes)
	}
	if err := json.Unmarshal(body, &b); err != nil {
		return b, fmt.Errorf("corrupt %s: %w", key, err)
	}
	return b, nil
}

// boxes lists status/boxes/ and reads each object conditionally, decoding
// as status.LoadBoxes does: objects past the horizon are not listed, an
// object that cannot be read, is over the size cap or does not parse is
// logged, fails the run and is skipped, and keys past the cap are not read.
// Each box's Label is its key's, the name the engine keys its heartbeat
// signals on. listedBoxes and unreadBoxes record what the listing held and
// what of it could not be read.
func (r *engineReads) boxes(ctx context.Context, store release.Store, now time.Time) ([]status.Box, error) {
	boxes, _, listed, unread, err := r.boxesUnder(ctx, store, alertStatusBoxesPrefix, now)
	if err != nil {
		return nil, err
	}
	r.listedBoxes, r.unreadBoxes = listed, unread
	return boxes, nil
}

// boxesUnder is boxes for the box reports under prefix (status/boxes/, or
// a fleet's fleets/<name>/status/boxes/): the boxes read, every key
// listed, and the labels listed and left unread. It forgets the cached
// objects under prefix the listing no longer holds.
func (r *engineReads) boxesUnder(ctx context.Context, store release.Store, prefix string, now time.Time) (boxes []status.Box, keys []string, listed, unread map[string]bool, err error) {
	keys, err = engineBoxKeyList(ctx, store, prefix, now)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	r.forget(prefix, keys)
	listed, unread = map[string]bool{}, map[string]bool{}
	for i, key := range keys {
		label := strings.TrimSuffix(strings.TrimPrefix(key, prefix), ".json")
		if label == "" || !strings.HasSuffix(key, ".json") {
			continue
		}
		listed[label] = true
		if i >= engineBoxKeys {
			unread[label] = true
			continue
		}
		b, err := r.boxReport(ctx, store, key)
		if err != nil {
			alertReadFailed(ctx, err)
			unread[label] = true
			continue
		}
		b.Label = label
		boxes = append(boxes, b)
	}
	if len(keys) > engineBoxKeys {
		log.Printf("console: alert engine: %d keys under %s, reading the first %d", len(keys), prefix, engineBoxKeys)
	}
	return boxes, keys, listed, unread, nil
}

// engineBoxKeyList is one listing of prefix (a status/boxes/) without the objects not
// written within the horizon of now (the pass's clock), as status.LoadBoxes
// lists it. A store that cannot say when an object was written is listed
// whole, as is one whose listing with times answers errors.ErrUnsupported.
// A listing with times that fails returns its error and is not listed
// again plainly (ruling R-41).
func engineBoxKeyList(ctx context.Context, store release.Store, prefix string, now time.Time) ([]string, error) {
	ml, ok := store.(release.ModLister)
	if !ok {
		return store.List(ctx, prefix)
	}
	mods, err := ml.ListMod(ctx, prefix)
	if errors.Is(err, errors.ErrUnsupported) {
		return store.List(ctx, prefix)
	}
	if err != nil {
		return nil, err
	}
	cut := now.Add(-engineListingHorizon)
	keys := make([]string, 0, len(mods))
	for _, m := range mods {
		if m.Mod.IsZero() || !m.Mod.Before(cut) {
			keys = append(keys, m.Key)
		}
	}
	return keys, nil
}

// fleet reads status/fleet.json conditionally. No object is a fleet that
// reports no services: nil, and no error.
func (r *engineReads) fleet(ctx context.Context, store release.Store) (*status.Fleet, error) {
	body, changed, err := r.get(ctx, store, alertFleetKey)
	if errors.Is(err, os.ErrNotExist) {
		r.fleetSeen = nil
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !changed && r.fleetSeen != nil {
		return r.fleetSeen, nil
	}
	var f status.Fleet
	if err := json.Unmarshal(body, &f); err != nil {
		return nil, fmt.Errorf("unparsable %s: %w", alertFleetKey, err)
	}
	r.fleetSeen = &f
	return &f, nil
}

// ---- signals -----------------------------------------------------------------

// alertSignals is one pass's signals and what the pass read.
type alertSignals struct {
	list []alertSignal
	has  map[alertKey]bool
	// covered is each console rule a source reported this pass, with the
	// subjects whose state could not be read. keepMissing is a covered rule
	// whose source may have left out subjects it still has: its members
	// with no signal keep their state rather than go gone.
	covered     map[string]map[string]bool
	keepMissing map[string]bool
	// boxRules is whether alerts/boxes/ was listed this pass; boxUnknown
	// the boxes listed whose object could not be read or parsed.
	boxRules   bool
	boxUnknown map[string]bool
	// firedAt is each firing box rule's FiredAt, for the dashboard.
	firedAt map[alertKey]time.Time
	// The copy unhealthy rule's evidence from this pass's root heartbeats
	// (copyEvidence): copyRead is set only when the root listing was read,
	// and the three maps are copyReporters'.
	copyRead     bool
	copyHubs     map[string]hubReport
	copyListers  map[copyID]copyListers
	copyReadings map[copyID]copyReading
}

func newAlertSignals() *alertSignals {
	return &alertSignals{has: map[alertKey]bool{}, covered: map[string]map[string]bool{}, keepMissing: map[string]bool{},
		boxUnknown: map[string]bool{}, firedAt: map[alertKey]time.Time{}}
}

func (g *alertSignals) add(sg alertSignal) {
	g.list = append(g.list, sg)
	g.has[sg.Key] = true
}

// cover records that rule's source was read this pass, unknown naming the
// subjects it could not read.
func (g *alertSignals) cover(rule string, unknown map[string]bool) {
	g.covered[rule] = unknown
}

// value is the last value this pass reported for k.
func (g *alertSignals) value(k alertKey) (float64, bool) {
	for i := len(g.list) - 1; i >= 0; i-- {
		if g.list[i].Key == k && !g.list[i].Gone {
			return g.list[i].Value, true
		}
	}
	return 0, false
}

// withGone is the pass's signals plus a Gone signal for every member of an
// open fleet incident whose source was read this pass and did not report
// it. A rule whose source was not read this pass (a heartbeat rule between
// heartbeat passes) keeps its members as they are.
func (g *alertSignals) withGone(open []alertIncident, now time.Time) []alertSignal {
	out := slices.Clone(g.list)
	for _, in := range open {
		if in.Scope != alertScopeFleet {
			continue
		}
		unknown, read := g.covered[in.Rule]
		if !read { // a source with one incident per subject covers its kind
			unknown, read = g.covered[alertRuleKind(in.Rule)]
		}
		if !alertConsoleRules[alertRuleKind(in.Rule)] {
			unknown, read = g.boxUnknown, g.boxRules
		}
		if !read || g.keepMissing[in.Rule] {
			continue
		}
		for _, m := range in.Members {
			k := alertKey{in.Scope, in.Rule, m}
			if g.has[k] || unknown[m] {
				continue
			}
			out = append(out, alertSignal{Key: k, Level: in.Level, At: now, Gone: true})
		}
	}
	return out
}

// boxAlerts is what one listing of alerts/boxes/ read: each readable box's
// state by box name, and the boxes listed whose object could not be read or
// parsed.
type boxAlerts struct {
	states map[string]metrics.AlertState
	unread map[string]bool
}

// boxAlertSignals lists alerts/boxes/ and reads every object through the
// cache, adding a signal for each rule each box reports. Only the listing
// failing is an error; one box's trouble is logged, fails the run
// (jobFailed) and leaves that box's members as they are.
func (s *Server) boxAlertSignals(ctx context.Context, sig *alertSignals) (boxAlerts, error) {
	r := &s.alertEngine.reads
	keys, err := s.cfg.Releases.List(ctx, alertPrefix)
	if err != nil {
		return boxAlerts{}, fmt.Errorf("list %s: %w", alertPrefix, err)
	}
	r.forget(alertPrefix, keys)
	got := boxAlerts{states: map[string]metrics.AlertState{}, unread: map[string]bool{}}
	for _, key := range keys {
		if !strings.HasSuffix(key, ".json") {
			continue
		}
		// The key names the box: it is what the publisher's own AlertKey
		// produced. Unknown boxes and members are tracked by this one name.
		box := strings.TrimSuffix(strings.TrimPrefix(key, alertPrefix), ".json")
		body, _, err := r.get(ctx, s.cfg.Releases, key)
		if err != nil {
			alertReadFailed(ctx, fmt.Errorf("read %s: %w", key, err))
			got.unread[box] = true
			continue
		}
		var st metrics.AlertState
		if err := json.Unmarshal(body, &st); err != nil {
			alertReadFailed(ctx, fmt.Errorf("unparsable %s: %w", key, err))
			got.unread[box] = true
			continue
		}
		if st.Box != "" && st.Box != box {
			log.Printf("console: alert engine: %s says it is box %q; using the key's name", key, st.Box)
		}
		got.states[box] = st
		for rule, rs := range st.Rules {
			if !alertBoxRule(rule) {
				continue // a console rule's: the console makes its signals (copy health from the root heartbeats)
			}
			k := alertKey{alertScopeFleet, rule, box}
			at := rs.FiredAt
			if at.IsZero() {
				at = st.UpdatedAt
			} else if rs.Firing {
				sig.firedAt[k] = rs.FiredAt
			}
			sig.add(alertSignal{Key: k, Level: alertRuleLevel(rule), Firing: rs.Firing, Value: rs.Value, At: at})
		}
	}
	sig.boxRules, sig.boxUnknown = true, got.unread
	return got, nil
}

// heartbeatSignals reads the heartbeats and fleet.json, on every 5th pass,
// and adds box_silent, alert_delivery_broken, cert_expiring, mailer_unarmed
// and service_down. It records the root heartbeats' copy evidence for
// copySignals, and publishes the copy rule's diagnostics, whenever the root
// listing is read. A source whose read fails is logged, fails the run and
// adds nothing. It adds demo_sandbox from the demo fleet's own reports,
// where a failed read is not nothing but unknown (alertdemosandbox.go).
// A box report both the mailer pass and demo_sandbox need is read once.
// The cached fleets/ reads are forgotten once, at the end, by what each
// fleet's readers knew of it (fleetKeep), so neither evicts the other's
// and a failure reading one fleet keeps no other's.
func (s *Server) heartbeatSignals(ctx context.Context, settings map[string]alertRuleSetting, now time.Time, sig *alertSignals) {
	r := &s.alertEngine.reads
	r.passReports = map[string]boxRead{}
	defer func() { r.passReports = nil }()
	var keep fleetKeep
	if boxes, err := r.boxes(ctx, s.cfg.Releases, now); err != nil {
		alertReadFailed(ctx, fmt.Errorf("list %s: %w", alertStatusBoxesPrefix, err))
	} else {
		// Copy evidence counts every root heartbeat, before any row filter
		// (addendum §3.3): a fresh heartbeat activeStatusRows drops still
		// lists what it lists.
		sig.copyEvidence(r.listedBoxes, boxes, now)
		d := copyDiagOf(boxes, sig.copyListers, copyFieldsSince, now)
		s.copyDiag.Store(&d)
		rows := s.activeStatusRows(ctx, boxes)
		heartbeatBoxSignals(rows, r.unreadBoxes, settings, now, sig)
		s.mailerUnarmedPass(ctx, rows, now, sig, &keep)
	}
	if f, err := r.fleet(ctx, s.cfg.Releases); err != nil {
		alertReadFailed(ctx, fmt.Errorf("read %s: %w", alertFleetKey, err))
	} else {
		serviceSignals(f, now, sig)
	}
	s.demoSandboxPass(ctx, now, sig, &keep)
	r.forgetFleets(keep)
}

// fleetKeep is what one heartbeat pass's readers knew of each fleet's
// cached box reports, for the forget at its end. keys is, for each
// fleets/<name>/status/boxes/ prefix some reader read the membership of
// (the bucket's listing, or the registry's boxes), the report keys to
// keep: every such reader's. held is each prefix a reader needed and could
// not read the membership of. listed is whether the mailer pass listed
// the fleets, so that a prefix no reader needed is a fleet none reads.
type fleetKeep struct {
	keys   map[string][]string
	held   map[string]bool
	listed bool
}

// read records that prefix's membership was read, keys its reports.
func (k *fleetKeep) read(prefix string, keys []string) {
	if k.keys == nil {
		k.keys = map[string][]string{}
	}
	k.keys[prefix] = append(k.keys[prefix], keys...)
}

// hold records that prefix was needed and its membership not read.
func (k *fleetKeep) hold(prefix string) {
	if k.held == nil {
		k.held = map[string]bool{}
	}
	k.held[prefix] = true
}

// forgetFleets drops the cached fleets/ reads k does not keep: under a
// prefix whose membership was read, every key no reader kept, whatever
// another reader of it failed to read; under a prefix only held, none;
// under a prefix no reader needed, all, once the fleets were listed.
func (r *engineReads) forgetFleets(k fleetKeep) {
	for key := range r.cache {
		if !strings.HasPrefix(key, "fleets/") {
			continue
		}
		var prefix string
		if name, _, ok := strings.Cut(strings.TrimPrefix(key, "fleets/"), "/"+alertStatusBoxesPrefix); ok {
			prefix = "fleets/" + name + "/" + alertStatusBoxesPrefix
		}
		keys, known := k.keys[prefix]
		switch {
		case known:
			if !slices.Contains(keys, key) {
				delete(r.cache, key)
			}
		case k.held[prefix]:
		case k.listed:
			delete(r.cache, key)
		}
	}
}

// alertReadFailed logs one source's failed read and fails the run, unless
// the run is being cancelled: shutdown is not a source failing.
func alertReadFailed(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	log.Printf("console: alert engine: %v", err)
	jobFailed(ctx, err)
}

// heartbeatBoxSignals adds, for each retained heartbeat row, box_silent
// (including boxes that never fired anything) and alert_delivery_broken,
// and cert_expiring for
// every host the fresh boxes serve. Certificates are judged only when every
// heartbeat was read. While a listed box is stale, the fresh boxes' hosts
// are still judged, but a host missing from their readings does not go
// gone (ruling R-40b): aliasReadingsFrom leaves a stale box out, and that
// box may be the one serving it.
func heartbeatBoxSignals(boxes []status.Box, unread map[string]bool, settings map[string]alertRuleSetting, now time.Time, sig *alertSignals) {
	silentAfter := time.Duration(alertThreshold(settings, "box_silent")) * time.Minute
	for _, b := range boxes {
		age := now.Sub(b.GeneratedAt)
		sig.add(alertSignal{Key: alertKey{alertScopeFleet, "box_silent", b.Label}, Level: alertRuleLevel("box_silent"),
			Firing: age > silentAfter, Value: age.Minutes(), At: b.GeneratedAt})
		var delivery *status.AlertDelivery
		if b.Metrics != nil {
			delivery = b.Metrics.Alerts
		}
		sig.add(alertSignal{Key: alertKey{alertScopeFleet, "alert_delivery_broken", b.Label},
			Level: alertRuleLevel("alert_delivery_broken"), Firing: delivery.NotDelivered(), At: now})
	}
	sig.cover("box_silent", unread)
	sig.cover("alert_delivery_broken", unread)
	if len(unread) > 0 {
		return
	}
	within := time.Duration(alertThreshold(settings, "cert_expiring")*24) * time.Hour
	for host, reading := range aliasReadingsFrom(boxes, now) {
		if reading.CertExpiresAt == 0 {
			continue // not stamped: nothing to judge
		}
		left := time.Unix(reading.CertExpiresAt, 0).Sub(now)
		sig.add(alertSignal{Key: alertKey{alertScopeFleet, "cert_expiring", host}, Level: alertRuleLevel("cert_expiring"),
			Firing: left <= within, Value: left.Hours() / 24, At: now})
	}
	sig.cover("cert_expiring", nil)
	sig.keepMissing["cert_expiring"] = slices.ContainsFunc(boxes, func(b status.Box) bool {
		return status.BoxStale(b, now, status.SnapshotPeriod)
	})
}

// mailerUnarmedPass reads the boxes the switch's door reads
// (submissionBoxes: the platform's, and each account's own fleets') and
// adds mailer_unarmed for them. The platform's are rows, read already. The
// switched apps are read only when some box could fire: with no fleet,
// and every platform box armed or hosting nothing, none can, and every box
// is clear without a read. A fleet's boxes are read only while its account
// has a switched app, or the switched set is partial; they are labelled
// fleets/<name>/<label>. A registry that cannot be listed is logged, fails
// the run, and keeps every open fleet box's incident as it is. It records
// in keep, for heartbeatSignals' forget, each fleet's report keys it
// listed, each fleet it could not list, and whether it listed the fleets.
func (s *Server) mailerUnarmedPass(ctx context.Context, rows []status.Box, now time.Time, sig *alertSignals, keep *fleetKeep) {
	r := &s.alertEngine.reads
	unread := maps.Clone(r.unreadBoxes)
	if unread == nil {
		unread = map[string]bool{}
	}
	var (
		fleets []registry.Fleet
		reg    consoleRegistry
	)
	fleetsRead := true
	if s.cfg.Registry != "" {
		var err error
		reg, err = s.openPassRegistry()
		if err == nil {
			fleets, err = reg.ListFleets()
		}
		if err != nil {
			alertReadFailed(ctx, fmt.Errorf("list fleets for mailer_unarmed: %w", err))
			fleetsRead = false
		}
	}
	keep.listed = fleetsRead
	var switched map[string]string
	partial := false
	if len(fleets) > 0 || slices.ContainsFunc(rows, func(b status.Box) bool { return mailerCouldFire(b, now) }) {
		switched, partial = s.mailerSwitchedHosts(ctx, now)
	}
	accts := map[string]bool{}
	for _, acct := range switched {
		accts[acct] = true
	}
	boxes, owner := slices.Clone(rows), map[string]string{}
	for _, f := range fleets {
		if !partial && !accts[f.Account] {
			continue
		}
		prefix := "fleets/" + f.Name + "/" + alertStatusBoxesPrefix
		fb, keys, _, funread, err := r.boxesUnder(ctx, s.cfg.Releases, prefix, now)
		if err != nil {
			alertReadFailed(ctx, fmt.Errorf("list %s: %w", prefix, err))
			keep.hold(prefix)
			fleetsRead = false
			continue
		}
		keep.read(prefix, keys)
		// A box the registry holds detached is no longer the fleet's: its
		// report is neither signalled nor unknown, whatever it says.
		detached, err := detachedFleetBoxes(ctx, reg, f.Name)
		if err != nil {
			alertReadFailed(ctx, fmt.Errorf("list fleet %s boxes: %w", f.Name, err))
			fleetsRead = false
			continue
		}
		fb = withoutDetached(fb, detached)
		for label := range detached {
			delete(funread, label)
		}
		for _, b := range fb {
			b.Label = "fleets/" + f.Name + "/" + b.Label
			owner[b.Label] = f.Account
			boxes = append(boxes, b)
		}
		for label := range funread {
			unread["fleets/"+f.Name+"/"+label] = true
		}
	}
	mailerUnarmedSignals(boxes, owner, switched, partial, unread, now, sig)
	if !fleetsRead {
		sig.keepMissing["mailer_unarmed"] = true
	}
}

// mailerUnarmedSignals adds mailer_unarmed for every fresh box (platform
// mail submission plan, gap G6 (b)): firing, value 1, while it reports a
// route, installed or serving, whose host is in switched (an app switched
// to mail submission, by its account) and its mailer is not armed; clear,
// value 0, otherwise, so an open incident clears on its own. A fleet's box
// (in owner, with its fleet's account) fires only for its own account's
// apps, as the door reads it. A stale box adds nothing: box_silent covers
// it. A box whose snapshot could not be read (unread) is unknown, not
// clear. With partial set, switched is missing what could not be read: a
// box it does not fire for is unknown too, unless its mailer is armed,
// which clears it whatever the set holds.
func mailerUnarmedSignals(boxes []status.Box, owner, switched map[string]string, partial bool, unread map[string]bool, now time.Time, sig *alertSignals) {
	unknown := maps.Clone(unread)
	if unknown == nil {
		unknown = map[string]bool{}
	}
	for _, b := range boxes {
		if status.BoxStale(b, now, status.SnapshotPeriod) {
			continue
		}
		firing := false
		if mailerCouldFire(b, now) {
			own, fleet := owner[b.Label]
			reports := func(routes map[string]string) bool {
				for host := range routes {
					if acct, ok := switched[host]; ok && (!fleet || own == acct) {
						return true
					}
				}
				return false
			}
			firing = reports(b.Metrics.RouteVersions) || reports(b.Metrics.RouteServing)
			if !firing && partial {
				unknown[b.Label] = true
				continue
			}
		}
		value := 0.0
		if firing {
			value = 1
		}
		sig.add(alertSignal{Key: alertKey{alertScopeFleet, "mailer_unarmed", b.Label}, Level: alertRuleLevel("mailer_unarmed"),
			Firing: firing, Value: value, At: now})
	}
	sig.cover("mailer_unarmed", unknown)
}

// mailerCouldFire is whether box b is fresh, reports routes and has no
// armed mailer: the boxes mailer_unarmed could fire for, if one of those
// routes is a switched app's.
func mailerCouldFire(b status.Box, now time.Time) bool {
	return !status.BoxStale(b, now, status.SnapshotPeriod) && b.Metrics != nil && !b.Metrics.MailerArmed &&
		(len(b.Metrics.RouteVersions) > 0 || len(b.Metrics.RouteServing) > 0)
}

// engineAbsentRecheck is how long an app with no sender object goes
// before its sender is read again. A sender is made when the app's mail is
// enabled, long before it can be switched, and the switch's door refuses
// while a box hosting the app is unarmed; so this only delays the alert
// for a box joining within the hour after a sender is first made and
// switched.
const engineAbsentRecheck = time.Hour

// engineSwitchedRecordKeys bounds the instance records the engine reads
// for one switched app. An app with more is partial: its boxes past the
// cap could be its routes.
const engineSwitchedRecordKeys = 1000

// mailerSwitchedHosts is every host an instance record of an app switched
// to mail submission names, with the app's account sqid: an app whose sender
// apps/<acct>/<app>/email/senders/app.json has submission.on. The apps are
// the console's own rows, trashed ones included (their routes may still
// run); an app with no sender object is not switched, and its sender is
// not read again for engineAbsentRecheck. Each sender and each switched
// app's records are read through the engine's cache, so an unchanged
// object costs a 304; the records are listed, one LIST a switched app. A
// read that fails is logged, fails the run, and leaves the set partial, so
// no box goes clear on it.
func (s *Server) mailerSwitchedHosts(ctx context.Context, now time.Time) (hosts map[string]string, partial bool) {
	r := &s.alertEngine.reads
	apps, err := s.store.alertMailApps(ctx)
	if err != nil {
		alertReadFailed(ctx, fmt.Errorf("list apps for mailer_unarmed: %w", err))
		return nil, true
	}
	absent := r.senderAbsent
	r.senderAbsent = map[string]time.Time{}
	hosts = map[string]string{}
	var read []string
	for _, a := range apps {
		key := mailwire.SenderKey(a.Sqid, a.App, mailwire.SenderAppID)
		if at, ok := absent[key]; ok && now.Sub(at) < engineAbsentRecheck {
			r.senderAbsent[key] = at
			continue
		}
		read = append(read, key)
		body, _, err := r.get(ctx, s.cfg.Releases, key)
		if errors.Is(err, os.ErrNotExist) {
			r.senderAbsent[key] = now // no app sender: not switched
			continue
		}
		if err != nil {
			alertReadFailed(ctx, fmt.Errorf("read %s: %w", key, err))
			partial = true
			continue
		}
		var v mailwire.SenderView
		if err := json.Unmarshal(body, &v); err != nil {
			alertReadFailed(ctx, fmt.Errorf("unparsable %s: %w", key, err))
			partial = true
			continue
		}
		if v.Submission == nil || !v.Submission.On {
			continue
		}
		keys, whole := r.switchedRecordHosts(ctx, s.cfg.Releases, a.Sqid, a.App, hosts)
		read = append(read, keys...)
		partial = partial || !whole
	}
	// Forget the objects of apps no longer listed, and records gone. Only
	// this read caches keys under apps/.
	r.forget("apps/", read)
	return hosts, partial
}

// switchedRecordHosts adds to hosts the host of every instance record of
// acct/app, reading each through the cache. keys is every record key read;
// whole is false when the listing, a record or the cap left some out. A
// record gone since the listing is a route gone, not a failure.
func (r *engineReads) switchedRecordHosts(ctx context.Context, store release.Store, acct, app string, hosts map[string]string) (keys []string, whole bool) {
	prefix := provision.RecordsPrefix(acct, app)
	listed, err := store.List(ctx, prefix)
	if err != nil {
		alertReadFailed(ctx, fmt.Errorf("list %s: %w", prefix, err))
		return nil, false
	}
	whole = true
	for _, key := range listed {
		host, ok := strings.CutSuffix(strings.TrimPrefix(key, prefix), ".json")
		if !ok || host == "" || strings.Contains(host, "/") {
			continue // the manifest or a nested key: not a record
		}
		if len(keys) >= engineSwitchedRecordKeys {
			log.Printf("console: alert engine: more than %d records under %s, reading the first %d", engineSwitchedRecordKeys, prefix, engineSwitchedRecordKeys)
			return keys, false
		}
		keys = append(keys, key)
		body, _, err := r.get(ctx, store, key)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			alertReadFailed(ctx, fmt.Errorf("read %s: %w", key, err))
			whole = false
			continue
		}
		rec, err := provision.DecodeRecord(body)
		if err != nil || rec.Account != acct || rec.App != app || rec.Host != host {
			alertReadFailed(ctx, fmt.Errorf("unreadable record %s", key))
			whole = false
			continue
		}
		hosts[rec.Host] = acct
	}
	return keys, whole
}

// alertMailApps is every app row, trashed ones included, by its account's
// sqid: the apps mailer_unarmed reads a sender for. A plain read.
func (st *Store) alertMailApps(ctx context.Context) ([]AppRef, error) {
	rows, err := st.db.QueryContext(ctx, `SELECT a.sqid,p.app FROM apps p JOIN accounts a ON a.id=p.account_id ORDER BY a.sqid,p.app`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppRef
	for rows.Next() {
		var ref AppRef
		if err := rows.Scan(&ref.Sqid, &ref.App); err != nil {
			return nil, err
		}
		out = append(out, ref)
	}
	return out, rows.Err()
}

// serviceSignals adds service_down for every service fleet.json lists. A
// nil fleet lists none.
func serviceSignals(f *status.Fleet, now time.Time, sig *alertSignals) {
	if f != nil {
		for _, svc := range f.Services {
			sig.add(alertSignal{Key: alertKey{alertScopeFleet, "service_down", svc.Name}, Level: alertRuleLevel("service_down"),
				Firing: !svc.Up, At: now})
		}
	}
	sig.cover("service_down", nil)
}

// ---- rules -------------------------------------------------------------------

const alertScopeFleet = "fleet"

// alertRuleLevels is each fleet rule's level (fleet alerts spec §7.1). Box
// rules come from alerts/boxes/<box>.json, keyed (fleet, rule, box).
var alertRuleLevels = map[string]string{
	"disk_eta":              alerting.LevelWarning,
	"disk":                  alerting.LevelIncident,
	"mem":                   alerting.LevelWarning,
	"cpu":                   alerting.LevelWarning,
	"lag":                   alerting.LevelWarning,
	"geoip":                 alerting.LevelWarning,
	"engine_silent":         alerting.LevelIncident,
	"restarts":              alerting.LevelIncident,
	"verify_failed":         alerting.LevelIncident,
	"verify_unverified":     alerting.LevelWarning,
	"verify_snapshot":       alerting.LevelIncident,
	"verify_coverage":       alerting.LevelWarning,
	"backhaul_shed":         alerting.LevelWarning,
	metrics.CrashCopyRule:   alerting.LevelWarning,
	"box_silent":            alerting.LevelIncident,
	"service_down":          alerting.LevelIncident,
	"cert_expiring":         alerting.LevelWarning,
	"alert_delivery_broken": alerting.LevelWarning,
	"seal_key":              alerting.LevelIncident,
	consoleBackupRule:       alerting.LevelIncident,
	"mailer_unarmed":        alerting.LevelWarning,
	demoSandboxRule:         demoSandboxLevel,
	unpaidBoxesRule:         alerting.LevelWarning,
	overPlacesRule:          alerting.LevelWarning,
	copyUnhealthyKind:       alerting.LevelWarning,
}

// alertRuleKind is a rule's kind: the rule itself, or for a per-subject
// box rule ("restarts@<unit>") its name without the subject. A per-subject
// rule is its own incident, one per subject, with the boxes as members,
// so one unit's loop never hides another's. Its level, words and settings
// are its kind's.
func alertRuleKind(rule string) string {
	kind, _ := metrics.SplitRule(rule)
	return kind
}

// alertConsoleRules are the rules the console evaluates, by kind: a
// copy_unhealthy@<box> incident is a console rule's. Every other fleet rule
// is a box rule, read from the box's alert object.
var alertConsoleRules = map[string]bool{
	"box_silent": true, "service_down": true, "cert_expiring": true, "alert_delivery_broken": true, "seal_key": true,
	consoleBackupRule: true, "mailer_unarmed": true, demoSandboxRule: true, copyUnhealthyKind: true,
	unpaidBoxesRule: true, overPlacesRule: true,
}

// alertBoxRule is whether rule is a box rule, one a box's alert object may
// report: any rule whose kind is not a console rule. A box object naming a
// console kind (box_silent, seal_key@x, copy_unhealthy@b1) is ignored, by
// the pass and the cutover alike (Fable branch R1 P3-2): withGone judges
// that kind as a console rule, so a box's signal for it could never leave.
func alertBoxRule(rule string) bool { return !alertConsoleRules[alertRuleKind(rule)] }

// alertRuleLevel is rule's level; a rule this console has not been taught
// is a warning. A per-subject rule ("restarts@<unit>") has its kind's.
func alertRuleLevel(rule string) string {
	if l, ok := alertRuleLevels[alertRuleKind(rule)]; ok {
		return l
	}
	return alerting.LevelWarning
}

// alertThresholdDefaults are the editable console thresholds: box_silent in
// minutes, cert_expiring in days (spec §5.2, §7.1), copy_unhealthy in
// minutes not running (app alerts addendum §5).
var alertThresholdDefaults = map[string]float64{"box_silent": 15, "cert_expiring": 14, copyUnhealthyKind: 5}

// alertThreshold is rule's threshold in scope fleet, by its kind: the
// alert_rules row's when one is set, else the default.
func alertThreshold(settings map[string]alertRuleSetting, rule string) float64 {
	kind := alertRuleKind(rule)
	if st, ok := settings[kind]; ok && st.Threshold != nil {
		return *st.Threshold
	}
	return alertThresholdDefaults[kind]
}

// alertRulesAdmittedAtSignal are the rules whose members are each admitted
// (copyAdmitted) when their signal is made (app alerts addendum §5.1), not
// when a message is queued or sent: the scope's switch does not gate their
// emits (alertEmitRows), and what was queued for them goes out as written
// (ruling P2-C), whatever the switch says by then (SetAlertRule,
// AlertIncidentRuleOff).
var alertRulesAdmittedAtSignal = map[string]bool{copyUnhealthyKind: true}

// alertRulesOffByDefault are the rules that start off in the fleet scope
// (app alerts addendum §5.1): with no settings row they are off, where
// every other rule is on.
var alertRulesOffByDefault = map[string]bool{copyUnhealthyKind: true}

// alertRuleEnabled is whether rule's kind is on in settings: its row's
// switch, else on unless the kind starts off.
func alertRuleEnabled(settings map[string]alertRuleSetting, rule string) bool {
	kind := alertRuleKind(rule)
	if st, ok := settings[kind]; ok {
		return st.Enabled
	}
	return !alertRulesOffByDefault[kind]
}
