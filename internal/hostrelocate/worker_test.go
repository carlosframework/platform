package hostrelocate

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfence"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/termfence"
)

const host = "shop.bab.oncarlos.com"

var boxes = map[string]string{"wrk": "a", "src": "b", "dst": "c", "spa": "d", "sp2": "e", "sp3": "f"}

func enrollment(box string) string { return strings.Repeat(boxes[box], 32) }

type fixture struct {
	pinErr   error
	t        *testing.T
	s        release.Store
	w        Worker
	now      time.Time
	notified int
	sign     release.Signer
	roster   hostactors.Roster
	// leases records the lease provider's calls in order with the pinner's.
	leases     []string
	loseLease  bool
	ineligible map[string]bool
}

// fakeLease is one held replica lease; lost is closed when the test takes
// it away before the pin is journaled.
type fakeLease struct {
	f    *fixture
	lost chan struct{}
}

func (l *fakeLease) Lost() <-chan struct{} { return l.lost }
func (l *fakeLease) Release(context.Context) error {
	l.f.leases = append(l.f.leases, "release")
	return nil
}

type okReleases struct{}

func (okReleases) VerifyRelease(context.Context, hostclaim.Claim, hostclaim.Release) error {
	return nil
}

type admission struct{ registered []string }

func (a *admission) Register(_ context.Context, _ hostclaim.Observed, o Owner, id string) (string, error) {
	if o.Box != "wrk" || o.Enrollment != enrollment("wrk") {
		return "", errors.New("wrong owner")
	}
	a.registered = append(a.registered, id)
	return "adm-" + id, nil
}
func (a *admission) Recheck(context.Context, string) error { return nil }

// built reports P built once the target has said so (the participant's
// half), as moves' install routine would leave it.
type built struct{}

func (built) Verify(_ context.Context, o hostclaim.Observed) (hostclaim.PreparedAuthority, bool, error) {
	c := o.Claim
	if c.Op.Journal["test.built"] != c.Op.Journal["prepared"] {
		return hostclaim.PreparedAuthority{}, false, nil
	}
	var pin hostclaim.RecoveryPin
	_ = json.Unmarshal([]byte(c.Op.Journal["pin"]), &pin)
	return hostclaim.PreparedAuthority{Generation: c.Op.Journal["prepared"], InstallManifest: "m", SHA256: strings.Repeat("c", 64), SnapshotTXID: pin.MaxTXID,
		SourceFilesSeq: pin.FilesSeq, FilesManifestSHA256: strings.Repeat("f", 64)}, true, nil
}

type pins struct{ f *fixture }

func (p pins) Pin(_ context.Context, o hostclaim.Observed, now time.Time) (hostclaim.RecoveryPin, error) {
	p.f.leases = append(p.f.leases, "pin")
	if p.f.pinErr != nil {
		return hostclaim.RecoveryPin{}, p.f.pinErr
	}
	var r hostclaim.Release
	_ = json.Unmarshal([]byte(o.Claim.Op.Journal["release"]), &r)
	return hostclaim.RecoveryPin{Key: PinKey(o.Claim.Host, o.Claim.Op.ID, o.Claim.Gen), SHA256: strings.Repeat("a", 64), Generation: o.Claim.Holder.Generation,
		MaxTXID: max(r.FinalTXID, 40), FilesManifest: "m", FilesSeq: max(r.ManifestSeq, 7), PinnedAt: now, Release: "v1.4.2"}, nil
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	f := &fixture{t: t, s: release.NewDirStore(t.TempDir()), now: time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC)}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f.sign = release.RootSigner(key)
	f.roster = hostactors.Roster{V: 1, DeploymentBucket: "bucket", Revision: 1, Regions: map[string]hostactors.Region{"ie": {Account: "123", AWSRegion: "eu-west-1"}},
		Boxes: map[string]hostactors.Box{}, Consoles: map[string]hostactors.Console{}, Holds: map[string]hostactors.Reservation{}, Activations: map[string]hostactors.Reservation{}}
	for ref := range boxes {
		f.roster.Boxes[ref] = hostactors.Box{Enrollment: enrollment(ref), Namespace: "platform", BoxID: ref, Label: ref, Region: "ie", Pool: "default",
			Cloud: hostactors.Cloud{Provider: "aws", Account: "123", Region: "eu-west-1", InstanceID: "i-" + ref}, EvidenceSHA256: strings.Repeat("c", 64), State: "active"}
	}
	f.writeRoster()
	d := hostactors.Directory{Store: f.s, PublicKey: pub, Bucket: "bucket"}
	clock := func() time.Time { return f.now }
	n := 0
	f.w = Worker{Claims: f.s, Directory: d, Fences: hostfence.ClaimFenceAuthority{Directory: d, Now: clock}, Releases: okReleases{}, Admission: &admission{},
		Census: func(context.Context, string, []string) error { return nil },
		Choose: func(_ context.Context, _ hostclaim.Observed, exclude []string) (hostclaim.Target, error) {
			for _, b := range []string{"dst", "spa", "sp2", "sp3"} {
				if !slices.Contains(exclude, b) {
					return hostclaim.Target{Box: b, Enrollment: enrollment(b)}, nil
				}
			}
			return hostclaim.Target{}, errors.New("no eligible box")
		},
		Eligible: func(_ context.Context, _ hostclaim.Observed, box string) error {
			if f.ineligible[box] {
				return errors.New("not eligible: " + box)
			}
			return nil
		},
		Relocatable: func(context.Context, hostclaim.Observed) error { return nil },
		Leases: func(context.Context, string) (Lease, error) {
			f.leases = append(f.leases, "acquire")
			l := &fakeLease{f: f, lost: make(chan struct{})}
			if f.loseLease {
				close(l.lost)
			}
			return l, nil
		},
		Pins:      pins{f},
		Prepared:  built{},
		Discharge: func(context.Context, hostactors.Box, termfence.Record) *hostclaim.LocalDischarge { return nil },
		Notify:    func(context.Context) { f.notified++ },
		Self:      termfence.WrittenBy{Box: "wrk", Enrollment: enrollment("wrk")}, Region: "ie", Controller: "ctl",
		NewID: func() string { n++; return "id" + string(rune('0'+n)) }, Now: clock}
	f.ineligible = map[string]bool{}
	// A host serving on src, whose source admitted one cold session.
	created := time.Date(2026, 10, 4, 1, 0, 0, 0, time.UTC)
	nh := hostclaim.NewHolder{Family: "instance", Key: "apps/bab/jam/instances/" + host + ".json", Account: "bab", App: "jam", Host: host, Region: "ie", RecordRegion: "ie", CreatedAt: created}
	body := []byte(`{"host":"` + host + `","account":"bab","app":"jam","region":"ie","created_at":"2026-10-04T01:00:00Z"}`)
	o, err := hostclaim.Read(ctx, f.s, host)
	if err != nil {
		t.Fatal(err)
	}
	o = f.step(o, hostclaim.BeginCreateOn(nh, body, "c1", "console", created, hostclaim.ExecutorSelection{Box: "src", Enrollment: enrollment("src")}))
	o = f.step(o, hostclaim.CompleteCreate("c1", "src"))
	f.step(o, hostclaim.AdmitWriter(hostclaim.Admission{Box: "src", Mode: "cold", NewGeneration: "g1", Region: "ie", KeepStamp: true}))
	return f
}

