package console

import (
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// The copy unhealthy rule's one function (app alerts addendum §3.3) and the
// one builder of its evidence. Boxes r10r/b1 (where the copy runs) and the
// root hubs hub-a and hub-b; the app shop of account tst.

var copyTestNow = time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)

const copyTestN = 5 * time.Minute

var copyTestID = copyID{Account: "tst", App: "shop", Host: "shop.example.com", Fleet: "r10r", Box: "b1"}

// copyAt is a copy of copyTestID in state, healthy or not, not running for
// nrf seconds.
func copyAt(state string, healthy bool, nrf int64) replicas.Copy {
	return replicas.Copy{
		Host: copyTestID.Host, Account: copyTestID.Account, App: copyTestID.App,
		Fleet: copyTestID.Fleet, Box: copyTestID.Box, Incarnation: "inc-1",
		State: state, Healthy: healthy, NotRunningFor: nrf,
	}
}

// heartbeat is a root heartbeat labelled label, written at generated, whose
// copy sample was taken at sampled (nil: none written) and is complete or
// not, listing copies.
func heartbeat(label string, generated time.Time, sampled *time.Time, complete bool, copies ...replicas.Copy) status.Box {
	m := &status.BoxMetrics{ReplicaCopiesSampledAt: sampled, ReplicaCopiesComplete: complete}
	if len(copies) > 0 {
		m.ReplicaCopies = map[string][]replicas.Copy{}
		for _, c := range copies {
			m.ReplicaCopies[c.Host] = append(m.ReplicaCopies[c.Host], c)
		}
	}
	return status.Box{Label: label, GeneratedAt: generated, Metrics: m}
}

func timeAt(t time.Time) *time.Time { return &t }

// reportersOf runs copyReporters over decoded, with every decoded label and
// extra labels listed.
func reportersOf(decoded []status.Box, extra ...string) (map[string]hubReport, map[copyID]copyListers, map[copyID]copyReading) {
	listed := map[string]bool{}
	for _, b := range decoded {
		listed[b.Label] = true
	}
	for _, l := range extra {
		listed[l] = true
	}
	return copyReporters(listed, decoded, copyTestNow)
}

// judge is copySignal for copyTestID from what copyReporters makes of
// decoded.
func judge(listing *copyListing, firing bool, decoded []status.Box, extra ...string) copyVerdict {
	hubs, listers, readings := reportersOf(decoded, extra...)
	var reading *copyReading
	if r, ok := readings[copyTestID]; ok {
		reading = &r
	}
	return copySignal(listing, firing, listers[copyTestID].Count, reading, hubs, copyTestN)
}

// moveListing applies one pass's sightings to the listing as the engine
// stores it: through copyListingUpdate, then through the column's
// conversion, as a console restart would read it back.
func moveListing(t *testing.T, prev *copyListing, decoded []status.Box, extra ...string) *copyListing {
	t.Helper()
	hubs, listers, _ := reportersOf(decoded, extra...)
	next, write := copyListingUpdate(prev, copyTestID, listers[copyTestID], hubs)
	if !write {
		return prev
	}
	next.SampledAt = copySampledTime(copySampledAt(next.SampledAt))
	return &next
}

func wantVerdict(t *testing.T, what string, got, want copyVerdict) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: verdict %s, want %s", what, got, want)
	}
}

func TestCopyReportersCountsAnyFreshHeartbeat(t *testing.T) {
	sampled := copyTestNow.Add(-time.Minute)
	// hub-a reads the copy down past N in a complete sample. g-old is a
	// fresh heartbeat of a departed group member, a row activeStatusRows
	// would drop; it still lists the copy, so the copy is not judged.
	decoded := []status.Box{
		heartbeat("hub-a", sampled, timeAt(sampled), true, copyAt("down", false, 1200)),
		heartbeat("g-old", sampled, timeAt(sampled), false, copyAt("down", false, 60)),
	}
	hubs, listers, readings := reportersOf(decoded)
	if got := listers[copyTestID].Count; got != 2 {
		t.Fatalf("listers = %d, want 2", got)
	}
	if _, ok := readings[copyTestID]; ok {
		t.Fatalf("reading made for a copy two hubs list")
	}
	if !hubs["g-old"].Fresh || hubs["g-old"].Complete || !hubs["g-old"].Listed[copyTestID] {
		t.Fatalf("g-old = %+v, want fresh, incomplete, listing the copy", hubs["g-old"])
	}
	if !hubs["hub-a"].Fresh || !hubs["hub-a"].Complete || !hubs["hub-a"].SampledAt.Equal(sampled) {
		t.Fatalf("hub-a = %+v, want fresh, complete, sampled %v", hubs["hub-a"], sampled)
	}
	wantVerdict(t, "two hubs", judge(nil, false, decoded), copyKeep)
}

