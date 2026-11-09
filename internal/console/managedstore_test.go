package console

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/registry"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func managedDB(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "console.db")
	s, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	s.managedRegistry = managedRegistryFixture{account: "a"}
	return s, p
}
func managedReq(fleet, account string) managedRequest {
	return managedRequest{RequestID: strings.Repeat("a", 22), Account: account, Fleet: fleet, Kind: "create", Region: "eu-west-1", Size: "large", Boxes: 2, CreatedBy: "member"}
}
func managedHash(token string) (string, error) {
	_, h := deriveManagedEnrolToken([]byte("test-key"), token)
	return h, nil
}
func reserveTest(s *Store, r managedRequest, c managedConfig) (managedOp, []managedBox, bool, error) {
	s.managedRegistry = managedRegistryFixture{account: r.Account}
	return s.ReserveManaged(context.Background(), r, managedConfigSnapshot{c, 7}, "deployment", time.Now().UTC(), managedHash)
}
func TestManagedQuotaAcrossAccounts(t *testing.T) {
	s, p := managedDB(t)
	other, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	c := validManagedConfig()
	c.Ceiling = 3
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i, db := range []*Store{s, other} {
		wg.Add(1)
		go func(i int, db *Store) {
			defer wg.Done()
			r := managedReq([]string{"one", "two"}[i], []string{"a", "b"}[i])
			_, _, _, e := reserveTest(db, r, c)
			errs <- e
		}(i, db)
	}
	wg.Wait()
	close(errs)
	ok := 0
	for e := range errs {
		if e == nil {
			ok++
		} else {
			var refusal *managedStoreError
			if !errors.As(e, &refusal) || refusal.Status != 409 {
				t.Fatal(e)
			}
		}
	}
	if ok != 1 {
		t.Fatalf("successes=%d", ok)
	}
	ops, boxes, e := s.ManagedWork(context.Background())
	if e != nil || len(ops) != 1 || len(boxes) != 2 {
		t.Fatalf("ops=%v boxes=%v err=%v", ops, boxes, e)
	}
}
func TestManagedRequestID(t *testing.T) {
	s, p := managedDB(t)
	c := validManagedConfig()
	r := managedReq("production", "a")
	for _, id := range []string{"", "short", strings.Repeat("a", 65), strings.Repeat("!", 22)} {
		bad := r
		bad.RequestID = id
		_, _, _, e := reserveTest(s, bad, c)
		var refusal *managedStoreError
		if !errors.As(e, &refusal) || refusal.Status != 400 {
			t.Fatalf("id=%q err=%v", id, e)
		}
	}
	op, boxes, _, e := reserveTest(s, r, c)
	if e != nil {
		t.Fatal(e)
	}
	joined := r
	joined.RequestID = strings.Repeat("b", 22)
	got, _, existing, e := reserveTest(s, joined, managedConfig{})
	if e != nil || !existing || got.ID != op.ID {
		t.Fatalf("join %v %v", got, e)
	}
	for _, b := range boxes {
		next := b
		next.State = "terminated"
		if ok, e := s.AdvanceManagedBox(context.Background(), b, next); e != nil || !ok {
			t.Fatal(ok, e)
		}
	}
	if e := s.FinishManagedOp(context.Background(), op.ID, time.Now()); e != nil {
		t.Fatal(e)
	}
	other, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	for _, req := range []managedRequest{r, joined} {
		got, bs, existing, e := reserveTest(other, req, managedConfig{})
		if e != nil || !existing || got.ID != op.ID || got.State != "failed" || len(bs) != 2 {
			t.Fatalf("replay %v %v", got, e)
		}
		req.Boxes++
		_, _, _, e = reserveTest(other, req, c)
		if e == nil {
			t.Fatal("changed payload accepted")
		}
	}
	foreign := r
	foreign.Account = "foreign"
	_, _, _, e = reserveTest(s, foreign, c)
	if e == nil || strings.Contains(e.Error(), op.ID) {
		t.Fatalf("foreign: %v", e)
	}
}
func TestManagedFrozenLaunchAcrossConfigChange(t *testing.T) {
	s, p := managedDB(t)
	c := validManagedConfig()
	op, boxes, _, e := reserveTest(s, managedReq("production", "a"), c)
	if e != nil {
		t.Fatal(e)
	}
	c.Regions["eu-west-1"].Subnets[0] = "changed"
	c.Regions["eu-west-1"].Sizes["large"] = "m8g.large"
	other, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	ops, got, e := other.ManagedFleet(context.Background(), "a", "production")
	if e != nil || len(got) != 2 || ops[0].ID != op.ID {
		t.Fatal(e)
	}
	for i, b := range got {
		if b.Launch.InstanceType != "m7g.large" || b.Launch.Deployment != "deployment" || b.ConfigGeneration != 7 || b.ClientToken != boxes[i].ClientToken || b.Launch.UserData != "" {
			t.Fatalf("changed: %+v", b)
		}
		want := []string{"subnet-b", "subnet-a"}[i]
		if b.Launch.Subnet != want {
			t.Fatalf("subnet=%s want=%s", b.Launch.Subnet, want)
		}
	}
}
func TestManagedTransitionCAS(t *testing.T) {
	s, _ := managedDB(t)
	op, bs, _, e := reserveTest(s, managedReq("production", "a"), validManagedConfig())
	if e != nil {
		t.Fatal(e)
	}
	b := bs[0]
	after := b
	after.State = "publishing"
	after.CloudID = "cloud"
	after.ReadyAt = time.Now().UTC()
	after.ObservedVersion = "v1"
	after.LaunchStartedAt = after.ReadyAt
	if ok, e := s.AdvanceManagedBox(context.Background(), b, after); e != nil || !ok {
		t.Fatal(ok, e)
	}
	if ok, e := s.AdvanceManagedBox(context.Background(), b, b); e != nil || ok {
		t.Fatal(ok, e)
	}
	bad := after
	bad.ReadyAt = bad.ReadyAt.Add(time.Second)
	if _, e := s.AdvanceManagedBox(context.Background(), after, bad); e == nil {
		t.Fatal("ready time changed")
	}
	ops, got, e := s.ManagedFleet(context.Background(), "a", "production")
	if e != nil || ops[0].Region != op.Region || ops[0].Size != op.Size || !got[0].ReadyAt.Equal(after.ReadyAt) || got[0].ObservedVersion != "v1" {
		t.Fatalf("roundtrip %+v %+v %v", ops, got, e)
	}
}

