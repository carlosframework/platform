package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	boxlayout "github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/version"
)

// Offline activation and invalidation (nearest-region never-reuse; Paul's
// cut on #404, 2026-10-26). The history is made active, or invalidated by an
// operator, only with the console stopped, by the console binary's
// `hosts-used` verbs (cmd/console), which hold the console's serve lock for
// the whole run. Nothing serving changes records or the mode meanwhile, so
// there is no window to drain: activation reads the console's database
// directly, checks that the scan covers the roster as it is now, marks every
// hostname its sources name, and writes the floor and the active mode.

// The approved strings (docs/superpowers/notes/copy/nearest-region-never-reuse-b.md).
const (
	msgHostsAlreadyComplete = "The hostname history is already complete."                                                                                              // C1
	msgHostsNotActive       = "The hostname history is not active, so there is nothing to invalidate."                                                                 // C12
	msgHostsClaimsOn        = "This console runs host claims or live moves, so the hostname history can't be completed."                                               // C11
	msgHostsPageOperator    = "the hostname history is invalidated by an operator"                                                                                     // D4
	msgHostsFloorNoCommit   = "This console doesn't name a full commit, so the history's floor can't name one. Build it with make build-console, then run this again." // C13
)

func msgHostsNoListing(targets []string) string { // C7
	return "No listing has been imported for " + strings.Join(targets, ", ") + "."
}

func msgHostsListingFailed(target string) string { // C8
	return "The listing of " + target + " failed. Scan it again and import it."
}

func msgHostsListingUnmapped(target, entry string) string { // C9
	return "The listing of " + target + " has entries with no hostname, such as " + entry + "."
}

// The approved rework strings (nearest-region-never-reuse-b.md, the rework list).
func msgHostsStillSettling(n int) string { // N3
	return fmt.Sprintf("%d instance creates or deletes are still settling. start the console until they finish, stop it, then run this again", n)
}

func msgHostsWorkUnfinished(n int) string { // N4
	return fmt.Sprintf("%d moves or seeded instances have not finished. start the console until they finish, stop it, then run this again", n)
}

const msgHostsRosterChanged = "the regions, fleets or boxes changed since the roster was taken. take the roster again and scan its targets again" // N5

func msgHostsNotOnRoster(target string) string { // N6
	return target + " is not on the roster"
}

func msgHostsNotAFleet(name string) string { // N7
	return name + " is not a fleet on the roster. regions can't be closed"
}

// unmappedSample is how many unmapped entries a refusal can name.
const unmappedSample = 1

// HostsRoster is everything that may hold a hostname's data, as the console
// sees it now: the listing targets ("box:<box>", "bucket:<bucket>") and,
// for each region ("region:<placement code>") and fleet ("fleet:<name>"),
// the targets it uses. The adapter scans its Targets; activation refuses if
// the roster has changed since (a fleet's or region's target set is fixed
// once recorded).
type HostsRoster struct {
	Targets []string            `json:"targets"`
	Regions map[string][]string `json:"regions"`
	Fleets  map[string][]string `json:"fleets"`
}

// HostsActivation is what the offline verbs need: the console's database,
// opened while the console is stopped, the deployment bucket, the registry
// path and the two switches the history is bound to.
type HostsActivation struct {
	DB           *Store
	Releases     release.Store
	Registry     string
	HostClaim    bool
	MovesEnabled bool
	// Floor is the build that completes the history, written as its floor:
	// HostsFloorNow() for the console binary. Activate refuses one that does not
	// name a full commit and a release.
	Floor provision.HostsFloor
}

// Roster reads the roster now: the edges files (all of them, read and
// parsed, or an error) and the console's fleet table.
func (a HostsActivation) Roster(ctx context.Context) (HostsRoster, error) {
	snap, err := readEdgesSnapshot(ctx, a.Releases)
	if err != nil {
		return HostsRoster{}, fmt.Errorf("list the edges files: %w", err)
	}
	if !snap.Complete {
		return HostsRoster{}, errors.New("an edges file could not be read or parsed")
	}
	r := HostsRoster{Regions: rosterRegions(snap), Fleets: map[string][]string{}}
	if a.Registry != "" {
		reg, err := openRegistry(a.Registry)
		if err != nil {
			return HostsRoster{}, fmt.Errorf("open the registry: %w", err)
		}
		fleets, err := reg.ListFleets()
		if err != nil {
			return HostsRoster{}, fmt.Errorf("list the fleets: %w", err)
		}
		for _, fl := range fleets {
			ts, err := rosterFleet(reg, fl)
			if err != nil {
				return HostsRoster{}, err
			}
			r.Fleets["fleet:"+fl.Name] = ts
		}
	}
	var all []string
	for k, ts := range r.Regions {
		r.Regions[k] = sortedUnique(ts)
		all = append(all, ts...)
	}
	for k, ts := range r.Fleets {
		r.Fleets[k] = sortedUnique(ts)
		all = append(all, ts...)
	}
	r.Targets = sortedUnique(all)
	return r, nil
}

