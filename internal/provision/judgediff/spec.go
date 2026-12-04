package judgediff

import (
	"fmt"
	"math/rand"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
)

// Spec is a pure-data fixture: everything a reader's differential test needs
// to build two identical worlds. Generate makes one from a seed; Materialize
// writes it. Fields a reader does not use are ignored by it.
//
// Materialize writes Accounts, Records, Slots and Routes (through the
// Backend and the registry). The rest is data the reader's own test applies
// to its own state (Box, ReplicaPending, RecordViewArmed,
// DepartureInProgress) or writes with the store shapes it owns (Journals for
// Reconcile, Snapshots for the seed sweep, Releases for retention,
// OrphanRuns and OrphanGrants for the run sweep); a later task that writes
// one of those here extends Materialize.
type Spec struct {
	Seed int64
	Now  time.Time

	Accounts []Account
	Records  []RecordSpec
	Slots    []SlotSpec // one per host at most; a host with none has no slot

	Box             Box
	Routes          []Route   // this box's registry rows
	Journals        []Journal // seed import journals this box holds
	ReplicaPending  map[string]bool
	RecordViewArmed bool

	DepartureInProgress bool

	Snapshots    []Snapshot
	Releases     []Release
	OrphanRuns   []Orphan
	OrphanGrants []Orphan

	// FailSlots are the hosts whose slot GET fails. Run sets it (from
	// SkippedOnlyFailures) before the two compared runs; Materialize
	// applies it.
	FailSlots map[string]bool
}

// Account is one materialized account.
type Account struct {
	ID   int64
	Sqid string
}

// Body is how a record's body is written.
type Body int

const (
	BodyValid       Body = iota // the record, JSON
	BodyUndecodable             // bytes that are not a record
	BodyWrongPath               // a record naming another host
)

// RecordSpec is one instance record. Incarnation 0 with Migrating false is a
// pre-lifetime record; Migrating sets IncarnationMigrating.
type RecordSpec struct {
	Account, App, Host string
	Region, Pool, Kind string
	Fleet              string // FleetBox: the record is fleet-placed
	Channel            string // "" is the empty channel
	HA                 bool
	Move               bool
	ActiveRun          bool
	Interactive        bool
	Seed               bool
	Incarnation        uint64
	Migrating          bool
	Retired            bool
	Body               Body
}

// Key is the record's bucket key.
func (r RecordSpec) Key() string { return provision.RecordKey(r.Account, r.App, r.Host) }

// Record is the record body (for BodyValid).
func (r RecordSpec) Record(now time.Time) provision.Record {
	rec := provision.Record{
		Schema: 1, Account: r.Account, App: r.App, Host: r.Host,
		Region: r.Region, Pool: r.Pool, Kind: r.Kind, Channel: r.Channel,
		FleetBox: r.Fleet, HA: r.HA, CreatedAt: now,
		Incarnation: r.Incarnation, Retired: r.Retired,
	}
	if r.Kind == "static" {
		off := false
		rec.Hibernate = &off
	}
	if r.Migrating {
		rec.IncarnationMigrating = "mig-" + r.Host
	}
	if r.Move {
		rec.Move = &provision.MoveState{ID: "mv_" + r.Host, From: "region-a", To: "region-b"}
	}
	if r.ActiveRun {
		rec.ActiveRun = &provision.RunState{ID: "run_" + r.Host, State: "running", Deadline: now.Add(time.Hour)}
	}
	if r.Interactive {
		rec.Interactive = &provision.InteractiveState{ID: "int_" + r.Host, Console: "boot-1", PickupBy: now.Add(time.Minute)}
	}
	if r.Seed {
		rec.Seed = &provision.SeedSource{ID: "seed_" + r.Host, Kind: "import", SHA256: "00", State: "pending"}
	}
	return rec
}

// SlotSpec is one host incarnation slot.
type SlotSpec struct {
	Host, Account, App string
	Incarnation        uint64
	State              string // provision.SlotLive or SlotRetired
}

// Box is the reading box's configuration.
type Box struct {
	Region      string
	Pools       []string
	FleetOwners []string // set on a hub
}