func (f *fixture) writeRoster() {
	f.t.Helper()
	raw, err := release.SignRootEnvelope(f.sign, f.roster)
	if err != nil {
		f.t.Fatal(err)
	}
	_, etag, err := f.s.Get(context.Background(), hostactors.Key)
	if err != nil {
		etag = ""
	}
	if _, err := f.s.Put(context.Background(), hostactors.Key, raw, etag); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) step(o hostclaim.Observed, tr func(*hostclaim.Claim) error) hostclaim.Observed {
	f.t.Helper()
	next, err := hostclaim.Update(context.Background(), f.s, o, tr)
	if err != nil {
		f.t.Fatal(err)
	}
	return next
}

func (f *fixture) claim() hostclaim.Observed {
	f.t.Helper()
	o, err := hostclaim.Read(context.Background(), f.s, host)
	if err != nil {
		f.t.Fatal(err)
	}
	return o
}

// participant applies a box-side transition (Plan 6b's half) to the claim.
func (f *fixture) participant(tr func(*hostclaim.Claim) error) {
	f.t.Helper()
	f.step(f.claim(), tr)
}

func (f *fixture) ack(box string) {
	f.participant(hostclaim.AcknowledgeExecution(box, hostclaim.ExecutionAcknowledgement{Op: f.claim().Claim.Op.ID, Enrollment: enrollment(box), BootID: "boot", ControllerID: "ctl", LeaseETag: "lease", Expires: f.now.Add(time.Hour)}))
}

// terminate writes box's termination fence as hostfence.TerminationWorker
// would, observed a minute ago by wrk.
func (f *fixture) terminate(box string) {
	f.t.Helper()
	b := f.roster.Boxes[box]
	rec := termfence.Record{V: 1, Box: box, Enrollment: b.Enrollment, Cloud: b.Cloud, State: "terminated", ObservedAt: f.now.Add(-time.Minute).Format(time.RFC3339Nano),
		Via: termfence.ViaDescribe, RequestID: "req", WrittenBy: termfence.WrittenBy{Box: "wrk", Enrollment: enrollment("wrk")}}
	raw, _ := json.Marshal(rec)
	if _, err := f.s.Put(context.Background(), hostfence.FenceKey(b.Enrollment), raw, ""); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fixture) worker(want error) hostclaim.Observed {
	f.t.Helper()
	o, err := f.w.Step(context.Background(), host)
	if !errors.Is(err, want) {
		f.t.Fatalf("step: %v, want %v", err, want)
	}
	return o
}

func (f *fixture) installAndProbe(target string) {
	f.t.Helper()
	c := f.claim().Claim
	id, p := c.Op.ID, c.Op.Journal["prepared"]
	f.worker(ErrNotYet) // P is not built yet
	f.participant(func(c *hostclaim.Claim) error { c.Op.Journal["test.built"] = p; return nil })
	if o := f.worker(nil); o.Claim.Op.Phase != hostclaim.PhaseInstalled {
		f.t.Fatalf("the worker records installed once P verifies: %s", o.Claim.Op.Phase)
	}
	stamp := f.claim().Claim.Op.Journal["install_stamp"]
	var n uint64
	_ = json.Unmarshal([]byte(stamp), &n)
	f.participant(hostclaim.RecordLocalInstall(id, hostclaim.LocalInstall{Box: target, Enrollment: enrollment(target), InstallStamp: n, FilesManifestVersion: 1, JournalSHA256: strings.Repeat("d", 64)}))
	f.participant(hostclaim.ToProbing(id, f.now))
	o := f.claim()
	f.participant(hostclaim.AdmitWriter(hostclaim.Admission{ObservedOpID: id, ObservedPhase: hostclaim.PhaseRelocatingProbing, ObservedSession: o.Claim.Holder.Session, ObservedGeneration: o.Claim.Holder.Generation,
		Box: target, Mode: "cold", NewGeneration: p, KeepStamp: true, Region: "ie", PredecessorRegion: "ie"}))
}

func TestWorkerDrivesADrain(t *testing.T) {
	f := newFixture(t)
	o, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Claim.Op.Intent["admission_id"] == "" || o.Claim.Op.Intent["directory_revision"] != "1" {
		t.Fatalf("intent: %+v", o.Claim.Op.Intent)
	}
	f.worker(ErrNotYet) // no acknowledgements yet
	f.ack("src")
	f.ack("dst")
	if o = f.worker(nil); o.Claim.Op.Phase != hostclaim.PhaseReleasing {
		t.Fatalf("phase %s", o.Claim.Op.Phase)
	}
	f.worker(ErrNotYet) // the source has not released
	h := f.claim().Claim.Holder
	f.participant(hostclaim.JournalRelease(o.Claim.Op.ID, hostclaim.Release{ReleasedBy: "src", Enrollment: enrollment("src"), Generation: h.Generation, Session: h.Session, FinalTXID: 40, ManifestSeq: 7, Receipt: "r", ReceiptSHA256: strings.Repeat("d", 64)}))
	if o = f.worker(nil); o.Claim.Op.Phase != hostclaim.PhasePinning || o.Claim.Op.Exec != "none" {
		t.Fatalf("pinning: %+v", o.Claim.Op)
	}
	if o = f.worker(nil); o.Claim.Op.Journal["pin"] == "" {
		t.Fatal("no pin journaled")
	}
	if want := []string{"acquire", "pin", "release"}; !slices.Equal(f.leases, want) {
		t.Fatalf("the pin was not selected and journaled under the location lease: %v", f.leases)
	}
	before := f.notified
	if o = f.worker(nil); o.Claim.Op.Phase != hostclaim.PhaseInstalling || o.Claim.Op.Exec != "dst" || f.notified != before+1 {
		t.Fatalf("installing: %+v notified %d", o.Claim.Op, f.notified-before)
	}
	f.installAndProbe("dst")
	f.worker(ErrNotYet) // probing, no probe result, within the deadline
	o = f.claim()
	f.participant(hostclaim.RecordProbe(o.Claim.Op.ID, hostclaim.Probe{Box: "dst", Session: o.Claim.Holder.Session}))
	f.worker(ErrNotYet) // the probe passed; its session is not stopped yet (ruling 49)
	f.participant(hostclaim.RecordProbeStop(o.Claim.Op.ID, hostclaim.ProbeStop{Box: "dst", Session: o.Claim.Holder.Session, Receipt: "fence-1", ReceiptSHA256: strings.Repeat("a", 64)}))
	if o = f.worker(nil); o.Claim.Op.Kind != hostclaim.KindServing || o.Claim.Op.Exec != "dst" {
		t.Fatalf("serving: %+v", o.Claim.Op)
	}
}

