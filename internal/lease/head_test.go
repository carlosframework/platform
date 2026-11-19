package lease_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

const headLoc = "instances/shop.example.com"

func sampleHead() lease.Head {
	at := time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC)
	return lease.Head{
		V:          1,
		Generation: replicagen.Name(42),
		CreatedBy: lease.HeadCreator{LockGeneration: 42, Box: "box-a", IID: "i-0abc",
			Lifetime: "inc-1", At: at},
		StartTXID:   1234,
		Predecessor: replicagen.Name(37),
		History: []lease.HeadHistory{{Generation: replicagen.Name(37), StartTXID: 900,
			CreatedAt: at.Add(-time.Hour), EndedAt: at}},
	}
}

func TestHeadRoundTripAndCAS(t *testing.T) {
	ctx := t.Context()
	st := release.NewDirStore(t.TempDir())

	if h, etag, found, err := lease.ReadHead(ctx, st, headLoc); err != nil || found || etag != "" || !reflect.DeepEqual(h, lease.Head{}) {
		t.Fatalf("ReadHead(absent) = %+v, %q, %v, %v; want zero, not found, nil", h, etag, found, err)
	}

	want := sampleHead()
	etag, err := lease.PutHead(ctx, st, headLoc, want, "")
	if err != nil || etag == "" {
		t.Fatalf("PutHead(create) = %q, %v", etag, err)
	}
	body, _, err := st.Get(ctx, headLoc+"/head.json")
	if err != nil {
		t.Fatalf("head.json not at <loc>/head.json: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"v", "generation", "created_by", "start_txid", "predecessor", "history"} {
		if _, ok := fields[k]; !ok {
			t.Errorf("head.json lacks %q: %s", k, body)
		}
	}
	if len(fields) != 6 {
		t.Errorf("head.json has %d fields, want 6: %s", len(fields), body)
	}
	cb := fields["created_by"].(map[string]any)
	for _, k := range []string{"lock_generation", "box", "iid", "lifetime", "at"} {
		if _, ok := cb[k]; !ok {
			t.Errorf("created_by lacks %q: %s", k, body)
		}
	}
	if cb["at"] != "2026-11-12T10:00:00Z" {
		t.Errorf("created_by.at = %v, want RFC 3339 UTC", cb["at"])
	}
	hist := fields["history"].([]any)[0].(map[string]any)
	for _, k := range []string{"generation", "start_txid", "created_at", "ended_at"} {
		if _, ok := hist[k]; !ok {
			t.Errorf("history[0] lacks %q: %s", k, body)
		}
	}

	got, readTag, found, err := lease.ReadHead(ctx, st, headLoc)
	if err != nil || !found || readTag != etag || !reflect.DeepEqual(got, want) {
		t.Fatalf("ReadHead = %+v, %q, %v, %v; want %+v, %q", got, readTag, found, err, want, etag)
	}

	// A second create-only write loses.
	if _, err := lease.PutHead(ctx, st, headLoc, want, ""); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("second create-only PutHead = %v, want ErrCASConflict", err)
	}

	// A switch by If-Match succeeds once; the stale ETag then loses.
	next := want
	next.Generation, next.Predecessor = replicagen.Name(50), want.Generation
	next.CreatedBy.LockGeneration = 50
	etag2, err := lease.PutHead(ctx, st, headLoc, next, etag)
	if err != nil || etag2 == etag {
		t.Fatalf("PutHead(If-Match) = %q, %v", etag2, err)
	}
	if _, err := lease.PutHead(ctx, st, headLoc, want, etag); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("stale If-Match PutHead = %v, want ErrCASConflict", err)
	}
	if got, _, _, _ := lease.ReadHead(ctx, st, headLoc); got.Generation != next.Generation {
		t.Fatalf("head moved to %q, want %q", got.Generation, next.Generation)
	}
}