func TestCopyReportersUnreadListed(t *testing.T) {
	decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true)}
	hubs, _, _ := reportersOf(decoded, "hub-b")
	b, ok := hubs["hub-b"]
	if !ok {
		t.Fatalf("listed, unread hub-b has no report")
	}
	if b.Fresh || b.Complete {
		t.Fatalf("hub-b = %+v, want not fresh", b)
	}
	if !hubs["hub-a"].Fresh {
		t.Fatalf("hub-a = %+v, want fresh", hubs["hub-a"])
	}
}

func TestCopyReportersReadings(t *testing.T) {
	sampled := copyTestNow.Add(-2 * time.Minute)
	stale := copyTestNow.Add(-16 * time.Minute)

	// One fresh complete hub: a reading, from that hub, at its sample time.
	hubs, listers, readings := reportersOf([]status.Box{heartbeat("hub-a", sampled, timeAt(sampled), true, copyAt("down", false, 400))})
	r, ok := readings[copyTestID]
	if !ok || r.Hub != "hub-a" || !r.SampledAt.Equal(sampled) || r.Copy.State != "down" || r.Copy.NotRunningFor != 400 {
		t.Fatalf("reading = %+v, %v; want hub-a's down 400 s at %v", r, ok, sampled)
	}
	if l := listers[copyTestID]; l.Count != 1 || l.Hub != "hub-a" || l.Incarnation != "inc-1" {
		t.Fatalf("listers = %+v, want 1 from hub-a, inc-1", l)
	}
	if !hubs["hub-a"].Listed[copyTestID] {
		t.Fatalf("hub-a does not list the copy")
	}

	// One fresh incomplete hub: a lister, no reading.
	_, listers, readings = reportersOf([]status.Box{heartbeat("hub-a", sampled, timeAt(sampled), false, copyAt("down", false, 400))})
	if _, ok := readings[copyTestID]; ok || listers[copyTestID].Count != 1 {
		t.Fatalf("incomplete: reading %v, listers %+v; want no reading, one lister", ok, listers[copyTestID])
	}

	// A complete flag without a sample time is not a complete sample.
	hubs, _, readings = reportersOf([]status.Box{heartbeat("hub-a", sampled, nil, true, copyAt("down", false, 400))})
	if _, ok := readings[copyTestID]; ok || hubs["hub-a"].Complete {
		t.Fatalf("undated complete: reading %v, hub %+v; want neither", ok, hubs["hub-a"])
	}

	// A stale heartbeat neither lists nor reads, and its hub is not fresh.
	hubs, listers, readings = reportersOf([]status.Box{heartbeat("hub-a", stale, timeAt(stale), true, copyAt("down", false, 4000))})
	if _, ok := readings[copyTestID]; ok || listers[copyTestID].Count != 0 || hubs["hub-a"].Fresh {
		t.Fatalf("stale: reading %v, listers %+v, hub %+v; want nothing", ok, listers[copyTestID], hubs["hub-a"])
	}

	// A heartbeat that lists the same copy twice counts once.
	_, listers, readings = reportersOf([]status.Box{heartbeat("hub-a", sampled, timeAt(sampled), true, copyAt("down", false, 400), copyAt("down", false, 400))})
	if _, ok := readings[copyTestID]; !ok || listers[copyTestID].Count != 1 {
		t.Fatalf("listed twice by one hub: reading %v, listers %+v; want a reading, one lister", ok, listers[copyTestID])
	}

	// A heartbeat without metrics is fresh, complete false and lists nothing.
	hubs, _, _ = reportersOf([]status.Box{{Label: "hub-a", GeneratedAt: sampled}})
	if h := hubs["hub-a"]; !h.Fresh || h.Complete || len(h.Listed) != 0 {
		t.Fatalf("no metrics: %+v", h)
	}
}

func TestCopySignalRule0MultiHubKeeps(t *testing.T) {
	r := &copyReading{Hub: "hub-a", SampledAt: copyTestNow, Copy: copyAt("down", false, 3600)}
	wantVerdict(t, "two listers, down past N", copySignal(nil, false, 2, r, nil, copyTestN), copyKeep)
	wantVerdict(t, "two listers, member", copySignal(nil, true, 2, nil, nil, copyTestN), copyKeep)
}