func TestWorkerFailoverWaitsForThePinWindow(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonFailover, Source: "src", Target: "dst"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("failover with no fence: %v", err)
	}
	f.terminate("src")
	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("drain of a fenced source: %v", err)
	}
	o, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonFailover, Source: "src", Target: "dst"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Claim.Op.Exec != "none" || !slices.Contains(o.Claim.Lost, "src") {
		t.Fatalf("failover start: %+v", o.Claim.Op)
	}
	f.ack("dst")
	if o = f.worker(nil); o.Claim.Op.Phase != hostclaim.PhasePinning {
		t.Fatalf("phase %s", o.Claim.Op.Phase)
	}
	// The fence was observed a minute ago, so the 30-second window is open.
	if o = f.worker(nil); o.Claim.Op.Journal["pin"] == "" {
		t.Fatal("not pinned")
	}
}

func TestWorkerPinsNoEarlierThanThirtySecondsAfterTheFence(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.terminate("src")
	f.now = f.now.Add(-time.Minute + 10*time.Second) // ten seconds after the observation
	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonFailover, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.ack("dst")
	f.worker(nil) // pinning
	f.worker(ErrNotYet)
	f.now = f.now.Add(20 * time.Second)
	if o := f.worker(nil); o.Claim.Op.Journal["pin"] == "" {
		t.Fatal("not pinned at observation plus thirty seconds")
	}
}

func TestWorkerConvertsADrainWhoseSourceIsTerminated(t *testing.T) {
	f := newFixture(t)
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.ack("dst")
	f.terminate("src")
	o := f.worker(nil)
	if o.Claim.Op.Phase != hostclaim.PhaseStarting || o.Claim.Op.Exec != "none" || slices.Contains(o.Claim.Op.Participants, "src") || !slices.Contains(o.Claim.Lost, "src") {
		t.Fatalf("conversion: %+v lost %v", o.Claim.Op, o.Claim.Lost)
	}
	if o = f.worker(nil); o.Claim.Op.Phase != hostclaim.PhasePinning {
		t.Fatalf("the barrier now needs only the target: %s", o.Claim.Op.Phase)
	}
}

func TestWorkerReplacesATerminatedTargetTwiceThenStops(t *testing.T) {
	f := newFixture(t)
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ dead, next string }{{"dst", "spa"}, {"spa", "sp2"}} {
		f.terminate(tc.dead)
		o := f.worker(nil)
		if o.Claim.Op.Intent["target_box"] != tc.next || !slices.Contains(o.Claim.Lost, tc.dead) {
			t.Fatalf("replacement of %s: %+v", tc.dead, o.Claim.Op.Intent)
		}
	}
	f.terminate("sp2")
	o := f.worker(nil)
	if o.Claim.Op.Journal["stuck"] == "" {
		t.Fatalf("a third replacement must stop the operation: %+v", o.Claim.Op.Journal)
	}
	before := o.Claim.Gen
	if o = f.worker(nil); o.Claim.Gen != before {
		t.Fatal("a worker moved a stuck operation")
	}
}

func TestWorkerFailsAProbePastItsDeadline(t *testing.T) {
	f := newFixture(t)
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.ack("src")
	f.ack("dst")
	f.worker(nil)
	h := f.claim().Claim.Holder
	f.participant(hostclaim.JournalRelease(f.claim().Claim.Op.ID, hostclaim.Release{ReleasedBy: "src", Enrollment: enrollment("src"), Generation: h.Generation, Session: h.Session, FinalTXID: 40, ManifestSeq: 7, Receipt: "r", ReceiptSHA256: strings.Repeat("d", 64)}))
	f.worker(nil)
	f.worker(nil)
	f.worker(nil)
	f.installAndProbe("dst")
	f.now = f.now.Add(ProbeDeadline + time.Second)
	if o := f.worker(nil); o.Claim.Op.Phase != hostclaim.PhaseProbeFailed {
		t.Fatalf("phase %s", o.Claim.Op.Phase)
	}
	f.worker(ErrNotYet) // the failed target has not released
}

func TestWorkerRefusesWhenItIsNotAnActiveWorker(t *testing.T) {
	f := newFixture(t)
	b := f.roster.Boxes["wrk"]
	b.Region = "uk"
	f.roster.Boxes["wrk"] = b
	f.roster.Revision++
	f.writeRoster()
	before := f.claim().ETag
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); !errors.Is(err, ErrNotWorker) {
		t.Fatalf("start: %v", err)
	}
	if f.claim().ETag != before {
		t.Fatal("a refused start wrote the claim")
	}
}

func TestWorkerStartRefusesAnUpdateReservedForAParticipant(t *testing.T) {
	f := newFixture(t)
	f.roster.Activations["upd-1"] = hostactors.Reservation{ID: "upd-1", FloorSHA256: strings.Repeat("f", 64),
		Actors: map[string]string{"box:dst": enrollment("dst")}, Releases: map[string]hostactors.Report{"box:dst": {Enrollment: enrollment("dst")}}}
	f.roster.Revision++
	f.writeRoster()
	before := f.claim().ETag
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err == nil {
		t.Fatal("started while an executable update is reserved for the target (H14)")
	}
	if f.claim().ETag != before {
		t.Fatal("a refused start wrote the claim")
	}
}

