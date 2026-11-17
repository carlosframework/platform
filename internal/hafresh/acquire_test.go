package hafresh

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestDecideAcquireTable(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	self := Self{Ref: "a", IID: "i-a"}
	exp := now.Add(-time.Minute)
	other, mine := OwnerFor(Self{Ref: "b", IID: "i-b"}, 9, true), OwnerFor(self, 9, true)
	yes := Proofs{LocalEligible: func() bool { return true }, SameBoxEmpty: func() (bool, error) { return true, nil }}
	no := Proofs{LocalEligible: func() bool { return true }, SameBoxEmpty: func() (bool, error) { return false, nil }}
	broken := Proofs{LocalEligible: func() bool { return true }, SameBoxEmpty: func() (bool, error) { return true, errors.New("cgroup unreadable") }}
	terminated := Proofs{LocalEligible: func() bool { return true }, OwnerTerminated: func(string) (bool, error) { return true, nil }}
	terminatedErr := Proofs{LocalEligible: func() bool { return true }, OwnerTerminated: func(string) (bool, error) { return true, errors.New("ec2 unreachable") }}
	noIIDOther := OwnerFor(Self{Ref: "c"}, 9, true)
	for i, c := range []struct {
		v    View
		p    Proofs
		want Action
	}{
		{View{Absent: true}, Proofs{LocalEligible: func() bool { return true }}, ActCreate},
		{View{Lock: Lock{ExpiresAt: exp, Owner: "ip-10-0-0-1:77"}}, Proofs{LocalEligible: func() bool { return true }}, ActRefuse},
		{View{Lock: Lock{Owner: "released/v1;ref=b;iid=i-b", Release: &Marker{Box: "b", Settled: true}}}, Proofs{LocalEligible: func() bool { return true }}, ActTake},
		{View{Lock: Lock{ExpiresAt: now.Add(time.Minute), Owner: other}}, Proofs{LocalEligible: func() bool { return true }}, ActHeld},
		{View{Lock: Lock{ExpiresAt: exp, Owner: other}}, yes, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, Proofs{LocalEligible: func() bool { return true }}, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, yes, ActTake},
		// Beyond the plan's table: a proof that says "not empty", or that
		// fails, refuses; an unexpired lock of this very box is held; a
		// legacy box owner (no ;ha=1) is a leftover lock even when it is
		// this box's; a marker owner without its record is refused.
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, no, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, broken, ActRefuse},
		{View{Lock: Lock{ExpiresAt: now.Add(time.Minute), Owner: mine}}, yes, ActHeld},
		{View{Lock: Lock{ExpiresAt: exp, Owner: OwnerFor(self, 9, false)}}, yes, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: "released/v1;ref=b"}}, yes, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: other}}, Proofs{LocalEligible: func() bool { return true }}, ActRefuse},
		// Another box's lock, EC2 confirming it terminated: taken only
		// once expired; a failed confirmation or an iid-less owner refuses.
		{View{Lock: Lock{ExpiresAt: exp, Owner: other}}, terminated, ActTake},
		{View{Lock: Lock{ExpiresAt: now.Add(time.Minute), Owner: other}}, terminated, ActHeld},
		{View{Lock: Lock{ExpiresAt: exp, Owner: other}}, terminatedErr, ActRefuse},
		{View{Lock: Lock{ExpiresAt: exp, Owner: noIIDOther}}, terminated, ActRefuse},
	} {
		if got := DecideAcquire(c.v, self, now, 15*time.Minute, c.p).Action; got != c.want {
			t.Errorf("case %d: %v, want %v", i, got, c.want)
		}
	}
	// The reasons callers match on.
	for _, c := range []struct {
		v    View
		p    Proofs
		want string
	}{
		{View{Lock: Lock{ExpiresAt: exp, Owner: "ip-10-0-0-1:77"}}, Proofs{LocalEligible: func() bool { return true }}, ReasonLeftoverLock},
		{View{Lock: Lock{ExpiresAt: exp, Owner: other}}, yes, ReasonOtherExpired},
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, Proofs{LocalEligible: func() bool { return true }}, ReasonSameBoxUnsure},
		{View{Lock: Lock{ExpiresAt: now.Add(time.Minute), Owner: other}}, Proofs{LocalEligible: func() bool { return true }}, other},
		{View{Lock: Lock{ExpiresAt: exp, Owner: other}}, terminated, ReasonTerminated},
		{View{Lock: Lock{ExpiresAt: exp, Owner: mine}}, yes, ReasonSameBox},
	} {
		if got := DecideAcquire(c.v, self, now, 15*time.Minute, c.p).Reason; got != c.want {
			t.Errorf("reason %q, want %q", got, c.want)
		}
	}
	if got := DecideAcquire(View{Lock: Lock{ExpiresAt: exp, Owner: other}}, self, now, 15*time.Minute, terminatedErr).Reason; !strings.HasPrefix(got, ReasonOtherExpired+": ") {
		t.Fatalf("terminated-proof error reason %q", got)
	}
	// A box whose instance id is still unknown never proves itself the
	// owner of an expired lock, even one with no iid either.
	noIID := OwnerFor(Self{Ref: "a"}, 9, true)
	if d := DecideAcquire(View{Lock: Lock{ExpiresAt: exp, Owner: noIID}}, Self{Ref: "a"}, now, 15*time.Minute, yes); d.Action != ActRefuse {
		t.Fatalf("no iid: %+v", d)
	}
}