func TestCopySignalRule1RunningNotFiring(t *testing.T) {
	decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt("running", true, 0))}
	wantVerdict(t, "member running", judge(nil, true, decoded), copyNotFiring)
	wantVerdict(t, "running", judge(nil, false, decoded), copyNotFiring)
	// Running but unhealthy is not rule 1: a member is kept.
	decoded = []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt("running", false, 0))}
	wantVerdict(t, "member running unhealthy", judge(nil, true, decoded), copyKeep)
}

func TestCopySignalRule2NotRunningPastNFires(t *testing.T) {
	for _, state := range []string{"down", "failed", "unknown"} {
		decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt(state, false, 300))}
		wantVerdict(t, state+" at N", judge(nil, false, decoded), copyFiring)
		wantVerdict(t, state+" at N, member", judge(nil, true, decoded), copyFiring)
		decoded = []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt(state, false, 299))}
		wantVerdict(t, state+" under N", judge(nil, false, decoded), copyNotFiring)
	}
	// starting never fires, however long.
	decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt("starting", false, 3600))}
	wantVerdict(t, "starting past N", judge(nil, false, decoded), copyNotFiring)
	// A forged duration that would overflow, and a negative one.
	r := &copyReading{Hub: "hub-a", SampledAt: copyTestNow, Copy: copyAt("down", false, 1<<62)}
	wantVerdict(t, "huge", copySignal(nil, false, 1, r, nil, copyTestN), copyFiring)
	r = &copyReading{Hub: "hub-a", SampledAt: copyTestNow, Copy: copyAt("down", false, -1)}
	wantVerdict(t, "negative", copySignal(nil, false, 1, r, nil, copyTestN), copyNotFiring)
}

func TestCopySignalRule3HubOmissionGone(t *testing.T) {
	listed := copyTestNow.Add(-10 * time.Minute)
	listing := &copyListing{ID: copyTestID, Hub: "hub-a", Incarnation: "inc-1", SampledAt: listed}
	decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true)}
	wantVerdict(t, "complete omission after the listing", judge(listing, true, decoded), copyGone)
	wantVerdict(t, "not a member", judge(listing, false, decoded), copyGone)
	// An incomplete omission is not an omission.
	decoded = []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), false)}
	wantVerdict(t, "incomplete omission", judge(listing, true, decoded), copyKeep)
	// No listing: nothing to remove.
	decoded = []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true)}
	wantVerdict(t, "no listing", judge(nil, true, decoded), copyKeep)
}

func TestCopyReportersNoListingKeeps(t *testing.T) {
	// A failed root LIST (nil listed): no evidence, never every hub gone.
	listing := &copyListing{ID: copyTestID, Hub: "hub-a", SampledAt: copyTestNow.Add(-time.Hour)}
	hubs, listers, readings := copyReporters(nil, []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt("down", false, 3600))}, copyTestNow)
	if hubs != nil || len(listers) != 0 || len(readings) != 0 {
		t.Fatalf("nil listing gave hubs %v, listers %v, readings %v", hubs, listers, readings)
	}
	wantVerdict(t, "nil listing", copySignal(listing, true, 0, nil, hubs, copyTestN), copyKeep)
	// An empty listing that succeeded is a listing of nothing: hub-a left.
	hubs, _, _ = copyReporters(map[string]bool{}, nil, copyTestNow)
	if hubs == nil {
		t.Fatalf("empty listing gave nil hubs")
	}
	wantVerdict(t, "empty listing", copySignal(listing, true, 0, nil, hubs, copyTestN), copyGone)
}

func TestCopySignalRule3HubLeftListingGone(t *testing.T) {
	listing := &copyListing{ID: copyTestID, Hub: "hub-a", Incarnation: "inc-1", SampledAt: copyTestNow.Add(-time.Hour)}
	decoded := []status.Box{heartbeat("hub-b", copyTestNow, timeAt(copyTestNow), false)}
	wantVerdict(t, "hub-a left the listing", judge(listing, true, decoded), copyGone)
	// A nil report map is no listing read at all, never every hub gone.
	wantVerdict(t, "no listing read", copySignal(listing, true, 0, nil, nil, copyTestN), copyKeep)
}