func TestWorkerTreatsAnUnreadableFenceAsAnErrorNeverAsNoFence(t *testing.T) {
	f := newFixture(t)
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.ack("src")
	f.ack("dst")
	if _, err := f.s.Put(context.Background(), hostfence.FenceKey(enrollment("src")), []byte("{"), ""); err != nil {
		t.Fatal(err)
	}
	before := f.claim().ETag
	if _, err := f.w.Step(context.Background(), host); err == nil || errors.Is(err, ErrNotYet) {
		t.Fatalf("an unreadable fence let the drain proceed: %v", err)
	}
	if f.claim().ETag != before {
		t.Fatal("the claim moved")
	}
}

func TestWorkerRefusesToJournalAPinAfterTheLeaseIsLost(t *testing.T) {
	f := newFixture(t)
	f.terminate("src")
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonFailover, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.ack("dst")
	f.worker(nil) // pinning
	f.loseLease = true
	o := f.worker(ErrNotYet)
	if o.Claim.Op.Journal["pin"] != "" {
		t.Fatal("a pin was journaled after its lease was lost: a park could have retired its versions")
	}
}

func TestWorkerStartRefusesAnIneligibleTargetAndANonRelocatableHost(t *testing.T) {
	f := newFixture(t)
	before := f.claim().ETag
	f.ineligible["dst"] = true
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err == nil {
		t.Fatal("started on a target the eligible set does not hold")
	}
	f.ineligible["dst"] = false
	shape := errors.New("unit-backed route")
	f.w.Relocatable = func(context.Context, hostclaim.Observed) error { return shape }
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); !errors.Is(err, shape) {
		t.Fatalf("started a non-relocatable host: %v", err)
	}
	if f.claim().ETag != before {
		t.Fatal("a refused start wrote the claim")
	}
}

func TestWorkerRefusesToDrainAHostThatNeverHadAWriter(t *testing.T) {
	f := newFixture(t)
	// A second host created on src and never woken: session 0.
	ctx := context.Background()
	const quiet = "quiet.bab.oncarlos.com"
	nh := hostclaim.NewHolder{Family: "instance", Key: "apps/bab/jam/instances/" + quiet + ".json", Account: "bab", App: "jam", Host: quiet, Region: "ie", RecordRegion: "ie", CreatedAt: time.Date(2026, 10, 4, 1, 0, 0, 0, time.UTC)}
	body := []byte(`{"host":"` + quiet + `","account":"bab","app":"jam","region":"ie","created_at":"2026-10-04T01:00:00Z"}`)
	o, err := hostclaim.Read(ctx, f.s, quiet)
	if err != nil {
		t.Fatal(err)
	}
	o = f.step(o, hostclaim.BeginCreateOn(nh, body, "c2", "console", f.now, hostclaim.ExecutorSelection{Box: "src", Enrollment: enrollment("src")}))
	f.step(o, hostclaim.CompleteCreate("c2", "src"))
	if _, err := f.w.Start(ctx, quiet, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); !errors.Is(err, ErrRefused) {
		t.Fatalf("drained a never-woken host: %v", err)
	}
	f.terminate("src")
	if _, err := f.w.Start(ctx, quiet, Request{Reason: hostclaim.ReasonFailover, Source: "src", Target: "dst"}); err != nil {
		t.Fatalf("a failover of a never-woken host: %v", err)
	}
}

func TestWorkerMarksALiveTargetsThirdReplacementStuck(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	// Two terminated targets use the replacements; the third target is
	// alive but fails its probe, and its release names a fourth box: stuck.
	for _, dead := range []string{"dst", "spa"} {
		f.terminate(dead)
		f.worker(nil)
	}
	f.ack("src")
	f.ack("sp2")
	f.worker(nil) // releasing
	h := f.claim().Claim.Holder
	id := f.claim().Claim.Op.ID
	f.participant(hostclaim.JournalRelease(id, hostclaim.Release{ReleasedBy: "src", Enrollment: enrollment("src"), Generation: h.Generation, Session: h.Session, FinalTXID: 40, ManifestSeq: 7, Receipt: "r", ReceiptSHA256: strings.Repeat("d", 64)}))
	f.worker(nil) // pinning
	f.worker(nil) // pin
	f.worker(nil) // installing on sp2
	f.installAndProbe("sp2")
	f.now = f.now.Add(ProbeDeadline + time.Second)
	if o := f.worker(nil); o.Claim.Op.Phase != hostclaim.PhaseProbeFailed {
		t.Fatalf("phase %s", o.Claim.Op.Phase)
	}
	h = f.claim().Claim.Holder
	f.participant(hostclaim.JournalRelease(id, hostclaim.Release{ReleasedBy: "sp2", Enrollment: enrollment("sp2"), Generation: h.Generation, Session: h.Session, FinalTXID: 41, ManifestSeq: 7, Receipt: "r2", ReceiptSHA256: strings.Repeat("d", 64)}))
	if o := f.worker(nil); o.Claim.Op.Journal["stuck"] == "" || o.Claim.Op.Phase != hostclaim.PhaseProbeFailed {
		t.Fatalf("a live target's third replacement must stop the operation: %+v", o.Claim.Op)
	}
}

func TestWorkerMarksExhaustionStuckBeforeLookingForASpare(t *testing.T) {
	// Two replacements used; no box is eligible for a third. The
	// operation is stuck at once, not retried forever on "no eligible box".
	f := newFixture(t)
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	for _, dead := range []string{"dst", "spa"} {
		f.terminate(dead)
		f.worker(nil)
	}
	f.w.Choose = func(context.Context, hostclaim.Observed, []string) (hostclaim.Target, error) {
		return hostclaim.Target{}, errors.New("no eligible box")
	}
	f.terminate("sp2")
	if o := f.worker(nil); o.Claim.Op.Journal["stuck"] == "" {
		t.Fatalf("exhaustion with no spare was not stuck: %+v", o.Claim.Op.Journal)
	}
}