// Route is a registry row this box holds.
type Route struct{ Host, Account, App string }

// Journal is a seed import journal; RouteRow says whether its route row is
// still there.
type Journal struct {
	Host, Account, App, SeedID string
	RouteRow                   bool
}

// Snapshot is a seed snapshot listed in the bucket.
type Snapshot struct{ Account, App, Name string }

// Release is a release version and the channel (or "") that points at it.
type Release struct{ Account, App, Version, Channel string }

// Orphan is a run or grant whose app may have no records.
type Orphan struct{ Account, App, ID string }

// Options weights Generate. Counts left zero take their defaults; every
// probability is in [0, 1] and zero turns its feature off. DefaultOptions
// turns every feature on.
type Options struct {
	Accounts int // default 3
	Apps     int // per account, default 3
	Records  int // most records per app, default 3

	Regions []string // default region-a, region-b
	Pools   []string // default "", hapair

	// Lifetimes: one is drawn per record, in this order; none drawn is a
	// live record its slot vouches for.
	PreLifetime, Migrating, Retired, Recreated, OtherOwner, SlotRetired, MissingSlot float64

	Undecodable, WrongPath, InvalidHost, DuplicateHost, EmptyChannel float64
	Everywhere, Fleet, HA, Move, ActiveRun, Interactive, Seed        float64

	Hub                                                float64 // the box has FleetOwners
	RouteRow, Journal, JournalRouteRow, ReplicaPending float64 // per record
	RecordViewArmed, Departure                         float64 // per spec
	Snapshot, Release, OrphanRun, OrphanGrant          float64 // per app
}

// DefaultOptions turns every feature on at a modest rate.
func DefaultOptions() Options {
	return Options{
		PreLifetime: 0.1, Migrating: 0.05, Retired: 0.08, Recreated: 0.08, OtherOwner: 0.05, SlotRetired: 0.05, MissingSlot: 0.05,
		Undecodable: 0.05, WrongPath: 0.03, InvalidHost: 0.03, DuplicateHost: 0.08, EmptyChannel: 0.05,
		Everywhere: 0.1, Fleet: 0.1, HA: 0.1, Move: 0.1, ActiveRun: 0.1, Interactive: 0.05, Seed: 0.08,
		Hub: 0.3, RouteRow: 0.4, Journal: 0.05, JournalRouteRow: 0.5, ReplicaPending: 0.05,
		RecordViewArmed: 0.5, Departure: 0.2,
		Snapshot: 0.1, Release: 0.3, OrphanRun: 0.1, OrphanGrant: 0.1,
	}
}

func (o Options) withDefaults() Options {
	if o.Accounts <= 0 {
		o.Accounts = 3
	}
	if o.Apps <= 0 {
		o.Apps = 3
	}
	if o.Records <= 0 {
		o.Records = 3
	}
	if len(o.Regions) == 0 {
		o.Regions = []string{"region-a", "region-b"}
	}
	if len(o.Pools) == 0 {
		o.Pools = []string{"", "hapair"}
	}
	return o
}

// FixedNow is the clock every Spec carries.
var FixedNow = time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)

