package provision

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// The hostname history (nearest-region never-reuse plan, Task 2; spec
// 2026-10-26-nearest-region-without-claims-design.md §1): a create-only mark
// per hostname that may hold data, the data-kind predicate that decides who
// marks, and the mode and floor objects beside the marks.

func TestMarkHostUsedCreateOnly(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	at := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	first := HostUse{Host: "shop.example.com", Account: "bab", App: "shop", Kind: "instance", Source: "create", At: at}
	fresh, err := MarkHostUsed(ctx, s, first)
	if err != nil || !fresh {
		t.Fatalf("first mark = (%v, %v), want (true, nil)", fresh, err)
	}
	key := HostsUsedKey("shop.example.com")
	if key != "control/hosts-used/shop.example.com.json" {
		t.Fatalf("HostsUsedKey = %q", key)
	}
	before, _, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	second := first
	second.Account, second.App, second.At = "other", "other", at.Add(time.Hour)
	fresh, err = MarkHostUsed(ctx, s, second)
	if err != nil || fresh {
		t.Fatalf("second mark = (%v, %v), want (false, nil)", fresh, err)
	}
	after, _, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("the second mark changed the body:\n%s\n%s", before, after)
	}
	used, err := HostIsUsed(ctx, s, "shop.example.com")
	if err != nil || !used {
		t.Fatalf("HostIsUsed = (%v, %v), want (true, nil)", used, err)
	}
	used, err = HostIsUsed(ctx, s, "other.example.com")
	if err != nil || used {
		t.Fatalf("HostIsUsed of an unmarked host = (%v, %v), want (false, nil)", used, err)
	}
}

func TestMarkHostUsedRefusesABadHost(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	for _, host := range []string{"", "Shop.example.com", "shop.example.com.", "../x", "a/b"} {
		if HostsUsedKey(host) != "" {
			t.Errorf("HostsUsedKey(%q) = %q, want empty", host, HostsUsedKey(host))
		}
		if fresh, err := MarkHostUsed(context.Background(), s, HostUse{Host: host}); err == nil || fresh {
			t.Errorf("MarkHostUsed(%q) = (%v, %v), want an error", host, fresh, err)
		}
	}
}

// failingStore fails every call with err.
type failingStore struct {
	release.Store
	err error
}

func (f failingStore) Get(context.Context, string) ([]byte, string, error) { return nil, "", f.err }
func (f failingStore) Put(context.Context, string, []byte, string) (string, error) {
	return "", f.err
}

func TestMarkHostUsedStoreError(t *testing.T) {
	down := errors.New("the bucket did not answer")
	s := failingStore{Store: release.NewDirStore(t.TempDir()), err: down}
	fresh, err := MarkHostUsed(context.Background(), s, HostUse{Host: "shop.example.com"})
	if !errors.Is(err, down) || fresh {
		t.Fatalf("MarkHostUsed = (%v, %v), want the store's error", fresh, err)
	}
	if used, err := HostIsUsed(context.Background(), s, "shop.example.com"); !errors.Is(err, down) || used {
		t.Fatalf("HostIsUsed = (%v, %v), want the store's error", used, err)
	}
}

func TestDataKindExemptsStaticAndService(t *testing.T) {
	for _, c := range []struct {
		rec  Record
		want bool
	}{
		{Record{}, true},
		{Record{Kind: "instance"}, true},
		{Record{Kind: "instance", Addrs: []string{"10.0.0.1:8080"}}, true},
		{Record{Kind: "instance", Addr: "10.0.0.1:8080"}, true},
		{Record{Kind: "static"}, false},
		{Record{Kind: "service", Addrs: []string{"10.0.0.1:8080"}}, false},
	} {
		if got := c.rec.DataKind(); got != c.want {
			t.Errorf("Record{Kind: %q, Addrs: %v, Addr: %q}.DataKind() = %v, want %v", c.rec.Kind, c.rec.Addrs, c.rec.Addr, got, c.want)
		}
	}
}

func TestHostsModeDefaultsIncomplete(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	mode, etag, err := ReadHostsMode(ctx, s)
	if err != nil || mode != HostsModeIncomplete || etag != "" {
		t.Fatalf("ReadHostsMode of an empty store = (%q, %q, %v), want (incomplete, \"\", nil)", mode, etag, err)
	}
	tag, err := WriteHostsMode(ctx, s, HostsModeInvalidated, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WriteHostsMode(ctx, s, HostsModeActive, ""); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("a create-only mode write over a present one = %v, want a conflict", err)
	}
	if _, err := WriteHostsMode(ctx, s, HostsModeActive, tag); err != nil {
		t.Fatal(err)
	}
	mode, _, err = ReadHostsMode(ctx, s)
	if err != nil || mode != HostsModeActive {
		t.Fatalf("ReadHostsMode = (%q, %v), want active", mode, err)
	}
	if _, err := WriteHostsMode(ctx, s, "sideways", ""); err == nil {
		t.Fatal("WriteHostsMode accepted an unknown mode")
	}
	// An unknown mode in the store is an error, never a default.
	if _, err := s.Put(ctx, HostsModeKey, []byte(`{"mode":"sideways"}`), ""); err == nil {
		t.Fatal("the mode key was writable create-only while present")
	}
	_, etag, _ = ReadHostsMode(ctx, s)
	if _, err := s.Put(ctx, HostsModeKey, []byte(`{"mode":"sideways"}`), etag); err != nil {
		t.Fatal(err)
	}
	if mode, _, err := ReadHostsMode(ctx, s); err == nil {
		t.Fatalf("ReadHostsMode of an unknown mode = %q, want an error", mode)
	}
	// The mode and floor keys never parse as marks.
	if HostsUsedKey("@mode") != "" || HostsUsedKey("@floor") != "" {
		t.Fatal("a mode or floor name passes as a host")
	}
}