// Final review: a malformed replacements count is an error, never 0. The
// worker refuses before it looks for a spare, and the claim is unchanged.
func TestWorkerRefusesAMalformedReplacementsCount(t *testing.T) {
	f := newFixture(t)
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.participant(func(c *hostclaim.Claim) error {
		if c.Op.Journal == nil {
			c.Op.Journal = map[string]string{}
		}
		c.Op.Journal["replacements"] = "two"
		return nil
	})
	chose := 0
	f.w.Choose = func(context.Context, hostclaim.Observed, []string) (hostclaim.Target, error) {
		chose++
		return hostclaim.Target{}, errors.New("no eligible box")
	}
	f.now = f.now.Add(ReleaseDeadline + time.Minute)
	f.terminate("dst")
	before := f.claim()
	if _, err := f.w.Step(context.Background(), host); !errors.Is(err, hostclaim.ErrRelocation) {
		t.Fatalf("step over a malformed count: %v", err)
	}
	if after := f.claim(); after.ETag != before.ETag || chose != 0 {
		t.Fatalf("the claim moved (%v) or a spare was looked for (%d)", after.ETag != before.ETag, chose)
	}
}

func TestWorkerFencesAnExhaustedTargetThatDiedAfterItsLocalInstall(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	for _, dead := range []string{"dst", "spa"} {
		f.terminate(dead)
		f.worker(nil)
	}
	f.ack("src")
	f.ack("sp2")
	f.worker(nil) // releasing
	h := f.claim().Claim.Holder
	id := f.claim().Claim.Op.ID
	f.participant(hostclaim.JournalRelease(id, hostclaim.Release{ReleasedBy: "src", Enrollment: enrollment("src"), Generation: h.Generation, Session: h.Session, FinalTXID: 40, ManifestSeq: 7, Receipt: "r", ReceiptSHA256: strings.Repeat("d", 64)}))
	f.worker(nil) // pinning
	f.worker(nil) // pin
	f.worker(nil) // installing on sp2
	c := f.claim().Claim
	f.participant(func(c *hostclaim.Claim) error { c.Op.Journal["test.built"] = c.Op.Journal["prepared"]; return nil })
	f.worker(nil) // installed
	var n uint64
	_ = json.Unmarshal([]byte(f.claim().Claim.Op.Journal["install_stamp"]), &n)
	f.participant(hostclaim.RecordLocalInstall(c.Op.ID, hostclaim.LocalInstall{Box: "sp2", Enrollment: enrollment("sp2"), InstallStamp: n, FilesManifestVersion: 1, JournalSHA256: strings.Repeat("d", 64)}))
	f.terminate("sp2") // dead between installed and its probe
	o := f.worker(nil)
	if o.Claim.Op.Journal["stuck"] == "" || o.Claim.Op.Phase != hostclaim.PhasePinning || o.Claim.Op.Exec != "none" || !slices.Contains(o.Claim.Lost, "sp2") {
		t.Fatalf("an exhausted dead target was not fenced into a stuck pinning: %+v", o.Claim.Op)
	}
	before := o.Claim.Gen
	if o = f.worker(nil); o.Claim.Gen != before {
		t.Fatal("a worker moved a stuck operation")
	}
}

func TestWorkerMarksAnOverdueReleaseStuck(t *testing.T) {
	f := newFixture(t)
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.ack("src")
	f.ack("dst")
	f.worker(nil) // releasing
	f.now = f.now.Add(ReleaseDeadline)
	f.worker(ErrNotYet) // at the deadline: still waiting
	f.now = f.now.Add(time.Second)
	o := f.worker(nil)
	if o.Claim.Op.Journal["stuck"] == "" || o.Claim.Op.Phase != hostclaim.PhaseReleasing || o.Claim.Op.Exec != "src" {
		t.Fatalf("a source that never released must leave the operation stuck on the source: %+v", o.Claim.Op)
	}
}

// Final review Minor 3 (Task 7's ruling): a source removed from the roster
// makes every pass refuse at its fence read. The release deadline is
// checked before that refusal stands, so the operation goes stuck at the
// deadline, released or not, instead of refusing for ever.
func TestWorkerMarksARosterRemovedSourceStuckAtTheReleaseDeadline(t *testing.T) {
	for _, journaled := range []bool{false, true} {
		t.Run(fmt.Sprintf("release journaled %v", journaled), func(t *testing.T) {
			f := newFixture(t)
			if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
				t.Fatal(err)
			}
			f.ack("src")
			f.ack("dst")
			f.worker(nil) // releasing
			if journaled {
				h, id := f.claim().Claim.Holder, f.claim().Claim.Op.ID
				f.participant(hostclaim.JournalRelease(id, hostclaim.Release{ReleasedBy: "src", Enrollment: enrollment("src"), Generation: h.Generation, Session: h.Session, FinalTXID: 40, ManifestSeq: 7, Receipt: "r", ReceiptSHA256: strings.Repeat("d", 64)}))
			}
			delete(f.roster.Boxes, "src")
			f.roster.Revision++
			f.writeRoster()
			f.now = f.now.Add(ReleaseDeadline)
			if o := f.worker(ErrRefused); o.Claim.Op.Journal["stuck"] != "" {
				t.Fatal("stuck before the deadline")
			}
			f.now = f.now.Add(time.Second)
			o := f.worker(nil)
			if o.Claim.Op.Journal["stuck"] == "" || o.Claim.Op.Phase != hostclaim.PhaseReleasing || o.Claim.Op.Exec != "src" {
				t.Fatalf("a roster-removed source must leave the operation stuck at the release deadline: %+v", o.Claim.Op)
			}
		})
	}
	// Outside releasing and probe-failed there is no release deadline: the
	// refusal stands.
	f := newFixture(t)
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	delete(f.roster.Boxes, "src")
	f.roster.Revision++
	f.writeRoster()
	f.now = f.now.Add(ReleaseDeadline + time.Hour)
	if o := f.worker(ErrRefused); o.Claim.Op.Journal["stuck"] != "" || o.Claim.Op.Phase != hostclaim.PhaseStarting {
		t.Fatalf("starting: %+v", o.Claim.Op)
	}
}

// Round 5 finding 1: a spare that owes an older local retirement for the
// host is never offered to the chooser; the worker replaces the dead
// target with a clean spare (the claim refuses the other in its CAS).
func TestWorkerNeverReplacesATargetWithABoxOwingALocalRetirement(t *testing.T) {
	f := newFixture(t)
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.participant(func(c *hostclaim.Claim) error {
		c.Obligations = append(c.Obligations, hostclaim.Obligation{ID: "old", Op: "old-op", Kind: "park-local", Box: "spa", Retirement: "r", Owner: "box:spa"})
		return nil
	})
	f.terminate("dst")
	o := f.worker(nil)
	if o.Claim.Op.Intent["target_box"] != "sp2" || slices.Contains(o.Claim.Op.Participants, "spa") {
		t.Fatalf("replacement: %+v participants %v", o.Claim.Op.Intent, o.Claim.Op.Participants)
	}
}

