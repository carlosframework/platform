package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

func TestReplicaAssignmentOrdinaryWritersPreserve(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := Record{Schema: 1, Account: "bab", App: "shop", Host: "shop.example.com", Slug: "shop", Channel: "edge", CreatedAt: time.Now().UTC()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	key := RecordKey(rec.Account, rec.App, rec.Host)
	raw, etag, _ := s.Get(ctx, key)
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	want := &replicas.Assignment{Revision: 7, Desired: 2, Boxes: []string{"a", "b"}, Retiring: []string{"c"}}
	rec.ReplicaAssignment = want
	raw, _ = json.Marshal(rec)
	if _, err := s.Put(ctx, key, raw, etag); err != nil {
		t.Fatal(err)
	}
	for _, mut := range []func(*Record) error{
		func(r *Record) error { r.ReplicaAssignment = nil; return nil },
		func(r *Record) error { r.ReplicaAssignment.Boxes[0] = "spoofed"; return nil },
		func(r *Record) error { r.ReplicaAssignment.Retiring = nil; return nil },
	} {
		if _, err := updateRecord(ctx, s, rec.Account, rec.App, rec.Host, mut); err == nil {
			t.Fatal("ordinary writer changed assignment")
		}
	}
	if _, err := updateRecord(ctx, s, rec.Account, rec.App, rec.Host, func(r *Record) error { r.Channel = "stable"; return nil }); err != nil {
		t.Fatal(err)
	}
	got, err := GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
	if err != nil || !reflect.DeepEqual(got.ReplicaAssignment, want) {
		t.Fatalf("assignment lost: %+v %v", got, err)
	}
}

func assignmentFixture(t *testing.T) (context.Context, release.Store, Record, replicas.Identity, replicas.Expect) {
	t.Helper()
	s := release.NewDirStore(t.TempDir())
	rec := Record{Schema: 1, Account: "bab", App: "shop", Host: "shop.example.com", Slug: "shop", Channel: "edge", Region: "fleet/pi", Hibernate: new(bool), CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}
	ctx := WithRecordSequence(context.Background())
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	r, err := GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	rec = *r
	inc, err := Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	id := replicas.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Incarnation: inc}
	ctx, err = WithReplicaAssignmentManifest(ctx, rec, &release.Manifest{Schema: 1, App: rec.App, Version: "v1", Kind: "binary", Stateless: true})
	if err != nil {
		t.Fatal(err)
	}
	return ctx, s, rec, id, replicas.Expect{Incarnation: inc, Region: rec.Region, RecordSeq: rec.RecordSeq}
}

