package provision

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestLifetimeOf(t *testing.T) {
	live := func(inc uint64) *HostIncarnation {
		return &HostIncarnation{Incarnation: inc, State: SlotLive, Account: "bab", App: "shop"}
	}
	migration := func(marker, etag string) *HostIncarnation {
		return &HostIncarnation{Incarnation: 1, State: SlotLive, Account: "bab", App: "shop",
			Intent: "migration " + marker, RecordETag: etag}
	}
	base := Record{Schema: 1, Host: "shop.example.com", App: "shop", Account: "bab"}
	with := func(f func(*Record)) *Record { r := base; f(&r); return &r }

	retiredSlot := live(3)
	retiredSlot.State = SlotRetired
	otherApp := live(3)
	otherApp.App = "other"

	cases := []struct {
		name string
		rec  *Record
		etag string
		slot *HostIncarnation
		want LifetimeVerdict
	}{
		{"retired record, no slot", with(func(r *Record) { r.Retired = true; r.Incarnation = 3 }), "e", nil, LifetimeStale},
		{"retired record, live slot", with(func(r *Record) { r.Retired = true; r.Incarnation = 3 }), "e", live(3), LifetimeStale},
		{"fieldless, no slot", &base, "e", nil, LifetimeValid},
		{"fieldless, slot present", &base, "e", live(1), LifetimeStale},
		{"marked, no slot", with(func(r *Record) { r.IncarnationMigrating = "m1" }), "e", nil, LifetimeValid},
		{"marked, matching migration slot", with(func(r *Record) { r.IncarnationMigrating = "m1" }), "e", migration("m1", "e"), LifetimeValid},
		{"marked, different etag", with(func(r *Record) { r.IncarnationMigrating = "m1" }), "e2", migration("m1", "e"), LifetimeStale},
		{"marked, different marker", with(func(r *Record) { r.IncarnationMigrating = "m2" }), "e", migration("m1", "e"), LifetimeStale},
		{"marked, plain live slot", with(func(r *Record) { r.IncarnationMigrating = "m1" }), "e", live(1), LifetimeStale},
		{"marked, migration slot of another app", with(func(r *Record) { r.IncarnationMigrating = "m1" }), "e",
			&HostIncarnation{Incarnation: 1, State: SlotLive, Account: "bab", App: "other", Intent: "migration m1", RecordETag: "e"}, LifetimeStale},
		{"incarnation, matching live slot", with(func(r *Record) { r.Incarnation = 3 }), "e", live(3), LifetimeValid},
		{"incarnation, no slot", with(func(r *Record) { r.Incarnation = 3 }), "e", nil, LifetimeStale},
		{"incarnation, other number", with(func(r *Record) { r.Incarnation = 3 }), "e", live(4), LifetimeStale},
		{"incarnation, retired slot", with(func(r *Record) { r.Incarnation = 3 }), "e", retiredSlot, LifetimeStale},
		{"incarnation, slot owned by another app", with(func(r *Record) { r.Incarnation = 3 }), "e", otherApp, LifetimeStale},
	}
	for _, c := range cases {
		if got := LifetimeOf(c.rec, c.etag, c.slot); got != c.want {
			t.Errorf("%s: LifetimeOf = %d, want %d", c.name, got, c.want)
		}
	}
}

func TestHostIncarnationKey(t *testing.T) {
	if got := HostIncarnationKey("shop.example.com"); got != "control/host-incarnations/shop.example.com.json" {
		t.Errorf("key = %q", got)
	}
	for _, bad := range []string{"", "../x", "a/b", "UPPER space"} {
		if got := HostIncarnationKey(bad); got != "" {
			t.Errorf("HostIncarnationKey(%q) = %q, want empty", bad, got)
		}
	}
}

