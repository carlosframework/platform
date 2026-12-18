package provision

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func replicaReconcileFixture(t *testing.T) (*release.DirStore, Record, ReconcileConfig) {
	t.Helper()
	s := dirStore(t)
	acct := writeAccountManifest(t, s, acctID, "shop")
	rec := Record{Schema: 1, Account: acct, App: "shop", Host: "shop.example.com", Slug: "shop", Channel: "edge", Region: "fleet/pi", CreatedAt: time.Now().UTC(), RecordSeq: 1, Hibernate: new(bool), ReplicaAssignment: &replicas.Assignment{Revision: 1, Desired: 2, Boxes: []string{"a", "b"}}}
	raw, _ := json.Marshal(rec)
	if _, err := s.Put(ctx, RecordKey(acct, rec.App, rec.Host), raw, ""); err != nil {
		t.Fatal(err)
	}
	cfg := ReconcileConfig{Region: rec.Region, DataDir: t.TempDir()}
	return s, rec, cfg
}
func TestReplicaReconcileMembership(t *testing.T) {
	s, rec, cfg := replicaReconcileFixture(t)
	regs := map[string]*registry.Registry{}
	for _, box := range []string{"a", "b", "c"} {
		reg := regWith(t)
		defer reg.Close()
		regs[box] = reg
		cfg.FleetBox = box
		if err := Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
		got, _ := reg.Get(rec.Host)
		if (got != nil) != (box != "c") {
			t.Fatalf("%s: %+v", box, got)
		}
		if got != nil && (got.FleetBoxes != `["a","b"]` || !got.Stateless || got.Copies != 2) {
			t.Fatalf("projection: %+v", got)
		}
	}
	rec.RecordSeq = 2
	rec.ReplicaAssignment = &replicas.Assignment{Revision: 2, Desired: 2, Boxes: []string{"a"}, Retiring: []string{"b"}}
	raw, _ := json.Marshal(rec)
	putReplace(t, s, RecordKey(rec.Account, rec.App, rec.Host), raw)
	for box, reg := range regs {
		cfg.FleetBox = box
		if err := Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
		got, _ := reg.Get(rec.Host)
		if (got != nil) != (box == "a") {
			t.Fatalf("removal %s: %+v", box, got)
		}
	}
	cfg.FleetBox = "a"
	if err := Reconcile(ctx, s, regs["a"], cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, regs["a"], rec.Host)
	raw = []byte(`{"schema":1,"host":"shop.example.com","replica_assignment":{"desired":2,"boxes":["a","a"]}}`)
	putReplace(t, s, RecordKey(rec.Account, rec.App, rec.Host), raw)
	if err := Reconcile(ctx, s, regs["a"], cfg); err != nil {
		t.Fatal(err)
	}
	mustGet(t, regs["a"], rec.Host)
}
func TestReplicaRemovalOnlyOwnsItsKindAndLifetime(t *testing.T) {
	for _, kind := range []string{"sidecar", "platform", "canary", "unrelated", "recreated"} {
		t.Run(kind, func(t *testing.T) {
			s, rec, cfg := replicaReconcileFixture(t)
			cfg.FleetBox = "c"
			rt := RouteFor(rec, cfg.DataDir, "", false, nil)
			switch kind {
			case "sidecar":
				rt.Kind = "sidecar"
				rt.Socket = ""
			case "platform":
				rt.Platform = true
			case "canary":
				rt.Canary = true
			case "unrelated":
				rt.Account = "other"
			case "recreated":
				rt.ReplicaIncarnation = "new-life"
			}
			reg := regWith(t, rt)
			defer reg.Close()
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			mustGet(t, reg, rt.Host)
		})
	}
}
func TestReplicaScaleDownRequiresStopProof(t *testing.T) {
	ctx, s, rec, id, want := assignmentFixture(t)
	got, err := SetRecordReplicaAssignment(ctx, s, id, want, replicas.Assignment{Desired: 3, Boxes: []string{"a", "b", "c"}})
	if err != nil {
		t.Fatal(err)
	}
	want.RecordSeq, want.Revision = got.RecordSeq, got.ReplicaAssignment.Revision
	current := *got.ReplicaAssignment
	current.Desired = 1
	next, err := replicas.Place(current, []replicas.Candidate{{Label: "a", Eligible: true}, {Label: "b", Eligible: false}})
	if err != nil {
		t.Fatal(err)
	}
	got, err = SetRecordReplicaAssignment(ctx, s, id, want, next)
	if err != nil {
		t.Fatal(err)
	}
	revision := got.ReplicaAssignment.Revision
	// Further down/lost inventory observations cannot discharge either box.
	next, err = replicas.Place(*got.ReplicaAssignment, []replicas.Candidate{{Label: "a", Eligible: true}})
	if err != nil || len(next.Retiring) != 2 {
		t.Fatal("lost reports erased retirement", err)
	}
	if _, err := RecordReplicaRetired(ctx, s, id, revision-1, "b"); err == nil {
		t.Fatal("stale proof accepted")
	}
	got, err = RecordReplicaRetired(ctx, s, id, revision, "b")
	if err != nil || len(got.ReplicaAssignment.Retiring) != 1 || got.ReplicaAssignment.Retiring[0] != "c" {
		t.Fatal("one proof cleared another box", err)
	}
	if _, err := RecordReplicaRetired(ctx, s, id, revision, "c"); err == nil {
		t.Fatal("old revision accepted for second proof")
	}
	if _, err := RecordReplicaRetired(ctx, s, id, got.ReplicaAssignment.Revision, "c"); err != nil {
		t.Fatal(err)
	}
	got, err = GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
	if err != nil || len(got.ReplicaAssignment.Retiring) != 0 {
		t.Fatal("all proven retirements did not clear", err)
	}
}

