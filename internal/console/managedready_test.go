package console

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

type readyExtras struct{ storage, router managedCheck }

func (e readyExtras) Checks(context.Context, managedBox) (managedCheck, managedCheck, error) {
	return e.storage, e.router, nil
}
func readyFixture(t *testing.T) (*Server, managedBox, time.Time) {
	t.Helper()
	s, _, _, now := managedWorkerFixture(t)
	b := workerStep(t, s, now)
	b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "enrolled"; b.EnrolDrainStart = 123 })
	reg, _ := openRegistry(s.cfg.Registry)
	if err := reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: b.EnrolHash}, 123); err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	s.cfg.Key = priv
	s.cfg.ReleasePub = pub
	readyStable(t, s, "v0.34.0")
	readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true, Tunnel: "connected"}})
	s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pass"}}
	return s, b, now
}
func readyStable(t *testing.T, s *Server, v string) {
	t.Helper()
	r := release.SystemRelease{Version: v, Source: "release:" + v, ReleaseTag: v, Artifacts: map[string]release.SystemArtifact{"linux-amd64": {Key: release.SystemArtifactKey(v, "linux-amd64"), SHA256: strings.Repeat("a", 64)}}}
	if _, err := release.PromoteSystem(context.Background(), s.cfg.Releases, release.RootSigner(s.cfg.Key), "router", "stable", r, release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
}
func readyBeat(t *testing.T, s *Server, b managedBox, beat status.Box) {
	t.Helper()
	readyBeatIn(t, s.cfg.Releases, b, beat)
}

// readyBeatIn writes a heartbeat without passing through a counting store.
func readyBeatIn(t *testing.T, st release.Store, b managedBox, beat status.Box) {
	t.Helper()
	raw, _ := json.Marshal(beat)
	key := "fleets/" + b.Fleet + "/status/boxes/" + b.Label + ".json"
	_, etag, _ := st.Get(context.Background(), key)
	if _, err := st.Put(context.Background(), key, raw, etag); err != nil {
		t.Fatal(err)
	}
}
func TestManagedReadinessSixChecks(t *testing.T) {
	s, b, now := readyFixture(t)
	s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pending"}}
	b = workerStep(t, s, now)
	if b.State != "enrolled" || len(b.Checks) != 6 || b.ObservedVersion != "v0.34.0" {
		t.Fatalf("pending: %+v", b)
	}
	if _, _, err := s.cfg.Releases.Get(context.Background(), managedReadyKey(b)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("early publication", err)
	}
	s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pass"}}
	b = workerStep(t, s, now.Add(time.Minute))
	if b.State != "ready" || b.ReadyAt.IsZero() {
		t.Fatalf("checks did not authorize publishing: %+v", b)
	}
	b = workerStep(t, s, now.Add(time.Minute))
	if b.State != "ready" || !b.DrainClearCompleted || len(b.Checks) != 6 {
		t.Fatalf("publication: %+v", b)
	}
	raw, _, err := s.cfg.Releases.Get(context.Background(), managedReadyKey(b))
	if err != nil {
		t.Fatal(err)
	}
	var object map[string]any
	if err = json.Unmarshal(raw, &object); err != nil || len(object) != 4 || object["op"] != b.OpID {
		t.Fatal(string(raw), err)
	}
	reg, _ := openRegistry(s.cfg.Registry)
	boxes, _ := reg.ListFleetBoxes(b.Fleet)
	if boxes[0].DrainingSince != 0 {
		t.Fatal("joining drain retained")
	}
	view := fleetView{Boxes: []fleetBoxView{fleetBoxViewOf(boxes[0])}, Load: map[string]int{}}
	joinBeats(view.Boxes, []status.Box{{Label: b.Label, GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}}}, now)
	if got := view.chooseDestination(false, ""); got != b.Label {
		t.Fatal("ready placement refused", got)
	}

}
func TestManagedReadinessTracksStableRoll(t *testing.T) {
	s, b, now := readyFixture(t)
	readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.33.0", RootfsReady: true}})
	c, err := s.managedReadiness(context.Background(), b, now)
	if err != nil || c["version"].State != "pending" {
		t.Fatal(c, err)
	}
	if c["version"].Reason != "waiting for version v0.34.0 (running v0.33.0)" {
		t.Fatal(c)
	}
	readyBeat(t, s, b, status.Box{Label: b.Label, GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}})
	c, _ = s.managedReadiness(context.Background(), b, now)
	if c["version"].State != "pass" {
		t.Fatal(c)
	}
	key := release.SystemPointerKey("router", "stable")
	_, etag, _ := s.cfg.Releases.Get(context.Background(), key)
	s.cfg.Releases.Put(context.Background(), key, []byte(`{}`), etag)
	c, _ = s.managedReadiness(context.Background(), b, now)
	if c["version"].State != "pending" {
		t.Fatal(c)
	}
	s.cfg.Releases.Delete(context.Background(), key)
	c, _ = s.managedReadiness(context.Background(), b, now)
	if c["version"].State != "pending" {
		t.Fatal(c)
	}
}
func TestManagedReadinessStaleOrPartial(t *testing.T) {
	for _, kind := range []string{"stale", "missing", "metrics", "zero", "future-boundary", "future", "label", "foreign", "partial", "rootfs"} {
		t.Run(kind, func(t *testing.T) {
			s, b, now := readyFixture(t)
			beat := status.Box{Label: b.Label, GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}}
			switch kind {
			case "stale":
				beat.GeneratedAt = now.Add(-4 * status.SnapshotPeriod)
			case "metrics":
				beat.Metrics = nil
			case "zero":
				beat.GeneratedAt = time.Time{}
			case "future-boundary":
				beat.GeneratedAt = now.Add(2 * time.Minute)
			case "future":
				beat.GeneratedAt = now.Add(2*time.Minute + time.Nanosecond)
			case "label":
				beat.Label = "box-other"
			case "partial":
				beat.Metrics.Release = ""
			case "rootfs":
				beat.Metrics.RootfsReady = false
			}
			readyBeat(t, s, b, beat)
			if kind == "missing" || kind == "foreign" {
				s.cfg.Releases.Delete(context.Background(), "fleets/"+b.Fleet+"/status/boxes/"+b.Label+".json")
				if kind == "foreign" {
					other := b
					other.Fleet = "other"
					readyBeat(t, s, other, beat)
				}
			}
			c, _ := s.managedReadiness(context.Background(), b, now)
			all := true
			for _, v := range c {
				all = all && v.State == "pass"
			}
			if all != (kind == "future-boundary") {
				t.Fatal(c)
			}
		})
	}
}
func TestManagedReadinessDefaults(t *testing.T) {
	s, b, now := readyFixture(t)
	s.managedExtra = nil
	c, _ := s.managedReadiness(context.Background(), b, now)
	if c["storage"].State != "pending" || c["router_probe"].State != "pending" {
		t.Fatal(c)
	}
	reg, _ := openRegistry(s.cfg.Registry)
	reg.SetFleetBoxStatus(b.Fleet, b.Label, "detached")
	c, _ = s.managedReadiness(context.Background(), b, now)
	if c["registered"].State == "pass" {
		t.Fatal(c)
	}
}
func TestManagedReadinessOwner(t *testing.T) {
	for _, field := range []string{"account", "fleet"} {
		t.Run(field, func(t *testing.T) {
			s, b, now := readyFixture(t)
			key := release.FleetOwnerKey(b.Account, b.Fleet)
			raw, etag, err := s.cfg.Releases.Get(context.Background(), key)
			if err != nil {
				t.Fatal(err)
			}
			var owner release.FleetOwner
			json.Unmarshal(raw, &owner)
			if field == "account" {
				owner.Account = "foreign"
			} else {
				owner.Fleet = "foreign"
			}
			raw, _ = json.Marshal(owner)
			s.cfg.Releases.Put(context.Background(), key, raw, etag)
			c, _ := s.managedReadiness(context.Background(), b, now)
			if c["owner_record"].State != "fail" {
				t.Fatal(c)
			}
			got, _, _ := s.cfg.Releases.Get(context.Background(), key)
			if string(got) != string(raw) {
				t.Fatal("owner replaced")
			}
		})
	}
}