func TestHostIncarnationWrites(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	const host = "shop.example.com"
	slot := HostIncarnation{Incarnation: 1, State: SlotLive, Account: "bab", App: "shop"}

	if got, etag, err := ReadHostIncarnation(ctx, s, host); got != nil || etag != "" || err != nil {
		t.Fatalf("absent read = %v %q %v, want nil, empty, nil", got, etag, err)
	}
	etag1, err := WriteHostIncarnation(ctx, s, host, slot, "")
	if err != nil || etag1 == "" {
		t.Fatalf("create-only: %q %v", etag1, err)
	}
	if _, err := WriteHostIncarnation(ctx, s, host, slot, ""); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("second create-only err = %v, want ErrCASConflict", err)
	}
	got, readTag, err := ReadHostIncarnation(ctx, s, host)
	if err != nil || got == nil || *got != slot || readTag != etag1 {
		t.Fatalf("read = %+v %q %v", got, readTag, err)
	}
	retired := slot
	retired.State = SlotRetired
	_, err = WriteHostIncarnation(ctx, s, host, retired, etag1)
	if err != nil {
		t.Fatalf("If-Match with the returned ETag: %v", err)
	}
	if _, err := WriteHostIncarnation(ctx, s, host, slot, etag1); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("stale ETag err = %v, want ErrCASConflict", err)
	}
	if got, _, _ := ReadHostIncarnation(ctx, s, host); got == nil || got.State != SlotRetired {
		t.Fatalf("stale write changed the slot: %+v", got)
	}

	for _, bad := range []HostIncarnation{
		{State: SlotLive, Account: "bab", App: "shop"},
		{Incarnation: 1, State: "bogus", Account: "bab", App: "shop"},
		{Incarnation: 1, State: SlotLive, App: "shop"},
		{Incarnation: 1, State: SlotLive, Account: "bab"},
	} {
		if _, err := WriteHostIncarnation(ctx, s, "other.example.com", bad, ""); !errors.Is(err, ErrSlotMalformed) {
			t.Errorf("invalid slot %+v: err = %v, want ErrSlotMalformed", bad, err)
		}
	}
	if keys, _ := s.List(ctx, "control/host-incarnations/other"); len(keys) != 0 {
		t.Errorf("an invalid slot left objects behind: %v", keys)
	}

	for _, body := range []string{`not json`, `{"incarnation":0,"state":"live","account":"bab","app":"shop"}`} {
		if _, err := s.Put(ctx, HostIncarnationKey("bad.example.com"), []byte(body), ""); err != nil {
			t.Fatal(err)
		}
		if _, _, err := ReadHostIncarnation(ctx, s, "bad.example.com"); !errors.Is(err, ErrSlotMalformed) {
			t.Errorf("body %q read err = %v, want ErrSlotMalformed", body, err)
		}
		if err := s.Delete(ctx, HostIncarnationKey("bad.example.com")); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTombstoneBodyKeepsTheSequence(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: "bab",
		Pool: "p", Region: "ie", Channel: "stable", Gate: "hash", Incarnation: 2, MoveSeq: 5, RecordSeq: 7,
		Replicas: []string{"uk"}}
	before, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	key := RecordKey("bab", "shop", "shop.example.com")
	etag, err := s.Put(ctx, key, before, "")
	if err != nil {
		t.Fatal(err)
	}
	body, err := TombstoneBody(before)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	var names []string
	for k := range fields {
		names = append(names, k)
	}
	sort.Strings(names)
	if got := strings.Join(names, ","); got != "account,app,host,incarnation,record_seq,retired,schema" {
		t.Fatalf("tombstone keys = %s", got)
	}
	if string(fields["record_seq"]) != "7" || string(fields["retired"]) != "true" || string(fields["incarnation"]) != "2" {
		t.Errorf("tombstone = %s", body)
	}
	if _, _, err := WriteRecord(ctx, s, key, before, body, etag); err != nil {
		t.Fatal(err)
	}
	raw, _, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var written Record
	if err := json.Unmarshal(raw, &written); err != nil {
		t.Fatal(err)
	}
	if written.RecordSeq != 8 || !written.Retired {
		t.Errorf("written tombstone = %s, want record_seq 8 and retired", raw)
	}

	// A record with an incarnation but no sequence: six keys, and writing the
	// tombstone grows no sequence.
	noSeq := []byte(`{"schema":1,"host":"shop.example.com","slug":"shop","app":"shop","account":"bab","region":"ie","incarnation":2,"move_seq":3}`)
	noSeqKey := RecordKey("bab", "shop", "other.example.com")
	noSeqETag, err := s.Put(ctx, noSeqKey, noSeq, "")
	if err != nil {
		t.Fatal(err)
	}
	body, err = TombstoneBody(noSeq)
	if err != nil {
		t.Fatal(err)
	}
	fields = nil
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 6 || string(fields["incarnation"]) != "2" || string(fields["retired"]) != "true" {
		t.Errorf("tombstone without a sequence = %s, want six keys with incarnation 2", body)
	}
	if _, ok := fields["record_seq"]; ok {
		t.Errorf("tombstone grew a sequence: %s", body)
	}
	if _, seq, err := WriteRecord(ctx, s, noSeqKey, noSeq, body, noSeqETag); err != nil || seq != 0 {
		t.Errorf("WriteRecord of a sequenceless tombstone = seq %d, err %v, want 0, nil", seq, err)
	}
	if raw, _, err := s.Get(ctx, noSeqKey); err != nil || strings.Contains(string(raw), "record_seq") {
		t.Errorf("written tombstone = %s %v, want no record_seq", raw, err)
	}

	legacy := []byte(`{"schema":1,"host":"shop.example.com","slug":"shop","app":"shop","account":"bab","region":"ie"}`)
	body, err = TombstoneBody(legacy)
	if err != nil {
		t.Fatal(err)
	}
	fields = nil
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 5 {
		// schema, host, account, app, retired: no incarnation, no sequence.
		t.Errorf("legacy tombstone = %s, want five keys", body)
	}
	if _, ok := fields["record_seq"]; ok {
		t.Errorf("legacy tombstone grew a sequence: %s", body)
	}

	if _, err := TombstoneBody([]byte(`not json`)); err == nil {
		t.Error("TombstoneBody accepted a body that is not JSON")
	}
}