func TestHostsFloorRoundTrips(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	f, etag, err := ReadHostsFloor(ctx, s)
	if err != nil || f != nil || etag != "" {
		t.Fatalf("ReadHostsFloor of an empty store = (%v, %q, %v), want nothing", f, etag, err)
	}
	if _, err := WriteHostsFloor(ctx, s, HostsFloor{Version: "v0.29.0", Commit: "0123456789abcdef0123456789abcdef01234567"}, ""); err != nil {
		t.Fatal(err)
	}
	f, _, err = ReadHostsFloor(ctx, s)
	if err != nil || f == nil || f.Version != "v0.29.0" || f.Commit != "0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("ReadHostsFloor = (%+v, %v)", f, err)
	}
}

// TestWriteHostsFloorRefusesNoCommit (#442): a floor that names only a
// version is refused by roll-console.sh (a tag can be moved), so it is never
// written: the old floor stays as it was.
func TestWriteHostsFloorRefusesNoCommit(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if _, err := WriteHostsFloor(ctx, s, HostsFloor{Version: "v0.28.28"}, ""); err == nil {
		t.Fatal("a floor with no commit was written")
	}
	if f, _, err := ReadHostsFloor(ctx, s); err != nil || f != nil {
		t.Fatalf("after the refusal the floor is (%+v, %v), want none", f, err)
	}
}