func assignmentBytes(t *testing.T, s release.Store, id replicas.Identity) []byte {
	t.Helper()
	b, _, err := s.Get(context.Background(), RecordKey(id.Account, id.App, id.Host))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func assignmentReplace(t *testing.T, s release.Store, id replicas.Identity, f func(*Record)) []byte {
	t.Helper()
	key := RecordKey(id.Account, id.App, id.Host)
	b, tag, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := DecodeRecord(b)
	if err != nil {
		t.Fatal(err)
	}
	f(&rec)
	b, err = json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Put(context.Background(), key, b, tag); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReplicaAssignmentCASAndShape(t *testing.T) {
	ctx, s, _, id, want := assignmentFixture(t)
	next := replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}}
	got, err := SetRecordReplicaAssignment(ctx, s, id, want, next)
	if err != nil {
		t.Fatal(err)
	}
	if got.ReplicaAssignment.Revision != 1 || got.RecordSeq != want.RecordSeq+1 {
		t.Fatalf("counters not advanced: %+v", got)
	}
	want.Revision, want.RecordSeq = got.ReplicaAssignment.Revision, got.RecordSeq
	next = *got.ReplicaAssignment
	before := assignmentBytes(t, s, id)
	if _, err := SetRecordReplicaAssignment(ctx, s, id, want, next); err != nil || !bytes.Equal(before, assignmentBytes(t, s, id)) {
		t.Fatalf("no-op wrote: %v", err)
	}
	for name, bad := range map[string]replicas.Assignment{
		"duplicates": {Revision: 1, Desired: 3, Boxes: []string{"a", "a"}},
		"unsorted":   {Revision: 1, Desired: 2, Boxes: []string{"b", "a"}},
		"too-many":   {Revision: 1, Desired: 1, Boxes: []string{"a", "b"}},
		"bad-name":   {Revision: 1, Desired: 2, Boxes: []string{"../a"}},
		"zero":       {Revision: 1}, "negative": {Revision: 1, Desired: -1},
		"rollback":   {Desired: 2, Boxes: []string{"a", "b"}},
		"future":     {Revision: 8, Desired: 2, Boxes: []string{"a", "b"}},
		"lost-proof": {Revision: 1, Desired: 1, Boxes: []string{"a"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := SetRecordReplicaAssignment(ctx, s, id, want, bad); err == nil || !bytes.Equal(before, assignmentBytes(t, s, id)) {
				t.Fatal("invalid assignment wrote")
			}
		})
	}
	next = replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"a"}, Retiring: []string{"b"}}
	got, err = SetRecordReplicaAssignment(ctx, s, id, want, next)
	if err != nil || got.ReplicaAssignment.Revision != 2 {
		t.Fatalf("scale down: %+v %v", got, err)
	}
	before = assignmentBytes(t, s, id)
	if _, err := RecordReplicaRetired(ctx, s, id, 1, "b"); err == nil || !bytes.Equal(before, assignmentBytes(t, s, id)) {
		t.Fatal("stale proof wrote")
	}
	want.Revision, want.RecordSeq = 2, got.RecordSeq
	if _, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Revision: 2, Desired: 1, Boxes: []string{"a"}}); err == nil {
		t.Fatal("assignment erased stop obligation")
	}
	got, err = RecordReplicaRetired(ctx, s, id, 2, "b")
	if err != nil || len(got.ReplicaAssignment.Retiring) != 0 || got.ReplicaAssignment.Revision != 3 {
		t.Fatalf("retirement: %+v %v", got, err)
	}
	before = assignmentBytes(t, s, id)
	if _, err := RecordReplicaRetired(ctx, s, id, 3, "b"); err != nil || !bytes.Equal(before, assignmentBytes(t, s, id)) {
		t.Fatal("repeated retirement wrote")
	}
}

func TestReplicaAssignmentRejectsOldLifetime(t *testing.T) {
	for _, raced := range []bool{false, true} {
		for _, change := range []string{"region", "record-seq", "channel", "recreate", "revision", "retired"} {
			t.Run(fmt.Sprintf("%s/retry=%v", change, raced), func(t *testing.T) {
				ctx, base, _, id, want := assignmentFixture(t)
				var beforeRecord []byte
				mutate := func() {
					if change == "recreate" {
						key := RecordKey(id.Account, id.App, id.Host)
						r, err := GetRecord(ctx, base, id.Account, id.App, id.Host)
						if err != nil {
							t.Fatal(err)
						}
						if err := base.Delete(ctx, key); err != nil {
							t.Fatal(err)
						}
						r.CreatedAt = r.CreatedAt.Add(time.Second)
						r.RecordSeq = 0
						if err := CreateRecord(ctx, base, *r); err != nil {
							t.Fatal(err)
						}
						beforeRecord = assignmentBytes(t, base, id)
						return
					}
					beforeRecord = assignmentReplace(t, base, id, func(r *Record) {
						switch change {
						case "region":
							r.Region = "fleet/other"
						case "record-seq":
							r.RecordSeq++
						case "channel":
							r.Channel = "stable"
							r.RecordSeq++
						case "revision":
							r.ReplicaAssignment = &replicas.Assignment{Revision: 5, Desired: 1}
						case "retired":
							r.Retired = true
						}
					})
				}
				var s release.Store = base
				if raced {
					s = &replicaConflictStore{Store: base, hook: func(context.Context, string, []byte, string) { mutate() }}
				} else {
					mutate()
				}
				_, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}})
				afterRecord := assignmentBytes(t, base, id)
				if err == nil || !bytes.Equal(beforeRecord, afterRecord) {
					t.Fatal("stale assignment changed the recreated host")
				}
			})
		}
	}
}