func TestReadHeadRefusesBadBodies(t *testing.T) {
	ctx := t.Context()
	good, err := json.Marshal(sampleHead())
	if err != nil {
		t.Fatal(err)
	}
	edit := func(f func(m map[string]any)) []byte {
		var m map[string]any
		if err := json.Unmarshal(good, &m); err != nil {
			t.Fatal(err)
		}
		f(m)
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for name, body := range map[string][]byte{
		"v2":               edit(func(m map[string]any) { m["v"] = 2 }),
		"no v":             edit(func(m map[string]any) { delete(m, "v") }),
		"claim generation": edit(func(m map[string]any) { m["generation"] = "g-42" }),
		"root generation":  edit(func(m map[string]any) { m["generation"] = "@root" }),
		"empty generation": edit(func(m map[string]any) { m["generation"] = "" }),
		"traversal":        edit(func(m map[string]any) { m["generation"] = "../x" }),
		"bad predecessor":  edit(func(m map[string]any) { m["predecessor"] = "g-37" }),
		"bad history":      edit(func(m map[string]any) { m["history"].([]any)[0].(map[string]any)["generation"] = "g-0000/" }),
		"not json":         []byte("{"),
		"empty body":       {},
		"trailing data":    append(append([]byte{}, good...), []byte(`{}`)...),
		"trailing ]":       append(append([]byte{}, good...), ']'),
		"trailing }":       append(append([]byte{}, good...), '}'),
		"trailing ws ]":    append(append([]byte{}, good...), []byte(" \n]")...),
	} {
		t.Run(name, func(t *testing.T) {
			st := release.NewDirStore(t.TempDir())
			if _, err := st.Put(ctx, headLoc+"/head.json", body, ""); err != nil {
				t.Fatal(err)
			}
			if h, _, found, err := lease.ReadHead(ctx, st, headLoc); err == nil {
				t.Fatalf("ReadHead(%s) = %+v, found %v, nil error; want an error", body, h, found)
			}
		})
	}
	// Trailing whitespace after the object is still one valid JSON value.
	{
		st := release.NewDirStore(t.TempDir())
		if _, err := st.Put(ctx, headLoc+"/head.json", append(append([]byte{}, good...), []byte(" \n\t\r\n")...), ""); err != nil {
			t.Fatal(err)
		}
		if got, _, found, err := lease.ReadHead(ctx, st, headLoc); err != nil || !found || !reflect.DeepEqual(got, sampleHead()) {
			t.Fatalf("ReadHead(trailing whitespace) = %+v, %v, %v; want the head", got, found, err)
		}
	}
	// The root generation is a valid predecessor (the migration) and an
	// empty one is a first wake.
	for _, pred := range []string{replicagen.Root, ""} {
		st := release.NewDirStore(t.TempDir())
		h := sampleHead()
		h.Predecessor, h.History = pred, nil
		if _, err := lease.PutHead(ctx, st, headLoc, h, ""); err != nil {
			t.Fatalf("PutHead(predecessor %q) = %v", pred, err)
		}
		if got, _, found, err := lease.ReadHead(ctx, st, headLoc); err != nil || !found || got.Predecessor != pred {
			t.Fatalf("ReadHead(predecessor %q) = %+v, %v, %v", pred, got, found, err)
		}
	}
}

func TestPutHeadRefusesBadHeads(t *testing.T) {
	ctx := t.Context()
	st := release.NewDirStore(t.TempDir())
	for name, mut := range map[string]func(h *lease.Head){
		"v0":               func(h *lease.Head) { h.V = 0 },
		"claim generation": func(h *lease.Head) { h.Generation = "g-42" },
		"root generation":  func(h *lease.Head) { h.Generation = replicagen.Root },
		"bad history":      func(h *lease.Head) { h.History[0].Generation = "x" },
	} {
		h := sampleHead()
		mut(&h)
		if _, err := lease.PutHead(ctx, st, headLoc, h, ""); err == nil {
			t.Errorf("PutHead(%s) = nil error", name)
		}
	}
	for _, loc := range []string{"", headLoc + "/"} {
		if _, err := lease.PutHead(ctx, st, loc, sampleHead(), ""); err == nil {
			t.Errorf("PutHead(loc %q) = nil error", loc)
		}
		if _, _, _, err := lease.ReadHead(ctx, st, loc); err == nil {
			t.Errorf("ReadHead(loc %q) = nil error", loc)
		}
	}
	if keys, err := st.List(ctx, ""); err != nil || len(keys) != 0 {
		t.Fatalf("refused PutHeads wrote %v (%v)", keys, err)
	}
}

func TestTrimHistoryDropsEndedOutsideWindow(t *testing.T) {
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	window := 7 * 24 * time.Hour
	entry := func(n int64, ago time.Duration) lease.HeadHistory {
		return lease.HeadHistory{Generation: replicagen.Name(n), EndedAt: now.Add(-ago)}
	}
	in := []lease.HeadHistory{
		entry(9, time.Hour),
		entry(8, 6*24*time.Hour),
		entry(7, window-time.Second),
		entry(6, window), // exactly at the edge: not after now-window
		entry(5, 8*24*time.Hour),
		entry(4, 30*24*time.Hour),
	}
	orig := append([]lease.HeadHistory(nil), in...)
	got := lease.TrimHistory(in, now, window)
	var names []string
	for _, h := range got {
		names = append(names, h.Generation)
	}
	want := []string{replicagen.Name(9), replicagen.Name(8), replicagen.Name(7)}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("TrimHistory = %v, want %v (newest first)", names, want)
	}
	if !reflect.DeepEqual(in, orig) {
		t.Fatalf("TrimHistory changed its input")
	}
	if got := lease.TrimHistory(nil, now, window); got == nil || len(got) != 0 {
		t.Fatalf("TrimHistory(nil) = %#v, want an empty, non-nil slice", got)
	}
}