func TestDecideAcquireReasons(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	self := Self{Ref: "a", IID: "i-a"}
	v := View{Lock: Lock{ExpiresAt: now.Add(-time.Minute), Owner: OwnerFor(Self{Ref: "b", IID: "i-b"}, 9, true)}}
	d := DecideAcquire(v, self, now, 15*time.Minute, Proofs{LocalEligible: func() bool { return true }, OwnerTerminated: func(string) (bool, error) { return true, nil }})
	if d.Action != ActTake || d.Reason != ReasonTerminated {
		t.Fatalf("terminated take: %+v", d)
	}
	d = DecideAcquire(v, self, now, 15*time.Minute, Proofs{LocalEligible: func() bool { return true }, OwnerTerminated: func(string) (bool, error) { return false, errors.New("throttled") }})
	if d.Action != ActRefuse || d.Reason != ReasonOtherExpired+": throttled" {
		t.Fatalf("proof error: %+v", d)
	}
}

// Each proof is asked only about the lock it can speak to.
func TestDecideAcquireProofScope(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	self := Self{Ref: "a", IID: "i-a"}
	exp, live := now.Add(-time.Minute), now.Add(time.Minute)
	b, mine := OwnerFor(Self{Ref: "b", IID: "i-b"}, 9, true), OwnerFor(self, 9, true)
	noIID := OwnerFor(Self{Ref: "c"}, 9, true)
	for _, c := range []struct {
		name        string
		lock        Lock
		wantTerm    []string
		wantSameBox int
	}{
		{"expired other", Lock{ExpiresAt: exp, Owner: b}, []string{"i-b"}, 0},
		{"unexpired other", Lock{ExpiresAt: live, Owner: b}, nil, 0},
		{"unexpired mine", Lock{ExpiresAt: live, Owner: mine}, nil, 0},
		{"expired mine", Lock{ExpiresAt: exp, Owner: mine}, nil, 1},
		{"expired iid-less owner", Lock{ExpiresAt: exp, Owner: noIID}, nil, 0},
	} {
		var term []string
		same := 0
		p := Proofs{LocalEligible: func() bool { return true },
			SameBoxEmpty:    func() (bool, error) { same++; return true, nil },
			OwnerTerminated: func(iid string) (bool, error) { term = append(term, iid); return true, nil },
		}
		DecideAcquire(View{Lock: c.lock}, self, now, 15*time.Minute, p)
		if strings.Join(term, ",") != strings.Join(c.wantTerm, ",") || same != c.wantSameBox {
			t.Errorf("%s: OwnerTerminated calls %v, SameBoxEmpty calls %d; want %v, %d", c.name, term, same, c.wantTerm, c.wantSameBox)
		}
	}
}

