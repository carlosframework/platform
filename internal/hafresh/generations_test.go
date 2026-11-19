package hafresh

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// Storage generations (spec §9, Task 1): a generations release marker is
// owner released/v1;ref=<box>;iid=<iid>;gen=1 with its record in
// carlos_release_g, never carlos_release. It decodes into Lock.Release with
// Gen set, so every consumer of Release and MarkerOwner reads it unchanged.
func TestGenMarkerFormat(t *testing.T) {
	at := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	m := Marker{V: 1, Box: "b", IID: "i-b", Lifetime: "L1", TXID: 12, FilesGen: "3:ab", At: at, Clean: true, Gen: true}
	if got := MarkerOwner(m); got != "released/v1;ref=b;iid=i-b;gen=1" {
		t.Fatalf("MarkerOwner = %q", got)
	}
	if got := MarkerOwner(Marker{Box: "b", Gen: true}); got != "released/v1;ref=b;gen=1" {
		t.Fatalf("MarkerOwner without an iid = %q", got)
	}
	body, err := MarkerBody(7, m)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["carlos_release"]; ok {
		t.Fatalf("a generations marker carries carlos_release: %s", body)
	}
	if _, ok := raw["carlos_generation"]; ok {
		t.Fatalf("a marker carries carlos_generation: %s", body)
	}
	var rec map[string]any
	if err := json.Unmarshal(raw["carlos_release_g"], &rec); err != nil {
		t.Fatalf("carlos_release_g: %v (%s)", err, body)
	}
	if _, ok := rec["gen"]; ok || rec["box"] != "b" || rec["clean"] != true {
		t.Fatalf("carlos_release_g record %v", rec)
	}
	if string(raw["owner"]) != `"released/v1;ref=b;iid=i-b;gen=1"` || string(raw["expires_at"]) != `"1970-01-01T00:00:00Z"` {
		t.Fatalf("marker %s", body)
	}
	v, err := DecodeLock(body, `"e"`)
	if err != nil {
		t.Fatal(err)
	}
	if v.Lock.Release == nil || *v.Lock.Release != m || len(v.Unknown) != 0 || !v.HAOn() || !v.Generations() || v.Lock.GenName != "" {
		t.Fatalf("decoded %+v", v)
	}
	if v.Lock.Owner != MarkerOwner(*v.Lock.Release) {
		t.Fatalf("owner %q is not MarkerOwner of its record %q", v.Lock.Owner, MarkerOwner(*v.Lock.Release))
	}
	// An ordinary marker is not a generations one, and its owner does not
	// match the generations owner of the same record.
	m.Gen = false
	plain, _ := MarkerBody(7, m)
	pv, err := DecodeLock(plain, "")
	if err != nil || pv.Generations() || pv.Lock.Release.Gen || pv.Lock.Owner == MarkerOwner(*v.Lock.Release) {
		t.Fatalf("ordinary marker %+v %v", pv, err)
	}
}

// With nothing set, a marker's bytes are exactly what the release before
// storage generations wrote.
func TestOrdinaryMarkerBytesUnchanged(t *testing.T) {
	type before struct {
		Generation int64     `json:"generation"`
		ExpiresAt  time.Time `json:"expires_at"`
		Owner      string    `json:"owner"`
		Release    *Marker   `json:"carlos_release,omitempty"`
	}
	m := Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: 12, FilesGen: "3:ab", At: time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC), Settled: true}
	body, err := MarkerBody(4, m)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(before{Generation: 4, ExpiresAt: time.Unix(0, 0).UTC(), Owner: "released/v1;ref=a;iid=i-a", Release: &m})
	if string(body) != string(want) {
		t.Fatalf("marker\n got %s\nwant %s", body, want)
	}
	held := Lock{Generation: 5, ExpiresAt: time.Date(2026, 11, 17, 0, 15, 0, 0, time.UTC), Owner: "box/v1;ref=a;iid=i-a;pid=7;ha=1"}
	got, _ := json.Marshal(held)
	want, _ = json.Marshal(before{Generation: 5, ExpiresAt: held.ExpiresAt, Owner: held.Owner})
	if string(got) != string(want) {
		t.Fatalf("held lock\n got %s\nwant %s", got, want)
	}
}