// Two-box model finding F2: a pin that cannot show the platform files
// never existed (StorePinner's ErrFilesUnevidenced) stops the operation
// for an operator instead of retrying or pinning empty.
func TestWorkerMarksAnUnevidencedFilesPinStuck(t *testing.T) {
	f := newFixture(t)
	if _, err := f.w.Start(context.Background(), host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.ack("src")
	f.ack("dst")
	f.worker(nil) // releasing
	h := f.claim().Claim.Holder
	f.participant(hostclaim.JournalRelease(f.claim().Claim.Op.ID, hostclaim.Release{ReleasedBy: "src", Enrollment: enrollment("src"), Generation: h.Generation, Session: h.Session, FinalTXID: 40, ManifestSeq: 7, Receipt: "r", ReceiptSHA256: strings.Repeat("d", 64)}))
	f.worker(nil) // pinning
	f.pinErr = fmt.Errorf("%w: test", ErrFilesUnevidenced)
	if o := f.worker(nil); o.Claim.Op.Journal["stuck"] == "" || o.Claim.Op.Journal["pin"] != "" {
		t.Fatalf("an unevidenced files pin: %+v", o.Claim.Op)
	}
}

// Two-box model finding F1: a drain's target fails its probe and
// releases; with no spare (two boxes: the source is excluded) the worker
// waits, then, ReleaseDeadline after the target failed, marks the
// operation stuck for an operator.
func TestWorkerBoundsAProbeFailedWithNoSpare(t *testing.T) {
	for _, terminated := range []bool{false, true} {
		t.Run(fmt.Sprintf("target terminated after its release %v", terminated), func(t *testing.T) { boundsAProbeFailed(t, terminated) })
	}
}

func boundsAProbeFailed(t *testing.T, terminated bool) {
	f := newFixture(t)
	ctx := context.Background()
	if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); err != nil {
		t.Fatal(err)
	}
	f.ack("src")
	f.ack("dst")
	f.worker(nil) // releasing
	h := f.claim().Claim.Holder
	id := f.claim().Claim.Op.ID
	f.participant(hostclaim.JournalRelease(id, hostclaim.Release{ReleasedBy: "src", Enrollment: enrollment("src"), Generation: h.Generation, Session: h.Session, FinalTXID: 40, ManifestSeq: 7, Receipt: "r", ReceiptSHA256: strings.Repeat("d", 64)}))
	f.worker(nil) // pinning
	f.worker(nil) // pin
	f.worker(nil) // installing on dst
	f.installAndProbe("dst")
	f.now = f.now.Add(ProbeDeadline + time.Second)
	if o := f.worker(nil); o.Claim.Op.Phase != hostclaim.PhaseProbeFailed {
		t.Fatalf("phase %s", o.Claim.Op.Phase)
	}
	h = f.claim().Claim.Holder
	f.participant(hostclaim.JournalRelease(id, hostclaim.Release{ReleasedBy: "dst", Enrollment: enrollment("dst"), Generation: h.Generation, Session: h.Session, FinalTXID: 41, ManifestSeq: 7, Receipt: "r2", ReceiptSHA256: strings.Repeat("d", 64)}))
	noSpare := errors.New("no eligible box")
	f.w.Choose = func(context.Context, hostclaim.Observed, []string) (hostclaim.Target, error) {
		return hostclaim.Target{}, noSpare
	}
	if _, err := f.w.Step(ctx, host); !errors.Is(err, noSpare) || f.claim().Claim.Op.Journal["stuck"] != "" {
		t.Fatalf("before the deadline: %v %+v", err, f.claim().Claim.Op.Journal)
	}
	if terminated {
		// Round 17 finding 2: the released target is terminated. Its
		// fence goes to the replacement path first; with no spare that
		// path is bounded too, and consumes the fence as it stops.
		f.terminate("dst")
		if _, err := f.w.Step(ctx, host); !errors.Is(err, noSpare) || f.claim().Claim.Op.Journal["stuck"] != "" {
			t.Fatalf("a dead target, before the deadline: %v %+v", err, f.claim().Claim.Op.Journal)
		}
	}
	f.now = f.now.Add(ReleaseDeadline + time.Second)
	o := f.worker(nil)
	if o.Claim.Op.Journal["stuck"] == "" {
		t.Fatalf("no spare after the deadline: %+v", o.Claim.Op)
	}
	if terminated && (!slices.Contains(o.Claim.Lost, "dst") || o.Claim.Op.Journal["fence.dst"] == "" || o.Claim.Op.Exec != "none") {
		t.Fatalf("the dead target's fence was not consumed: %+v lost %v", o.Claim.Op, o.Claim.Lost)
	}
	if !terminated && o.Claim.Op.Phase != hostclaim.PhaseProbeFailed {
		t.Fatalf("a live failed target: %+v", o.Claim.Op)
	}
}

// preFlip is the moves door's durable pre-flip decision as
// ConvertMovingToRelocating reads it: the record is still in ie.
type preFlip struct{}

func (preFlip) CheckMovingBeforeFlip(context.Context, hostclaim.Observed, string, hostclaim.FenceRef) (string, error) {
	return "ie", nil
}

