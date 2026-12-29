package lease_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Where a generation ends (#2176): at its newest upload, or at its newest
// snapshot when that reaches further and the release that wrote the
// generation is trusted to store only snapshots of one moment.

// trusted is genHead by a take that records what its snapshots can be
// trusted for.
func trusted(gen string) lease.Head {
	h := genHead(gen)
	h.CreatedBy.Writer = lease.WriterOneMoment
	return h
}

func startedAt(h lease.Head, txid uint64) lease.Head {
	h.StartTXID = txid
	return h
}

func fromSnapshot(h lease.Head) lease.Head {
	h.StartSnapshot = true
	return h
}

func TestWhereAGenerationEnds(t *testing.T) {
	for _, c := range []struct {
		name    string
		head    lease.Head
		files   []ltxSpec
		clean   uint64
		T       uint64
		plan    string
		leftOut uint64
	}{
		{"a trusted snapshot past the uploads", trusted(gsFrom), []ltxSpec{{9, 1, 9}, {9, 1, 12}, {0, 10, 10}}, 0, 12, "L9[1..12]", 0},
		{"a trusted snapshot and no upload", trusted(gsFrom), []ltxSpec{{9, 1, 12}}, 0, 12, "L9[1..12]", 0},
		{"uploads past a trusted snapshot", trusted(gsFrom), []ltxSpec{{9, 1, 9}, {0, 10, 10}}, 0, 10, "L9[1..9] L0[10..10]", 0},
		{"a trusted snapshot level with the uploads", trusted(gsFrom), []ltxSpec{{9, 1, 10}, {0, 10, 10}}, 0, 10, "L9[1..10] L0[10..10]", 0},
		{"a clean marker the snapshot reaches", trusted(gsFrom), []ltxSpec{{9, 1, 12}, {0, 1, 10}}, 12, 12, "L9[1..12]", 0},
		{"a merged file past the uploads", trusted(gsFrom), []ltxSpec{{0, 1, 10}, {1, 1, 14}}, 0, 10, "L0[1..10]", 14},
		{"a merged file past the trusted snapshot", trusted(gsFrom), []ltxSpec{{0, 1, 10}, {9, 1, 12}, {1, 1, 14}}, 0, 12, "L9[1..12]", 14},
		{"an untrusted snapshot past the uploads", genHead(gsFrom), []ltxSpec{{9, 1, 9}, {9, 1, 12}, {0, 10, 10}}, 0, 10, "L9[1..9] L0[10..10]", 12},
		{"a snapshot that does not start at 1", trusted(gsFrom), []ltxSpec{{0, 1, 10}, {9, 2, 12}}, 0, 10, "L0[1..10]", 12},
		{"one below a trusted snapshot", trusted(gsFrom), []ltxSpec{{0, 1, 10}, {9, 1, 12}, {9, 2, 11}}, 0, 12, "L9[1..12]", 0},
		{"one level with a trusted snapshot", trusted(gsFrom), []ltxSpec{{0, 1, 10}, {9, 1, 12}, {9, 2, 12}}, 0, 12, "L9[1..12]", 0},
		{"the copy of a start from a trusted snapshot", fromSnapshot(startedAt(trusted(gsFrom), 10)), []ltxSpec{{9, 1, 10}}, 0, 10, "L9[1..10]", 0},
		{"a snapshot past the start", startedAt(trusted(gsFrom), 10), []ltxSpec{{9, 1, 10}, {9, 1, 11}}, 0, 11, "L9[1..11]", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newGenBucket()
			putLTX(m, gsFrom, c.files...)
			p, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, c.head, true, c.clean)
			if err != nil {
				t.Fatal(err)
			}
			wantPlan(t, p, gsFrom, c.T, c.plan)
			if p.LeftOut != c.leftOut {
				t.Fatalf("left out up to %d, want %d", p.LeftOut, c.leftOut)
			}
		})
	}
}

// Nothing says who wrote the root layout, so its snapshots never count.
func TestTheRootEndsAtItsNewestUpload(t *testing.T) {
	m := newGenBucket()
	putLTX(m, replicagen.Root, ltxSpec{0, 1, 10}, ltxSpec{9, 1, 12})
	p, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, lease.Head{}, false, 0)
	if err != nil {
		t.Fatal(err)
	}
	wantPlan(t, p, replicagen.Root, 10, "L0[1..10]")
	if p.LeftOut != 12 {
		t.Fatalf("left out up to %d, want 12", p.LeftOut)
	}
}

func TestATrustedSnapshotStillAnswersTheBound(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{0, 1, 10}, ltxSpec{9, 1, 12})
	_, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, trusted(gsFrom), true, 13)
	wantRefusal(t, err, "clean_marker_above_l0")
}