func TestCopySignalRule4ReadingKeepsMember(t *testing.T) {
	decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt("down", false, 120))}
	wantVerdict(t, "member down under N", judge(nil, true, decoded), copyKeep)
	// Legacy reading without the new fields keeps the member.
	decoded = []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt("down", false, 0))}
	wantVerdict(t, "member, no duration", judge(nil, true, decoded), copyKeep)
}

func TestCopySignalRule5ReadingNotFiring(t *testing.T) {
	decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt("unknown", false, 30))}
	wantVerdict(t, "not a member, down under N", judge(nil, false, decoded), copyNotFiring)
}

func TestCopySignalRule6OtherwiseKeeps(t *testing.T) {
	wantVerdict(t, "nothing at all", judge(nil, false, nil), copyKeep)
	wantVerdict(t, "member, silence", judge(nil, true, nil), copyKeep)
	listing := &copyListing{ID: copyTestID, Hub: "hub-a", SampledAt: copyTestNow.Add(-time.Hour)}
	decoded := []status.Box{heartbeat("hub-a", copyTestNow.Add(-20*time.Minute), timeAt(copyTestNow.Add(-20*time.Minute)), true)}
	wantVerdict(t, "listing hub stale", judge(listing, true, decoded), copyKeep)
}

func TestCopySignalRestartInsideN(t *testing.T) {
	// A box restart: down, waiting (unknown), then running, all inside N.
	for _, step := range []replicas.Copy{copyAt("down", false, 20), copyAt("unknown", false, 90), copyAt("unknown", false, 150), copyAt("running", true, 0)} {
		decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, step)}
		if v := judge(nil, false, decoded); v == copyFiring {
			t.Fatalf("%s %d s fired", step.State, step.NotRunningFor)
		}
	}
}

func TestCopySignalHubRestartKeepsOpenMember(t *testing.T) {
	// The hub restarted: its new job reads the firing copy down 60 s.
	decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt("down", false, 60))}
	wantVerdict(t, "new job, down 60 s", judge(nil, true, decoded), copyKeep)
	// While it starts, its sample is incomplete and empty.
	listing := &copyListing{ID: copyTestID, Hub: "hub-a", SampledAt: copyTestNow.Add(-10 * time.Minute)}
	decoded = []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), false)}
	wantVerdict(t, "hub starting, empty", judge(listing, true, decoded), copyKeep)
}

func TestCopySignalStartingKeeps(t *testing.T) {
	decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt("starting", false, 600))}
	wantVerdict(t, "member starting", judge(nil, true, decoded), copyKeep)
}

func TestCopySignalIncompleteHubKeeps(t *testing.T) {
	listing := &copyListing{ID: copyTestID, Hub: "hub-a", SampledAt: copyTestNow.Add(-10 * time.Minute)}
	decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), false, copyAt("running", true, 0))}
	wantVerdict(t, "member, incomplete running", judge(listing, true, decoded), copyKeep)
	wantVerdict(t, "incomplete running", judge(listing, false, decoded), copyKeep)
	wantVerdict(t, "direct", copySignal(listing, true, 1, nil, nil, copyTestN), copyKeep)
}

func TestCopySignalTwoHubsNotJudged(t *testing.T) {
	// hub-a reads the copy down for 20 minutes; hub-b, a second root box
	// armed as a hub on an older release, lists it too.
	decoded := []status.Box{
		heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), true, copyAt("down", false, 1200)),
		heartbeat("hub-b", copyTestNow, nil, false, copyAt("down", false, 0)),
	}
	wantVerdict(t, "not a member", judge(nil, false, decoded), copyKeep)
	wantVerdict(t, "member", judge(nil, true, decoded), copyKeep)
}

func TestCopySignalIgnoresOtherHubOmission(t *testing.T) {
	listing := &copyListing{ID: copyTestID, Hub: "hub-a", SampledAt: copyTestNow.Add(-10 * time.Minute)}
	// hub-b's complete sample omits the copy; hub-a's is incomplete.
	decoded := []status.Box{
		heartbeat("hub-a", copyTestNow, timeAt(copyTestNow), false),
		heartbeat("hub-b", copyTestNow, timeAt(copyTestNow), true),
	}
	wantVerdict(t, "hub-a incomplete", judge(listing, true, decoded), copyKeep)
	// hub-a unread.
	decoded = []status.Box{heartbeat("hub-b", copyTestNow, timeAt(copyTestNow), true)}
	wantVerdict(t, "hub-a unread", judge(listing, true, decoded, "hub-a"), copyKeep)
}