type readinessStore struct {
	release.Store
	gets                      map[string]int
	puts, lists, deletes      int
	failPut, failGet, losePut bool
	onPut                     func()
}

func (s *readinessStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets[key]++
	if strings.HasSuffix(key, "/ready.json") && s.failGet {
		return nil, "", errors.New("unavailable")
	}
	return s.Store.Get(ctx, key)
}
func (s *readinessStore) Put(ctx context.Context, key string, raw []byte, etag string) (string, error) {
	if strings.HasSuffix(key, "/ready.json") {
		s.puts++
		if etag != "" {
			return "", errors.New("publication was not create-only")
		}
		if s.failPut {
			return "", errors.New("unavailable")
		}
		got, err := s.Store.Put(ctx, key, raw, etag)
		if err == nil && s.onPut != nil {
			s.onPut()
		}
		if s.losePut {
			return "", errors.New("lost response")
		}
		return got, err
	}
	return s.Store.Put(ctx, key, raw, etag)
}
func (s *readinessStore) List(ctx context.Context, key string) ([]string, error) {
	s.lists++
	return s.Store.List(ctx, key)
}
func (s *readinessStore) ListDirs(ctx context.Context, key string) ([]string, error) {
	s.lists++
	return s.Store.ListDirs(ctx, key)
}
func (s *readinessStore) Delete(ctx context.Context, key string) error {
	s.deletes++
	return s.Store.Delete(ctx, key)
}
func countReadiness(s *Server) *readinessStore {
	st := &readinessStore{Store: s.cfg.Releases, gets: map[string]int{}}
	s.cfg.Releases = st
	return st
}
func TestManagedReadinessBudget(t *testing.T) {
	s, b, now := readyFixture(t)
	st := countReadiness(s)
	s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pending"}}
	workerStep(t, s, now)
	beat := "fleets/" + b.Fleet + "/status/boxes/" + b.Label + ".json"
	pointer := release.SystemPointerKey("router", "stable")
	owner := release.FleetOwnerKey(b.Account, b.Fleet)
	if st.gets[beat] != 1 || st.gets[pointer] != 1 || st.gets[owner] != 0 {
		t.Fatal(st.gets)
	}
	s = restartManagedWorker(t, s)
	workerStep(t, s, now.Add(59*time.Second))
	if st.gets[beat] != 1 {
		t.Fatal("restart lost heartbeat budget", st.gets)
	}
	s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pass"}}
	// Two evaluations in one pass share only the signed pointer. Owner proof
	// is deliberately re-read for each candidate, even with identical identity.
	ctx := context.WithValue(context.Background(), managedReadinessPassKey{}, &managedReadinessPass{})
	for i := 0; i < 2; i++ {
		if _, err := s.managedReadiness(ctx, b, now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if st.gets[pointer] != 2 || st.gets[owner] != 2 {
		t.Fatal(st.gets)
	}
	b = workerStep(t, s, now.Add(time.Minute))
	if b.State != "ready" {
		t.Fatal(b.State)
	}
	reads := st.gets[beat]
	owners := st.gets[owner]
	workerStep(t, s, now.Add(time.Minute))
	workerStep(t, s, now.Add(2*time.Minute))
	if st.gets[beat] != reads || st.gets[owner] != owners || st.lists != 0 {
		t.Fatal(st.gets, st.lists)
	}
	b = workerBox(t, s)
	workerAdvance(t, s, b, func(b *managedBox) { b.State = "terminated" })
	workerStep(t, s, now.Add(3*time.Minute))
	if st.gets[beat] != reads || st.gets[owner] != owners {
		t.Fatal("terminal box read observations", st.gets)
	}

}
func TestManagedPublishDeadline(t *testing.T) {
	for _, kind := range []string{"published_window", "unpublished_window", "mismatch"} {
		t.Run(kind, func(t *testing.T) {
			s, b, now := readyFixture(t)
			st := countReadiness(s)
			switch kind {
			case "published_window":
				st.losePut = true
				st.onPut = func() {
					// The box consumes authorization before the console can verify it.
					if _, _, err := st.Store.Get(context.Background(), managedReadyKey(b)); err != nil {
						t.Fatal(err)
					}
					st.failGet = true
				}
			case "unpublished_window":
				st.failPut = true
			case "mismatch":
				if _, err := st.Store.Put(context.Background(), managedReadyKey(b), []byte(`{"fleet":"foreign"}`), ""); err != nil {
					t.Fatal(err)
				}
			}
			b = workerStep(t, s, now)
			readyAt := b.ReadyAt
			if b.State != "publishing" {
				t.Fatal(b.State)
			}
			b = workerStep(t, s, now.Add(20*time.Minute))
			if kind == "unpublished_window" {
				if b.State != "failed" {
					t.Fatal(b.State)
				}
				b = workerStep(t, s, now.Add(20*time.Minute))
				if !b.TokenRevoked || b.TerminateAttemptedAt.IsZero() {
					t.Fatal("unpublished cleanup missing", b)
				}
				return
			}
			if b.State != "publishing" || b.LastError != "uncertain" || b.NextCleanupAt.IsZero() || b.TokenRevoked || !b.TerminateAttemptedAt.IsZero() || st.deletes != 0 || len(b.Checks) != 6 {
				t.Fatalf("unsafe uncertainty: %+v", b)
			}
			if err := s.store.FinishManagedOp(context.Background(), b.OpID, now.Add(20*time.Minute)); err != nil {
				t.Fatal(err)
			}
			ops, _, _ := s.store.ManagedFleet(context.Background(), b.Account, b.Fleet)
			if ops[0].State == "open" {
				t.Fatal("op cannot close")
			}
			var quota int
			s.store.db.QueryRow(`SELECT count(*) FROM managed_boxes WHERE state!='terminated'`).Scan(&quota)
			if quota != 1 {
				t.Fatal("lost quota")
			}
			s = restartManagedWorker(t, s)
			reads := st.gets[managedReadyKey(b)]
			workerStep(t, s, now.Add(21*time.Minute))
			if st.gets[managedReadyKey(b)] != reads {
				t.Fatal("lost hourly schedule")
			}
			st.failGet = false
			b = workerStep(t, s, b.NextCleanupAt)
			if !b.ReadyAt.Equal(readyAt) {
				t.Fatal("ready timestamp changed")
			}
			if kind == "published_window" {
				if b.State != "ready" || !b.DrainClearCompleted || b.TokenRevoked {
					t.Fatal("late publication not recovered", b)
				}
			} else {
				if b.State != "publishing" || st.puts != 0 || st.deletes != 0 {
					t.Fatal("mismatch modified", b)
				}
			}
		})
	}
}
func TestManagedReadinessDrainRecovery(t *testing.T) {
	for _, stage := range []string{"before-put", "after-put", "before-clear", "changed-drain", "later-drain"} {
		t.Run(stage, func(t *testing.T) {
			s, b, now := readyFixture(t)
			st := countReadiness(s)
			st.failPut = true
			b = workerStep(t, s, now)
			st.failPut = false
			at := b.ReadyAt
			if stage != "before-put" {
				raw, _ := json.Marshal(managedReadyObject{b.Fleet, b.Label, b.ReadyAt, b.OpID})
				if _, err := s.cfg.Releases.Put(context.Background(), managedReadyKey(b), raw, ""); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "before-clear" || stage == "later-drain" {
				b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "ready" })
			}
			reg, _ := openRegistry(s.cfg.Registry)
			if stage == "changed-drain" {
				reg.ClearFleetBoxDraining(b.Fleet, b.Label, 123)
				reg.SetFleetBoxDraining(b.Fleet, b.Label, 456)
			}
			s = restartManagedWorker(t, s)
			b = workerStep(t, s, now.Add(time.Second))
			if b.State != "ready" || !b.DrainClearCompleted || !b.ReadyAt.Equal(at) {
				t.Fatal(b)
			}
			if stage == "later-drain" {
				reg.SetFleetBoxDraining(b.Fleet, b.Label, 789)
				s = restartManagedWorker(t, s)
				workerStep(t, s, now.Add(21*time.Minute))
			}
			boxes, _ := reg.ListFleetBoxes(b.Fleet)
			want := int64(0)
			if stage == "changed-drain" {
				want = 456
			}
			if stage == "later-drain" {
				want = 789
			}
			if boxes[0].DrainingSince != want {
				t.Fatal("wrong drain cleared", boxes)
			}
		})
	}
}

func TestManagedJoiningPlacement(t *testing.T) {
	s, b, now := readyFixture(t)
	// The placement destination predicate must exclude the joining row even
	// when its heartbeat reports a connected tunnel and a ready rootfs.
	reg, _ := openRegistry(s.cfg.Registry)
	boxes, _ := reg.ListFleetBoxes(b.Fleet)
	if boxes[0].DrainingSince != 123 {
		t.Fatal("missing joining exclusion")
	}
	view := fleetView{Boxes: []fleetBoxView{fleetBoxViewOf(boxes[0])}, Load: map[string]int{}}
	joinBeats(view.Boxes, []status.Box{{Label: b.Label, GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}}}, now)
	if got := view.chooseDestination(false, ""); got != "" {
		t.Fatal("joining box was placed", got)
	}

	st := countReadiness(s)
	st.failPut = true
	for _, state := range []string{"enrolled", "publishing"} {
		if state == "publishing" {
			b = workerStep(t, s, now)
		}
		if _, err := s.drainBox(context.Background(), b.Fleet, b.Label); !errors.Is(err, errManagedJoiningDrain) {
			t.Fatal("joining drain accepted", state, err)
		}
		if _, _, err := s.cfg.Releases.Get(context.Background(), managedReadyKey(b)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("early publication", err)
		}
	}
	st.failPut = false
	// Simulate a crash after ready was persisted, before the conditional clear.
	raw, _ := json.Marshal(managedReadyObject{b.Fleet, b.Label, b.ReadyAt, b.OpID})
	s.cfg.Releases.Put(context.Background(), managedReadyKey(b), raw, "")
	b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "ready" })
	if _, err := s.drainBox(context.Background(), b.Fleet, b.Label); err != nil {
		t.Fatal("ready drain failed", err)
	}
	b = workerBox(t, s)
	if !b.DrainClearCompleted {
		t.Fatal("member drain preceded completion")
	}
	boxes, _ = reg.ListFleetBoxes(b.Fleet)
	since := boxes[0].DrainingSince
	if since == 0 || since == 123 {
		t.Fatal("member drain not installed", since)
	}
	s = restartManagedWorker(t, s)
	workerStep(t, s, now.Add(21*time.Minute))
	boxes, _ = reg.ListFleetBoxes(b.Fleet)
	if boxes[0].DrainingSince != since {
		t.Fatal("recovery cleared member drain")
	}
}