func TestReplicaForwardProjection(t *testing.T) {
	s, rec, cfg := replicaReconcileFixture(t)
	cfg.Region = "ie"
	cfg.FleetOwners = func() (map[string]string, error) { return map[string]string{"pi": rec.Account}, nil }
	reg := regWith(t)
	defer reg.Close()
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	rt := mustGet(t, reg, rec.Host)
	if !rt.InertForward() || rt.FleetBoxes != `["a","b"]` || rt.Copies != 2 || rt.ReplicaRevision != 1 || rt.ReplicaIncarnation == "" || !rt.Stateless {
		t.Fatalf("forward projection: %+v", rt)
	}
	if !forwardCurrent(*rt, forwardRowFor(rec)) {
		t.Fatal("fresh forward projection drifts")
	}
}

func TestReplicaReconcileConvertsExistingRoute(t *testing.T) {
	s, rec, cfg := replicaReconcileFixture(t)
	cfg.FleetBox = "a"
	legacy := rec
	legacy.ReplicaAssignment = nil
	reg := regWith(t, RouteFor(legacy, cfg.DataDir, "", false, nil))
	defer reg.Close()
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	rt := mustGet(t, reg, rec.Host)
	if !rt.ValidReplicaProjection() || rt.FleetBoxes != `["a","b"]` {
		t.Fatalf("legacy row conversion: %+v", rt)
	}
}

func TestReplicaReconcileConvertedLegacyRows(t *testing.T) {
	for _, judged := range []bool{false, true} {
		for _, labelled := range []bool{false, true} {
			t.Run(fmt.Sprintf("judged=%v/labelled=%v", judged, labelled), func(t *testing.T) {
				s, rec, cfg := replicaReconcileFixture(t)
				legacy := rec
				legacy.ReplicaAssignment = nil
				if labelled {
					legacy.FleetBox = "old"
					legacy.FleetBoxAt = "assigned"
					rec.FleetBox = "old"
					rec.FleetBoxAt = "assigned"
					rec.ReplicaAssignment.Retiring = []string{"old"}
					raw, _ := json.Marshal(rec)
					putReplace(t, s, RecordKey(rec.Account, rec.App, rec.Host), raw)
				}
				if judged {
					cfg.Judge = NewLifetimeJudge()
				}
				for _, box := range []string{"a", "b", "c", "old"} {
					reg := regWith(t, RouteFor(legacy, cfg.DataDir, "", false, nil))
					defer reg.Close()
					cfg.FleetBox = box
					if err := Reconcile(ctx, s, reg, cfg); err != nil {
						t.Fatal(err)
					}
					row, err := reg.Get(rec.Host)
					if err != nil {
						t.Fatal(err)
					}
					if box == "a" || box == "b" {
						if row == nil || row.FleetBoxes != `["a","b"]` {
							t.Fatalf("member %s: %+v", box, row)
						}
					} else if row != nil {
						t.Fatalf("nonmember %s retained legacy row: %+v", box, row)
					}
				}
				got, err := GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
				if err != nil {
					t.Fatal(err)
				}
				if labelled && !slices.Equal(got.ReplicaAssignment.Retiring, []string{"old"}) {
					t.Fatal("route removal forged a stop ACK")
				}
			})
		}
	}
}