func TestReplicaAssignmentEligibilityAndLegacyGuards(t *testing.T) {
	for _, name := range []string{"unverified", "schema", "kind", "region", "pool", "ha", "role", "upstream", "unit", "hibernate", "move", "retired"} {
		t.Run(name, func(t *testing.T) {
			ctx, s, _, id, want := assignmentFixture(t)
			before := assignmentReplace(t, s, id, func(r *Record) {
				switch name {
				case "schema":
					r.Schema = 2
				case "kind":
					r.Kind = "sidecar"
				case "region":
					r.Region = "eu-west-1"
					want.Region = r.Region
				case "pool":
					r.Pool = "pool"
				case "ha":
					r.HA = true
				case "role":
					r.Role = "primary"
				case "upstream":
					r.Addr = "127.0.0.1:1234"
				case "unit":
					r.Unit = "console.service"
				case "hibernate":
					*r.Hibernate = true
				case "move":
					r.Move = &MoveState{State: "unknown"}
				case "retired":
					r.Retired = true
				}
			})
			if name == "unverified" {
				ctx = context.Background()
			}
			if _, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}}); err == nil || !bytes.Equal(before, assignmentBytes(t, s, id)) {
				t.Fatal("ineligible record wrote")
			}
		})
	}
	for _, a := range []*replicas.Assignment{nil, {Revision: 1, Desired: 1, Boxes: []string{"a"}}, {Revision: 1, Desired: 2, Boxes: []string{"a", "b"}}, {Revision: 1, Desired: 1, Boxes: []string{"a"}, Retiring: []string{"b"}}} {
		for _, region := range []bool{false, true} {
			ctx, s, rec, id, _ := assignmentFixture(t)
			before := assignmentReplace(t, s, id, func(r *Record) { r.ReplicaAssignment = a; r.FleetBox = "a" })
			var err error
			if region {
				err = SetRecordRegion(ctx, s, id.Account, id.App, id.Host, "fleet/other")
			} else {
				err = SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, Label: "a", CreatedAt: rec.CreatedAt}, "c", time.Now())
			}
			active := a != nil
			if active && (err == nil || !bytes.Equal(before, assignmentBytes(t, s, id))) {
				t.Fatal("single-label writer changed active set")
			}
			if !active && err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestReplicaAssignmentRetryAndPreservation(t *testing.T) {
	ctx, base, _, id, want := assignmentFixture(t)
	assignmentReplace(t, base, id, func(r *Record) {
		r.Coordinator = &replicas.Coordinator{Term: "term", Box: "a", BootID: "boot"}
		r.ReplicaDeploy = &replicas.Deploy{ID: "deploy", Phase: "released", Revision: 4}
	})
	s := &replicaConflictStore{Store: base, hook: func(context.Context, string, []byte, string) {}}
	got, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}})
	if err != nil || got.ReplicaAssignment.Revision != 1 || got.Coordinator.Term != "term" || got.ReplicaDeploy.ID != "deploy" {
		t.Fatalf("retry/preservation: %+v %v", got, err)
	}
	for _, change := range []string{"lifetime", "revision"} {
		t.Run(change, func(t *testing.T) {
			ctx, base, _, id, _ := assignmentFixture(t)
			assignmentReplace(t, base, id, func(r *Record) {
				r.ReplicaAssignment = &replicas.Assignment{Revision: 4, Desired: 1, Boxes: []string{"a"}, Retiring: []string{"b", "c"}}
			})
			var before []byte
			s := &replicaConflictStore{Store: base, hook: func(context.Context, string, []byte, string) {
				before = assignmentReplace(t, base, id, func(r *Record) {
					if change == "lifetime" {
						r.CreatedAt = r.CreatedAt.Add(time.Second)
					} else {
						r.ReplicaAssignment.Revision++
					}
				})
			}}
			if _, err := RecordReplicaRetired(ctx, s, id, 4, "b"); err == nil || !bytes.Equal(before, assignmentBytes(t, base, id)) {
				t.Fatal("stale retirement wrote on retry")
			}
		})
	}
}