func TestManagedReadinessExtraIndependence(t *testing.T) {
	for _, pending := range []string{"storage", "router_probe"} {
		t.Run(pending, func(t *testing.T) {
			s, b, now := readyFixture(t)
			extras := readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pass"}}
			if pending == "storage" {
				extras.storage.State = "pending"
			} else {
				extras.router.State = "pending"
			}
			s.managedExtra = extras
			c, err := s.managedReadiness(context.Background(), b, now)
			if err != nil || c[pending].State != "pending" || c["owner_record"].State != "pending" {
				t.Fatal(c, err)
			}
			b = workerStep(t, s, now)
			if b.State != "enrolled" {
				t.Fatal(b.State)
			}
		})
	}
}

// TestManagedDelayedPublicationFreshness: an absent ready object found long
// after the checks passed is published only on six fresh passes, with the
// original ready time. A matching object is authority already granted.
func TestManagedDelayedPublicationFreshness(t *testing.T) {
	for _, kind := range []string{"stale-heartbeat", "new-stable", "storage-failed", "router-pending", "pass", "pass-restart", "matching", "mismatch", "unreadable", "deadline-unpassed"} {
		t.Run(kind, func(t *testing.T) {
			s, b, now := readyFixture(t)
			p := s.cfg.ManagedCompute.(*compute.Fake)
			st := countReadiness(s)
			st.failPut = true
			b = workerStep(t, s, now)
			st.failPut = false
			if b.State != "publishing" || !b.ReadinessCheckedAt.Equal(now) || st.puts != 1 {
				t.Fatalf("fixture: %+v", b)
			}
			readyAt, at := b.ReadyAt, now.Add(2*time.Minute)
			beat := status.Box{Label: b.Label, GeneratedAt: at, Metrics: &status.BoxMetrics{Release: "v0.34.0", RootfsReady: true}}
			switch kind {
			case "stale-heartbeat", "deadline-unpassed":
				beat.GeneratedAt = now.Add(-time.Hour)
			case "new-stable":
				readyStable(t, s, "v0.35.0")
			case "storage-failed":
				s.managedExtra = readyExtras{managedCheck{State: "fail"}, managedCheck{State: "pass"}}
			case "router-pending":
				s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pending"}}
			case "matching":
				beat.GeneratedAt = now.Add(-time.Hour)
				raw, _ := json.Marshal(managedReadyObject{b.Fleet, b.Label, b.ReadyAt, b.OpID})
				if _, err := st.Store.Put(context.Background(), managedReadyKey(b), raw, ""); err != nil {
					t.Fatal(err)
				}
			case "mismatch":
				if _, err := st.Store.Put(context.Background(), managedReadyKey(b), []byte(`{"fleet":"foreign"}`), ""); err != nil {
					t.Fatal(err)
				}
			case "unreadable":
				st.failGet = true
			}
			readyBeat(t, s, b, beat)
			if kind == "pass-restart" {
				extra := s.managedExtra
				s = restartManagedWorker(t, s)
				s.managedExtra = extra
			}
			if kind == "deadline-unpassed" {
				at = b.LaunchStartedAt.Add(20 * time.Minute)
			}
			beats := st.gets["fleets/"+b.Fleet+"/status/boxes/"+b.Label+".json"]
			b = workerStep(t, s, at)
			if !b.ReadyAt.Equal(readyAt) {
				t.Fatal("ready time changed", b.ReadyAt)
			}
			switch kind {
			case "pass", "pass-restart":
				if st.puts != 2 || b.State != "ready" || !b.ReadinessCheckedAt.Equal(at) {
					t.Fatalf("fresh passes did not publish: %d %+v", st.puts, b)
				}
				raw, _, err := s.cfg.Releases.Get(context.Background(), managedReadyKey(b))
				var got managedReadyObject
				if err != nil || json.Unmarshal(raw, &got) != nil || !got.ReadyAt.Equal(readyAt) || got.Op != b.OpID {
					t.Fatal("published object", string(raw), err)
				}
			case "matching":
				if b.State != "ready" || st.puts != 1 || st.gets["fleets/"+b.Fleet+"/status/boxes/"+b.Label+".json"] != beats {
					t.Fatalf("matching object reconsidered: %+v", b)
				}
			case "mismatch", "unreadable":
				if b.State != "publishing" || b.RecoveryReason != "uncertain" || st.puts != 1 || st.deletes != 0 {
					t.Fatalf("uncertain object modified: %+v", b)
				}
				b = workerStep(t, s, b.LaunchStartedAt.Add(20*time.Minute))
				if b.State != "publishing" || !b.NextCleanupAt.Equal(b.LaunchStartedAt.Add(80*time.Minute)) || st.puts != 1 || st.deletes != 0 || b.TokenRevoked {
					t.Fatalf("post-deadline uncertainty: %+v", b)
				}
			case "deadline-unpassed":
				if b.State != "failed" || b.LastError != "managed_publication_absent" || st.puts != 1 {
					t.Fatalf("absent at deadline: %+v", b)
				}
				b = workerStep(t, s, at)
				if !b.TokenRevoked || b.TerminateAttemptedAt.IsZero() {
					t.Fatal("proven-unpublished cleanup missing", b)
				}
				return
			default:
				if b.State != "publishing" || st.puts != 1 || !b.ReadinessCheckedAt.Equal(at) {
					t.Fatalf("degraded box published: %d %+v", st.puts, b)
				}
				if _, _, err := s.cfg.Releases.Get(context.Background(), managedReadyKey(b)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("ready object written", err)
				}
			}
			if p.Calls()["Terminate"] != 0 || b.TokenRevoked {
				t.Fatal("publication terminated or revoked")
			}
		})
	}
}