func TestReplicaReconcileRecreatedMember(t *testing.T) {
	for _, ordering := range []string{"older", "newer", "unknown"} {
		t.Run(ordering, func(t *testing.T) {
			s, rec, cfg := replicaReconcileFixture(t)
			cfg.FleetBox = "a"
			rec.Incarnation = 1
			rec.RecordSeq = 1
			raw, _ := json.Marshal(rec)
			putReplace(t, s, RecordKey(rec.Account, rec.App, rec.Host), raw)
			reg := regWith(t)
			defer reg.Close()
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			old := *mustGet(t, reg, rec.Host)
			cfg.GuardMint = func(context.Context, string, func() error) error {
				t.Fatal("same-owner replica replacement entered the fresh mint barrier")
				return nil
			}
			rec.CreatedAt = rec.CreatedAt.Add(time.Hour)
			rec.Incarnation = 2
			if ordering == "newer" {
				rec.Incarnation = 0
			} else if ordering == "unknown" {
				rec.Incarnation = 1
			}
			raw, _ = json.Marshal(rec)
			putReplace(t, s, RecordKey(rec.Account, rec.App, rec.Host), raw)
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			got := mustGet(t, reg, rec.Host)
			if ordering == "older" {
				want := RouteFor(rec, cfg.DataDir, "", false, nil)
				if got.ReplicaIncarnation != want.ReplicaIncarnation || got.Incarnation != rec.Incarnation {
					t.Fatalf("old row not replaced: %+v", got)
				}
			} else if *got != old {
				t.Fatalf("unproven ordering changed row: %+v", got)
			}
		})
	}
}

func TestReplicaReconcileLegacySuccessor(t *testing.T) {
	for _, judged := range []bool{false, true} {
		for _, ordering := range []string{"older", "installed", "newer"} {
			t.Run(fmt.Sprintf("judged=%v/%s", judged, ordering), func(t *testing.T) {
				s, rec, cfg := replicaReconcileFixture(t)
				rec.Incarnation = 1
				old := RouteFor(rec, cfg.DataDir, "", false, nil)
				rec.CreatedAt = rec.CreatedAt.Add(time.Hour)
				rec.Incarnation = 2
				rec.ReplicaAssignment = nil
				rec.FleetBox = "a"
				if ordering == "installed" {
					old.Incarnation = rec.Incarnation
				} else if ordering == "newer" {
					old.Incarnation = rec.Incarnation + 1
				}
				judgePut(t, s, RecordKey(rec.Account, rec.App, rec.Host), rec)
				if judged {
					cfg.Judge = NewLifetimeJudge()
					judgePut(t, s, HostIncarnationKey(rec.Host), HostIncarnation{Account: rec.Account, App: rec.App, Incarnation: rec.Incarnation, State: SlotLive})
				}
				for _, box := range []string{"a", "b"} {
					reg := regWith(t, old)
					defer reg.Close()
					before := *mustGet(t, reg, rec.Host)
					cfg.FleetBox = box
					passes := 1
					if judged && ordering == "older" && box == "a" {
						// Installing the pair invalidates the first pass's exact-row CAS.
						passes = 2
					}
					for pass := 0; pass < passes; pass++ {
						if err := Reconcile(ctx, s, reg, cfg); err != nil {
							t.Fatal(err)
						}
					}
					got, err := reg.Get(rec.Host)
					if err != nil {
						t.Fatal(err)
					}
					if ordering == "newer" {
						if got == nil || *got != before {
							t.Fatalf("%s: newer row changed: %+v", box, got)
						}
					} else if box == "b" {
						if got != nil {
							t.Fatalf("former member retained row: %+v", got)
						}
					} else if got == nil || got.FleetBoxes != "" || got.Copies != 0 || got.ReplicaRevision != 0 || got.ReplicaIncarnation != "" || got.FleetBox != "a" || got.FleetLabel != "a" {
						t.Fatalf("owner did not recover legacy projection: %+v", got)
					}
				}
			})
		}
	}
}

func TestReplicaAssignmentInvalidProjection(t *testing.T) {
	s, rec, cfg := replicaReconcileFixture(t)
	cfg.FleetBox = "a"
	reg := regWith(t)
	defer reg.Close()
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	before := *mustGet(t, reg, rec.Host)
	rec.ReplicaAssignment.Boxes = []string{"c", "c"}
	if RouteFor(rec, cfg.DataDir, "", false, nil).ValidReplicaProjection() || replicaAssignmentAdmitted(rec) {
		t.Fatal("invalid assignment became a valid legacy projection")
	}
	raw, _ := json.Marshal(rec)
	putReplace(t, s, RecordKey(rec.Account, rec.App, rec.Host), raw)
	if _, err := GetRecord(ctx, s, rec.Account, rec.App, rec.Host); err != nil {
		t.Fatalf("shape prevented record decode: %v", err)
	}
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if *mustGet(t, reg, rec.Host) != before {
		t.Fatal("invalid shape was deletion evidence")
	}
}