// A held generations lock carries carlos_generation, and this binary knows
// it: not Unknown, Generations, HA-format.
func TestHeldGenerationsLock(t *testing.T) {
	body := []byte(`{"generation":3,"expires_at":"2030-01-01T00:00:00Z","owner":"box/v1;ref=a;iid=i-a;pid=1;ha=1","carlos_generation":"g-00000000000000000003"}`)
	v, err := DecodeLock(body, "e")
	if err != nil {
		t.Fatal(err)
	}
	if v.Lock.GenName != "g-00000000000000000003" || len(v.Unknown) != 0 || !v.Generations() || !v.HAOn() || v.Lock.Release != nil {
		t.Fatalf("%+v", v)
	}
	again, _ := json.Marshal(v.Lock)
	if string(again) != string(body) {
		t.Fatalf("round trip\n got %s\nwant %s", again, body)
	}
	// carlos_generation on a non-HA owner still reads as a generations
	// lock, so every take treats it as HA-format (the legacy acquire
	// refuses it, the HA acquire finds no marker record and refuses).
	legacy, err := DecodeLock([]byte(`{"generation":3,"expires_at":"2020-01-01T00:00:00Z","owner":"ip-10-0-0-1:77","carlos_generation":"g-00000000000000000003"}`), "e")
	if err != nil || !legacy.HAOn() || !legacy.Generations() {
		t.Fatalf("%+v %v", legacy, err)
	}
	if (View{Absent: true}).Generations() {
		t.Fatal("an absent lock is a generations lock")
	}
}

// A generations field this binary cannot read is an error, never ignored:
// both release records, an empty or null generation name, a null or empty
// carlos_release_g.
func TestDecodeLockRefusesMalformedGenerationsFields(t *testing.T) {
	for _, body := range []string{
		`{"generation":1,"expires_at":"1970-01-01T00:00:00Z","owner":"released/v1;ref=a","carlos_release":{"v":1,"box":"a"},"carlos_release_g":{"v":1,"box":"a"}}`,
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"box/v1;ref=a;iid=i-a;pid=1;ha=1","carlos_generation":""}`,
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"box/v1;ref=a;iid=i-a;pid=1;ha=1","carlos_generation":null}`,
		`{"generation":1,"expires_at":"2030-01-01T00:00:00Z","owner":"box/v1;ref=a;iid=i-a;pid=1;ha=1","carlos_generation":3}`,
		`{"generation":1,"expires_at":"1970-01-01T00:00:00Z","owner":"released/v1;ref=a;gen=1","carlos_release_g":null}`,
	} {
		if v, err := DecodeLock([]byte(body), ""); err == nil {
			t.Errorf("%s decoded: %+v", body, v)
		}
	}
}

// The old-binary fence (spec §9): a binary from before slice 0 decodes a
// generations marker with only the fields it knows, so it sees an owner
// starting released/v1; and no carlos_release record. That view is
// HA-format, so its legacy take refuses it (*HALockError, the HAOn check in
// takeLegacy), and its HA acquire finds a marker owner with no record:
// ReasonBadMarker, nothing taken.
func TestOldBinaryRefusesGenMarker(t *testing.T) {
	body, err := MarkerBody(3, Marker{V: 1, Box: "b", IID: "i-b", Clean: true, Settled: true, At: time.Now(), Gen: true})
	if err != nil {
		t.Fatal(err)
	}
	type preSliceZero struct {
		Generation int64     `json:"generation"`
		ExpiresAt  time.Time `json:"expires_at"`
		Owner      string    `json:"owner"`
		Release    *Marker   `json:"carlos_release,omitempty"`
	}
	var old preSliceZero
	if err := json.Unmarshal(body, &old); err != nil {
		t.Fatal(err)
	}
	v := View{Lock: Lock{Generation: old.Generation, ExpiresAt: old.ExpiresAt, Owner: old.Owner, Release: old.Release}, ETag: "e"}
	if v.Lock.Release != nil || len(v.Unknown) != 0 {
		t.Fatalf("not what an old binary sees: %+v", v)
	}
	if !v.HAOn() {
		t.Fatal("an old binary reads a generations marker as not HA-format: its legacy take would take it")
	}
	p := Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true },
		SameBoxEmpty:    func() (bool, error) { return true, nil },
		OwnerTerminated: func(string) (bool, error) { return true, nil }}
	for _, self := range []Self{{Ref: "a", IID: "i-a"}, {Ref: "b", IID: "i-b"}} {
		if d := DecideAcquire(v, self, time.Now(), 15*time.Minute, p); d.Action != ActRefuse || d.Reason != ReasonBadMarker {
			t.Fatalf("old HA acquire as %s: %+v, want refuse %q", self.Ref, d, ReasonBadMarker)
		}
	}
}