// TestWriteRecordRefusesKindChange: a record's kind is fixed at create, so
// an exempt record (static, service) can never become a data kind in place
// and skip the mark its create would have written.
func TestWriteRecordRefusesKindChange(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	key := RecordKey("bab", "shop", "shop.example.com")
	body := func(kind string) []byte {
		if kind == "-" {
			return []byte(`{"schema":1,"host":"shop.example.com","slug":"shop","app":"shop","account":"bab","channel":"stable","created_at":"2026-10-26T09:00:00Z"}`)
		}
		return []byte(`{"schema":1,"host":"shop.example.com","slug":"shop","app":"shop","account":"bab","channel":"stable","created_at":"2026-10-26T09:00:00Z","kind":"` + kind + `"}`)
	}
	tag, _, err := WriteRecord(ctx, s, key, []byte(`{}`), body("static"), "")
	if err != nil {
		t.Fatalf("a create from {} of any kind: %v", err)
	}
	if _, _, err := WriteRecord(ctx, s, key, body("static"), body("instance"), tag); !errors.Is(err, ErrKindChange) {
		t.Fatalf("static to instance = %v, want ErrKindChange", err)
	}
	if _, _, err := WriteRecord(ctx, s, key, body("static"), body("-"), tag); !errors.Is(err, ErrKindChange) {
		t.Fatalf("static to an absent kind = %v, want ErrKindChange", err)
	}
	if _, _, err := WriteRecord(ctx, s, key, body("static"), body("service"), tag); !errors.Is(err, ErrKindChange) {
		t.Fatalf("static to service = %v, want ErrKindChange", err)
	}
	if raw, _, _ := s.Get(ctx, key); !bytes.Equal(raw, body("static")) {
		t.Fatalf("a refused kind change wrote %s", raw)
	}
	if tag, _, err = WriteRecord(ctx, s, key, body("static"), body("static"), tag); err != nil {
		t.Fatalf("same kind: %v", err)
	}
	// "" and "instance" are one kind.
	key2 := RecordKey("bab", "shop", "two.example.com")
	tag2, _, err := WriteRecord(ctx, s, key2, []byte(`{}`), body("-"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteRecord(ctx, s, key2, body("-"), body("instance"), tag2); err != nil {
		t.Fatalf("absent kind to instance: %v", err)
	}
	// Retiring a static record lands, and so does a tombstone that keeps
	// no kind, as they were written before #1952.
	tomb, err := TombstoneBody(body("static"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteRecord(ctx, s, key, body("static"), tomb, tag); err != nil {
		t.Fatalf("tombstoning a static record: %v", err)
	}
	key3 := RecordKey("bab", "shop", "three.example.com")
	tag3, _, err := WriteRecord(ctx, s, key3, []byte(`{}`), body("static"), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := WriteRecord(ctx, s, key3, body("static"), bytes.Replace(tomb, []byte(`"kind":"static",`), nil, 1), tag3); err != nil {
		t.Fatalf("tombstoning a static record with no kind: %v", err)
	}
}

// TestWriteRecordKindReadsAsReadersDo (Astra Task 2 round 1, P1): the kind
// check decodes as DecodeRecord does (case-insensitive names, the later
// match wins) and checks the bytes actually written, after the sequence
// re-encoding, so alias spellings cannot carry a kind change past it.
func TestWriteRecordKindReadsAsReadersDo(t *testing.T) {
	ctx := context.Background()
	const ident = `"schema":1,"host":"shop.example.com","slug":"shop","app":"shop","account":"bab","channel":"stable","created_at":"2026-10-26T09:00:00Z"`
	key := RecordKey("bab", "shop", "shop.example.com")
	put := func(t *testing.T, s release.Store, raw string) string {
		t.Helper()
		tag, err := s.Put(ctx, key, []byte(raw), "")
		if err != nil {
			t.Fatal(err)
		}
		return tag
	}
	t.Run("aliases reordered by hand", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		before := `{` + ident + `,"kind":"instance","Kind":"static"}` // reads static
		after := `{` + ident + `,"Kind":"static","kind":"instance"}`  // reads instance
		if got := mustDecodeKind(t, before); got != "static" {
			t.Fatalf("fixture: before reads %q", got)
		}
		tag := put(t, s, before)
		if _, _, err := WriteRecord(ctx, s, key, []byte(before), []byte(after), tag); !errors.Is(err, ErrKindChange) {
			t.Fatalf("static to instance by alias order = %v, want ErrKindChange", err)
		}
	})
	t.Run("aliases reordered by the sequence advance", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		raw := `{` + ident + `,"record_seq":1,"kind":"instance","Kind":"static"}` // reads static
		tag := put(t, s, raw)
		// The same bytes, re-encoded by AdvanceRecordSequence in sorted key
		// order ("Kind" before "kind"), would read as instance.
		if _, _, err := WriteRecord(WithRecordSequence(ctx), s, key, []byte(raw), []byte(raw), tag); !errors.Is(err, ErrKindChange) {
			t.Fatalf("a sequence advance that flips the read kind = %v, want ErrKindChange", err)
		}
		if got, _, _ := s.Get(ctx, key); string(got) != raw {
			t.Fatalf("the refused write landed: %s", got)
		}
	})
	t.Run("a same-kind typed update over another spelling", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		before := `{` + ident + `,"Kind":"static"}`
		tag := put(t, s, before)
		if _, _, err := WriteRecord(ctx, s, key, []byte(before), []byte(`{`+ident+`,"kind":"static"}`), tag); err != nil {
			t.Fatalf("static to static, respelled: %v", err)
		}
	})
}

func mustDecodeKind(t *testing.T, raw string) string {
	t.Helper()
	rec, err := DecodeRecord([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return rec.Kind
}

// TestHostsStateRoundTrips: the mode object carries the window's facts
// beside the mode (merge B), and a merge-A body, mode alone, still reads.
func TestHostsStateRoundTrips(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	st, etag, err := ReadHostsState(ctx, s)
	if err != nil || st.Mode != HostsModeIncomplete || etag != "" {
		t.Fatalf("empty = %+v %q %v", st, etag, err)
	}
	if _, err := s.Put(ctx, HostsModeKey, []byte(`{"mode":"incomplete"}`), ""); err != nil {
		t.Fatal(err)
	}
	st, etag, err = ReadHostsState(ctx, s)
	if err != nil || st.Mode != HostsModeIncomplete || etag == "" {
		t.Fatalf("merge-A body = %+v %q %v", st, etag, err)
	}
	want := HostsState{Mode: HostsModeInvalidated, RegionTargets: []string{"box:a", "bucket:b"},
		Closed: []string{"fleet:f"}, Examined: []string{"region:uk"}, Reason: "r"}
	if _, err := WriteHostsState(ctx, s, want, etag); err != nil {
		t.Fatal(err)
	}
	got, _, err := ReadHostsState(ctx, s)
	if err != nil || got.Mode != want.Mode || len(got.RegionTargets) != 2 || got.Closed[0] != "fleet:f" || got.Examined[0] != "region:uk" || got.Reason != "r" {
		t.Fatalf("round trip = %+v %v", got, err)
	}
	if mode, _, err := ReadHostsMode(ctx, s); err != nil || mode != HostsModeInvalidated {
		t.Fatalf("ReadHostsMode = %q %v", mode, err)
	}
	if _, err := WriteHostsState(ctx, s, HostsState{Mode: "sideways"}, ""); err == nil {
		t.Fatal("an unknown mode was written")
	}
}