// A stopped box is not a terminated one: EC2 answering false leaves the
// lock to its owner.
func TestDecideAcquireStoppedOwnerIsNotTaken(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	v := View{Lock: Lock{ExpiresAt: now.Add(-time.Minute), Owner: OwnerFor(Self{Ref: "b", IID: "i-b"}, 9, true)}}
	d := DecideAcquire(v, Self{Ref: "a", IID: "i-a"}, now, 15*time.Minute, Proofs{LocalEligible: func() bool { return true }, OwnerTerminated: func(string) (bool, error) { return false, nil }})
	if d.Action != ActRefuse || d.Reason != ReasonOtherExpired {
		t.Fatalf("%+v", d)
	}
}

func TestMarkerBodyFormat(t *testing.T) {
	at := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	body, err := MarkerBody(7, Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: 12, FilesGen: "3:ab", At: at, Clean: true})
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["expires_at"] != "1970-01-01T00:00:00Z" || raw["owner"] != "released/v1;ref=a;iid=i-a" || raw["generation"] != float64(7) {
		t.Fatalf("marker %s", body)
	}
	rel, _ := raw["carlos_release"].(map[string]any)
	for k, want := range map[string]any{"v": float64(1), "box": "a", "iid": "i-a", "lifetime": "L1", "txid": float64(12), "files_gen": "3:ab", "at": "2026-10-26T12:00:00Z", "clean": true} {
		if rel[k] != want {
			t.Errorf("carlos_release.%s = %v, want %v", k, rel[k], want)
		}
	}
	v, err := DecodeLock(body, `"e"`)
	if err != nil || !v.HAOn() || v.Lock.Release == nil || v.Lock.Release.TXID != 12 || v.ETag != `"e"` {
		t.Fatalf("%+v %v", v, err)
	}
	if b, _ := MarkerBody(1, Marker{V: 1, Box: "a"}); !strings.Contains(string(b), `"owner":"released/v1;ref=a"`) {
		t.Fatalf("iid not left out: %s", b)
	}
	if _, err := MarkerBody(1, Marker{V: 1}); err == nil {
		t.Fatal("a marker with no box")
	}
}

func TestDecodeLockAndHAOn(t *testing.T) {
	if _, err := DecodeLock([]byte(`{"generation":1,"owner":"x"}`), ""); err == nil {
		t.Fatal("a lock with no expiry decoded")
	}
	if _, err := DecodeLock([]byte(`not json`), ""); err == nil {
		t.Fatal("garbage decoded")
	}
	for body, ha := range map[string]bool{
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"ip-10-0-0-1:77"}`:                       false,
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"box/v1;ref=a;iid=i-a;pid=7"}`:           false,
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"moved:abc"}`:                            false,
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"box/v1;ref=a;iid=i-a;pid=7;ha=1"}`:      true,
		`{"generation":1,"expires_at":"1970-01-01T00:00:00Z","owner":"released/v1;ref=a"}`:                    true,
		`{"generation":1,"expires_at":"1970-01-01T00:00:00Z","owner":"x","carlos_release":{"v":1,"box":"a"}}`: true,
	} {
		v, err := DecodeLock([]byte(body), "")
		if err != nil || v.HAOn() != ha {
			t.Errorf("%s: HAOn %v (err %v), want %v", body, v.HAOn(), err, ha)
		}
	}
	if (View{Absent: true}).HAOn() {
		t.Fatal("an absent lock is HA-format")
	}
}

