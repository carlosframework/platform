package provision

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/seeds"
)

// Fleet record labels (#1008 option B), spec §5: SetRecordFirstFleetBox is
// the owner's door's only writer. It writes a first label, with the write
// time and FleetBoxMoved (R2), and refuses on every attempt, CAS retries
// included, unless the record is still the unlabelled, unassigned, unmoved,
// unretired one the door read. Record shop/web.shop.example.com in acme, on
// fleet pi (fleetBoxFixture).

// firstLabelWant is the expectation the door reads off fleetBoxFixture's
// record.
func firstLabelWant(rec Record) FleetBoxExpect {
	return FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}
}

// firstLabelEdit changes the stored record with mut, as another writer
// would, straight through the store.
func firstLabelEdit(t *testing.T, s release.Store, mut func(*Record)) {
	t.Helper()
	ctx := context.Background()
	key := RecordKey("acme", "shop", "web.shop.example.com")
	raw, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := DecodeRecord(raw)
	if err != nil {
		t.Fatal(err)
	}
	mut(&rec)
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, key, body, etag); err != nil {
		t.Fatal(err)
	}
}

// wantUnlabelled fails unless the stored record carries no label.
func wantUnlabelled(t *testing.T, s release.Store) *Record {
	t.Helper()
	got, _, _, err := GetRecordRaw(context.Background(), s, "acme", "shop", "web.shop.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got.FleetBox != "" || got.FleetBoxAt != "" || got.FleetBoxMoved {
		t.Fatalf("a refused first label wrote: box %q at %q moved %v", got.FleetBox, got.FleetBoxAt, got.FleetBoxMoved)
	}
	return got
}

func TestFirstLabelWritesMovedAndAt(t *testing.T) {
	s, rec := fleetBoxFixture(t)
	at := time.Date(2026, 11, 14, 10, 0, 0, 5, time.FixedZone("x", 3600))
	out, err := SetRecordFirstFleetBox(context.Background(), s, "acme", "shop", rec.Host, firstLabelWant(rec), "pi-1", at)
	if err != nil {
		t.Fatalf("first label: %v", err)
	}
	want := at.UTC().Format(time.RFC3339Nano)
	got := fleetBoxGet(t, s)
	if got.FleetBox != "pi-1" || got.FleetBoxAt != want || !got.FleetBoxMoved {
		t.Fatalf("stored: box %q at %q moved %v; want pi-1 at %s, moved", got.FleetBox, got.FleetBoxAt, got.FleetBoxMoved, want)
	}
	if out == nil || out.FleetBox != "pi-1" || out.FleetBoxAt != want || !out.FleetBoxMoved {
		t.Fatalf("returned record %+v; want the written label", out)
	}
	if got.Region != rec.Region || got.Channel != rec.Channel || !got.CreatedAt.Equal(rec.CreatedAt) || got.CreatedBy != rec.CreatedBy {
		t.Fatalf("the first label changed other fields: %+v", got)
	}
}

func TestFirstLabelRefusesALabelledRecord(t *testing.T) {
	ctx := context.Background()
	s, rec := fleetBoxFixture(t)
	if err := SetRecordFleetBox(ctx, s, "acme", "shop", rec.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "pi-2", time.Now()); err != nil {
		t.Fatal(err)
	}
	before := fleetBoxGet(t, s)
	out, err := SetRecordFirstFleetBox(ctx, s, "acme", "shop", rec.Host, firstLabelWant(rec), "pi-1", time.Now())
	if !errors.Is(err, ErrFleetBoxNotFirst) {
		t.Fatalf("err = %v, want ErrFleetBoxNotFirst", err)
	}
	if out == nil || out.FleetBox != "pi-2" {
		t.Fatalf("refusal's record = %+v; want the label it already has, pi-2", out)
	}
	if got := fleetBoxGet(t, s); got.FleetBox != "pi-2" || got.FleetBoxAt != before.FleetBoxAt || got.FleetBoxMoved {
		t.Fatalf("a refused first label wrote: %+v", got)
	}
}

func TestFirstLabelRefusesAnAssignment(t *testing.T) {
	s, rec := fleetBoxFixture(t)
	firstLabelEdit(t, s, func(r *Record) {
		r.ReplicaAssignment = &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"pi-1"}}
	})
	_, err := SetRecordFirstFleetBox(context.Background(), s, "acme", "shop", rec.Host, firstLabelWant(rec), "pi-1", time.Now())
	if !errors.Is(err, ErrFleetBoxAssigned) {
		t.Fatalf("err = %v, want ErrFleetBoxAssigned", err)
	}
	wantUnlabelled(t, s)
}

