package console

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func managedPreparationFixture(t *testing.T) (*Server, consoleRegistry) {
	t.Helper()
	db, _ := managedDB(t)
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, e := openRegistry(path)
	if e != nil {
		t.Fatal(e)
	}
	db.managedRegistry = reg
	s := &Server{store: db, cfg: Config{Registry: path, Releases: release.NewDirStore(t.TempDir()), AlertSealKeyPath: filepath.Join(t.TempDir(), "seal"), ManagedStorage: fleetstore.NewFake(), ManagedCompute: compute.NewFake(), ManagedDeployment: "test"}}
	s.managed.watch = &managedTestWatch{ok: true}
	s.managed.snapshot = managedConfigSnapshot{Config: validManagedConfig()}
	s.managed.read = true
	// A frozen clock: no wall time elapses inside a pass, so stamps equal
	// the pass time. Clock-sensitive tests install a controlled one.
	fixed := time.Now()
	s.managedClock = func() time.Time { return fixed }
	// Boxes freeze their boot inputs at launch: a signed stable pointer
	// with a linux-arm64 seed, the release key and both origins.
	managedBootConfig(t, s)
	return s, reg
}
func setManagedHistory(t *testing.T, s *Server, st provision.HostsState) {
	t.Helper()
	_, tag, _ := provision.ReadHostsState(context.Background(), s.cfg.Releases)
	if _, e := provision.WriteHostsState(context.Background(), s.cfg.Releases, st, tag); e != nil {
		t.Fatal(e)
	}
}
func TestManagedBornExamined(t *testing.T) {
	s, reg := managedPreparationFixture(t)
	ctx := context.Background()
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeActive})
	op, boxes, _, e := s.reserveManagedFleet(ctx, managedReq("production", "abc"))
	if e != nil {
		t.Fatal(e)
	}
	if ref := s.hostsTargetRefusal(ctx, "fleet/production"); ref == nil {
		t.Fatal("unprepared fleet admitted")
	}
	if e = s.prepareManagedFleet(ctx, op, boxes); e != nil {
		t.Fatal(e)
	}
	f, _ := reg.GetFleet(op.Fleet)
	st, _, e := provision.ReadHostsState(ctx, s.cfg.Releases)
	if e != nil || !slices.Contains(st.Examined, "fleet:production") || !slices.Contains(st.FleetTargets["fleet:production"], "bucket:"+f.Bucket) {
		t.Fatalf("%+v %v", st, e)
	}
	if s.hosts.verified {
		t.Fatal("admission bypassed startup verification")
	}
	if e = s.admitManagedHistory(ctx, *f, "box-1"); e != nil {
		t.Fatal(e)
	}
	if ref := s.hostsCoverageRefusal(ctx, "fleet/production"); ref != nil {
		t.Fatal(ref)
	}
}
func TestManagedHistoryModes(t *testing.T) {
	ctx := context.Background()
	for _, mode := range []string{"absent", "incomplete", "active", "closed", "invalidated", "off", "unreadable"} {
		t.Run(mode, func(t *testing.T) {
			s, _ := managedPreparationFixture(t)
			f := registry.Fleet{Name: "production", Managed: true, Account: "abc", Bucket: "bucket"}
			switch mode {
			case "absent":
			case "off", "unreadable":
				raw := []byte(`{"mode":"off"}`)
				if mode == "unreadable" {
					raw = []byte("invalid")
				}
				if _, e := s.cfg.Releases.Put(ctx, provision.HostsModeKey, raw, ""); e != nil {
					t.Fatal(e)
				}
			default:
				st := provision.HostsState{Mode: mode}
				if mode == "closed" {
					st.Mode = "active"
					st.Closed = []string{"fleet:production"}
				}
				setManagedHistory(t, s, st)
			}
			_, before, _ := s.cfg.Releases.Get(ctx, provision.HostsModeKey)
			byo := s.gateDataCreate(ctx, "shop.example.com", "fleet/production")
			e := s.admitManagedHistory(ctx, f, "")
			_, after, _ := s.cfg.Releases.Get(ctx, provision.HostsModeKey)
			switch mode {
			case "absent", "incomplete":
				if byo != nil || e != nil || before != after {
					t.Fatalf("incomplete parity: BYO=%v managed=%v history changed=%v", byo, e, before != after)
				}
			case "active":
				st, _, readErr := provision.ReadHostsState(ctx, s.cfg.Releases)
				if e != nil || readErr != nil || !slices.Contains(st.Examined, "fleet:production") || before == after {
					t.Fatalf("active admission: %+v %v %v", st, e, readErr)
				}
				if s.hosts.verified {
					t.Fatal("admission bypassed startup verification")
				}
			default:
				if byo == nil || e == nil || before != after {
					t.Fatalf("refusal parity: BYO=%v managed=%v history changed=%v", byo, e, before != after)
				}
			}
		})
	}
	s, _ := managedPreparationFixture(t)
	setManagedHistory(t, s, provision.HostsState{Mode: "active"})
	s.hosts.latched = "breach"
	if e := s.admitManagedHistory(ctx, registry.Fleet{Name: "production", Managed: true, Bucket: "bucket"}, ""); e == nil {
		t.Fatal("latch cleared")
	}
}
func TestManagedPrepareNameRace(t *testing.T) {
	s, reg := managedPreparationFixture(t)
	ctx := context.Background()
	reg.CreateFleet(registry.Fleet{Name: "production", Account: "other"})
	if _, _, _, e := s.reserveManagedFleet(ctx, managedReq("production", "abc")); e == nil {
		t.Fatal("foreign name accepted")
	}
	reg.CreateFleet(registry.Fleet{Name: "resume", Account: "abc", Managed: true})
	if _, _, _, e := s.reserveManagedFleet(ctx, managedReq("resume", "abc")); e != nil {
		t.Fatal(e)
	}
}
func TestManagedPreparationDeadline(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	ctx := context.Background()
	op, bs, _, e := s.reserveManagedFleet(ctx, managedReq("production", "abc"))
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.store.db.Exec(`UPDATE managed_ops SET preparation_started_at=? WHERE id=?`, managedStamp(time.Now().Add(-31*time.Minute)), op.ID)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.prepareManagedFleet(ctx, op, bs); e == nil {
		t.Fatal("expired preparation accepted")
	}
	ops, boxes, e := s.store.ManagedFleet(ctx, "abc", "production")
	if e != nil || ops[0].State != "failed" {
		t.Fatalf("%+v %v", ops, e)
	}
	for _, b := range boxes {
		if b.State != "terminated" {
			t.Fatal(b.State)
		}
	}
}
func TestManagedFleetCredentials(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	ctx := context.Background()
	setManagedHistory(t, s, provision.HostsState{Mode: "incomplete"})
	op, bs, _, e := s.reserveManagedFleet(ctx, managedReq("production", "abc"))
	if e != nil {
		t.Fatal(e)
	}
	if e = s.prepareManagedFleet(ctx, op, bs); e != nil {
		t.Fatal(e)
	}
	a, e := s.managedFleetCredentials(ctx, op.Fleet, op.Account)
	if e != nil {
		t.Fatal(e)
	}
	b, e := s.managedFleetCredentials(ctx, op.Fleet, op.Account)
	if e != nil || a.ID != b.ID || string(a.Secret) != string(b.Secret) {
		t.Fatal("credentials changed", e)
	}
	var sealed []byte
	var delivered string
	if e = s.store.db.QueryRow(`SELECT credential_sealed,delivered_key_id FROM managed_fleet_storage WHERE fleet=?`, op.Fleet).Scan(&sealed, &delivered); e != nil {
		t.Fatal(e)
	}
	if string(sealed) == string(a.Secret) || delivered != a.ID {
		t.Fatal("credential persistence")
	}
}

