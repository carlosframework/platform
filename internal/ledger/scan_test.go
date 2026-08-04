package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// pagedFunc builds a PageFunc that serves the given pages in order, keyed by
// a cursor naming the page index — the same page-then-cursor shape the
// console's read door has.
func pagedFunc(pages [][]Step) (PageFunc, *[]Cursor) {
	var seen []Cursor
	fn := func(ctx context.Context, from Cursor, limit int) ([]Step, *Cursor, error) {
		seen = append(seen, from)
		idx := 0
		if strings.HasPrefix(from.Key, "page-") {
			if n, _ := fmt.Sscanf(from.Key, "page-%d", &idx); n != 1 {
				return nil, nil, fmt.Errorf("pagedFunc: bad cursor %q", from.Key)
			}
		}
		if idx >= len(pages) {
			return nil, nil, nil
		}
		var next *Cursor
		if idx+1 < len(pages) {
			next = &Cursor{Key: fmt.Sprintf("page-%d", idx+1), SHA256: "x"}
		}
		return pages[idx], next, nil
	}
	return fn, &seen
}

func idStep(id string) Step {
	return Step{
		Key: "ledgers/bab/platform/carbon/entries/" + id + ".json", SHA256: "x",
		Entry: Entry{Schema: Schema, Ledger: "carbon", Payload: json.RawMessage(fmt.Sprintf(`{"id":%q}`, id))},
	}
}

func idsOf(steps *[]string) func(Step) error {
	return func(s Step) error {
		var p struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(s.Entry.Payload, &p); err != nil {
			return err
		}
		*steps = append(*steps, p.ID)
		return nil
	}
}

func TestScanAllVisitsEveryEntryNewestFirst(t *testing.T) {
	pages := [][]Step{{idStep("c"), idStep("b")}, {idStep("a")}}
	fn, _ := pagedFunc(pages)

	var got []string
	n, err := ScanAll(context.Background(), fn, Cursor{}, 10000, idsOf(&got))
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("walked = %d, want 3 — the count is what lets a caller cross-check HEAD", n)
	}
	if strings.Join(got, ",") != "c,b,a" {
		t.Fatalf("visited %v, want every entry across both pages, newest first", got)
	}
}

// TestScanAllSeedsFromGivenCursor: the walk starts where the CALLER says,
// not at the zero cursor. apimode's ledgerScan seeds from HEAD's own cursor
// so its count check is honest, and that only works if ScanAll passes the
// seed straight through to the first page request.
func TestScanAllSeedsFromGivenCursor(t *testing.T) {
	fn, seen := pagedFunc([][]Step{{idStep("a")}})
	seed := Cursor{Key: "ledgers/bab/platform/carbon/entries/head.json", SHA256: strings.Repeat("a", 64)}

	if _, err := ScanAll(context.Background(), fn, seed, 10000, func(Step) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(*seen) == 0 || (*seen)[0] != seed {
		t.Fatalf("first page requested from %+v, want the seed cursor %+v", *seen, seed)
	}
}

func TestScanAllRefusesOverlongChain(t *testing.T) {
	var page []Step
	for i := range 5 {
		page = append(page, idStep(fmt.Sprintf("v%d", i)))
	}
	fn, _ := pagedFunc([][]Step{page})

	var got []string
	n, err := ScanAll(context.Background(), fn, Cursor{}, 3, idsOf(&got))
	if err == nil {
		t.Fatal("want a hard error when the chain exceeds maxWalk, got nil")
	}
	if n != 0 {
		t.Fatalf("walked = %d alongside an error, want 0 — a partial scan must never look like a complete one", n)
	}
	if !strings.Contains(err.Error(), "3") {
		t.Fatalf("error = %v, want it to name the cap it exceeded", err)
	}
}

func TestScanAllReturnsNothingOnPageError(t *testing.T) {
	boom := errors.New("entries door 404d mid-walk")
	calls := 0
	fn := PageFunc(func(ctx context.Context, from Cursor, limit int) ([]Step, *Cursor, error) {
		calls++
		if calls == 1 {
			next := Cursor{Key: "page-1", SHA256: "x"}
			return []Step{idStep("c")}, &next, nil
		}
		return nil, nil, boom
	})

	var got []string
	n, err := ScanAll(context.Background(), fn, Cursor{}, 10000, idsOf(&got))
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the page error surfaced unwrapped enough to match", err)
	}
	if n != 0 {
		t.Fatalf("walked = %d alongside a page error, want 0 — a dedup decision made against half a chain is not a dedup decision", n)
	}
}

func TestScanAllReturnsNothingOnVisitError(t *testing.T) {
	boom := errors.New("entry has an empty id")
	fn, _ := pagedFunc([][]Step{{idStep("c"), idStep("b")}, {idStep("a")}})

	n, err := ScanAll(context.Background(), fn, Cursor{}, 10000, func(s Step) error {
		if strings.Contains(s.Key, "b.json") {
			return boom
		}
		return nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the visit's own error", err)
	}
	if n != 0 {
		t.Fatalf("walked = %d alongside a visit error, want 0", n)
	}
}