func TestFirstLabelRefusesAMove(t *testing.T) {
	s, rec := fleetBoxFixture(t)
	firstLabelEdit(t, s, func(r *Record) { r.Move = &MoveState{ID: "mv_1", To: "eu"} })
	_, err := SetRecordFirstFleetBox(context.Background(), s, "acme", "shop", rec.Host, firstLabelWant(rec), "pi-1", time.Now())
	if !errors.Is(err, ErrFleetBoxMoveInFlight) {
		t.Fatalf("err = %v, want ErrFleetBoxMoveInFlight", err)
	}
	wantUnlabelled(t, s)
}

// blockingSeed is an import not yet committed: its seed blocks a move.
func blockingSeed() *SeedSource {
	id, _ := seeds.NewID()
	return &SeedSource{ID: id, Kind: seeds.KindImport, State: seeds.StateSwapped, SHA256: strings.Repeat("a", 64), Bytes: 10,
		Replaces: "127.0.0.1:8401", VerifyHash: strings.Repeat("b", 64), By: "t", At: time.Now()}
}

func TestFirstLabelRefusesABlockingSeed(t *testing.T) {
	s, rec := fleetBoxFixture(t)
	firstLabelEdit(t, s, func(r *Record) { r.Seed = blockingSeed() })
	_, err := SetRecordFirstFleetBox(context.Background(), s, "acme", "shop", rec.Host, firstLabelWant(rec), "pi-1", time.Now())
	var sme *SeedMoveError
	if !errors.Is(err, ErrFleetBoxImportInFlight) || !errors.As(err, &sme) {
		t.Fatalf("err = %v, want ErrFleetBoxImportInFlight wrapping a *SeedMoveError", err)
	}
	wantUnlabelled(t, s)
}

func TestFirstLabelRefusesALiveCoordinatorElsewhere(t *testing.T) {
	s, rec := fleetBoxFixture(t)
	firstLabelEdit(t, s, func(r *Record) {
		r.Coordinator = &replicas.Coordinator{Term: "t1", Box: "pi-2", BootID: "b", ExpiresAt: time.Now().Add(time.Hour)}
	})
	_, err := SetRecordFirstFleetBox(context.Background(), s, "acme", "shop", rec.Host, firstLabelWant(rec), "pi-1", time.Now())
	if !errors.Is(err, ErrFleetBoxCoordinated) {
		t.Fatalf("err = %v, want ErrFleetBoxCoordinated", err)
	}
	// M2 review P2: the refusal names the coordinating box it read.
	var ce *FleetBoxCoordinatedError
	if !errors.As(err, &ce) || ce.Box != "pi-2" {
		t.Fatalf("err = %v, want a *FleetBoxCoordinatedError naming pi-2", err)
	}
	wantUnlabelled(t, s)
}

func TestFirstLabelAllowsAnExpiredCoordinator(t *testing.T) {
	for _, c := range []struct {
		what string
		co   replicas.Coordinator
	}{
		{"expired, on another box", replicas.Coordinator{Term: "t1", Box: "pi-2", BootID: "b", ExpiresAt: time.Now().Add(-time.Minute)}},
		{"live, on the named box", replicas.Coordinator{Term: "t1", Box: "pi-1", BootID: "b", ExpiresAt: time.Now().Add(time.Hour)}},
	} {
		t.Run(c.what, func(t *testing.T) {
			s, rec := fleetBoxFixture(t)
			co := c.co
			firstLabelEdit(t, s, func(r *Record) { r.Coordinator = &co })
			if _, err := SetRecordFirstFleetBox(context.Background(), s, "acme", "shop", rec.Host, firstLabelWant(rec), "pi-1", time.Now()); err != nil {
				t.Fatalf("first label: %v", err)
			}
			if got := fleetBoxGet(t, s); got.FleetBox != "pi-1" {
				t.Fatalf("box %q, want pi-1", got.FleetBox)
			}
		})
	}
}

func TestFirstLabelRefusesARetiredRecord(t *testing.T) {
	s, rec := fleetBoxFixture(t)
	firstLabelEdit(t, s, func(r *Record) { r.Retired = true })
	_, err := SetRecordFirstFleetBox(context.Background(), s, "acme", "shop", rec.Host, firstLabelWant(rec), "pi-1", time.Now())
	if !errors.Is(err, ErrFleetBoxMoved) {
		t.Fatalf("err = %v, want ErrFleetBoxMoved", err)
	}
	wantUnlabelled(t, s)
}

// The expectation: another region, another creation time (a later record
// at the same host) or a caller that read a label is refused.
func TestFirstLabelRefusesAnotherExpectation(t *testing.T) {
	s, rec := fleetBoxFixture(t)
	for _, want := range []FleetBoxExpect{
		{Region: "fleet/other", CreatedAt: rec.CreatedAt},
		{Region: rec.Region, CreatedAt: rec.CreatedAt.Add(time.Nanosecond)},
		{Region: rec.Region, Label: "pi-2", CreatedAt: rec.CreatedAt},
	} {
		if _, err := SetRecordFirstFleetBox(context.Background(), s, "acme", "shop", rec.Host, want, "pi-1", time.Now()); !errors.Is(err, ErrFleetBoxMoved) {
			t.Fatalf("expectation %+v: err = %v, want ErrFleetBoxMoved", want, err)
		}
	}
	wantUnlabelled(t, s)
}

