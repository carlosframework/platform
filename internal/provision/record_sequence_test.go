package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The migration marker in the write primitive (self-serve moves plan 1,
// Task 5): a record carrying incarnation_migrating refuses every writer that
// does not carry the marker's own id.

const markHost = "shop.example.com"

// markedFixture is a legacy record of bab/shop at shop.example.com marked by
// migration m1 through WriteRecord, as the console's step (1) writes it.
func markedFixture(t *testing.T) (release.Store, []byte, string) {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	rec := Record{Schema: 1, Host: markHost, Slug: "shop", App: "shop", Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	key := RecordKey("bab", "shop", markHost)
	raw, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	marked, err := MarkMigrating(raw, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteRecord(WithMigration(WithRecordSequence(ctx), "m1"), s, key, raw, marked, etag); err != nil {
		t.Fatalf("the marker write: %v", err)
	}
	raw, etag, err = s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if got := mustDecode(t, raw); got.IncarnationMigrating != "m1" || got.RecordSeq != 1 {
		t.Fatalf("marked record = %s, want marker m1 with record_seq 1", raw)
	}
	return s, raw, etag
}

func mustDecode(t *testing.T, raw []byte) Record {
	t.Helper()
	rec, err := DecodeRecord(raw)
	if err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return rec
}

// shortMigrationWait bounds updateRecordSeeding's wait for a test.
func shortMigrationWait(t *testing.T, wait time.Duration) {
	t.Helper()
	t.Cleanup(SetRecordMigrationWaitForTest(wait, wait/10))
}

func TestWriteRecordRefusesAMarkedRecordWithoutTheMigrationContext(t *testing.T) {
	s, raw, etag := markedFixture(t)
	ctx := context.Background()
	key := RecordKey("bab", "shop", markHost)
	body := bytes.Replace(raw, []byte(`"channel":"stable"`), []byte(`"channel":"beta"`), 1)
	for name, wctx := range map[string]context.Context{
		"no context":         ctx,
		"the sequence alone": WithRecordSequence(ctx),
		"another migration":  WithMigration(WithRecordSequence(ctx), "m2"),
		"an empty migration": WithMigration(ctx, ""),
		"under a judge":      WithLifetimes(ctx, NewLifetimeJudge()),
		"a near id":          WithMigration(ctx, "m1-not"),
	} {
		_, _, err := WriteRecord(wctx, s, key, raw, body, etag)
		if !errors.Is(err, ErrRecordMigrating) || !errors.Is(err, release.ErrCASConflict) {
			t.Fatalf("%s: WriteRecord = %v, want ErrRecordMigrating, which is a CAS conflict", name, err)
		}
	}
	// The ordinary updaters wait for the marker, then give up with it.
	shortMigrationWait(t, 50*time.Millisecond)
	start := time.Now()
	err := SetRecordRegion(WithLifetimes(ctx, NewLifetimeJudge()), s, "bab", "shop", markHost, "uk")
	if !errors.Is(err, ErrRecordMigrating) {
		t.Fatalf("SetRecordRegion = %v, want ErrRecordMigrating after the wait", err)
	}
	if waited := time.Since(start); waited < 50*time.Millisecond {
		t.Fatalf("SetRecordRegion gave up after %v, before the wait", waited)
	}
	if now, tag, _ := s.Get(ctx, key); !bytes.Equal(now, raw) || tag != etag {
		t.Fatalf("record = %s, want the marked record untouched", now)
	}
}

func TestWriteRecordAllowsTheMigrationsOwnWrite(t *testing.T) {
	s, raw, etag := markedFixture(t)
	ctx := WithMigration(WithRecordSequence(context.Background()), "m1")
	key := RecordKey("bab", "shop", markHost)
	final, err := FinishMigration(raw)
	if err != nil {
		t.Fatal(err)
	}
	tag, seq, err := WriteRecord(ctx, s, key, raw, final, etag)
	if err != nil || seq != 2 {
		t.Fatalf("the migration's own write = %d %v, want record_seq 2", seq, err)
	}
	now, cur, _ := s.Get(context.Background(), key)
	got := mustDecode(t, now)
	if cur != tag || got.Incarnation != 1 || got.IncarnationMigrating != "" || got.RecordSeq != 2 || got.Channel != "stable" {
		t.Fatalf("record = %s, want incarnation 1, no marker, record_seq 2, the rest kept", now)
	}
	// Once the marker is gone every writer is admitted again.
	if err := SetRecordRegion(context.Background(), s, "bab", "shop", markHost, "uk"); err != nil {
		t.Fatalf("an update after the migration = %v", err)
	}
}

func TestCreateOnlyWriteIgnoresTheMarker(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := RecordKey("bab", "shop", markHost)
	rec := Record{Schema: 1, Host: markHost, Slug: "shop", App: "shop", Account: "bab", Channel: "stable", IncarnationMigrating: "m1", CreatedAt: time.Now().UTC()}
	body, _ := json.Marshal(rec)
	if _, _, err := WriteRecord(ctx, s, key, []byte(`{}`), body, ""); err != nil {
		t.Fatalf("a create-only write of a marked body = %v, want it written", err)
	}
	// A create over a marked record is the plain create conflict, not the
	// marker's refusal.
	_, _, err := WriteRecord(ctx, s, key, []byte(`{}`), body, "")
	if !errors.Is(err, release.ErrCASConflict) || errors.Is(err, ErrRecordMigrating) {
		t.Fatalf("a create over a marked record = %v, want the plain CAS conflict", err)
	}
}

func TestClaimRawUpdateRecordSurfacesTheMarker(t *testing.T) {
	for _, judged := range []bool{false, true} {
		s, raw, etag := markedFixture(t)
		ctx := context.Background()
		if judged {
			ctx = WithLifetimes(ctx, NewLifetimeJudge())
		}
		// A long wait: the whole-record update must not take it.
		shortMigrationWait(t, time.Minute)
		rec := mustDecode(t, raw)
		rec.Channel = "beta"
		start := time.Now()
		err := UpdateRecord(ctx, s, rec, etag)
		if !errors.Is(err, ErrRecordMigrating) || !errors.Is(err, release.ErrCASConflict) {
			t.Fatalf("judged %v: UpdateRecord = %v, want ErrRecordMigrating as it comes", judged, err)
		}
		if waited := time.Since(start); waited > 5*time.Second {
			t.Fatalf("judged %v: UpdateRecord waited %v; it returns the marker at once", judged, waited)
		}
		if now, _, _ := s.Get(context.Background(), RecordKey("bab", "shop", markHost)); !bytes.Equal(now, raw) {
			t.Fatalf("judged %v: record = %s, want it untouched", judged, now)
		}
	}
}

func TestUpdaterWaitEndsWithItsContext(t *testing.T) {
	s, raw, _ := markedFixture(t)
	shortMigrationWait(t, time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	start := time.Now()
	err := SetRecordRegion(ctx, s, "bab", "shop", markHost, "uk")
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrRecordMigrating) {
		t.Fatalf("SetRecordRegion = %v, want the cancellation, wrapped with the marker", err)
	}
	if waited := time.Since(start); waited > 10*time.Second {
		t.Fatalf("SetRecordRegion waited %v after its context ended", waited)
	}
	if now, _, _ := s.Get(context.Background(), RecordKey("bab", "shop", markHost)); !bytes.Equal(now, raw) {
		t.Fatalf("record = %s, want it untouched", now)
	}
}

func TestTheMarkerIsTheOneDecodeRecordReads(t *testing.T) {
	s, raw, etag := markedFixture(t)
	ctx := context.Background()
	key := RecordKey("bab", "shop", markHost)
	// Add an earlier spelling with another value: DecodeRecord, and so the
	// judge and the console, read the later m1.
	two := bytes.Replace(raw, []byte(`{`), []byte(`{"Incarnation_Migrating":"other",`), 1)
	tag, err := s.Put(ctx, key, two, etag)
	if err != nil {
		t.Fatal(err)
	}
	if got := mustDecode(t, two).IncarnationMigrating; got != "m1" {
		t.Fatalf("DecodeRecord reads %q, want m1", got)
	}
	if got, err := RecordMarker(two); err != nil || got != "m1" {
		t.Fatalf("RecordMarker = %q %v, want m1", got, err)
	}
	if _, _, err := WriteRecord(WithMigration(ctx, "other"), s, key, two, two, tag); !errors.Is(err, ErrRecordMigrating) {
		t.Fatalf("the other spelling's id = %v, want refused", err)
	}
	// Marking and finishing replace every spelling.
	marked, err := MarkMigrating(two, "m2")
	if err != nil || bytes.Contains(marked, []byte("Incarnation_Migrating")) || mustDecode(t, marked).IncarnationMigrating != "m2" {
		t.Fatalf("MarkMigrating = %s %v, want one spelling carrying m2", marked, err)
	}
	if _, _, err := WriteRecord(WithMigration(WithRecordSequence(ctx), "m1"), s, key, two, marked, tag); err != nil {
		t.Fatalf("the marker's own id = %v, want admitted", err)
	}
	final, err := FinishMigration(two)
	if err != nil || bytes.Contains(final, []byte("ncarnation_")) || mustDecode(t, final).Incarnation != 1 {
		t.Fatalf("FinishMigration = %s %v, want no marker in any spelling", final, err)
	}
	if _, err := RecordMarker([]byte(`{"incarnation_migrating":7}`)); !errors.Is(err, ErrRecordSequence) {
		t.Fatalf("a marker that is not a string = %v, want ErrRecordSequence", err)
	}
}