// The containment of the unclean-release late write (2026-11-12): a clean
// or settled marker is taken at once; an unsettled one is held until its
// At plus the lease term, equality held, then taken; one with no At (none
// is written) is open. No proof is asked for a marker, the same box's
// included.
func TestDecideAcquireUnsettledMarkerWaitsALeaseTerm(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	const term = 15 * time.Minute
	self := Self{Ref: "a", IID: "i-a"}
	p := Proofs{LocalEligible: func() bool { return true },
		SameBoxEmpty:    func() (bool, error) { t.Error("emptiness proof asked for a marker"); return true, nil },
		OwnerTerminated: func(string) (bool, error) { t.Error("termination proof asked for a marker"); return true, nil }}
	view := func(m Marker) View {
		return View{Lock: Lock{ExpiresAt: markerExpiry, Owner: MarkerOwner(m), Release: &m}}
	}
	other := Marker{V: 1, Box: "b", IID: "i-b", Lifetime: "L1", TXID: 7}
	mine := Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: 7}
	at := func(m Marker, t time.Time, clean, settled bool) Marker {
		m.At, m.Clean, m.Settled = t, clean, settled
		return m
	}
	for _, c := range []struct {
		name   string
		m      Marker
		action Action
		reason string
		until  time.Time
	}{
		{"clean, just written", at(other, now, true, true), ActTake, ReasonMarker, time.Time{}},
		{"clean, settled not recorded", at(other, now, true, false), ActTake, ReasonMarker, time.Time{}},
		{"unclean, settled", at(other, now, false, true), ActTake, ReasonMarker, time.Time{}},
		{"unsettled, just written", at(other, now, false, false), ActHeld, MarkerOwner(other), now.Add(term)},
		{"unsettled, a second short", at(other, now.Add(-term+time.Second), false, false), ActHeld, MarkerOwner(other), now.Add(time.Second)},
		{"unsettled, equality", at(other, now.Add(-term), false, false), ActHeld, MarkerOwner(other), now},
		{"unsettled, a term past", at(other, now.Add(-term-time.Nanosecond), false, false), ActTake, ReasonMarker, time.Time{}},
		{"unsettled, this box's own", at(mine, now.Add(-time.Minute), false, false), ActHeld, MarkerOwner(mine), now.Add(term - time.Minute)},
		{"unsettled, no At", at(other, time.Time{}, false, false), ActTake, ReasonMarker, time.Time{}},
		{"settled, no At", at(other, time.Time{}, false, true), ActTake, ReasonMarker, time.Time{}},
		{"unclean, finalized (files only)", func() Marker { m := at(other, now, false, false); m.Finalized = true; return m }(), ActTake, ReasonMarker, time.Time{}},
	} {
		d := DecideAcquire(view(c.m), self, now, term, p)
		if d.Action != c.action || d.Reason != c.reason || !d.Until.Equal(c.until) {
			t.Errorf("%s: %+v, want %v %q until %v", c.name, d, c.action, c.reason, c.until)
		}
	}
	// An unexpired owner's held answer carries its expiry.
	exp := now.Add(time.Minute)
	if d := DecideAcquire(View{Lock: Lock{ExpiresAt: exp, Owner: OwnerFor(Self{Ref: "b", IID: "i-b"}, 9, true)}}, self, now, term, p); d.Action != ActHeld || !d.Until.Equal(exp) {
		t.Fatalf("owner held: %+v", d)
	}
}