// DecideAcquire reads a generations marker as it reads an ordinary one: a
// clean one is taken, an unsettled unclean one is held a lease term; and a
// held generations lock as any HA owner's.
func TestDecideAcquireReadsGenMarker(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	term := 15 * time.Minute
	self := Self{Ref: "a", IID: "i-a"}
	p := Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}
	decode := func(m Marker) View {
		t.Helper()
		m.Gen = true
		b, err := MarkerBody(3, m)
		if err != nil {
			t.Fatal(err)
		}
		v, err := DecodeLock(b, "e")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if d := DecideAcquire(decode(Marker{V: 1, Box: "b", IID: "i-b", Clean: true, At: now}), self, now, term, p); d.Action != ActTake || d.Reason != ReasonMarker {
		t.Fatalf("clean gen marker: %+v", d)
	}
	d := DecideAcquire(decode(Marker{V: 1, Box: "b", IID: "i-b", At: now}), self, now.Add(time.Minute), term, p)
	if d.Action != ActHeld || !d.Until.Equal(now.Add(term)) || !strings.HasSuffix(d.Reason, ";gen=1") {
		t.Fatalf("unsettled gen marker: %+v", d)
	}
	held, _ := json.Marshal(Lock{Generation: 4, ExpiresAt: now.Add(time.Minute), Owner: OwnerFor(Self{Ref: "b", IID: "i-b"}, 9, true), GenName: "g-00000000000000000004"})
	hv, err := DecodeLock(held, "e")
	if err != nil {
		t.Fatal(err)
	}
	if d := DecideAcquire(hv, self, now, term, p); d.Action != ActHeld || !d.Until.Equal(now.Add(time.Minute)) {
		t.Fatalf("held generations lock: %+v", d)
	}
}

// DecideKeep reads a generations marker as it reads an ordinary one. The
// local record never carries the format (Gen is not serialized), and it
// does not need to.
func TestDecideKeepReadsGenMarker(t *testing.T) {
	self := Self{Ref: "a", IID: "i-a"}
	m := Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: 9, FilesGen: "3:ab", Clean: true, Gen: true}
	body, err := MarkerBody(5, m)
	if err != nil {
		t.Fatal(err)
	}
	v, err := DecodeLock(body, "e")
	if err != nil {
		t.Fatal(err)
	}
	recBody, _ := json.Marshal(LocalRecord{Marker: m, DB: FileID{1, 2, 3, 4}, WALEmpty: true, TreeDigest: "d"})
	var rec LocalRecord
	if err := json.Unmarshal(recBody, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Marker.Gen {
		t.Fatal("the local record serialized the marker format")
	}
	now := LocalNow{HaveRecord: true, Record: rec, DBExists: true, DB: rec.DB, WALEmpty: true, TreeDigest: "d"}
	if k, r := DecideKeep(v, self, "L1", now); !k || r != KeepKept {
		t.Fatalf("gen marker: keep %v %s", k, r)
	}
	m.Clean = false
	body, _ = MarkerBody(5, m)
	v, _ = DecodeLock(body, "e")
	if k, r := DecideKeep(v, self, "L1", now); k || r != KeepUnclean {
		t.Fatalf("unclean gen marker: keep %v %s", k, r)
	}
}

// SameRecord compares two markers' records, not their format: a local
// release record (no Gen) is the same release as the generations marker
// written from it.
func TestMarkerSameRecord(t *testing.T) {
	m := Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1", TXID: 9, FilesGen: "3:ab", Clean: true}
	g := m
	g.Gen = true
	if !m.SameRecord(g) || !g.SameRecord(m) || !m.SameRecord(m) {
		t.Fatal("the format changed the record")
	}
	g.TXID++
	if m.SameRecord(g) {
		t.Fatal("a different record matched")
	}
}

