package provision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
)

func TestCoordinatorSoleFleetBox(t *testing.T) {
	for _, writer := range []string{"coordinator", "release"} {
		for _, kind := range []string{"accepted", "absent", "wrong-box", "wrong-fleet", "empty", "multiple", "labelled", "assigned", "race-label-same", "race-label-other", "race-assigned", "race-region", "race-box"} {
			t.Run(writer+"/"+kind, func(t *testing.T) {
				ctx, id := replicaFixture(t)
				base, rec := fleetBoxFixture(t)
				id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
				proof := SoleFleetBox{Fleet: "pi", Box: "local"}
				got, err := SetRecordCoordinator(ctx, base, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"}, time.Now(), proof)
				if err != nil {
					t.Fatal(err)
				}
				options := []SoleFleetBox{proof}
				switch kind {
				case "absent":
					options = nil
				case "wrong-box":
					options[0].Box = "other"
				case "wrong-fleet":
					options[0].Fleet = "away"
				case "empty":
					options[0] = SoleFleetBox{}
				case "multiple":
					options = append(options, proof)
				}
				change := func(r *Record) {
					switch kind {
					case "labelled", "race-label-same":
						r.FleetBox = "local"
					case "race-label-other":
						r.FleetBox = "other"
					case "assigned", "race-assigned":
						r.ReplicaAssignment = &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"local"}}
					case "race-region":
						r.Region = "fleet/away"
					case "race-box":
						r.Coordinator.Box = "other"
					}
				}
				key := RecordKey(id.Account, id.App, id.Host)
				var before []byte
				rewrite := func() {
					raw, tag, err := base.Get(ctx, key)
					if err != nil {
						t.Fatal(err)
					}
					current, err := DecodeRecord(raw)
					if err != nil {
						t.Fatal(err)
					}
					change(&current)
					before, err = json.Marshal(current)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := base.Put(ctx, key, before, tag); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "labelled" || kind == "assigned" {
					rewrite()
				}
				before, _, err = base.Get(ctx, key)
				if err != nil {
					t.Fatal(err)
				}
				s := &replicaConflictStore{Store: base}
				if len(kind) >= 5 && kind[:5] == "race-" {
					s.hook = func(context.Context, string, []byte, string) { rewrite() }
				}
				var result *Record
				if writer == "coordinator" {
					result, err = SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "renew", Box: "local", BootID: "boot", Term: got.Coordinator.Term}, time.Now(), options...)
				} else {
					result, err = SetRecordReplicaRelease(ctx, s, id, 0, replicas.Deploy{ID: "deploy", Incarnation: id.Incarnation, Term: got.Coordinator.Term, Target: replicas.Build{Version: "s2", Digest: "digest"}, Phase: "pending"}, options...)
				}
				if kind == "accepted" {
					if err != nil || result.FleetBox != "" || result.ReplicaAssignment != nil {
						t.Fatalf("accepted: %+v %v", result, err)
					}
					return
				}
				if !errors.Is(err, replicas.ErrFenced) {
					t.Fatalf("%s: got %v, want fenced", kind, err)
				}
				if s.hook != nil {
					t.Fatal("CAS race did not run")
				}
				after, _, err := base.Get(ctx, key)
				if err != nil || !bytes.Equal(before, after) {
					t.Fatalf("refusal wrote record: %v", err)
				}
			})
		}
	}
}

func TestReplicaReleaseSoleFleetBoxResult(t *testing.T) {
	ctx, id := replicaFixture(t)
	s, rec := fleetBoxFixture(t)
	id.Incarnation, _ = Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	proof := SoleFleetBox{Fleet: "pi", Box: "local"}
	r, err := SetRecordCoordinator(ctx, s, id, replicas.CoordinatorChange{Op: "acquire", Box: "local", BootID: "boot"}, time.Now(), proof)
	if err != nil {
		t.Fatal(err)
	}
	d := replicas.Deploy{ID: "deploy", Incarnation: id.Incarnation, Term: r.Coordinator.Term, Target: replicas.Build{Version: "s2", Digest: "digest"}}
	var revision uint64
	for _, phase := range []string{"pending", "releasing", "released"} {
		d.Phase = phase
		r, err = SetRecordReplicaRelease(ctx, s, id, revision, d, proof)
		if err != nil {
			t.Fatal(err)
		}
		revision = r.ReplicaDeploy.Revision
	}
	before, _, _ := s.Get(ctx, RecordKey(id.Account, id.App, id.Host))
	if _, err := SetRecordReplicaRelease(ctx, s, id, 0, d, SoleFleetBox{Fleet: "pi", Box: "other"}); !errors.Is(err, replicas.ErrFenced) {
		t.Fatalf("wrong proof replay: %v", err)
	}
	replay, err := SetRecordReplicaRelease(ctx, s, id, 0, d, proof)
	if err != nil || replay.RecordSeq != r.RecordSeq {
		t.Fatalf("lost reply: %+v %v", replay, err)
	}
	after, _, _ := s.Get(ctx, RecordKey(id.Account, id.App, id.Host))
	if !bytes.Equal(before, after) {
		t.Fatal("replay wrote record")
	}
}