func TestReplicaAssignmentManifestEvidence(t *testing.T) {
	ctx, s, rec, id, want := assignmentFixture(t)
	for _, name := range []string{"nil", "stateful", "hibernate", "schema", "kind", "app", "version", "pin"} {
		t.Run(name, func(t *testing.T) {
			r := rec
			m := &release.Manifest{Schema: 1, App: rec.App, Version: "v1", Kind: "binary", Stateless: true}
			switch name {
			case "nil":
				m = nil
			case "stateful":
				m.Stateless = false
			case "hibernate":
				m.Hibernate = true
			case "schema":
				m.Schema = 2
			case "kind":
				m.Kind = "static"
			case "app":
				m.App = "other"
			case "version":
				m.Version = ""
			case "pin":
				r.Pin = "v2"
			}
			if _, err := WithReplicaAssignmentManifest(context.Background(), r, m); err == nil {
				t.Fatal("unusable evidence accepted")
			}
		})
	}
	before := assignmentReplace(t, s, id, func(r *Record) { r.FleetBox = "old" })
	if _, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}}); err == nil || !bytes.Equal(before, assignmentBytes(t, s, id)) {
		t.Fatal("bootstrap lost the old copy")
	}
	got, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}, Retiring: []string{"old"}})
	if err != nil {
		t.Fatal(err)
	}
	// An identical label or region does not move an active set.
	if err := SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, Label: "old", CreatedAt: rec.CreatedAt}, "old", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := SetRecordRegion(ctx, s, id.Account, id.App, id.Host, rec.Region); err != nil {
		t.Fatal(err)
	}
	// New writers introduce RecordSeq even for records born without it.
	ctx, s, _, id, want = assignmentFixture(t)
	assignmentReplace(t, s, id, func(r *Record) { r.RecordSeq = 0 })
	want.RecordSeq = 0
	got, err = SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 1, Boxes: []string{"a"}})
	if err != nil || got.RecordSeq != 1 {
		t.Fatalf("legacy counter: %+v %v", got, err)
	}
}

func TestReplicaAssignmentOverflowAndUnknownState(t *testing.T) {
	ctx, s, _, id, want := assignmentFixture(t)
	before := assignmentReplace(t, s, id, func(r *Record) {
		r.ReplicaAssignment = &replicas.Assignment{Revision: ^uint64(0), Desired: 1, Retiring: []string{"a"}}
	})
	want.Revision = ^uint64(0)
	if _, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Revision: want.Revision, Desired: 2, Retiring: []string{"a"}}); err == nil || !bytes.Equal(before, assignmentBytes(t, s, id)) {
		t.Fatal("assignment revision wrapped")
	}
	if _, err := RecordReplicaRetired(ctx, s, id, want.Revision, "a"); err == nil || !bytes.Equal(before, assignmentBytes(t, s, id)) {
		t.Fatal("retirement revision wrapped")
	}
	for _, field := range []string{`"schema":2`, `"state":"unknown"`} {
		ctx, s, _, id, want := assignmentFixture(t)
		key := RecordKey(id.Account, id.App, id.Host)
		raw, etag, err := s.Get(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatal(err)
		}
		fields["replica_assignment"] = json.RawMessage(`{"desired":1,` + field + `}`)
		before, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, key, before, etag); err != nil {
			t.Fatal(err)
		}
		if _, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 1}); err == nil || !bytes.Equal(before, assignmentBytes(t, s, id)) {
			t.Fatal("unknown assignment state was erased")
		}
	}
}

type assignmentCountingStore struct {
	release.Store
	gets, puts int
}

func (s *assignmentCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets++
	return s.Store.Get(ctx, key)
}
func (s *assignmentCountingStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	s.puts++
	return s.Store.Put(ctx, key, body, etag)
}

func TestReplicaAssignmentLegacyWriterReadBudget(t *testing.T) {
	for _, region := range []bool{false, true} {
		ctx, base, rec, id, _ := assignmentFixture(t)
		// A legacy stateful record has no manifest evidence or assignment.
		assignmentReplace(t, base, id, func(r *Record) { r.Hibernate = nil })
		ctx = context.Background()
		s := &assignmentCountingStore{Store: base}
		var err error
		if region {
			err = SetRecordRegion(ctx, s, id.Account, id.App, id.Host, "fleet/other")
		} else {
			err = SetRecordFleetBox(ctx, s, id.Account, id.App, id.Host, FleetBoxExpect{Region: rec.Region, CreatedAt: rec.CreatedAt}, "a", time.Now())
		}
		if err != nil || s.gets != 1 || s.puts != 1 {
			t.Fatalf("legacy writer budget: gets=%d puts=%d err=%v", s.gets, s.puts, err)
		}
	}
}