// managedClockStore advances a controlled clock while a ready-object GET is
// outstanding, as a slow store call would.
type managedClockStore struct {
	release.Store
	clock *time.Time
	slow  time.Duration
}

func (st *managedClockStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasSuffix(key, "/ready.json") {
		*st.clock = st.clock.Add(st.slow)
	}
	return st.Store.Get(ctx, key)
}

// TestManagedDelayedPublicationClock: freshness is judged on a clock reading
// taken after the slow GET, not on the pass's start time. Checks 50 s old at
// the start of the pass and 70 s old after the GET grant nothing.
func TestManagedDelayedPublicationClock(t *testing.T) {
	for _, kind := range []string{"crossing", "within"} {
		t.Run(kind, func(t *testing.T) {
			s, b, now := readyFixture(t)
			clock := now
			s.managedClock = func() time.Time { return clock }
			st := countReadiness(s)
			st.failPut = true
			b = workerStep(t, s, now)
			st.failPut = false
			if b.State != "publishing" || !b.ReadinessCheckedAt.Equal(now) {
				t.Fatalf("fixture: %+v", b)
			}
			// A refresh, if one runs, cannot authorize: the router check is pending.
			s.managedExtra = readyExtras{managedCheck{State: "pass"}, managedCheck{State: "pending"}}
			slow := 20 * time.Second
			if kind == "within" {
				slow = 5 * time.Second
			}
			s.cfg.Releases = &managedClockStore{Store: st, clock: &clock, slow: slow}
			at := now.Add(50 * time.Second)
			b = workerStep(t, s, at)
			if kind == "crossing" {
				if st.puts != 1 || b.State != "publishing" {
					t.Fatalf("70 s old checks authorized a PUT: puts=%d %+v", st.puts, b)
				}
				if !b.ReadinessCheckedAt.Equal(at.Add(slow)) || !b.LastHeartbeatAt.Equal(at.Add(slow)) {
					t.Fatalf("refresh not dated by the fresh reading: %+v", b)
				}
				return
			}
			if st.puts != 2 || b.State != "ready" || !b.ReadyAt.Equal(now) {
				t.Fatalf("55 s old checks did not publish: puts=%d %+v", st.puts, b)
			}
		})
	}
}