func TestCopySignalOmissionBeforeListingKeeps(t *testing.T) {
	listed := copyTestNow.Add(-time.Minute)
	listing := &copyListing{ID: copyTestID, Hub: "hub-a", SampledAt: listed}
	for _, at := range []time.Time{listed.Add(-time.Minute), listed} {
		decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(at), true)}
		wantVerdict(t, "omission sampled "+at.Format(time.RFC3339), judge(listing, true, decoded), copyKeep)
	}
	decoded := []status.Box{heartbeat("hub-a", copyTestNow, timeAt(listed.Add(time.Nanosecond)), true)}
	wantVerdict(t, "omission a nanosecond after", judge(listing, true, decoded), copyGone)
}

func TestCopySignalUnreadListingHubKeeps(t *testing.T) {
	listing := &copyListing{ID: copyTestID, Hub: "hub-a", SampledAt: copyTestNow.Add(-10 * time.Minute)}
	wantVerdict(t, "hub-a listed, unread", judge(listing, true, nil, "hub-a"), copyKeep)
	hubs := map[string]hubReport{"hub-a": {Fresh: false, Complete: true, SampledAt: copyTestNow}}
	wantVerdict(t, "hub-a not fresh", copySignal(listing, true, 0, nil, hubs, copyTestN), copyKeep)
}

func TestCopySignalHubChangeUnreadThenOmission(t *testing.T) {
	t1, t2, t3 := copyTestNow.Add(-3*time.Minute), copyTestNow.Add(-2*time.Minute), copyTestNow.Add(-time.Minute)
	// Listed by hub-a.
	pass := []status.Box{heartbeat("hub-a", t1, timeAt(t1), true, copyAt("down", false, 600))}
	listing := moveListing(t, nil, pass)
	if listing == nil || listing.Hub != "hub-a" || !listing.SampledAt.Equal(t1) {
		t.Fatalf("listing after hub-a = %+v", listing)
	}
	// Then by hub-b (hub-a, now complete, omits it).
	pass = []status.Box{
		heartbeat("hub-a", t2, timeAt(t2), true),
		heartbeat("hub-b", t2, timeAt(t2), true, copyAt("down", false, 900)),
	}
	listing = moveListing(t, listing, pass)
	if listing.Hub != "hub-b" || !listing.SampledAt.Equal(t2) {
		t.Fatalf("listing after hub-b = %+v", listing)
	}
	// hub-b unread, hub-a omits: kept.
	pass = []status.Box{heartbeat("hub-a", t3, timeAt(t3), true)}
	wantVerdict(t, "hub-b unread", judge(listing, true, pass, "hub-b"), copyKeep)
	// hub-b's fresh complete omission: gone.
	pass = []status.Box{heartbeat("hub-a", t3, timeAt(t3), true), heartbeat("hub-b", t3, timeAt(t3), true)}
	wantVerdict(t, "hub-b omits", judge(listing, true, pass), copyGone)
}

func TestCopySignalIncompleteSightingMovesListing(t *testing.T) {
	t1, t2, t3 := copyTestNow.Add(-3*time.Minute), copyTestNow.Add(-2*time.Minute), copyTestNow.Add(-time.Minute)
	// hub-a's complete reading opens the member.
	pass := []status.Box{heartbeat("hub-a", t1, timeAt(t1), true, copyAt("down", false, 600))}
	wantVerdict(t, "hub-a opens", judge(nil, false, pass), copyFiring)
	listing := moveListing(t, nil, pass)
	// hub-b alone lists it, incomplete; hub-a omits it.
	pass = []status.Box{
		heartbeat("hub-a", t2, timeAt(t2), true),
		heartbeat("hub-b", t2, timeAt(t2), false, copyAt("down", false, 30)),
	}
	wantVerdict(t, "hub-b incomplete", judge(listing, true, pass), copyKeep)
	listing = moveListing(t, listing, pass)
	if listing.Hub != "hub-b" || !listing.SampledAt.Equal(t2) || listing.Incarnation != "inc-1" {
		t.Fatalf("listing after hub-b's incomplete sighting = %+v", listing)
	}
	// hub-b unread; hub-a's complete omission is not the listing hub's.
	pass = []status.Box{heartbeat("hub-a", t3, timeAt(t3), true)}
	wantVerdict(t, "hub-b unread", judge(listing, true, pass, "hub-b"), copyKeep)
	// Across a console restart: the listing as stored, the member from the
	// open incident.
	stored := copyListing{ID: listing.ID, Hub: listing.Hub, Incarnation: listing.Incarnation, SampledAt: copySampledTime(copySampledAt(listing.SampledAt))}
	wantVerdict(t, "after a restart", judge(&stored, true, pass, "hub-b"), copyKeep)
}