// TestTombstoneBodyKeepsAnExemptKind (#1952): a tombstone is a record still,
// so it says when it cannot have held data. Of a record that may have, it
// carries no kind, and reads as one that may.
func TestTombstoneBodyKeepsAnExemptKind(t *testing.T) {
	for kind, want := range map[string]string{"static": "static", "service": "service", "instance": "", "odd": "", "": ""} {
		rec := Record{Schema: 1, Host: "shop.example.com", App: "shop", Account: "bab", Kind: kind, Incarnation: 2}
		before, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		body, err := TombstoneBody(before)
		if err != nil {
			t.Fatal(err)
		}
		var got Record
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatal(err)
		}
		if got.Kind != want || !got.Retired || got.DataKind() != rec.DataKind() {
			t.Errorf("tombstone of kind %q = %s, want kind %q", kind, body, want)
		}
	}
}

func TestGetRecordHidesATombstone(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	const host = "shop.example.com"
	key := RecordKey("bab", "shop", host)
	before := []byte(`{"schema":1,"host":"shop.example.com","slug":"shop","app":"shop","account":"bab","incarnation":2,"record_seq":3}`)
	etag, err := s.Put(ctx, key, before, "")
	if err != nil {
		t.Fatal(err)
	}
	if rec, _, err := GetRecordETag(ctx, s, "bab", "shop", host); err != nil || rec.Incarnation != 2 {
		t.Fatalf("live read = %+v %v", rec, err)
	}
	body, err := TombstoneBody(before)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteRecord(ctx, s, key, before, body, etag); err != nil {
		t.Fatal(err)
	}
	if _, _, err := GetRecordETag(ctx, s, "bab", "shop", host); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("GetRecordETag on a tombstone err = %v, want os.ErrNotExist", err)
	}
	if _, err := GetRecord(ctx, s, "bab", "shop", host); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("GetRecord on a tombstone err = %v, want os.ErrNotExist", err)
	}
	rec, raw, tag, err := GetRecordRaw(ctx, s, "bab", "shop", host)
	if err != nil || rec == nil || !rec.Retired || rec.Incarnation != 2 || len(raw) == 0 || tag == "" {
		t.Errorf("GetRecordRaw = %+v %s %q %v, want the tombstone", rec, raw, tag, err)
	}
	if _, _, _, err := GetRecordRaw(ctx, s, "bab", "shop", "absent.example.com"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("GetRecordRaw on an absent record err = %v, want os.ErrNotExist", err)
	}
}

func TestGetRecordRawReportsCorruptWithTheETag(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	cases := map[string]string{
		"not json":      `not json`,
		"wrong host":    `{"schema":1,"host":"other.example.com","app":"shop","account":"bab"}`,
		"wrong account": `{"schema":1,"host":"shop.example.com","app":"shop","account":"zzz"}`,
	}
	for name, body := range cases {
		key := RecordKey("bab", "shop", "shop.example.com")
		etag, err := s.Put(ctx, key, []byte(body), "")
		if err != nil {
			t.Fatal(err)
		}
		rec, raw, tag, err := GetRecordRaw(ctx, s, "bab", "shop", "shop.example.com")
		if !errors.Is(err, ErrRecordCorrupt) || rec != nil || string(raw) != body || tag != etag {
			t.Errorf("%s: GetRecordRaw = %+v %q %q %v, want ErrRecordCorrupt with raw and etag", name, rec, raw, tag, err)
		}
		if _, _, err := GetRecordETag(ctx, s, "bab", "shop", "shop.example.com"); err == nil {
			t.Errorf("%s: GetRecordETag accepted a corrupt record", name)
		}
		if err := s.Delete(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
}