// rosterRegions is each region's targets in the edges files: its boxes and
// their data buckets, keyed "region:<placement code>" ("region:" is the
// home).
func rosterRegions(snap edgesSnapshot) map[string][]string {
	out := map[string][]string{}
	for _, f := range snap.Files {
		region := "region:" + f.Placement
		out[region] = append(out[region], "box:"+f.Box)
		if f.DataBucket != "" {
			out[region] = append(out[region], "bucket:"+f.DataBucket)
		}
	}
	return out
}

// rosterFleet is one fleet's targets in the registry: its bucket and every
// box not detached.
func rosterFleet(reg consoleRegistry, fl registry.Fleet) ([]string, error) {
	out := []string{}
	if fl.Bucket != "" {
		out = append(out, "bucket:"+fl.Bucket)
	}
	boxes, err := reg.ListFleetBoxes(fl.Name)
	if err != nil {
		return nil, fmt.Errorf("list fleet %s's boxes: %w", fl.Name, err)
	}
	for _, b := range boxes {
		if b.Status != "detached" {
			out = append(out, "box:fleet/"+fl.Name+"/"+b.Label)
		}
	}
	return out, nil
}

// excusedTargets is every listing target the closed fleets excuse: a target
// only when every consumer of it, region or fleet, is a closed fleet.
func (r HostsRoster) excusedTargets(closed []string) map[string]bool {
	out := map[string]bool{}
	for _, c := range closed {
		for _, t := range r.Fleets[c] {
			out[t] = true
		}
	}
	for _, ts := range r.Regions {
		for _, t := range ts {
			delete(out, t)
		}
	}
	for fleet, ts := range r.Fleets {
		if slices.Contains(closed, fleet) {
			continue
		}
		for _, t := range ts {
			delete(out, t)
		}
	}
	return out
}

func sortedUnique(xs []string) []string {
	set := map[string]bool{}
	for _, x := range xs {
		set[x] = true
	}
	out := make([]string, 0, len(set))
	for x := range set {
		out = append(out, x)
	}
	sort.Strings(out)
	return out
}

func normalRoster(r HostsRoster) HostsRoster {
	n := HostsRoster{Targets: sortedUnique(r.Targets), Regions: map[string][]string{}, Fleets: map[string][]string{}}
	for k, v := range r.Regions {
		n.Regions[k] = sortedUnique(v)
	}
	for k, v := range r.Fleets {
		n.Fleets[k] = sortedUnique(v)
	}
	return n
}

// seedEnded is a seed state after which nothing more is copied or uploaded
// for it.
func seedEnded(state string) bool {
	switch state {
	case seeds.StateCommitted, seeds.StateRefused, seeds.StateAborted, seeds.StateRolledBack:
		return true
	}
	return false
}

// recordFacts walks every raw record key under apps/ once: the hostnames
// whose data a record may hold (source 1: whatever its app, account or body;
// only a body that decodes to static or service is skipped, an instance
// key's hostname is its key's, a sidecar's is its body's), and how many
// records carry a move or a seed that has not ended. unmapped is a sidecar
// key whose body names no hostname.
func recordFacts(ctx context.Context, rel release.Store) (hosts []string, unfinished int, unmapped string, err error) {
	keys, err := rel.List(ctx, "apps/")
	if err != nil {
		return nil, 0, "", err
	}
	for _, k := range keys {
		if !provision.IsRecordKey(k) {
			continue
		}
		raw, _, err := rel.Get(ctx, k)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, 0, "", err
		}
		segs := strings.Split(k, "/")
		var body struct {
			Kind string          `json:"kind"`
			Host string          `json:"host"`
			Move json.RawMessage `json:"move"`
			Seed *struct {
				State string `json:"state"`
			} `json:"seed"`
		}
		derr := json.Unmarshal(raw, &body)
		if derr == nil && ((len(body.Move) > 0 && string(body.Move) != "null") || (body.Seed != nil && !seedEnded(body.Seed.State))) {
			unfinished++
		}
		if segs[3] == "sidecars" {
			if derr != nil || !provision.ValidHostShape(body.Host) {
				return nil, 0, k, nil
			}
			hosts = append(hosts, body.Host)
			continue
		}
		host := strings.TrimSuffix(segs[4], ".json")
		if derr == nil && (body.Kind == "static" || body.Kind == "service") {
			continue
		}
		if !provision.ValidHostShape(host) {
			return nil, 0, k, nil
		}
		hosts = append(hosts, host)
	}
	return hosts, unfinished, "", nil
}