func TestReplicaAssignmentUnknownMembersSurviveOrdinaryWrite(t *testing.T) {
	ctx, s, rec, id, want := assignmentFixture(t)
	raw := assignmentBytes(t, s, id)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["replica_assignment"] = json.RawMessage(`{"revision":1,"desired":1,"boxes":["a"],"future":{"number":9007199254740993,"text":"<kept>","array":[1,2]}}`)
	raw, _ = json.Marshal(fields)
	putReplace(t, s, RecordKey(rec.Account, rec.App, rec.Host), raw)
	if err := json.Unmarshal(assignmentBytes(t, s, id), &fields); err != nil {
		t.Fatal(err)
	}
	if _, err := GetRecord(ctx, s, rec.Account, rec.App, rec.Host); err != nil {
		t.Fatalf("older reader refused additive member: %v", err)
	}
	if _, err := updateRecord(ctx, s, rec.Account, rec.App, rec.Host, func(r *Record) error { r.Environment = "preview"; return nil }); err != nil {
		t.Fatal(err)
	}
	after := assignmentBytes(t, s, id)
	var next map[string]json.RawMessage
	json.Unmarshal(after, &next)
	if !bytes.Equal(fields["replica_assignment"], next["replica_assignment"]) {
		var beforeA, afterA map[string]json.RawMessage
		json.Unmarshal(fields["replica_assignment"], &beforeA)
		json.Unmarshal(next["replica_assignment"], &afterA)
		if !bytes.Equal(beforeA["future"], afterA["future"]) {
			t.Fatalf("unknown member changed: %s -> %s", beforeA["future"], afterA["future"])
		}
	}
	got, _ := GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
	want.RecordSeq = got.RecordSeq
	want.Revision = 1
	if _, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"a"}}); err == nil {
		t.Fatal("typed writer accepted unknown member")
	}
	if _, err := RecordReplicaRetired(ctx, s, id, 1, "old"); err == nil {
		t.Fatal("retirement writer accepted unknown member")
	}
	if !bytes.Equal(after, assignmentBytes(t, s, id)) {
		t.Fatal("typed refusal changed bytes")
	}
	if _, err := updateRecord(ctx, s, rec.Account, rec.App, rec.Host, func(r *Record) error {
		r.ReplicaAssignment = &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"a"}}
		return nil
	}); err == nil {
		t.Fatal("ordinary writer erased unknown member")
	}
}

func TestReplicaCoordinatorTransferAfterExpiry(t *testing.T) {
	ctx, s, _, id, want := assignmentFixture(t)
	rec, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	rec, err = SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "a", BootID: "boot"}, now)
	if err != nil {
		t.Fatal(err)
	}
	old := *rec.Coordinator
	want.Revision = rec.ReplicaAssignment.Revision
	want.RecordSeq = rec.RecordSeq
	rec, err = SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Revision: want.Revision, Desired: 2, Boxes: []string{"b"}, Retiring: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	if ReplicaCoordinatorBox(rec, now) != "" {
		t.Fatal("early transfer")
	}
	_, err = SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "b", BootID: "new"}, now)
	var held *replicas.CoordinatorHeldError
	if !errors.As(err, &held) || !held.RetryAt.Equal(old.ExpiresAt) {
		t.Fatalf("early take or missing retry expiry: %v", err)
	}
	if _, err = SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "renew", Box: "a", BootID: "boot", Term: old.Term}, now); err == nil {
		t.Fatal("removed box renewed")
	}
	rec, err = SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "b", BootID: "new"}, old.ExpiresAt.Add(time.Second))
	if err != nil || rec.Coordinator.Box != "b" {
		t.Fatalf("transfer: %v", err)
	}
}