func TestCopySignalUndatedListingNeedsDatedOmission(t *testing.T) {
	t1, t2 := copyTestNow.Add(-3*time.Minute), copyTestNow.Add(-time.Minute)
	// A legacy sighting: the hub and incarnation, no sample time.
	pass := []status.Box{heartbeat("hub-a", t1, nil, false, copyAt("down", false, 0))}
	listing := moveListing(t, nil, pass)
	if listing == nil || listing.Hub != "hub-a" || !listing.SampledAt.IsZero() {
		t.Fatalf("legacy listing = %+v", listing)
	}
	// hub-a's complete, dated omission cannot order against an unknown time.
	pass = []status.Box{heartbeat("hub-a", t2, timeAt(t2), true)}
	wantVerdict(t, "omission after undated", judge(listing, true, pass), copyKeep)
	// hub-a leaving the listing removes it.
	wantVerdict(t, "hub-a left", judge(listing, true, []status.Box{heartbeat("hub-b", t2, timeAt(t2), true)}), copyGone)
	// A later dated sighting, then an omission, removes it.
	pass = []status.Box{heartbeat("hub-a", t1, timeAt(t1), false, copyAt("down", false, 30))}
	listing = moveListing(t, listing, pass)
	if !listing.SampledAt.Equal(t1) {
		t.Fatalf("dated sighting did not date the listing: %+v", listing)
	}
	pass = []status.Box{heartbeat("hub-a", t2, timeAt(t2), true)}
	wantVerdict(t, "dated sighting then omission", judge(listing, true, pass), copyGone)
}

func TestCopySignalListingUpdate(t *testing.T) {
	t1 := copyTestNow.Add(-time.Minute)
	pass := []status.Box{heartbeat("hub-a", t1, timeAt(t1), true, copyAt("down", false, 60))}
	hubs, listers, _ := reportersOf(pass)
	next, write := copyListingUpdate(nil, copyTestID, listers[copyTestID], hubs)
	want := copyListing{ID: copyTestID, Hub: "hub-a", Incarnation: "inc-1", SampledAt: t1}
	if !write || next != want {
		t.Fatalf("first sighting = %+v, %v; want %+v", next, write, want)
	}
	// The same sighting again writes nothing.
	if _, write := copyListingUpdate(&next, copyTestID, listers[copyTestID], hubs); write {
		t.Fatalf("unchanged sighting wrote")
	}
	// No lister, or two, writes nothing.
	if _, write := copyListingUpdate(&next, copyTestID, copyListers{}, hubs); write {
		t.Fatalf("no lister wrote")
	}
	if _, write := copyListingUpdate(&next, copyTestID, copyListers{Count: 2}, hubs); write {
		t.Fatalf("two listers wrote")
	}
	// A new incarnation from the same hub and sample is written.
	moved := copyListers{Count: 1, Hub: "hub-a", Incarnation: "inc-2"}
	if got, write := copyListingUpdate(&next, copyTestID, moved, hubs); !write || got.Incarnation != "inc-2" {
		t.Fatalf("new incarnation = %+v, %v", got, write)
	}
}

func TestCopySignalRuleAndMemberNames(t *testing.T) {
	if got := copyRule(copyTestID); got != "copy_unhealthy@r10r/b1" {
		t.Fatalf("copyRule = %q", got)
	}
	shared := copyTestID
	shared.Fleet = ""
	if got := copyRule(shared); got != "copy_unhealthy@b1" {
		t.Fatalf("copyRule without a fleet = %q", got)
	}
	key := copyMember(copyTestID)
	if key != "tst/shop/shop.example.com" {
		t.Fatalf("copyMember = %q", key)
	}
	if got := copyMemberLabel(key); got != "tst/shop (shop.example.com)" {
		t.Fatalf("copyMemberLabel = %q", got)
	}
	for _, s := range []string{"", "r10r/b1", "tst/shop/", "a/b/c/d", "/shop/h"} {
		if got := copyMemberLabel(s); got != s {
			t.Fatalf("copyMemberLabel(%q) = %q, want it unchanged", s, got)
		}
	}
}