// HostsFloorNow is this build: its version and its commit, as stamped by the
// release recipe or recorded by Go (version.Revision). It can be empty;
// Activate refuses then.
func HostsFloorNow() provision.HostsFloor {
	return provision.HostsFloor{Version: version.Build, Commit: version.Revision()}
}

// fullCommit is a whole git object name in lower-case hex: 40 characters,
// or 64 in a SHA-256 repository. roll-console.sh resolves the floor's
// commit in the platform checkout, so anything else (empty, abbreviated, a
// tag or ref name) is refused before the history is touched (#442).
var fullCommit = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// Activate makes the history active. scanned is the roster the adapter
// scanned, listings its output, closeFleets the fleets not scanned. It
// refuses (each error is the operator's sentence) with a build that names
// no full commit or no release, with claims or Phase 1
// on, a history already active, any pending lifetime row, any unfinished
// move or seed, a roster changed since scanned, a closed name that is not a
// roster fleet, a listing of a target off the roster, a target with no good
// listing, or any entry with no hostname. Then it marks every hostname from
// the records, the lifetime tables and the listings, writes the floor and
// the active mode, and answers how many hostnames the history holds.
func (a HostsActivation) Activate(ctx context.Context, scanned HostsRoster, listings []provision.TargetListing, closeFleets []string) (int, error) {
	if !fullCommit.MatchString(a.Floor.Commit) {
		return 0, errors.New(msgHostsFloorNoCommit)
	}
	// The floor names a release too, so every floor check can compare
	// versions (hostsused_floor.go): a binary cannot tell whether it
	// contains a bare commit.
	if !IsReleaseTag(a.Floor.Version) {
		return 0, errors.New(msgHostsFloorNotARelease)
	}
	if a.HostClaim || a.MovesEnabled {
		return 0, errors.New(msgHostsClaimsOn)
	}
	st, etag, err := provision.ReadHostsState(ctx, a.Releases)
	if err != nil {
		return 0, fmt.Errorf("read the hostname history's mode: %w", err)
	}
	if st.Mode == provision.HostsModeActive {
		return 0, errors.New(msgHostsAlreadyComplete)
	}
	allocs, err := a.DB.PendingAllocations()
	if err != nil {
		return 0, fmt.Errorf("read the pending creates: %w", err)
	}
	rets, err := a.DB.PendingRetirements()
	if err != nil {
		return 0, fmt.Errorf("read the pending deletes: %w", err)
	}
	migs, err := a.DB.PendingMigrations()
	if err != nil {
		return 0, fmt.Errorf("read the pending migrations: %w", err)
	}
	if n := len(allocs) + len(rets) + len(migs); n > 0 {
		return 0, errors.New(msgHostsStillSettling(n))
	}
	recordHosts, unfinished, unmappedKey, err := recordFacts(ctx, a.Releases)
	if err != nil {
		return 0, fmt.Errorf("read the records: %w", err)
	}
	if unfinished > 0 {
		return 0, errors.New(msgHostsWorkUnfinished(unfinished))
	}
	now, err := a.Roster(ctx)
	if err != nil {
		return 0, fmt.Errorf("read the roster: %w", err)
	}
	if !reflect.DeepEqual(normalRoster(now), normalRoster(scanned)) {
		return 0, errors.New(msgHostsRosterChanged)
	}
	var closed []string
	for _, name := range closeFleets {
		key := "fleet:" + strings.TrimPrefix(name, "fleet:")
		if _, ok := now.Fleets[key]; !ok {
			return 0, errors.New(msgHostsNotAFleet(name))
		}
		closed = append(closed, key)
	}
	closed = sortedUnique(closed)
	excused := now.excusedTargets(closed)
	onRoster := map[string]bool{}
	for _, t := range now.Targets {
		onRoster[t] = true
	}
	byTarget := map[string]provision.TargetListing{}
	for _, l := range listings {
		t := l.Kind + ":" + l.Target
		if !onRoster[t] {
			return 0, errors.New(msgHostsNotOnRoster(t))
		}
		byTarget[t] = l
	}
	sources := map[string]string{}
	add := func(host, source string) {
		if _, ok := sources[host]; !ok {
			sources[host] = source
		}
	}
	var missing []string
	for _, t := range now.Targets {
		if excused[t] {
			continue
		}
		l, ok := byTarget[t]
		switch {
		case !ok:
			missing = append(missing, t)
			continue
		case !l.OK:
			return 0, errors.New(msgHostsListingFailed(t))
		}
		var hosts, unmapped []string
		if l.Kind == "bucket" {
			hosts, unmapped = provision.HostsFromBucketListing(l.Prefix, l.Entries)
		} else {
			hosts, unmapped = boxlayout.HostsFromBoxListing(l.Entries)
		}
		if len(unmapped) > 0 {
			return 0, errors.New(msgHostsListingUnmapped(t, unmapped[0]))
		}
		for _, h := range hosts {
			add(h, t)
		}
	}
	if len(missing) > 0 {
		return 0, errors.New(msgHostsNoListing(missing))
	}
	if unmappedKey != "" {
		return 0, errors.New(msgHostsListingUnmapped("records", unmappedKey))
	}
	for _, h := range recordHosts {
		add(h, "records")
	}
	tableHosts, err := a.DB.LifetimeHosts()
	if err != nil {
		return 0, fmt.Errorf("read the lifetime tables: %w", err)
	}
	for _, h := range tableHosts {
		if !provision.ValidHostShape(h) {
			return 0, errors.New(msgHostsListingUnmapped("tables", h))
		}
		add(h, "tables")
	}
	hosts := make([]string, 0, len(sources))
	for h := range sources {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	at := time.Now().UTC()
	for _, h := range hosts {
		if _, err := provision.MarkHostUsed(ctx, a.Releases, provision.HostUse{Host: h, Kind: "inventory", Source: sources[h], At: at}); err != nil {
			return 0, fmt.Errorf("mark %s: %w", h, err)
		}
	}
	_, floorETag, err := provision.ReadHostsFloor(ctx, a.Releases)
	if err != nil {
		return 0, fmt.Errorf("read the floor: %w", err)
	}
	if _, err := provision.WriteHostsFloor(ctx, a.Releases, a.Floor, floorETag); err != nil {
		return 0, fmt.Errorf("write the floor: %w", err)
	}
	var examined []string
	for k := range now.Regions {
		examined = append(examined, k)
	}
	for k := range now.Fleets {
		if !slices.Contains(closed, k) {
			examined = append(examined, k)
		}
	}
	regionTargets := []string{}
	for _, ts := range now.Regions {
		regionTargets = append(regionTargets, ts...)
	}
	next := provision.HostsState{Mode: provision.HostsModeActive, Examined: sortedUnique(examined), Closed: closed,
		FleetTargets: now.Fleets, RegionTargets: sortedUnique(regionTargets), At: at}
	if _, err := provision.WriteHostsState(ctx, a.Releases, next, etag); err != nil {
		return 0, fmt.Errorf("write the active mode: %w", err)
	}
	keys, err := a.Releases.List(ctx, provision.HostsUsedPrefix)
	if err != nil {
		return len(hosts), nil
	}
	n := 0
	for _, k := range keys {
		if host, ok := strings.CutSuffix(strings.TrimPrefix(k, provision.HostsUsedPrefix), ".json"); ok && provision.HostsUsedKey(host) == k {
			n++
		}
	}
	return n, nil
}

// Invalidate moves an active history to invalidated (D4), offline. Leaving
// it again needs a fresh activation.
func (a HostsActivation) Invalidate(ctx context.Context) error {
	st, etag, err := provision.ReadHostsState(ctx, a.Releases)
	if err != nil {
		return fmt.Errorf("read the hostname history's mode: %w", err)
	}
	if st.Mode != provision.HostsModeActive {
		return errors.New(msgHostsNotActive)
	}
	next := st
	next.Mode, next.Reason, next.At = provision.HostsModeInvalidated, msgHostsPageOperator, time.Now().UTC()
	if _, err := provision.WriteHostsState(ctx, a.Releases, next, etag); err != nil {
		return fmt.Errorf("write the invalidated mode: %w", err)
	}
	return nil
}