type managedHistoryRaceStore struct {
	release.Store
	once bool
}

func (m *managedHistoryRaceStore) Put(ctx context.Context, key string, b []byte, tag string) (string, error) {
	if key == provision.HostsModeKey && !m.once {
		m.once = true
		st, current, e := provision.ReadHostsState(ctx, m.Store)
		if e != nil {
			return "", e
		}
		st.Examined = append(st.Examined, "fleet:other", "region:eu")
		st.FleetTargets = map[string][]string{"fleet:other": {"bucket:other"}}
		st.RegionTargets = []string{"box:region-box"}
		st.Closed = []string{"fleet:closed"}
		st.Reason = "retained"
		if _, e = provision.WriteHostsState(ctx, m.Store, st, current); e != nil {
			return "", e
		}
	}
	return m.Store.Put(ctx, key, b, tag)
}
func TestManagedHistoryCASRace(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	setManagedHistory(t, s, provision.HostsState{Mode: "active"})
	s.cfg.Releases = &managedHistoryRaceStore{Store: s.cfg.Releases}
	if e := s.admitManagedHistory(context.Background(), registry.Fleet{Name: "production", Account: "abc", Managed: true, Bucket: "bucket"}, "box-1"); e != nil {
		t.Fatal(e)
	}
	st, _, _ := provision.ReadHostsState(context.Background(), s.cfg.Releases)
	if !slices.Contains(st.Examined, "fleet:other") || !slices.Contains(st.Examined, "fleet:production") || !slices.Contains(st.FleetTargets["fleet:production"], "box:fleet/production/box-1") || len(st.RegionTargets) != 1 || len(st.Closed) != 1 || st.Reason != "retained" {
		t.Fatalf("lost concurrent state: %+v", st)
	}
}
func TestManagedHistoryBeforeRegistry(t *testing.T) {
	s, reg := managedPreparationFixture(t)
	ctx := context.Background()
	op, bs, _, e := s.reserveManagedFleet(ctx, managedReq("production", "abc"))
	if e != nil {
		t.Fatal(e)
	}
	// Invalidated history cannot publish storage.
	setManagedHistory(t, s, provision.HostsState{Mode: "invalidated"})
	if e = s.prepareManagedFleet(ctx, op, bs); e == nil {
		t.Fatal("invalidated history accepted")
	}
	f, _ := reg.GetFleet(op.Fleet)
	if f.Bucket != "" {
		t.Fatal("bucket published before admission")
	}
	setManagedHistory(t, s, provision.HostsState{Mode: "active"})
	if e = s.prepareManagedFleet(ctx, op, bs); e != nil {
		t.Fatal(e)
	}
	if e = s.prepareManagedFleet(ctx, op, bs); e != nil {
		t.Fatal("retry", e)
	}
	if s.cfg.ManagedCompute.(*compute.Fake).Calls()["Launch"] != 0 {
		t.Fatal("preparation launched")
	}
}
func TestManagedSealKeyLost(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	ctx := context.Background()
	setManagedHistory(t, s, provision.HostsState{Mode: "incomplete"})
	op, bs, _, e := s.reserveManagedFleet(ctx, managedReq("production", "abc"))
	if e != nil {
		t.Fatal(e)
	}
	if e = s.prepareManagedFleet(ctx, op, bs); e != nil {
		t.Fatal(e)
	}
	first, e := s.managedFleetCredentials(ctx, op.Fleet, op.Account)
	if e != nil {
		t.Fatal(e)
	}
	var delivered []string
	for _, lost := range []bool{true, false} {
		if lost {
			if e = os.Remove(s.cfg.AlertSealKeyPath); e != nil {
				t.Fatal(e)
			}
		} else {
			_, e = s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_sealed=? WHERE fleet=?`, []byte("corrupt"), op.Fleet)
			if e != nil {
				t.Fatal(e)
			}
			// The first delivered key is still live beside the second: the
			// second loss waits until an operator deletes it in IAM.
			if _, e = s.managedFleetCredentials(ctx, op.Fleet, op.Account); !errors.Is(e, errManagedNeedsOperator) {
				t.Fatal("second loss rotated past a live delivered key", e)
			}
			s.cfg.ManagedStorage.(*fleetstore.Fake).DeleteKey(op.Fleet, delivered[0])
		}
		next, e := s.managedFleetCredentials(ctx, op.Fleet, op.Account)
		if e != nil || next.ID == first.ID {
			t.Fatal("rotation", next.ID, e)
		}
		delivered = append(delivered, first.ID)
		first = next
	}
	key, _, e := openManagedEnrolKey(s.cfg.AlertSealKeyPath)
	if e != nil {
		t.Fatal(e)
	}
	_, hash := deriveManagedEnrolToken(key, bs[0].ClientToken)
	if hash == bs[0].EnrolHash {
		t.Fatal("key loss retained launch hash")
	}
	if s.cfg.ManagedCompute.(*compute.Fake).Calls()["Launch"] != 0 {
		t.Fatal("launched")
	}
}
func TestManagedAddAfterPreparationFailure(t *testing.T) {
	s, reg := managedPreparationFixture(t)
	ctx := context.Background()
	reg.CreateFleet(registry.Fleet{Name: "production", Account: "abc", Managed: true})
	r := managedReq("production", "abc")
	r.Kind = "add"
	op, bs, _, e := s.reserveManagedFleet(ctx, r)
	if e != nil || len(bs) != 0 {
		t.Fatal(op, bs, e)
	}
	s.store.FinishManagedOp(ctx, op.ID, time.Now())
	work, _, e := s.store.ManagedWork(ctx)
	if e != nil || len(work) != 1 || !work[0].PreparationStartedAt.Equal(op.PreparationStartedAt) {
		t.Fatal("lost preparing work", work, e)
	}
	setManagedHistory(t, s, provision.HostsState{Mode: "invalidated"})
	if e = s.prepareManagedFleet(ctx, op, nil); e == nil {
		t.Fatal("expected invalidated history failure")
	}
	setManagedHistory(t, s, provision.HostsState{Mode: "incomplete"})
	if e = s.prepareManagedFleet(ctx, work[0], nil); e != nil {
		t.Fatal(e)
	}
	bs, e = s.store.AllocatePreparedManaged(ctx, op.ID, managedConfigSnapshot{Config: validManagedConfig()}, "test", time.Now(), managedHash)
	if e != nil || len(bs) != r.Boxes || bs[0].Storage.Bucket == "" {
		t.Fatal("allocation", bs, e)
	}
}
func TestManagedBYOBoundary(t *testing.T) {
	fx, token := fleetFixture(t, "managed-boundary")
	reg := openTestReg(t, fx)
	defer reg.Close()
	reg.CreateFleet(registry.Fleet{Name: "production", Account: fx.sqid, Managed: true})
	reg.AddFleetBox(registry.FleetBox{Fleet: "production", Label: "box-1", TokenHash: strings.Repeat("a", 64)})
	base := fleetsURL(fx, fx.sqid) + "/production/boxes"
	for _, suffix := range []string{"", "/box-1/rotate", "/box-1/detach", "/box-1/drain"} {
		st, body := postJSON(t, base+suffix, map[string]any{"label": "box-1"}, token)
		if st != 409 {
			t.Fatalf("%s: %d %v", suffix, st, body)
		}
	}
	browser := newBrowser(t)
	signUp(t, fx, browser, "managed-boundary-browser")
	csrf := sessionToken(t, fx, browser)
	for _, action := range []string{"rotate", "detach"} {
		st, _, body := postFormHeaders(t, browser, fx.u("/fleets/production/"+action), url.Values{"csrf": {csrf}, "label": {"box-1"}})
		if st != 409 {
			t.Fatalf("page %s: %d %s", action, st, body)
		}
	}
	st, body := postJSON(t, base+"/box-1/tags", map[string]string{"tags": "ssd"}, token)
	if st != 200 {
		t.Fatal("managed tag", st, body)
	}
	before, _ := reg.ListFleetBoxes("production")
	if len(before) != 1 || before[0].DrainingSince != 0 || before[0].TokenHash != strings.Repeat("a", 64) || before[0].Status != "active" {
		t.Fatal(before)
	}
	// The common drain core distinguishes ready rows before its existing
	// inventory checks, without giving a joining box mutation authority.
	b := managedBox{Fleet: "production", Label: "box-1", Account: fx.sqid, State: "ready"}
	raw, _ := json.Marshal(b)
	_, e := fx.st.db.Exec(`INSERT INTO managed_boxes(fleet,label,op_id,account,state,client_token,cloud_id,launch) VALUES(?,?,?,?,?,?,?,?)`, b.Fleet, b.Label, "op", b.Account, b.State, "token", "", raw)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = fx.srv.drainBox(context.Background(), b.Fleet, b.Label, nil); errors.Is(e, errManagedJoiningDrain) {
		t.Fatal("ready box refused as joining")
	}
}

type managedStorageSpy struct {
	*fleetstore.Fake
	ensures, rotations int
	fail               bool
	drift              bool
	keeps              []string
	delivered          [][]string
}

func (p *managedStorageSpy) EnsureFleetStorage(ctx context.Context, fleet, region string) (fleetstore.FleetStorage, error) {
	p.ensures++
	if p.fail {
		return fleetstore.FleetStorage{}, errors.New("private provider error")
	}
	v, e := p.Fake.EnsureFleetStorage(ctx, fleet, region)
	if p.drift {
		v.Bucket = "foreign"
	}
	return v, e
}
func (p *managedStorageSpy) RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (fleetstore.Credentials, error) {
	p.rotations++
	p.keeps = append(p.keeps, keep)
	p.delivered = append(p.delivered, slices.Clone(delivered))
	return p.Fake.RotateFleetCredentials(ctx, fleet, keep, delivered)
}
func TestManagedFleetCredentialsLostSealWrite(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	ctx := context.Background()
	spy := &managedStorageSpy{Fake: fleetstore.NewFake()}
	s.cfg.ManagedStorage = spy
	setManagedHistory(t, s, provision.HostsState{Mode: "incomplete"})
	op, bs, _, e := s.reserveManagedFleet(ctx, managedReq("production", "abc"))
	if e != nil {
		t.Fatal(e)
	}
	if e = s.prepareManagedFleet(ctx, op, bs); e != nil {
		t.Fatal(e)
	}
	first, e := s.managedFleetCredentials(ctx, op.Fleet, op.Account)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.managedFleetCredentials(ctx, op.Fleet, op.Account); e != nil || spy.rotations != 1 {
		t.Fatal("mint on retry", spy.rotations, e)
	}
	s.store.db.Exec(`UPDATE managed_fleet_storage SET credential_sealed=NULL WHERE fleet=?`, op.Fleet)
	_, e = s.store.db.Exec(`CREATE TRIGGER refuse_managed_seal BEFORE UPDATE OF credential_sealed ON managed_fleet_storage BEGIN SELECT RAISE(ABORT,'test crash before sealing'); END`)
	if e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if _, e = s.managedFleetCredentials(ctx, op.Fleet, op.Account); e == nil {
			t.Fatal("failed seal accepted")
		}
		// The minted key was never recorded, so nothing here deletes it or
		// mints past it until an operator has deleted it.
		lost, e := spy.FleetCredentials(ctx, op.Fleet)
		if e != nil || lost.ID == first.ID {
			t.Fatal("no lost mint", lost.ID, e)
		}
		if _, e = s.managedFleetCredentials(ctx, op.Fleet, op.Account); !errors.Is(e, errManagedUnknownKeyLive) || !spy.KeyLive(op.Fleet, lost.ID) || !spy.KeyLive(op.Fleet, first.ID) {
			t.Fatal("after a lost seal", e)
		}
		spy.DeleteKey(op.Fleet, lost.ID)
	}
	var delivered string
	s.store.db.QueryRow(`SELECT delivered_key_id FROM managed_fleet_storage WHERE fleet=?`, op.Fleet).Scan(&delivered)
	if delivered != first.ID {
		t.Fatal("unsealed rotation advanced delivered ID")
	}
	s.store.db.Exec(`DROP TRIGGER refuse_managed_seal`)
	if _, e = s.managedFleetCredentials(ctx, op.Fleet, op.Account); e != nil {
		t.Fatal(e)
	}
	for _, keep := range spy.keeps[1:] {
		if keep != first.ID {
			t.Fatal("did not preserve delivered key", spy.keeps)
		}
	}
}
func TestManagedPreparationStorageDrift(t *testing.T) {
	s, reg := managedPreparationFixture(t)
	ctx := context.Background()
	spy := &managedStorageSpy{Fake: fleetstore.NewFake()}
	s.cfg.ManagedStorage = spy
	op, bs, _, e := s.reserveManagedFleet(ctx, managedReq("production", "abc"))
	if e != nil {
		t.Fatal(e)
	}
	// Storage persists before failed history admission, and survives retries.
	setManagedHistory(t, s, provision.HostsState{Mode: "invalidated"})
	if e = s.prepareManagedFleet(ctx, op, bs); e == nil {
		t.Fatal("invalidated history")
	}
	spy.drift = true
	setManagedHistory(t, s, provision.HostsState{Mode: "active"})
	if e = s.prepareManagedFleet(ctx, op, bs); e == nil {
		t.Fatal("drift accepted")
	}
	f, _ := reg.GetFleet(op.Fleet)
	if f.Bucket != "" {
		t.Fatal("drift published")
	}
	spy.drift = false
	owner := release.FleetOwnerKey(op.Account, op.Fleet)
	raw, _ := json.Marshal(release.FleetOwner{Fleet: op.Fleet, Account: "foreign", CreatedAt: 1})
	s.cfg.Releases.Put(ctx, owner, raw, "")
	if e = s.prepareManagedFleet(ctx, op, bs); e == nil {
		t.Fatal("foreign owner accepted")
	}
	after, _, _ := s.cfg.Releases.Get(ctx, owner)
	if string(after) != string(raw) {
		t.Fatal("foreign owner overwritten")
	}
}
func TestManagedPrepareNameCleanup(t *testing.T) {
	s, reg := managedPreparationFixture(t)
	ctx := context.Background()
	s.managed.snapshot.Config.Enabled = false
	if _, _, _, e := s.reserveManagedFleet(ctx, managedReq("new", "abc")); e == nil {
		t.Fatal("disabled accepted")
	}
	if f, _ := reg.GetFleet("new"); f != nil {
		t.Fatal("new empty claim leaked")
	}
	reg.CreateFleet(registry.Fleet{Name: "existing", Account: "abc", Managed: true})
	if _, _, _, e := s.reserveManagedFleet(ctx, managedReq("existing", "abc")); e == nil {
		t.Fatal("disabled resume accepted")
	}
	if f, _ := reg.GetFleet("existing"); f == nil {
		t.Fatal("deleted someone else's empty claim")
	}
	s.managed.snapshot.Config.Enabled = true
	// Two atomic claimers, only the winner can own the name.
	ready := make(chan struct{})
	done := make(chan bool)
	go func() {
		<-ready
		ok, _ := reg.CreateFleet(registry.Fleet{Name: "race", Account: "foreign"})
		done <- ok
	}()
	close(ready)
	op, _, _, e := s.reserveManagedFleet(ctx, managedReq("race", "abc"))
	byo := <-done
	if (e == nil) == byo {
		t.Fatal("claim winners", byo, e)
	}
	f, _ := reg.GetFleet("race")
	if e == nil && (f.Account != op.Account || !f.Managed) {
		t.Fatal(f)
	}
}

func TestManagedHistoryIncompleteAndUnreadable(t *testing.T) {
	s, _ := managedPreparationFixture(t)
	ctx := context.Background()
	f := registry.Fleet{Name: "production", Account: "abc", Managed: true, Bucket: "bucket"}
	setManagedHistory(t, s, provision.HostsState{Mode: "incomplete"})
	_, before, _ := provision.ReadHostsState(ctx, s.cfg.Releases)
	if e := s.admitManagedHistory(ctx, f, ""); e != nil {
		t.Fatal(e)
	}
	_, after, _ := provision.ReadHostsState(ctx, s.cfg.Releases)
	if before != after {
		t.Fatal("incomplete history written")
	}
	s.cfg.Releases.Put(ctx, provision.HostsModeKey, []byte("invalid"), after)
	if e := s.admitManagedHistory(ctx, f, ""); e == nil {
		t.Fatal("unreadable history accepted")
	}
}

func TestManagedPreparationCompletedDeadline(t *testing.T) {
	for _, state := range []string{"reserved", "launching", "enrolled", "missing-storage"} {
		t.Run(state, func(t *testing.T) {
			s, _ := managedPreparationFixture(t)
			ctx := context.Background()
			setManagedHistory(t, s, provision.HostsState{Mode: "active"})
			op, bs, _, e := s.reserveManagedFleet(ctx, managedReq("production", "abc"))
			if e != nil {
				t.Fatal(e)
			}
			if e = s.prepareManagedFleet(ctx, op, bs); e != nil {
				t.Fatal(e)
			}
			_, bs, e = s.store.ManagedFleet(ctx, op.Account, op.Fleet)
			if e != nil {
				t.Fatal(e)
			}
			for _, b := range bs {
				next := b
				if state == "missing-storage" {
					next.Storage = fleetstore.FleetStorage{}
				} else {
					next.State = state
				}
				if state == "launching" || state == "enrolled" {
					next.LaunchStartedAt = time.Now().UTC()
				}
				if ok, e := s.store.AdvanceManagedBox(ctx, b, next); e != nil || !ok {
					t.Fatal(ok, e)
				}
			}
			// Move the persisted anchor back rather than sleeping for 31 minutes.
			if _, e = s.store.db.Exec(`UPDATE managed_ops SET preparation_started_at=? WHERE id=?`, managedStamp(time.Now().Add(-31*time.Minute)), op.ID); e != nil {
				t.Fatal(e)
			}
			before, boxesBefore, e := s.store.ManagedFleet(ctx, op.Account, op.Fleet)
			if e != nil {
				t.Fatal(e)
			}
			// A fresh Server has no preparation cache and must use durable evidence.
			restarted := &Server{store: s.store, cfg: s.cfg}
			restarted.cfg.ManagedStorage = nil
			e = restarted.prepareManagedFleet(ctx, op, nil)
			after, boxesAfter, readErr := s.store.ManagedFleet(ctx, op.Account, op.Fleet)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if state == "missing-storage" {
				if e == nil || after[0].State != "failed" {
					t.Fatal("incomplete preparation escaped deadline", e, after)
				}
			} else if e != nil || !reflect.DeepEqual(before, after) || !reflect.DeepEqual(boxesBefore, boxesAfter) {
				t.Fatalf("completed preparation changed: err=%v before=%+v after=%+v", e, before, after)
			}
		})
	}
}