// blockingManagedRegistry parks one managed registry read until its context
// ends.
type blockingManagedRegistry struct {
	inner interface {
		GetFleetContext(context.Context, string) (*registry.Fleet, error)
		ListFleetBoxesContext(context.Context, string) ([]registry.FleetBox, error)
	}
	park    string
	entered chan struct{}
}

func (r *blockingManagedRegistry) block(ctx context.Context, call string) error {
	if r.park != call {
		return nil
	}
	select {
	case r.entered <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}
func (r *blockingManagedRegistry) GetFleetContext(ctx context.Context, name string) (*registry.Fleet, error) {
	if err := r.block(ctx, "get"); err != nil {
		return nil, err
	}
	return r.inner.GetFleetContext(ctx, name)
}
func (r *blockingManagedRegistry) ListFleetBoxesContext(ctx context.Context, name string) ([]registry.FleetBox, error) {
	if err := r.block(ctx, "list"); err != nil {
		return nil, err
	}
	return r.inner.ListFleetBoxesContext(ctx, name)
}

// TestManagedReadinessRegistryCancel: a blocked registry read during
// readiness observation honours cancellation; the pass ends and the box does
// not advance toward publication.
func TestManagedReadinessRegistryCancel(t *testing.T) {
	for _, park := range []string{"get", "list"} {
		t.Run(park, func(t *testing.T) {
			s, b, now := readyFixture(t)
			reg := &blockingManagedRegistry{inner: s.store.managedRegistry, park: park, entered: make(chan struct{}, 1)}
			s.store.managedRegistry = reg
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- s.RunManagedFleetsPass(ctx, now) }()
			select {
			case <-reg.entered:
			case <-time.After(5 * time.Second):
				t.Fatal("readiness did not read the managed registry")
			}
			cancel()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("cancelled pass reported success")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("cancellation did not reach the registry read")
			}
			got := workerBox(t, s)
			if got.State != "enrolled" || !got.ReadyAt.IsZero() || !got.ReadinessCheckedAt.IsZero() {
				t.Fatalf("cancelled observation advanced the box: %+v", got)
			}
			if _, _, err := s.cfg.Releases.Get(context.Background(), managedReadyKey(b)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("ready object written", err)
			}
		})
	}
}