func TestFirstLabelRefusesABadLabel(t *testing.T) {
	s, rec := fleetBoxFixture(t)
	for _, label := range []string{"", "PI-1", "pi_1", "../pi-1", "pi-1/x", strings.Repeat("a", 33)} {
		if _, err := SetRecordFirstFleetBox(context.Background(), s, "acme", "shop", rec.Host, firstLabelWant(rec), label, time.Now()); err == nil {
			t.Fatalf("label %q was accepted", label)
		}
	}
	wantUnlabelled(t, s)
}

// conflictStore counts the CAS conflicts its Puts answer.
type conflictStore struct {
	release.Store
	mu        sync.Mutex
	conflicts int
}

func (c *conflictStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := c.Store.Put(ctx, key, body, ifMatch)
	if errors.Is(err, release.ErrCASConflict) {
		c.mu.Lock()
		c.conflicts++
		c.mu.Unlock()
	}
	return etag, err
}

// firstLabelRetry arms firstLabelBeforeWrite to make change once, after
// the writer's first read passed every check and before its CAS: the first
// PUT then meets a store conflict, and the retry reads the changed record.
// It answers the writer's error and how many conflicts the store saw.
func firstLabelRetry(t *testing.T, change func(*Record)) (release.Store, error, int) {
	t.Helper()
	inner, rec := fleetBoxFixture(t)
	s := &conflictStore{Store: inner}
	var once sync.Once
	ran := false
	firstLabelBeforeWrite = func(host string) {
		once.Do(func() {
			if host != rec.Host {
				t.Errorf("seam ran for %q", host)
			}
			firstLabelEdit(t, inner, change)
			ran = true
		})
	}
	t.Cleanup(func() { firstLabelBeforeWrite = nil })
	_, err := SetRecordFirstFleetBox(context.Background(), s, "acme", "shop", rec.Host, firstLabelWant(rec), "pi-1", time.Now())
	if !ran {
		t.Fatal("the seam never ran: the first attempt was refused before its CAS")
	}
	return inner, err, s.conflicts
}

func TestFirstLabelRetryRefusesRetirement(t *testing.T) {
	s, err, conflicts := firstLabelRetry(t, func(r *Record) { r.Retired = true })
	if conflicts != 1 || !errors.Is(err, ErrFleetBoxMoved) {
		t.Fatalf("err = %v after %d conflicts; want ErrFleetBoxMoved on the retry", err, conflicts)
	}
	wantUnlabelled(t, s)
}

func TestFirstLabelRetryRefusesSeedBlock(t *testing.T) {
	s, err, conflicts := firstLabelRetry(t, func(r *Record) { r.Seed = blockingSeed() })
	if conflicts != 1 || !errors.Is(err, ErrFleetBoxImportInFlight) {
		t.Fatalf("err = %v after %d conflicts; want ErrFleetBoxImportInFlight on the retry", err, conflicts)
	}
	wantUnlabelled(t, s)
}

func TestFirstLabelRetryRefusesAssignment(t *testing.T) {
	s, err, conflicts := firstLabelRetry(t, func(r *Record) {
		r.ReplicaAssignment = &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"pi-2"}}
	})
	if conflicts != 1 || !errors.Is(err, ErrFleetBoxAssigned) {
		t.Fatalf("err = %v after %d conflicts; want ErrFleetBoxAssigned on the retry", err, conflicts)
	}
	wantUnlabelled(t, s)
}

func TestFirstLabelRetryRefusesCoordinator(t *testing.T) {
	s, err, conflicts := firstLabelRetry(t, func(r *Record) {
		r.Coordinator = &replicas.Coordinator{Term: "t1", Box: "pi-2", BootID: "b", ExpiresAt: time.Now().Add(time.Hour)}
	})
	if conflicts != 1 || !errors.Is(err, ErrFleetBoxCoordinated) {
		t.Fatalf("err = %v after %d conflicts; want ErrFleetBoxCoordinated on the retry", err, conflicts)
	}
	wantUnlabelled(t, s)
}

func TestFirstLabelRetryRefusesCompetingLabel(t *testing.T) {
	s, err, conflicts := firstLabelRetry(t, func(r *Record) {
		r.FleetBox, r.FleetBoxAt, r.FleetBoxMoved = "pi-2", "2026-11-14T09:00:00Z", true
	})
	if conflicts != 1 || !errors.Is(err, ErrFleetBoxNotFirst) {
		t.Fatalf("err = %v after %d conflicts; want ErrFleetBoxNotFirst on the retry", err, conflicts)
	}
	if got := fleetBoxGet(t, s); got.FleetBox != "pi-2" || got.FleetBoxAt != "2026-11-14T09:00:00Z" {
		t.Fatalf("the competing label was overwritten: %+v", got)
	}
}
