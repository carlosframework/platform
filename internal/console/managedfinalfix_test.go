package console

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/plans"
	"github.com/carlosframework/platform/internal/status"
)

func TestManagedRetryExhaustedBudget(t *testing.T) {
	for _, door := range []string{"create", "add"} {
		t.Run(door, func(t *testing.T) {
			s := managedAPIFixture(t)
			body := managedAPIBody("a", 1)
			original := managedAPIReply(t, managedAPICall(s, "create", "abc", "production", body))
			if door == "add" {
				if _, err := s.store.db.Exec(`UPDATE managed_ops SET state='done'`); err != nil {
					t.Fatal(err)
				}
				body = `{"boxes":1,"request_id":"bbbbbbbbbbbbbbbbbbbbbb"}`
				original = managedAPIReply(t, managedAPICall(s, door, "abc", "production", body))
			}
			p := Principal{Kind: PrincipalUser, Address: "member@example.com"}
			for i := 0; i < cliWriteBurst+cliCreateBurst; i++ {
				s.allowCreate(p, time.Now())
				s.allowWrite(p, time.Now())
			}
			retry := managedAPIReply(t, managedAPICall(s, door, "abc", "production", body))
			if retry.Operation.ID != original.Operation.ID {
				t.Fatal("retry changed operation")
			}
			s.cli = newCLILimits()
			s.cfg.PlanCatalog = &plans.Catalog{}
			retry = managedAPIReply(t, managedAPICall(s, door, "abc", "production", body))
			if retry.Operation.ID != original.Operation.ID {
				t.Fatal("plan change blocked retry")
			}
			allow, burst := s.allowCreate, cliCreateBurst
			if door == "add" {
				allow, burst = s.allowWrite, cliWriteBurst
			}
			for i := 0; i < burst; i++ {
				if !allow(p, time.Now()) {
					t.Fatal("replay charged budget")
				}
			}
			if allow(p, time.Now()) {
				t.Fatal("budget did not exhaust")
			}

		})
	}
}

func TestManagedPreparationRetrySuccess(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	ctx := context.Background()
	op, boxes, _, err := s.reserveManagedFleet(ctx, managedReq("production", "abc"))
	if err != nil {
		t.Fatal(err)
	}
	spy := &managedStorageSpy{Fake: fleetstore.NewFake(), fail: true}
	s.cfg.ManagedStorage = spy
	if err = s.prepareManagedFleet(ctx, op, boxes); err == nil {
		t.Fatal("expected transient failure")
	}
	spy.fail = false
	if err = s.prepareManagedFleet(ctx, op, boxes); err != nil {
		t.Fatal(err)
	}
	_, boxes, err = s.store.ManagedFleet(ctx, op.Account, op.Fleet)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range boxes {
		next := b
		next.State = "ready"
		next.ReadyAt = time.Now()
		next.DrainClearCompleted = true
		if ok, err := s.store.AdvanceManagedBox(ctx, b, next); err != nil || !ok {
			t.Fatal(ok, err)
		}
	}
	if err = s.store.FinishManagedOp(ctx, op.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	view, err := s.managedFleetView(ctx, op.Account, op.Fleet, nil)
	if err != nil {
		t.Fatal(err)
	}
	if view.Operation.State != "done" || view.Operation.Outcome != "success" || view.Operation.Error != "" {
		t.Fatalf("successful retry: %+v", view.Operation)
	}
}

func TestManagedPublicationNearDeadline(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "same_step", true: "restart"}[restart], func(t *testing.T) {
			s, b, now := readyFixture(t)
			at := now.Add(19*time.Minute + 59*time.Second)
			readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: at, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}})
			if restart {
				st := countReadiness(s)
				st.failPut = true
				b = workerStep(t, s, at)
				if b.State != "publishing" || !b.ReadyAt.Equal(at) {
					t.Fatalf("not persisted: %+v", b)
				}
				st.failPut = false
				s = restartManagedWorker(t, s)
				b = workerStep(t, s, now.Add(20*time.Minute+time.Second))
			} else {
				b = workerStep(t, s, at)
			}
			if b.State != "ready" || !b.DrainClearCompleted || b.TokenRevoked || !b.TerminateAttemptedAt.IsZero() {
				t.Fatalf("publication: %+v", b)
			}
			if _, _, err := s.cfg.Releases.Get(context.Background(), managedReadyKey(b)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManagedEnrolLookupIndex(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	source, err := os.ReadFile("managedenrol.go")
	if err != nil {
		t.Fatal(err)
	}
	clause := regexp.MustCompile("`(WHERE json_extract[^`]+)`").FindSubmatch(source)
	if len(clause) != 2 {
		t.Fatal("enrolment lookup not found")
	}
	rows, err := s.store.db.Query("EXPLAIN QUERY PLAN SELECT * FROM managed_boxes "+string(clause[1]), strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	indexed := false
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		t.Log(detail)
		indexed = indexed || strings.Contains(detail, "USING INDEX managed_enrol_hash")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !indexed {
		t.Fatal("public enrolment lookup scans managed_boxes")
	}
}

func TestManagedEnrolCredentialJSON(t *testing.T) {
	raw, err := json.Marshal(managedEnrolReply{Credentials: fleetstore.Credentials{ID: "key", Secret: []byte("secret")}})
	if err != nil {
		t.Fatal(err)
	}
	var reply map[string]json.RawMessage
	if err = json.Unmarshal(raw, &reply); err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err = json.Unmarshal(reply["credentials"], &keys); err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys["id"] == nil || keys["secret"] == nil {
		t.Fatalf("credential keys: %s", raw)
	}
}