func TestReplicaClearAssignmentCAS(t *testing.T) {
	ctx, s, _, id, want := assignmentFixture(t)
	rec, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 1, Boxes: []string{"a"}, Retiring: []string{"b"}})
	if err != nil {
		t.Fatal(err)
	}
	want.Revision = rec.ReplicaAssignment.Revision
	want.RecordSeq = rec.RecordSeq
	if _, err = ClearRecordReplicaAssignment(ctx, s, id, want); err == nil {
		t.Fatal("cleared before proof")
	}
	rec, err = RecordReplicaRetired(ctx, s, id, want.Revision, "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ClearRecordReplicaAssignment(ctx, s, id, want); err == nil {
		t.Fatal("stale CAS cleared")
	}
	want.Revision = rec.ReplicaAssignment.Revision
	want.RecordSeq = rec.RecordSeq
	rec, err = ClearRecordReplicaAssignment(ctx, s, id, want)
	if err != nil || rec.ReplicaAssignment != nil || rec.FleetBox != "a" {
		t.Fatalf("clear: %+v %v", rec, err)
	}
}

func TestReplicaP16ReoptInFencesOldACK(t *testing.T) {
	ctx, s, _, id, want := assignmentFixture(t)
	rec, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	assign := func(n int, boxes, retiring []string) {
		t.Helper()
		rev := uint64(0)
		if rec.ReplicaAssignment != nil {
			rev = rec.ReplicaAssignment.Revision
		}
		rec, err = SetRecordReplicaAssignment(ctx, s, id, replicas.Expect{Incarnation: id.Incarnation, Region: rec.Region, RecordSeq: rec.RecordSeq, Revision: rev}, replicas.Assignment{Revision: rev, Desired: n, Boxes: boxes, Retiring: retiring})
		if err != nil {
			t.Fatal(err)
		}
	}
	assign(1, []string{"a"}, []string{"b"})
	oldACK := rec.ReplicaAssignment.Revision
	rec, err = RecordReplicaRetired(ctx, s, id, oldACK, "b")
	if err != nil {
		t.Fatal(err)
	}
	rec, err = ClearRecordReplicaAssignment(ctx, s, id, replicas.Expect{Incarnation: id.Incarnation, Region: rec.Region, RecordSeq: rec.RecordSeq, Revision: rec.ReplicaAssignment.Revision})
	if err != nil {
		t.Fatal(err)
	}
	floor := rec.RecordSeq
	assign(2, []string{"a", "b"}, nil)
	if rec.ReplicaAssignment.Revision < floor {
		t.Fatal("re-opt-in reused assignment revisions")
	}
	assign(1, []string{"a"}, []string{"b"})
	before := assignmentBytes(t, s, id)
	if _, err = RecordReplicaRetired(ctx, s, id, oldACK, "b"); err == nil || !bytes.Equal(before, assignmentBytes(t, s, id)) {
		t.Fatal("delayed ACK erased the new retirement")
	}
}

func TestReplicaAssignmentRefusesDemo(t *testing.T) {
	ctx, st, rec, id, want := assignmentFixture(t)
	rec.Demo = &demo.Descriptor{ID: "marked"}
	raw, _ := json.Marshal(rec)
	key := RecordKey(rec.Account, rec.App, rec.Host)
	_, etag, err := st.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Put(ctx, key, raw, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := WithReplicaAssignmentManifest(ctx, rec, &release.Manifest{Schema: 1, App: rec.App, Version: "v1", Kind: "binary", Stateless: true}); err == nil {
		t.Fatal("demo received replica evidence")
	}
	if _, err := SetRecordReplicaAssignment(ctx, st, id, want, replicas.Assignment{Desired: 2, Boxes: []string{"a", "b"}}); err == nil {
		t.Fatal("demo received assignment using old evidence")
	}
	if got := assignmentBytes(t, st, id); !bytes.Equal(got, raw) {
		t.Fatal("refused writer changed record")
	}
	rec.ReplicaAssignment = &replicas.Assignment{Desired: 2, Revision: 1, Boxes: []string{"a", "b"}}
	rec.RecordSeq = 1
	if replicaAssignmentAdmitted(rec) {
		t.Fatal("demo assignment admitted")
	}
	if err := validateDemoRecord(rec); err == nil {
		t.Fatal("demo accepted replica assignment")
	}
}