// convertedMove begins an admitted move of host from src to "far", a box
// of another region that is not in this fixture's roster, terminates src
// (observed ten seconds before f.now), and converts the move to
// relocating as the moves door would. farAcks says whether the move's
// barrier had heard from far before the source died.
func convertedMove(f *fixture, farAcks bool) hostclaim.Observed {
	f.t.Helper()
	ctx := context.Background()
	far := strings.Repeat("9", 32) // the move target's enrollment
	f.step(f.claim(), hostclaim.BeginAdmittedMove("mv1", "member", "src", "far", "uk", f.now,
		hostclaim.MoveAdmission{AppID: "app", AdmissionID: "mv1", SourceEnrollment: enrollment("src"), TargetEnrollment: far}))
	f.ack("src")
	if farAcks {
		f.participant(hostclaim.AcknowledgeExecution("far", hostclaim.ExecutionAcknowledgement{Op: "mv1", Enrollment: far, BootID: "boot", ControllerID: "ctl", LeaseETag: "lease", Expires: f.now.Add(time.Hour)}))
	}
	f.terminate("src")
	f.now = f.now.Add(-time.Minute + 10*time.Second) // ten seconds after the observation
	ro, err := f.w.Directory.Read(ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	ref, _, err := f.w.fence(ctx, ro, "src")
	if err != nil || ref == nil {
		f.t.Fatalf("fence: %v %v", ref, err)
	}
	o, err := hostclaim.ConvertMovingToRelocating(ctx, f.s, f.claim(), "mv1", *ref, f.w.Fences, preFlip{})
	if err != nil {
		f.t.Fatal(err)
	}
	if o.Claim.Op.Journal["fence.src"] == "" || o.Claim.Op.Journal["fence.src.observed_at"] != "" || slices.Contains(o.Claim.Lost, "src") || !slices.Contains(o.Claim.Op.Participants, "far") {
		f.t.Fatalf("not the converted shape this test is about: %+v lost %v", o.Claim.Op, o.Claim.Lost)
	}
	return o
}

// Task 1's fix: a move converted to relocating binds fence.<source> with
// no observation time, and JournalPin refuses until FenceSource has
// consumed it. The worker reads the converted source as not yet lost, so
// its first CAS is FenceSource; the pin then waits FailoverPinDelay past
// the fence's observed_at, under the location lease. Task 5 fix round 1:
// the move's own target leaves the barrier when the same-region target is
// named, so one that never acknowledged (or died) holds nothing up.
func TestWorkerFencesAConvertedMovesSourceBeforeItPins(t *testing.T) {
	for _, farAcks := range []bool{true, false} {
		t.Run(fmt.Sprintf("the move target acknowledged %v", farAcks), func(t *testing.T) {
			f := newFixture(t)
			convertedMove(f, farAcks)
			o := f.worker(nil)
			if o.Claim.Op.Journal["fence.src.observed_at"] == "" || !slices.Contains(o.Claim.Lost, "src") || o.Claim.Op.Phase != hostclaim.PhasePinning || o.Claim.Op.Journal["pin"] != "" {
				t.Fatalf("the worker's first CAS on a converted move is FenceSource: %+v lost %v", o.Claim.Op, o.Claim.Lost)
			}
			if o = f.worker(nil); o.Claim.Op.Intent["target_box"] != "dst" || !slices.Equal(o.Claim.Op.Participants, []string{"dst"}) {
				t.Fatalf("the converted move names its same-region target alone: %+v", o.Claim.Op)
			}
			f.worker(ErrNotYet) // inside the 30-second hold
			if len(f.leases) != 0 {
				t.Fatalf("a lease was taken inside the hold: %v", f.leases)
			}
			f.now = f.now.Add(20 * time.Second)
			if o = f.worker(nil); o.Claim.Op.Journal["pin"] == "" {
				t.Fatal("not pinned at observation plus thirty seconds")
			}
			if want := []string{"acquire", "pin", "release"}; !slices.Equal(f.leases, want) {
				t.Fatalf("the pin was not selected and journaled under the location lease: %v", f.leases)
			}
			f.worker(ErrNotYet) // the named target has not acknowledged
			f.ack("dst")
			if o = f.worker(nil); o.Claim.Op.Phase != hostclaim.PhaseInstalling || o.Claim.Op.Exec != "dst" {
				t.Fatalf("installing: %+v", o.Claim.Op)
			}
		})
	}
}

// Task 5 fix round 1, absence is never evidence: a converted move's
// fence.<source> is bound in the journal, so a fence object that is no
// longer there is an error, never "not fenced". The worker refuses the
// pass: it names no target and never calls the pinner.
func TestWorkerRefusesAConvertedMoveWhoseBoundFenceIsMissing(t *testing.T) {
	f := newFixture(t)
	convertedMove(f, false)
	if err := f.s.Delete(context.Background(), hostfence.FenceKey(enrollment("src"))); err != nil {
		t.Fatal(err)
	}
	before := f.claim().ETag
	for range 3 {
		f.now = f.now.Add(time.Minute)
		if _, err := f.w.Step(context.Background(), host); err == nil || errors.Is(err, ErrNotYet) {
			t.Fatalf("a missing bound fence read as no fence: %v", err)
		}
	}
	if o := f.claim(); o.ETag != before || o.Claim.Op.Intent["target_box"] != "" || len(f.leases) != 0 {
		t.Fatalf("the worker acted on a missing fence: %+v leases %v", o.Claim.Op, f.leases)
	}
}

// committedGuard is moves' record for the landing: committed, from uk
// (the move's source region) to ie, this worker's region.
type committedGuard struct{ op string }

func (g committedGuard) CheckLandingCommitted(_ context.Context, o hostclaim.Observed, id string) (hostclaim.CommittedLanding, error) {
	if id != g.op || o.Claim.Op.ID != g.op {
		return hostclaim.CommittedLanding{}, hostclaim.ErrWrongState
	}
	h := o.Claim.Holder
	at := time.Date(2026, 10, 7, 8, 0, 0, 0, time.UTC)
	return hostclaim.CommittedLanding{FromRegion: "uk", ToRegion: "ie",
		SourceScope:  hostclaim.ParkScope{Location: h.Location, Incarnation: h.Incarnation, EvidenceAt: at, RequestLimit: 120 * time.Second},
		StagingScope: hostclaim.ParkScope{Location: "moves/" + host + "/" + g.op, Incarnation: h.Incarnation, EvidenceAt: at, RequestLimit: 120 * time.Second}}, nil
}

// convertedLanding drives the host through an admitted move from src (in
// uk, for the move) to dst through the claim's own transitions to a probed
// landing, terminates dst, and converts it with ConvertCommittedLanding:
// the claim the worker then finds is the conversion's real output.
func (f *fixture) convertedLanding() hostclaim.Observed {
	f.t.Helper()
	ctx := context.Background()
	const id = "mv_abcdefghijklmnopqrstuvwxyz"
	o := f.claim()
	o = f.step(o, hostclaim.BeginAdmittedMove(id, "ops", "src", "dst", "ie", f.now, hostclaim.MoveAdmission{AppID: "app-canonical", AdmissionID: id, SourceEnrollment: enrollment("src"), TargetEnrollment: enrollment("dst")}))
	o = f.step(o, hostclaim.ExecToNone(id, "src", "moves/"+host+"/"+id+"/stopped-source.json", hostclaim.JournalEvidenceSource))
	o = f.step(o, hostclaim.SetJournal(id, map[string]string{hostclaim.JournalSeal: `{"n":7}`, hostclaim.JournalCutSession: "1"}))
	o = f.step(o, hostclaim.SetMovePhase(id, hostclaim.KindMoving, hostclaim.PhaseMoving, hostclaim.PhaseSealed))
	o = f.step(o, hostclaim.Flip(id, "dst", o.Claim.Holder.Stamp, o.Claim.Holder.Generation))
	for _, p := range [][2]string{{"checking", "parking"}, {"parking", "building"}, {"building", "published"}, {"published", "local"}, {"local", "configured"}, {"configured", "restored"}, {"restored", "probing"}, {"probing", "probed"}} {
		o = f.step(o, hostclaim.SetMovePhase(id, hostclaim.KindLanding, p[0], p[1]))
	}
	// The probe's cold admission on dst (claim rev 6.9): its generation is
	// holder.generation and dst the writer.
	o = f.step(o, func(c *hostclaim.Claim) error {
		h := c.Holder
		h.Session++
		h.Admissions = append(h.Admissions, hostclaim.AdmissionRecord{Region: "ie", PredecessorRegion: "uk", Session: h.Session, Box: "dst", Generation: "gen-landed", Predecessor: h.Generation, Mode: "cold", Coverage: "sealed"})
		h.Generation, h.WriterBox = "gen-landed", "dst"
		return nil
	})
	f.terminate("dst")
	enr := enrollment("dst")
	raw, _, err := f.s.Get(ctx, hostfence.FenceKey(enr))
	if err != nil {
		f.t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	ref := hostclaim.FenceRef{Enrollment: enr, Key: hostfence.FenceKey(enr), SHA256: hex.EncodeToString(sum[:])}
	n := 0
	out, err := hostclaim.ConvertCommittedLanding(ctx, f.s, o, id, "dst", ref, f.w.Fences, committedGuard{op: id}, nil, func() string { n++; return fmt.Sprintf("mv-chore-%d", n) })
	if err != nil {
		f.t.Fatal(err)
	}
	return out
}

// J3: a committed landing converted to a failover (ConvertCommittedLanding)
// starts with no target. The worker names one in starting; it acknowledges
// before PinFailover, and the pin is selected after that, as an initial
// failover's is; installing then copies the pin's release (R9). The move's
// cleanup obligations ride through untouched.
func TestWorkerNamesAConvertedLandingsTargetBeforeItsPin(t *testing.T) {
	f := newFixture(t)
	converted := f.convertedLanding()
	c := converted.Claim
	if c.Op.Kind != hostclaim.KindRelocating || c.Op.Phase != hostclaim.PhaseStarting || c.Op.Exec != "none" || c.Op.Intent["source_box"] != "dst" ||
		c.Op.Intent["move_source_box"] != "src" || c.Op.Journal["conversion"] != "committed-landing" || len(c.Op.Participants) != 0 || len(c.Obligations) == 0 {
		t.Fatalf("not the conversion's output: %+v obligations %d", c.Op, len(c.Obligations))
	}
	chores, _ := json.Marshal(c.Obligations)
	o := f.worker(nil)
	if o.Claim.Op.Phase != hostclaim.PhaseStarting || o.Claim.Op.Intent["target_box"] != "spa" || !slices.Equal(o.Claim.Op.Participants, []string{"spa"}) || o.Claim.Op.Journal["pin"] != "" {
		t.Fatalf("named in starting: %+v", o.Claim.Op)
	}
	f.worker(ErrNotYet) // the target has not acknowledged: no pin yet
	f.ack("spa")
	if o = f.worker(nil); o.Claim.Op.Phase != hostclaim.PhasePinning {
		t.Fatalf("phase %s", o.Claim.Op.Phase)
	}
	if o = f.worker(nil); o.Claim.Op.Journal["pin"] == "" {
		t.Fatal("not pinned")
	}
	if o = f.worker(nil); o.Claim.Op.Phase != hostclaim.PhaseInstalling || o.Claim.Op.Exec != "spa" || o.Claim.Op.Journal["install_release"] != "v1.4.2" {
		t.Fatalf("installing: %+v", o.Claim.Op)
	}
	if after, _ := json.Marshal(o.Claim.Obligations); string(after) != string(chores) {
		t.Fatalf("the failover changed an obligation:\n%s\n%s", after, chores)
	}
}

// Main's home-region parks: a worker in the home holds the box's verified
// home binding. It starts a relocation under it (the op's "home_region",
// which lets the claim see the home's chores under park.HomeRegion too),
// and only when the signed roster designates that home and the worker's
// region is it.
func TestWorkerStartsUnderItsHomeBinding(t *testing.T) {
	ctx := context.Background()
	t.Run("designated", func(t *testing.T) {
		f := newFixture(t)
		f.roster.HomeRegion = "ie"
		f.writeRoster()
		f.w.HomeRegion = "ie"
		o, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"})
		if err != nil {
			t.Fatal(err)
		}
		if o.Claim.Op.Intent["home_region"] != "ie" || o.Claim.Op.Intent["region"] != "ie" {
			t.Fatalf("intent %v", o.Claim.Op.Intent)
		}
	})
	t.Run("not designated", func(t *testing.T) {
		f := newFixture(t)
		f.w.HomeRegion = "ie"
		before := f.claim()
		if _, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"}); !errors.Is(err, ErrNotWorker) {
			t.Fatalf("got %v", err)
		}
		if after := f.claim(); after.ETag != before.ETag {
			t.Fatal("a refused start wrote the claim")
		}
	})
	t.Run("an op bound to another home is not stepped", func(t *testing.T) {
		f := newFixture(t)
		o, err := f.w.Start(ctx, host, Request{Reason: hostclaim.ReasonDrain, Source: "src", Target: "dst"})
		if err != nil {
			t.Fatal(err)
		}
		f.ack("src")
		f.ack("dst")
		o, err = hostclaim.Update(ctx, f.s, f.claim(), func(c *hostclaim.Claim) error {
			c.Op.Intent["home_region"] = "uk"
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.w.Step(ctx, host); !errors.Is(err, park.ErrUnsafe) {
			t.Fatalf("got %v", err)
		}
		if after := f.claim(); after.ETag != o.ETag {
			t.Fatal("the step wrote the claim")
		}
	})
}