func TestReplicaRemovalLogsOutcome(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			s, rec, cfg := replicaReconcileFixture(t)
			cfg.FleetBox = "c"
			path := filepath.Join(t.TempDir(), "registry.db")
			reg, err := registry.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			if err := reg.Upsert(RouteFor(rec, cfg.DataDir, "", false, nil)); err != nil {
				t.Fatal(err)
			}
			if fail {
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if _, err := db.Exec(`CREATE TRIGGER refuse_retirement BEFORE DELETE ON routes BEGIN SELECT RAISE(ABORT, 'retire refused'); END`); err != nil {
					t.Fatal(err)
				}
			}
			var logs bytes.Buffer
			prior := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(prior)
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			want := "removed retired instance route " + rec.Host + " (record gone)"
			if fail {
				want = "remove retired instance route " + rec.Host + ":"
			}
			if !strings.Contains(logs.String(), want) {
				t.Fatalf("missing retirement outcome %q in %s", want, logs.String())
			}
			row, _ := reg.Get(rec.Host)
			if (row != nil) != fail {
				t.Fatalf("retirement outcome: %+v", row)
			}
		})
	}
}

func TestReplicaAssignmentAdmissionFromRecord(t *testing.T) {
	for _, tc := range []string{"valid", "unknown-member", "zero-revision", "zero-sequence", "revision-ahead", "legacy-lifetime", "not-fleet", "ha", "external", "hibernate"} {
		t.Run(tc, func(t *testing.T) {
			s, rec, _ := replicaReconcileFixture(t)
			rec.RecordSeq = 3
			switch tc {
			case "unknown-member":
				if err := json.Unmarshal([]byte(`{"revision":1,"desired":2,"boxes":["a","b"],"future_authority":true}`), rec.ReplicaAssignment); err != nil {
					t.Fatal(err)
				}
			case "zero-revision":
				rec.ReplicaAssignment.Revision = 0
			case "zero-sequence":
				rec.RecordSeq = 0
			case "revision-ahead":
				rec.ReplicaAssignment.Revision = 4
			case "legacy-lifetime":
				rec.CreatedAt = time.Time{}
			case "not-fleet":
				rec.Region = "ie"
			case "ha":
				rec.HA = true
			case "external":
				rec.Unit = "external.service"
			case "hibernate":
				on := true
				rec.Hibernate = &on
			}
			raw, _ := json.Marshal(rec)
			putReplace(t, s, RecordKey(rec.Account, rec.App, rec.Host), raw)
			reg := regWith(t)
			defer reg.Close()
			cfg := ReconcileConfig{Region: rec.Region, FleetBox: "a", DataDir: t.TempDir()}
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			rt, err := reg.Get(rec.Host)
			if err != nil {
				t.Fatal(err)
			}
			if (rt != nil) != (tc == "valid" || tc == "legacy-lifetime") {
				t.Fatalf("admission %s: %+v", tc, rt)
			}
			if rt != nil && (rt.ReplicaRevision != rec.ReplicaAssignment.Revision || rt.Region != rec.Region || rt.ReplicaIncarnation == "") {
				t.Fatalf("record binding lost: %+v", rt)
			}
		})
	}
}

// A record whose replica assignment projects it stateless is a resident the
// activator's tick starts, so on a nested box it is minted at the nested
// paths exactly as a hibernating row is; on a flat box it stays flat.
func TestReplicaResidentMintsNestedUnderANestedIntent(t *testing.T) {
	for _, mode := range []string{release.LayoutModeNested, release.LayoutModeFlat} {
		t.Run(mode, func(t *testing.T) {
			s, rec, cfg := replicaReconcileFixture(t)
			cfg.FleetBox = "a"
			cfg.Layout = func(context.Context, release.Store) (string, error) { return mode, nil }
			reg := regWith(t)
			defer reg.Close()
			if err := Reconcile(ctx, s, reg, cfg); err != nil {
				t.Fatal(err)
			}
			got := *mustGet(t, reg, rec.Host)
			if !got.Stateless || got.Hibernate {
				t.Fatalf("minted row stateless %v hibernate %v, want a stateless resident", got.Stateless, got.Hibernate)
			}
			wantDB, wantSock := DefaultDBPath(cfg.DataDir, rec.Host), DefaultSocket(rec.Host)
			if mode == release.LayoutModeNested {
				wantDB, wantSock = NestedDBPath(cfg.DataDir, rec.Host), NestedSocket(rec.Host)
			}
			if got.DBPath != wantDB || got.Socket != wantSock {
				t.Fatalf("%s box minted the resident at db %q socket %q, want %q, %q", mode, got.DBPath, got.Socket, wantDB, wantSock)
			}
			if NestedPaths(cfg.DataDir, got) != (mode == release.LayoutModeNested) {
				t.Fatalf("NestedPaths = %v under %s", NestedPaths(cfg.DataDir, got), mode)
			}
		})
	}
}