// min_txid (storage generations, Task 5 fix round 1): inside the marker
// record, round-tripped in either format, part of the record SameRecord
// compares, absent from markers that do not set it, and the take bound is
// the higher of it and a clean marker's TXID.
func TestMarkerMinTXID(t *testing.T) {
	for _, gen := range []bool{false, true} {
		m := Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L", Settled: true, MinTXID: 100, Gen: gen}
		body, err := MarkerBody(7, m)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), `"min_txid":100`) {
			t.Fatalf("body %s", body)
		}
		if u, err := UnknownFields(body); err != nil || len(u) != 0 {
			t.Fatalf("unknown top-level fields %v %v", u, err)
		}
		v, err := DecodeLock(body, `"e"`)
		if err != nil || v.Lock.Release == nil || v.Lock.Release.MinTXID != 100 || !v.Lock.Release.SameRecord(m) {
			t.Fatalf("decoded %+v %v", v.Lock.Release, err)
		}
		o := m
		o.MinTXID = 0
		if v.Lock.Release.SameRecord(o) {
			t.Fatal("SameRecord ignores min_txid")
		}
		if body, _ := MarkerBody(7, o); strings.Contains(string(body), "min_txid") {
			t.Fatalf("a marker without min_txid writes it: %s", body)
		}
	}
	for _, c := range []struct {
		m    Marker
		want uint64
	}{
		{Marker{TXID: 90, Clean: true}, 90},
		{Marker{TXID: 90}, 0},
		{Marker{MinTXID: 100}, 100},
		{Marker{TXID: 90, Clean: true, MinTXID: 100}, 100},
		{Marker{TXID: 120, Clean: true, MinTXID: 100}, 120},
	} {
		if got := c.m.TakeBound(); got != c.want {
			t.Fatalf("%+v: bound %d, want %d", c.m, got, c.want)
		}
	}
}

// Task 11b: a held generations lock carries its take's bound as
// carlos_min_txid, a field this binary knows (an older one refuses it as
// unknown, as it refuses every generations lock), so a holder dying
// before its switch or release does not drop the bound.
func TestHeldLockMinTXID(t *testing.T) {
	body := []byte(`{"generation":4,"expires_at":"2030-01-01T00:00:00Z","owner":"box/v1;ref=b;iid=i-b;pid=1;ha=1","carlos_generation":"g-00000000000000000004","carlos_min_txid":150}`)
	if u, err := UnknownFields(body); err != nil || len(u) != 0 {
		t.Fatalf("unknown fields %v %v: carlos_min_txid must be known", u, err)
	}
	v, err := DecodeLock(body, `"e"`)
	if err != nil || v.Lock.MinTXID != 150 || len(v.Unknown) != 0 || !v.Generations() {
		t.Fatalf("decoded %+v %v", v, err)
	}
	if again, _ := json.Marshal(v.Lock); string(again) != string(body) {
		t.Fatalf("round trip\n got %s\nwant %s", again, body)
	}
	// Left out when 0: a held lock without a bound is byte-for-byte today's.
	v.Lock.MinTXID = 0
	if again, _ := json.Marshal(v.Lock); strings.Contains(string(again), "carlos_min_txid") {
		t.Fatalf("a zero bound is written: %s", again)
	}
	// A value this binary cannot read is an error, never a missing bound.
	// null is malformed too: absent is the only way to say "no bound".
	for _, bad := range []string{`null`, `"150"`, `-1`, `1.5`, `true`, `{}`, `[]`} {
		b := strings.Replace(string(body), "150", bad, 1)
		if v, err := DecodeLock([]byte(b), ""); err == nil {
			t.Errorf("%s decoded: %+v", b, v)
		}
	}
	// The old-binary fence: a field outside a binary's known set refuses
	// the lock before any row of the table.
	if d := DecideAcquire(View{Lock: Lock{Owner: "box/v1;ref=b;iid=i-b;pid=1;ha=1"}, Unknown: []string{"carlos_min_txid"}}, Self{Ref: "a", IID: "i-a"}, time.Now(), time.Minute, Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }}); d.Reason != ReasonUnknownField {
		t.Fatalf("a binary that does not know the field: %+v", d)
	}
}

func TestViewTakeBound(t *testing.T) {
	for _, c := range []struct {
		name string
		v    View
		want uint64
	}{
		{"absent", View{Absent: true, Lock: Lock{MinTXID: 9}}, 0},
		{"held, no bound", View{Lock: Lock{GenName: "g-00000000000000000004"}}, 0},
		{"held with a bound", View{Lock: Lock{GenName: "g-00000000000000000004", MinTXID: 150}}, 150},
		{"clean marker", View{Lock: Lock{Release: &Marker{TXID: 90, Clean: true, Gen: true}}}, 90},
		{"settled marker with min_txid", View{Lock: Lock{Release: &Marker{Settled: true, MinTXID: 120, Gen: true}}}, 120},
		{"marker below the lock's own", View{Lock: Lock{MinTXID: 150, Release: &Marker{TXID: 90, Clean: true}}}, 150},
		{"marker above the lock's own", View{Lock: Lock{MinTXID: 50, Release: &Marker{TXID: 90, Clean: true}}}, 90},
	} {
		if got := c.v.TakeBound(); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}