// Generate builds a Spec from seed, deterministically: the same seed and
// options always give the same Spec.
func Generate(seed int64, opts Options) Spec {
	o := opts.withDefaults()
	rng := rand.New(rand.NewSource(seed))
	p := func(prob float64) bool { return prob > 0 && rng.Float64() < prob }
	pick := func(xs []string) string { return xs[rng.Intn(len(xs))] }

	sp := Spec{Seed: seed, Now: FixedNow, ReplicaPending: map[string]bool{}}
	sp.Box = Box{Region: pick(o.Regions), Pools: []string{pick(o.Pools)}}
	if p(o.Hub) {
		sp.Box.FleetOwners = []string{domains.Sqid(2)}
	}
	sp.RecordViewArmed = p(o.RecordViewArmed)
	sp.DepartureInProgress = p(o.Departure)

	slots := map[string]SlotSpec{}
	var hosts []RecordSpec // earlier records, for duplicate hosts
	n := 0
	for a := range o.Accounts {
		id := int64(a + 2)
		acct := Account{ID: id, Sqid: domains.Sqid(id)}
		sp.Accounts = append(sp.Accounts, acct)
		for ap := range o.Apps {
			app := fmt.Sprintf("app%d", ap)
			if p(o.Snapshot) {
				sp.Snapshots = append(sp.Snapshots, Snapshot{acct.Sqid, app, fmt.Sprintf("snap-%d", n)})
			}
			if p(o.Release) {
				ch := ""
				if rng.Intn(2) == 0 {
					ch = "edge"
				}
				sp.Releases = append(sp.Releases, Release{acct.Sqid, app, fmt.Sprintf("v%d", n), ch})
			}
			if p(o.OrphanRun) {
				sp.OrphanRuns = append(sp.OrphanRuns, Orphan{acct.Sqid, app, fmt.Sprintf("run_%d", n)})
			}
			if p(o.OrphanGrant) {
				sp.OrphanGrants = append(sp.OrphanGrants, Orphan{acct.Sqid, app, fmt.Sprintf("grant_%d", n)})
			}
			inApp := map[string]bool{}
			for range 1 + rng.Intn(o.Records) {
				n++
				r := RecordSpec{
					Account: acct.Sqid, App: app,
					Host:   fmt.Sprintf("h%d.example.com", n),
					Region: pick(o.Regions), Pool: pick(o.Pools), Channel: "edge",
				}
				switch {
				case p(o.InvalidHost):
					r.Host = fmt.Sprintf("Bad_Host-%d", n)
				case len(hosts) > 0 && p(o.DuplicateHost):
					if d := hosts[rng.Intn(len(hosts))]; !inApp[d.Host] && (d.Account != r.Account || d.App != r.App) {
						r.Host = d.Host
					}
				}
				if inApp[r.Host] {
					continue
				}
				inApp[r.Host] = true
				if p(o.EmptyChannel) {
					r.Channel = ""
				}
				if p(o.Everywhere) {
					r.Kind = "static"
				}
				if p(o.Fleet) {
					r.Fleet = "fleet-box-1"
				}
				r.HA, r.Move, r.ActiveRun = p(o.HA), p(o.Move), p(o.ActiveRun)
				r.Interactive, r.Seed = p(o.Interactive), p(o.Seed)
				switch {
				case p(o.Undecodable):
					r.Body = BodyUndecodable
				case p(o.WrongPath):
					r.Body = BodyWrongPath
				}
				r.Incarnation = uint64(1 + rng.Intn(3))
				slot := &SlotSpec{Host: r.Host, Account: r.Account, App: r.App, Incarnation: r.Incarnation, State: provision.SlotLive}
				switch {
				case p(o.PreLifetime):
					r.Incarnation, slot = 0, nil
				case p(o.Migrating):
					r.Incarnation, r.Migrating, slot = 0, true, nil
				case p(o.Retired):
					r.Retired = true
				case p(o.Recreated):
					slot.Incarnation++
				case p(o.OtherOwner):
					slot.App = "other"
				case p(o.SlotRetired):
					slot.State = provision.SlotRetired
				case p(o.MissingSlot):
					slot = nil
				}
				if _, taken := slots[r.Host]; slot != nil && !taken && provision.ValidHostShape(r.Host) {
					slots[r.Host] = *slot
				}
				if p(o.RouteRow) {
					sp.Routes = append(sp.Routes, Route{r.Host, r.Account, r.App})
				}
				if p(o.Journal) {
					sp.Journals = append(sp.Journals, Journal{r.Host, r.Account, r.App, "seed_" + r.Host, p(o.JournalRouteRow)})
				}
				if p(o.ReplicaPending) {
					sp.ReplicaPending[r.Host] = true
				}
				sp.Records = append(sp.Records, r)
				hosts = append(hosts, r)
			}
		}
	}
	for _, s := range slots {
		sp.Slots = append(sp.Slots, s)
	}
	sort.Slice(sp.Slots, func(i, j int) bool { return sp.Slots[i].Host < sp.Slots[j].Host })
	return sp
}