// A marker written before the field reads as unsettled, and the field
// round-trips; a settled false is left out of the body.
func TestMarkerSettledField(t *testing.T) {
	old := []byte(`{"generation":3,"expires_at":"1970-01-01T00:00:00Z","owner":"released/v1;ref=b;iid=i-b","carlos_release":{"v":1,"box":"b","iid":"i-b","lifetime":"L1","txid":9,"files_gen":"","at":"2026-11-12T10:00:00Z","clean":false}}`)
	v, err := DecodeLock(old, "e1")
	if err != nil {
		t.Fatal(err)
	}
	if v.Lock.Release.Settled {
		t.Fatal("an old marker read as settled")
	}
	if opens := MarkerOpensAt(*v.Lock.Release, time.Minute); !opens.Equal(time.Date(2026, 11, 12, 10, 1, 0, 0, time.UTC)) {
		t.Fatalf("old marker opens %v", opens)
	}
	for _, settled := range []bool{false, true} {
		body, err := MarkerBody(3, Marker{V: 1, Box: "b", At: time.Unix(1, 0).UTC(), Settled: settled})
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(body), `"settled"`); got != settled {
			t.Fatalf("settled %v: body %s", settled, body)
		}
		v, err := DecodeLock(body, "e")
		if err != nil || v.Lock.Release.Settled != settled {
			t.Fatalf("settled %v: %+v %v", settled, v, err)
		}
	}
}

// Slice 0 (storage generations spec §9): a lock carrying a carlos_ field
// this binary does not know is refused outright, whatever else it says.
// The row sits right after pool eligibility, so it comes before the
// marker row (a clean marker is not taken), the held row (no wait for an
// expiry) and the proof rows (no proof is asked).
func TestDecideAcquireRefusesUnknownField(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	const term = 15 * time.Minute
	self := Self{Ref: "a", IID: "i-a"}
	asked := 0
	p := Proofs{LocalEligible: func() bool { return true },
		SameBoxEmpty:    func() (bool, error) { asked++; return true, nil },
		OwnerTerminated: func(string) (bool, error) { asked++; return true, nil }}
	other, mine := OwnerFor(Self{Ref: "b", IID: "i-b"}, 9, true), OwnerFor(self, 9, true)
	clean, _ := MarkerBody(3, Marker{V: 1, Box: "b", IID: "i-b", Clean: true, Settled: true, At: now})
	body := func(owner string, expires time.Time) []byte {
		b, _ := json.Marshal(Lock{Generation: 9, ExpiresAt: expires, Owner: owner})
		return b
	}
	for _, c := range []struct {
		name  string
		body  []byte
		was   Action // the decision without the field
		field string
	}{
		{"held HA lock", body(other, now.Add(time.Minute)), ActHeld, "carlos_generation"},
		{"clean marker", clean, ActTake, "carlos_release_g"},
		{"another box's expired lock, terminated", body(other, now.Add(-time.Minute)), ActTake, "carlos_generation"},
		{"same box, proven empty", body(mine, now.Add(-time.Minute)), ActTake, "carlos_generation"},
		{"leftover legacy lock", body("ip-10-0-0-1:77", now.Add(-time.Minute)), ActRefuse, "carlos_generation"},
	} {
		v, err := DecodeLock(c.body, "e1")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if d := DecideAcquire(v, self, now, term, p); d.Action != c.was {
			t.Fatalf("%s without the field: %+v, want %v", c.name, d, c.was)
		}
		var m map[string]any
		if err := json.Unmarshal(c.body, &m); err != nil {
			t.Fatal(err)
		}
		m[c.field] = "g-00000000000000000003"
		withField, _ := json.Marshal(m)
		if v, err = DecodeLock(withField, "e2"); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		asked = 0
		d := DecideAcquire(v, self, now, term, p)
		if d.Action != ActRefuse || d.Reason != ReasonUnknownField || !d.Until.IsZero() {
			t.Errorf("%s with %s: %+v, want refuse %q", c.name, c.field, d, ReasonUnknownField)
		}
		if asked != 0 {
			t.Errorf("%s with %s: %d proofs asked", c.name, c.field, asked)
		}
	}
	// Pool eligibility still comes first.
	v := View{Lock: Lock{ExpiresAt: now.Add(time.Minute), Owner: other}, Unknown: []string{"carlos_generation"}}
	if d := DecideAcquire(v, self, now, term, Proofs{}); d.Reason != ReasonPoolIneligible {
		t.Fatalf("ineligible box: %+v", d)
	}
}