func TestManagedAccountQuota(t *testing.T) {
	for _, state := range []string{"ready", "failed", "terminating"} {
		t.Run(state, func(t *testing.T) {
			s, _ := managedDB(t)
			c := validManagedConfig()
			c.AccountLimit = 2
			_, bs, _, e := reserveTest(s, managedReq("one", "a"), c)
			if e != nil {
				t.Fatal(e)
			}
			for _, b := range bs {
				next := b
				next.State = state
				if state == "ready" {
					next.ReadyAt = time.Now().UTC()
				}
				if ok, e := s.AdvanceManagedBox(t.Context(), b, next); e != nil || !ok {
					t.Fatal(ok, e)
				}
			}
			r := managedReq("two", "a")
			r.RequestID = strings.Repeat("b", 22)
			r.Boxes = 1
			if _, _, _, e := reserveTest(s, r, c); e == nil {
				t.Fatal("account overflow")
			}
			r.Account = "b"
			if _, _, _, e := reserveTest(s, r, c); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestManagedJoin(t *testing.T) {
	s, p := managedDB(t)
	other, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	r := managedReq("production", "a")
	var wg sync.WaitGroup
	ids := make(chan string, 2)
	for i, db := range []*Store{s, other} {
		wg.Add(1)
		go func(i int, db *Store) {
			defer wg.Done()
			req := r
			req.RequestID = strings.Repeat(string(rune('a'+i)), 22)
			op, _, _, e := reserveTest(db, req, validManagedConfig())
			if e != nil {
				t.Error(e)
			}
			ids <- op.ID
		}(i, db)
	}
	wg.Wait()
	close(ids)
	id := ""
	for got := range ids {
		if id != "" && got != id {
			t.Fatal("duplicate operation")
		}
		id = got
	}
	for _, different := range []bool{false, true} {
		foreign := r
		foreign.Account = "b"
		if different {
			foreign.Boxes++
		}
		op, boxes, existing, err := reserveTest(s, foreign, validManagedConfig())
		var refusal *managedStoreError
		if !errors.As(err, &refusal) || refusal.Status != 409 || refusal.OpID != "" || refusal.Reason != "fleet name is unavailable" || strings.Contains(err.Error(), id) {
			t.Fatalf("foreign open-op request (different=%v): %+v", different, err)
		}
		if op.ID != "" || op.Account != "" || op.Fleet != "" || len(boxes) != 0 || existing {
			t.Fatalf("foreign open-op details: op=%+v boxes=%+v existing=%v", op, boxes, existing)
		}
	}
	for _, change := range []func(*managedRequest){func(r *managedRequest) { r.Boxes++ }, func(r *managedRequest) { r.Kind = "add" }, func(r *managedRequest) { r.Size = "small" }} {
		bad := r
		bad.RequestID = strings.Repeat("z", 22)
		change(&bad)
		_, _, _, e := reserveTest(s, bad, validManagedConfig())
		var refusal *managedStoreError
		if !errors.As(e, &refusal) || refusal.Status != 409 || refusal.OpID != id {
			t.Fatalf("%v", e)
		}
	}
}
func TestManagedJoinRemovedConfig(t *testing.T) {
	s, _ := managedDB(t)
	r := managedReq("production", "a")
	op, _, _, e := reserveTest(s, r, validManagedConfig())
	if e != nil {
		t.Fatal(e)
	}
	r.RequestID = strings.Repeat("b", 22)
	got, _, existing, e := reserveTest(s, r, managedConfig{})
	if e != nil || !existing || got.ID != op.ID {
		t.Fatal(got, e)
	}
	r.Fleet = "new"
	r.RequestID = strings.Repeat("c", 22)
	if _, _, _, e = reserveTest(s, r, managedConfig{}); e == nil {
		t.Fatal("disabled admission")
	}
}
func TestManagedPreparationAllocation(t *testing.T) {
	s, p := managedDB(t)
	r := managedReq("production", "a")
	r.Kind = "add"
	op, bs, _, e := reserveTest(s, r, validManagedConfig())
	if e != nil || len(bs) != 0 {
		t.Fatal(bs, e)
	}
	if e = s.FinishManagedOp(t.Context(), op.ID, time.Now()); e != nil {
		t.Fatal(e)
	}
	other, e := Open(p)
	if e != nil {
		t.Fatal(e)
	}
	defer other.Close()
	ops, _, e := other.ManagedWork(t.Context())
	if e != nil || len(ops) != 1 || !ops[0].PreparationStartedAt.Equal(op.PreparationStartedAt) {
		t.Fatal(ops, e)
	}
	if _, e = s.db.Exec(`INSERT INTO managed_fleet_storage(fleet,account,bucket,region,prepared) VALUES ('production','a','bucket','eu-west-1',1)`); e != nil {
		t.Fatal(e)
	}
	bs, e = s.AllocatePreparedManaged(t.Context(), op.ID, managedConfigSnapshot{validManagedConfig(), 8}, "deployment", time.Now(), managedHash)
	if e != nil || len(bs) != 2 || bs[0].Storage.Bucket != "bucket" {
		t.Fatal(bs, e)
	}
}
func TestManagedQuotaRollback(t *testing.T) {
	s, _ := managedDB(t)
	n := 0
	_, _, _, e := s.ReserveManaged(t.Context(), managedReq("production", "a"), managedConfigSnapshot{validManagedConfig(), 7}, "deployment", time.Now(), func(token string) (string, error) {
		n++
		if n == 2 {
			return "", errors.New("key unavailable")
		}
		return managedHash(token)
	})
	if e == nil {
		t.Fatal("accepted invalid batch")
	}
	ops, bs, e := s.ManagedWork(t.Context())
	if e != nil || len(ops) != 0 || len(bs) != 0 {
		t.Fatal(ops, bs, e)
	}
}
func TestManagedEnrolKey(t *testing.T) {
	p := filepath.Join(t.TempDir(), "seal")
	key, created, e := openManagedEnrolKey(p)
	if e != nil || !created || len(key) != 32 {
		t.Fatal(created, e)
	}
	plain, hash := deriveManagedEnrolToken(key, "token")
	key2, created, e := openManagedEnrolKey(p)
	if e != nil || created {
		t.Fatal(created, e)
	}
	p2, h2 := deriveManagedEnrolToken(key2, "token")
	if p2 != plain || h2 != hash || plain == hash {
		t.Fatal("unstable token")
	}
	seal, _, e := openConnectorSeal(p)
	if e != nil {
		t.Fatal(e)
	}
	data, e := seal.Seal([]byte("secret"))
	if e != nil {
		t.Fatal(e)
	}
	seal2, _, e := openConnectorSeal(p)
	if e != nil {
		t.Fatal(e)
	}
	got, e := seal2.Open(data)
	if e != nil || string(got) != "secret" {
		t.Fatal(e)
	}
}

type managedRegistryFixture struct {
	account string
	labels  []string
}

func (f managedRegistryFixture) GetFleetContext(ctx context.Context, name string) (*registry.Fleet, error) {
	return &registry.Fleet{Name: name, Account: f.account, Managed: true}, nil
}
func (f managedRegistryFixture) ListFleetBoxesContext(ctx context.Context, name string) (out []registry.FleetBox, err error) {
	for _, label := range f.labels {
		out = append(out, registry.FleetBox{Fleet: name, Label: label})
	}
	return
}
func TestManagedSubnetAllocation(t *testing.T) {
	s, _ := managedDB(t)
	s.managedRegistry = managedRegistryFixture{account: "a", labels: []string{"box-8"}}
	_, e := s.db.Exec(`INSERT INTO managed_fleet_storage(fleet,account,bucket,region,prepared) VALUES ('production','a','bucket','eu-west-1',1)`)
	if e != nil {
		t.Fatal(e)
	}
	r := managedReq("production", "a")
	r.Kind = "add"
	_, bs, _, e := s.ReserveManaged(t.Context(), r, managedConfigSnapshot{validManagedConfig(), 7}, "deployment", time.Now(), managedHash)
	if e != nil || len(bs) != 2 || bs[0].Label != "box-9" || bs[1].Label != "box-10" || bs[0].Launch.Subnet != "subnet-b" || bs[1].Launch.Subnet != "subnet-a" {
		t.Fatal(bs, e)
	}
}

func TestManagedRequestIDClosedKinds(t *testing.T) {
	for _, kind := range []string{"create", "add"} {
		for _, state := range []string{"done", "failed"} {
			t.Run(kind+state, func(t *testing.T) {
				s, _ := managedDB(t)
				r := managedReq("production", "a")
				r.Kind = kind
				op, _, _, e := reserveTest(s, r, validManagedConfig())
				if e != nil {
					t.Fatal(e)
				}
				if _, e = s.db.Exec(`UPDATE managed_ops SET state=? WHERE id=?`, state, op.ID); e != nil {
					t.Fatal(e)
				}
				got, _, existing, e := reserveTest(s, r, managedConfig{})
				if e != nil || !existing || got.ID != op.ID || got.State != state {
					t.Fatal(got, existing, e)
				}
				ops, bs, e := s.ManagedFleet(t.Context(), "foreign", r.Fleet)
				if e != nil || len(ops) != 0 || len(bs) != 0 {
					t.Fatal(ops, bs, e)
				}
			})
		}
	}
}
func TestManagedPreparationAllocationFailure(t *testing.T) {
	s, _ := managedDB(t)
	r := managedReq("production", "a")
	r.Kind = "add"
	op, _, _, e := reserveTest(s, r, validManagedConfig())
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.db.Exec(`INSERT INTO managed_fleet_storage(fleet,account,bucket,region,prepared) VALUES ('production','a','bucket','eu-west-1',1)`); e != nil {
		t.Fatal(e)
	}
	n := 0
	bs, e := s.AllocatePreparedManaged(t.Context(), op.ID, managedConfigSnapshot{validManagedConfig(), 8}, "deployment", time.Now(), func(token string) (string, error) {
		n++
		if n == 2 {
			return "", errors.New("key unavailable")
		}
		return managedHash(token)
	})
	if e == nil || len(bs) != 0 {
		t.Fatal(bs, e)
	}
	ops, bs, e := s.ManagedFleet(t.Context(), r.Account, r.Fleet)
	if e != nil || len(bs) != 0 || ops[0].State != "failed" || ops[0].Error == "" {
		t.Fatal(ops, bs, e)
	}
}

func TestManagedTransitionSameStateCAS(t *testing.T) {
	s, _ := managedDB(t)
	_, bs, _, e := reserveTest(s, managedReq("production", "a"), validManagedConfig())
	if e != nil {
		t.Fatal(e)
	}
	before := bs[0]
	after := before
	after.LastError = "first failure"
	after.NextCleanupAt = time.Now().UTC()
	if ok, e := s.AdvanceManagedBox(t.Context(), before, after); e != nil || !ok {
		t.Fatal(ok, e)
	}
	stale := before
	stale.ObservedVersion = "stale"
	if ok, e := s.AdvanceManagedBox(t.Context(), before, stale); e != nil || ok {
		t.Fatal(ok, e)
	}
	_, current, e := s.ManagedFleet(t.Context(), before.Account, before.Fleet)
	if e != nil {
		t.Fatal(e)
	}
	after = current[0]
	latest := after
	latest.LastError = "cleanup failure"
	latest.Checks = map[string]managedCheck{"cleanup": {State: "fail", Reason: "cleanup failure"}}
	if ok, e := s.AdvanceManagedBox(t.Context(), after, latest); e != nil || !ok {
		t.Fatal(ok, e)
	}
	_, got, e := s.ManagedFleet(t.Context(), "a", "production")
	if e != nil || got[0].LastError != "first failure" || got[0].Checks["cleanup"].Reason != "cleanup failure" {
		t.Fatal(got, e)
	}
}

func TestManagedTransitionOlderJSON(t *testing.T) {
	for _, field := range []string{"box", "launch", "check"} {
		t.Run(field, func(t *testing.T) {
			s, _ := managedDB(t)
			_, boxes, _, err := reserveTest(s, managedReq("production", "a"), validManagedConfig())
			if err != nil {
				t.Fatal(err)
			}
			b := boxes[0]
			b.Checks = map[string]managedCheck{"storage": {State: "pending"}}
			data, err := json.Marshal(b)
			if err != nil {
				t.Fatal(err)
			}
			var envelope map[string]any
			if err := json.Unmarshal(data, &envelope); err != nil {
				t.Fatal(err)
			}
			switch field {
			case "box":
				delete(envelope, "last_heartbeat_at")
			case "launch":
				delete(envelope["Launch"].(map[string]any), "UserData")
			case "check":
				delete(envelope["Checks"].(map[string]any)["storage"].(map[string]any), "reason")
			}
			data, err = json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE managed_boxes SET launch=? WHERE fleet=? AND label=?`, data, b.Fleet, b.Label); err != nil {
				t.Fatal(err)
			}
			_, loaded, err := s.ManagedFleet(t.Context(), b.Account, b.Fleet)
			if err != nil {
				t.Fatal(err)
			}
			before := loaded[0]
			after := before
			after.State = "launching"
			if ok, err := s.AdvanceManagedBox(t.Context(), before, after); err != nil || !ok {
				t.Fatalf("older %s JSON could not advance: ok=%v err=%v", field, ok, err)
			}
			if ok, err := s.AdvanceManagedBox(t.Context(), before, after); err != nil || ok {
				t.Fatalf("stale older JSON advanced: ok=%v err=%v", ok, err)
			}
			_, loaded, err = s.ManagedFleet(t.Context(), b.Account, b.Fleet)
			if err != nil || loaded[0].State != "launching" {
				t.Fatalf("persisted boxes=%+v err=%v", loaded, err)
			}
		})
	}
}

func TestManagedRequestResolutionParity(t *testing.T) {
	for _, lookup := range []bool{false, true} {
		t.Run(map[bool]string{false: "reserve", true: "lookup"}[lookup], func(t *testing.T) {
			s, _ := managedDB(t)
			ctx := context.Background()
			r := managedReq("production", "a")
			op, _, _, e := reserveTest(s, r, validManagedConfig())
			if e != nil {
				t.Fatal(e)
			}
			resolve := func(req managedRequest) (managedOp, []managedBox, bool, error) {
				if lookup {
					return s.lookupManagedRequest(ctx, req)
				}
				return s.ReserveManaged(ctx, req, managedConfigSnapshot{}, "", time.Now(), nil)
			}
			joined := r
			joined.RequestID = strings.Repeat("b", 22)
			for _, req := range []managedRequest{r, joined} {
				got, bs, found, e := resolve(req)
				if e != nil || !found || got.ID != op.ID || len(bs) != r.Boxes {
					t.Fatal(got, bs, found, e)
				}
			}
			changed := joined
			changed.Boxes++
			different := changed
			different.RequestID = strings.Repeat("c", 22)
			foreign := r
			foreign.Account = "foreign"
			for _, req := range []managedRequest{changed, different, foreign} {
				_, _, _, e := resolve(req)
				var refusal *managedStoreError
				if !errors.As(e, &refusal) || refusal.Status != 409 {
					t.Fatal("mismatch accepted", req, e)
				}
				if req.Account != r.Account && strings.Contains(e.Error(), op.ID) {
					t.Fatal("foreign operation exposed")
				}
			}
			if _, e = s.db.Exec(`UPDATE managed_ops SET state='done' WHERE id=?`, op.ID); e != nil {
				t.Fatal(e)
			}
			for _, req := range []managedRequest{r, joined} {
				got, bs, found, e := resolve(req)
				if e != nil || !found || got.ID != op.ID || got.State != "done" || len(bs) != r.Boxes {
					t.Fatal("closed replay", got, bs, found, e)
				}
			}
		})
	}
}