// An untrusted writer's snapshot alone is refused, as before.
func TestAnUntrustedSnapshotAloneIsRefused(t *testing.T) {
	m := newGenBucket()
	putLTX(m, gsFrom, ltxSpec{9, 1, 12})
	_, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, genHead(gsFrom), true, 0)
	wantRefusal(t, err, "no_l0")
}

// A generation never ends below the TXID its take started at, nor at a
// snapshot there that the take didn't start from: what it holds up to there
// is its predecessor's, copied, and maybe by a release whose
// snapshots its own writer can't vouch for.
func TestAGenerationNeverEndsBelowItsStart(t *testing.T) {
	for name, files := range map[string][]ltxSpec{
		"a copied snapshot": {{9, 1, 9}},
		"a copied upload":   {{0, 1, 9}},
		// The take started from the upload that ended at 10, and copied this
		// beside it: nothing says who made it.
		"a copied snapshot at the start": {{9, 1, 10}},
	} {
		t.Run(name, func(t *testing.T) {
			m := newGenBucket()
			putLTX(m, gsFrom, files...)
			_, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, startedAt(trusted(gsFrom), 10), true, 0)
			wantRefusal(t, err, "no_l0")
		})
	}
}

// oldHead is head.json as a release from before the writer number knows it:
// it decodes what it knows and writes only that.
type oldHead struct {
	V          int    `json:"v"`
	Generation string `json:"generation"`
	CreatedBy  struct {
		LockGeneration int64     `json:"lock_generation"`
		Box            string    `json:"box"`
		IID            string    `json:"iid"`
		Lifetime       string    `json:"lifetime"`
		At             time.Time `json:"at"`
	} `json:"created_by"`
	StartTXID   uint64           `json:"start_txid"`
	Predecessor string           `json:"predecessor"`
	History     []oldHeadHistory `json:"history"`
}

type oldHeadHistory struct {
	Generation string    `json:"generation"`
	StartTXID  uint64    `json:"start_txid"`
	CreatedAt  time.Time `json:"created_at"`
	EndedAt    time.Time `json:"ended_at"`
}

// A generation is trusted by its own record, never by a neighbour's, and a
// take by an older release in between leaves none: it writes only the fields
// it knows. What an earlier start left out goes with them.
func TestAnOlderReleaseLeavesNoWriter(t *testing.T) {
	g1, g2, g3, g4 := replicagen.Name(1), replicagen.Name(2), replicagen.Name(3), replicagen.Name(4)
	now := lease.Head{V: 1, Generation: g3, CreatedBy: lease.HeadCreator{Writer: 1}, StartTXID: 30, Predecessor: g2,
		History: []lease.HeadHistory{{Generation: g2, StartTXID: 20, LeftOut: 25}, {Generation: g1, StartTXID: 10, Writer: 1}}}
	for gen, want := range map[string]int{g1: 1, g2: 0, g3: 1, g4: 0} {
		if got := now.WriterOf(gen); got != want {
			t.Fatalf("writer of %s: %d, want %d", gen, got, want)
		}
	}

	body, err := json.Marshal(now)
	if err != nil {
		t.Fatal(err)
	}
	var old oldHead
	if err := json.Unmarshal(body, &old); err != nil {
		t.Fatal(err)
	}
	old.History = append([]oldHeadHistory{{Generation: old.Generation, StartTXID: old.StartTXID}}, old.History...)
	old.Generation, old.Predecessor, old.StartTXID = g4, g3, 40
	if body, err = json.Marshal(old); err != nil {
		t.Fatal(err)
	}
	var h lease.Head
	if err := json.Unmarshal(body, &h); err != nil {
		t.Fatal(err)
	}
	if h.Generation != g4 || len(h.History) != 3 || h.History[0].StartTXID != 30 {
		t.Fatalf("fixture: %+v", h)
	}
	for _, e := range h.History {
		if e.LeftOut != 0 || e.StartSnapshot {
			t.Errorf("history %+v", e)
		}
	}
	for _, gen := range []string{g1, g2, g3, g4} {
		if h.WriterOf(gen) != 0 {
			t.Errorf("%s is trusted after an older release's take: %+v", gen, h)
		}
	}
	m := newGenBucket()
	putLTX(m, g4, ltxSpec{0, 1, 40}, ltxSpec{9, 1, 42})
	p, err := lease.PlanStart(context.Background(), m, gsBucket, gsLoc, h, true, 0)
	if err != nil || p.T != 40 || p.LeftOut != 42 {
		t.Fatalf("a start from it: %+v, %v; want 40, leaving out 42", p, err)
	}
}
