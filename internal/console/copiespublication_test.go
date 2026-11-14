package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
)

func copiesUnsafeRelease(t *testing.T, fx *consoleFixture) {
	t.Helper()
	shipVersion(t, fx, "shop", "unsafe")
	for _, v := range []string{"unsafe", "v1"} {
		if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "shop", "edge", v); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "shop", "canary/unsafe", "unsafe"); err != nil {
		t.Fatal(err)
	}
}

type copiesDoor struct{ name, method, path, body string }

var copiesUnsafeDoors = []copiesDoor{
	{"promote", "POST", "/promote", `{"channel":"canary/new","version":"unsafe"}`},
	{"rollback", "POST", "/rollback", `{"channel":"edge"}`},
	{"channel", "POST", "/instances/a.example.com/channel", `{"channel":"canary/unsafe"}`},
	{"pin", "PUT", "/instances/a.example.com/updates", `{"pin":"unsafe"}`},
	{"hold", "PUT", "/swap", `{"swap":"hold"}`},
	{"create", "POST", "/instances", `{"host":"new.example.com","channel":"canary/unsafe"}`},
}

func copiesCall(t *testing.T, fx *consoleFixture, token string, door copiesDoor) (int, string) {
	t.Helper()
	code, _, out := rawReq(t, door.method, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop"+door.path, token, door.body)
	return code, out
}

func TestCopiesPublicationDoors(t *testing.T) {
	for _, door := range copiesUnsafeDoors {
		t.Run(door.name, func(t *testing.T) {
			fx, token := copiesWorld(t)
			copiesUnsafeRelease(t, fx)
			if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
				t.Fatalf("count: %d %s", code, out)
			}
			code, out := copiesCall(t, fx, token, door)
			want := copiesRelease
			switch door.name {
			case "hold":
				want = copiesOverlap
			case "create":
				// R13 closed up front: no instance is created at copies
				// above 1, whatever its release.
				want = copiesCreateAtCopies
			}
			if code != 409 || !strings.Contains(out, want) {
				t.Fatalf("publication: %d %s, want %s", code, out, want)
			}
		})
	}
}

func copiesAssignment(t *testing.T, fx *consoleFixture, a *replicas.Assignment, retired bool) {
	t.Helper()
	ctx := context.Background()
	key := provision.RecordKey(fx.sqid, "shop", "a.example.com")
	raw, etag, err := fx.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var rec provision.Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	rec.ReplicaAssignment = a
	rec.Retired = retired
	raw, _ = json.Marshal(rec)
	if _, err := fx.rel.Put(ctx, key, raw, etag); err != nil {
		t.Fatal(err)
	}
}

func TestCopiesStoredAssignmentAndDecrease(t *testing.T) {
	for _, tc := range []struct {
		name    string
		a       *replicas.Assignment
		retired bool
		refuse  bool
	}{
		{"two boxes", &replicas.Assignment{Revision: 1, Desired: 2, Boxes: []string{"pi-1", "pi-2"}}, false, true},
		{"retiring", &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"pi-1"}, Retiring: []string{"pi-2"}}, false, true},
		{"retired record", &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"pi-1"}, Retiring: []string{"pi-2"}}, true, true},
		{"one box", &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"pi-1"}}, false, true},
		{"none", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, token := copiesWorld(t)
			copiesUnsafeRelease(t, fx)
			if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
				t.Fatalf("count: %d %s", code, out)
			}
			copiesAssignment(t, fx, tc.a, tc.retired)
			before, _, _ := fx.rel.Get(context.Background(), provision.RecordKey(fx.sqid, "shop", "a.example.com"))
			if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 || !strings.Contains(out, `"copies":1`) {
				t.Fatalf("decrease: %d %s", code, out)
			}
			after, _, _ := fx.rel.Get(context.Background(), provision.RecordKey(fx.sqid, "shop", "a.example.com"))
			if string(before) != string(after) {
				t.Fatal("decrease changed assignments")
			}
			m, _ := appconfig.Get(context.Background(), fx.rel, fx.sqid, "shop")
			if m == nil || m.Copies != 1 {
				t.Fatal("decrease lost explicit count")
			}
			code, out := copiesCall(t, fx, token, copiesUnsafeDoors[0])
			if tc.refuse {
				if code != 409 || !strings.Contains(out, copiesStopping) {
					t.Fatalf("publication: %d %s", code, out)
				}
			} else if code != 200 {
				t.Fatalf("completed: %d %s", code, out)
			}
		})
	}
}

type copiesEvidenceStore struct {
	release.Store
	mu    sync.Mutex
	gets  map[string]int
	fail  string
	lists int
}

func (s *copiesEvidenceStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.gets[key]++
	s.mu.Unlock()
	if key == s.fail {
		return nil, "", errors.New("test evidence unavailable")
	}
	return s.Store.Get(ctx, key)
}
func (s *copiesEvidenceStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.lists++
	s.mu.Unlock()
	return s.Store.List(ctx, prefix)
}

func TestCopiesPublicationEvidence(t *testing.T) {
	for _, tc := range []struct {
		name           string
		explicit, safe bool
		failure        string
		status         int
	}{
		{"legacy", false, false, "", 200},
		{"explicit one", true, false, "", 200},
		{"unread config unsafe", false, false, "config", 503},
		{"unread config safe", false, true, "config", 200},
		{"unread inventory unsafe", true, false, "record", 503},
		// A stateless target reads the inventory for #1008's guard (an
		// unlabelled record on a multi-box fleet), and an unreadable one
		// refuses with a retry rather than publish unchecked.
		{"unread inventory safe", true, true, "record", 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx, token := copiesWorld(t)
			copiesUnsafeRelease(t, fx)
			if tc.explicit {
				for _, n := range []int{2, 1} {
					if _, err := appconfig.SetCopies(context.Background(), fx.rel, fx.sqid, "shop", n); err != nil {
						t.Fatal(err)
					}
				}
			}
			counter := &copiesEvidenceStore{Store: fx.rel, gets: map[string]int{}}
			cfgKey := appconfig.Key(fx.sqid, "shop")
			if tc.failure == "config" {
				counter.fail = cfgKey
			}
			recKey := provision.RecordKey(fx.sqid, "shop", "a.example.com")
			if tc.failure == "record" {
				counter.fail = recKey
			}
			fx.srv.cfg.Releases = counter
			door := copiesUnsafeDoors[0]
			if tc.safe {
				door.body = `{"channel":"canary/new","version":"v1"}`
			}
			code, out := copiesCall(t, fx, token, door)
			if code != tc.status {
				t.Fatalf("%d %s, want %d", code, out, tc.status)
			}
			counter.mu.Lock()
			defer counter.mu.Unlock()
			if counter.gets[cfgKey] != 1 {
				t.Fatalf("config GETs=%d, want exactly one", counter.gets[cfgKey])
			}
			if !tc.explicit && !tc.safe && counter.gets[recKey] != 0 {
				t.Fatal("legacy target read assignments")
			}
			if tc.safe && tc.failure != "record" && counter.gets[recKey] == 0 {
				t.Fatal("stateless target published without reading the inventory (#1008)")
			}
		})
	}
}

// A fresh instance is never created into a count above 1 (R13 closed up
// front, Task 5 fix round 1): the create is refused (SR-4-C78) and the
// app keeps its count.
func TestCopiesFreshInstanceRefusedAtCount(t *testing.T) {
	fx, token := copiesWorld(t)
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
		t.Fatalf("count: %d %s", code, out)
	}
	code, out := createShop(t, fx, token, `{"host":"new.example.com","channel":"edge"}`)
	if code != 409 || !strings.Contains(out, copiesCreateAtCopies) {
		t.Fatalf("create: %d %s", code, out)
	}
	if _, _, err := fx.rel.Get(context.Background(), provision.RecordKey(fx.sqid, "shop", "new.example.com")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused create wrote a record: %v", err)
	}
	m, _ := appconfig.Get(context.Background(), fx.rel, fx.sqid, "shop")
	if appconfig.CopiesOf(m) != 2 {
		t.Fatal("refused create changed the app count")
	}
}

func TestCopiesHibernatingShipAndArtifactRetention(t *testing.T) {
	for _, n := range []int{1, 2} {
		t.Run(string(rune('0'+n)), func(t *testing.T) {
			f := rootfsShipFixture(t)
			if _, err := appconfig.SetCopies(context.Background(), f.fx.rel, f.fx.sqid, "shop", 2); err != nil {
				t.Fatal(err)
			}
			if n == 1 {
				if _, err := appconfig.SetCopies(context.Background(), f.fx.rel, f.fx.sqid, "shop", 1); err != nil {
					t.Fatal(err)
				}
			}
			img := []byte("rootfs test image")
			fields := rootfsFields("v1", len(img), true)
			fields["stateless"] = true
			code, out := postShip(t, f.url("shop"), f.token, []shipPart{metaOf(t, fields), {name: "rootfs-linux-arm64", body: img}})
			if n == 2 {
				wantRefusal(t, "hibernate", code, out, 409, copiesRelease)
			} else if code != 201 {
				t.Fatalf("one copy: %d %v", code, out)
			}
			f.assertScratchEmpty(t)
		})
	}
	fx, token := copiesWorld(t)
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
		t.Fatalf("count: %d %s", code, out)
	}
	// A shipped stateful artifact is permitted but still cannot be selected.
	code, out := postShip(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/releases", token, []shipPart{metaPart(t, "unsafe", "binary"), {name: "linux-amd64", body: tinyProgramForConsole(t, "example.com/shop")}})
	if code != 201 {
		t.Fatalf("stateful artifact: %d %v", code, out)
	}
	code, body := copiesCall(t, fx, token, copiesUnsafeDoors[0])
	if code != 409 || !strings.Contains(body, copiesRelease) {
		t.Fatalf("selected artifact: %d %s", code, body)
	}
}

// The count writer parks after all evidence has been checked and before CAS.
// A selection must wait, then read the committed count under the same lock.
type copiesCommitBarrier struct {
	release.Store
	key             string
	entered, resume chan struct{}
	once            sync.Once
}

func (s *copiesCommitBarrier) Put(ctx context.Context, key string, b []byte, etag string) (string, error) {
	if key == s.key {
		s.once.Do(func() {
			close(s.entered)
			select {
			case <-s.resume:
			case <-ctx.Done():
			}
		})
	}
	return s.Store.Put(ctx, key, b, etag)
}
func TestCopiesAdmissionSerializesAppMutations(t *testing.T) {
	for _, door := range copiesUnsafeDoors {
		t.Run(door.name, func(t *testing.T) {
			fx, token := copiesWorld(t)
			copiesUnsafeRelease(t, fx)
			barrier := &copiesCommitBarrier{Store: fx.rel, key: appconfig.Key(fx.sqid, "shop"), entered: make(chan struct{}), resume: make(chan struct{})}
			fx.srv.cfg.Releases = barrier
			var resume sync.Once
			defer resume.Do(func() { close(barrier.resume) })
			type result struct {
				code int
				out  string
			}
			counted := make(chan result, 1)
			go func() { c, b := copiesPut(t, fx, token, `{"copies":2}`); counted <- result{c, b} }()
			select {
			case <-barrier.entered:
			case <-time.After(10 * time.Second):
				t.Fatal("count did not reach CAS")
			}
			if !witnessLockHeld(fx.rel.(*deletableStore), fx.sqid+"/shop") {
				t.Fatal("count CAS is not protected by the app lock")
			}
			waiting := make(chan struct{})
			appLockWaits(t, fx.sqid, waiting)
			selected := make(chan result, 1)
			go func() { c, b := copiesCall(t, fx, token, door); selected <- result{c, b} }()
			var early *result
			select {
			case <-waiting:
			case r := <-selected:
				early = &r
			case <-time.After(10 * time.Second):
				t.Error("selection neither waited nor completed")
			}
			resume.Do(func() { close(barrier.resume) })
			if r := <-counted; r.code != 200 {
				t.Fatalf("count: %d %s", r.code, r.out)
			}
			var r result
			if early != nil {
				r = *early
			} else {
				r = <-selected
			}
			if r.code != 409 {
				t.Fatalf("count>1 committed with unsafe %s: %d %s", door.name, r.code, r.out)
			}
		})
	}
	t.Run("trash recreate rejects old admission", func(t *testing.T) {
		fx, token := copiesWorld(t)
		unlock := fx.srv.lockApp(fx.sqid, "shop")
		waiting := make(chan struct{})
		appLockWaits(t, fx.sqid, waiting)
		done := make(chan int, 1)
		go func() { c, _ := copiesPut(t, fx, token, `{"copies":2}`); done <- c }()
		select {
		case <-waiting:
		case <-time.After(10 * time.Second):
			unlock()
			t.Fatal("admission did not wait")
		}
		if err := fx.st.TrashAppRow(OpsAccountID, "shop", time.Now()); err != nil {
			unlock()
			t.Fatal(err)
		}
		if err := fx.st.PurgeAppRow(OpsAccountID, "shop"); err != nil {
			unlock()
			t.Fatal(err)
		}
		if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
			unlock()
			t.Fatal(err)
		}
		unlock()
		if code := <-done; code != 409 {
			t.Fatalf("old admission: %d", code)
		}
		if _, _, err := fx.rel.Get(context.Background(), appconfig.Key(fx.sqid, "shop")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("old admission wrote: %v", err)
		}
	})
}

func TestCopiesPendingAndExactTargetGuard(t *testing.T) {
	fx, token := copiesWorld(t)
	copiesUnsafeRelease(t, fx)
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
		t.Fatalf("count: %d %s", code, out)
	}
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	ctx, unlock, ref := fx.srv.beginCopiesMutation(context.Background(), acct, "shop")
	if ref != nil {
		t.Fatal(ref)
	}
	defer unlock()
	if err := fx.srv.statelessSelectionGuard(ctx, fx.sqid, "shop", "edge")("unsafe"); err == nil || err.Error() != copiesRelease {
		t.Fatalf("actual CAS target: %v", err)
	}
	// Execution is a separate mutation from proposal creation.
	pc := &PendingChange{}
	pc.Payload, _ = json.Marshal(fastTrackPayload{Channel: "canary/unsafe", Version: "unsafe"})
	if _, err := fx.srv.executePendingFastTrack(ctx, acct, "shop", "paul@keymail.dev", pc); err == nil || !strings.Contains(err.Error(), copiesRelease) {
		t.Fatalf("pending fast-track: %v", err)
	}
}

// A request's captured incarnation also survives an upload before the lock.
func TestCopiesIncarnationFence(t *testing.T) {
	fx, _ := copiesWorld(t)
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	r := httptest.NewRequest("POST", "/", nil)
	fx.srv.captureCopiesAdmission(r, acct, "shop")
	if err := fx.st.TrashAppRow(OpsAccountID, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(OpsAccountID, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	_, unlock, ref := fx.srv.beginCopiesMutation(r.Context(), acct, "shop")
	defer unlock()
	if ref == nil || ref.Status != http.StatusConflict {
		t.Fatalf("stale publication admitted: %v", ref)
	}
}

func TestCopiesPendingPromoteAndChannel(t *testing.T) {
	fx, token := copiesWorld(t)
	copiesUnsafeRelease(t, fx)
	setPipeline(t, fx, "shop", release.PipelineChannel{Name: "edge"}, release.PipelineChannel{Name: "stable"})
	// These payloads are prepared at count 1 and executed after count 2 lands.
	promote := &PendingChange{}
	promote.Payload, _ = json.Marshal(promotePayload{Channel: "edge", Version: "unsafe", Hotfix: true})
	rec, etag, err := provision.GetRecordETag(context.Background(), fx.rel, fx.sqid, "shop", "a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	channel := &PendingChange{}
	channel.Payload, _ = json.Marshal(channelMovePayload{Host: rec.Host, From: rec.Channel, To: "canary/unsafe", ETag: etag})
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
		t.Fatalf("count: %d %s", code, out)
	}
	acct, _ := fx.st.AccountBySqid(fx.sqid)
	if _, err := fx.srv.executePendingPromote(context.Background(), acct, "shop", "paul@keymail.dev", promote); err == nil || err.Error() != copiesRelease {
		t.Fatalf("pending promote: %v", err)
	}
	if _, err := fx.srv.executePendingRouteChannel(context.Background(), acct, "shop", "paul@keymail.dev", channel); err == nil || err.Error() != copiesRelease {
		t.Fatalf("pending channel: %v", err)
	}
}

func TestCopiesBrowserPublication(t *testing.T) {
	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{"promote", url.Values{"channel": {"canary/new"}, "version": {"unsafe"}}},
		{"rollback", url.Values{"channel": {"edge"}}},
		{"canary", url.Values{"name": {"new"}, "version": {"unsafe"}}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			fx, token := copiesWorld(t)
			copiesUnsafeRelease(t, fx)
			if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
				t.Fatalf("count: %d %s", code, out)
			}
			c := signInPaul(t, fx)
			tc.form.Set("csrf", sessionToken(t, fx, c))
			tc.form.Set("confirmed", "1")
			code, _, out := postForm(t, c, fx.u("/apps/shop/"+tc.path), tc.form)
			if code != http.StatusSeeOther {
				t.Fatalf("browser: %d %s", code, out)
			}
			if fx.channelVersion(t, "shop", "edge").Version != "v1" {
				t.Fatal("browser rollback selected unsafe release")
			}
			if _, _, err := fx.rel.Get(context.Background(), release.ChannelKey(fx.sqid, "shop", "canary/new")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("browser selected unsafe release")
			}
		})
	}
}

func TestCopiesAdmissionSerializesShip(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "copies-rootfs-race", "pi-1", "pi-2")
	fx.srv.consoleBuild = release.StatelessReplicasFloor
	for i, host := range []string{"a.example.com", "b.example.com"} {
		channel := []string{"edge", "stable"}[i]
		ver := []string{"v1", "v2"}[i]
		putFleetRecord(t, fx, "shop", host, func(r *provision.Record) {
			r.Channel = channel
			r.Runtime = provision.RuntimeRootfsV1
			r.Hibernate = new(bool)
			r.FleetBox = []string{"pi-1", "pi-2"}[i]
		})
		copiesBaseline(t, fx, host, ver)
		m := release.Manifest{Schema: 1, App: "shop", Version: ver, Kind: release.KindRootfs, Stateless: true, Processes: map[string]release.Process{"web": {Command: []string{"bin/web"}}}, Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile}}}
		if err := release.Ship(context.Background(), fx.rel, fx.sqid, m, map[string][]byte{release.RootfsArtifactKey: []byte("rootfs image")}); err != nil {
			t.Fatal(err)
		}
		if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "shop", channel, ver); err != nil {
			t.Fatal(err)
		}
	}
	for _, box := range []string{"pi-1", "pi-2"} {
		copiesBeat(t, fx, box, release.StatelessReplicasFloor, time.Now())
	}
	scratch := filepath.Join(t.TempDir(), "seeds")
	if err := clearSeedScratch(scratch); err != nil {
		t.Fatal(err)
	}
	fx.srv.seedScratch = newSeedScratch(scratch, func(string) (int64, error) { return 64 << 30, nil })
	liftShipBudget(fx)
	barrier := &copiesCommitBarrier{Store: fx.rel, key: appconfig.Key(fx.sqid, "shop"), entered: make(chan struct{}), resume: make(chan struct{})}
	fx.srv.cfg.Releases = barrier
	var resume sync.Once
	defer resume.Do(func() { close(barrier.resume) })
	counted := make(chan int, 1)
	go func() { c, _ := copiesPut(t, fx, token, `{"copies":2}`); counted <- c }()
	select {
	case <-barrier.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("count did not reach CAS")
	}
	waiting := make(chan struct{})
	appLockWaits(t, fx.sqid, waiting)
	shipped := make(chan int, 1)
	go func() {
		img := []byte("hibernate image")
		fields := rootfsFields("v3", len(img), true)
		fields["stateless"] = true
		c, _ := postShip(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/releases", token, []shipPart{metaOf(t, fields), {name: "rootfs-linux-arm64", body: img}})
		shipped <- c
	}()
	early := 0
	select {
	case <-waiting:
	case early = <-shipped:
	case <-time.After(10 * time.Second):
		t.Error("ship did not wait")
	}
	resume.Do(func() { close(barrier.resume) })
	if code := <-counted; code != 200 {
		t.Fatalf("count: %d", code)
	}
	code := early
	if code == 0 {
		code = <-shipped
	}
	if code != 409 {
		t.Fatalf("hibernating ship committed across count admission: %d", code)
	}
	if _, _, err := fx.rel.Get(context.Background(), release.ManifestKey(fx.sqid, "shop", "v3")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("refused ship wrote manifest")
	}
}

// Two eligible destinations do not excuse an old draining member of the roster.
func TestCopiesFloorIncludesNonDestinations(t *testing.T) {
	fx, token := copiesWorld(t)
	reg := openTestReg(t, fx)
	defer reg.Close()
	registerFleetBox(t, reg, "pi", "pi-3")
	copiesBeat(t, fx, "pi-3", "v0.34.0", time.Now())
	if _, err := reg.SetFleetBoxDraining("pi", "pi-3", time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 409 || !strings.Contains(out, "copies above 1") {
		t.Fatalf("old draining box bypassed fleet floor: %d %s", code, out)
	}
}

func TestCopiesCannotAddSidecarAfterAdmission(t *testing.T) {
	fx, token := copiesWorld(t)
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
		t.Fatalf("count: %d %s", code, out)
	}
	reg := openTestReg(t, fx)
	defer reg.Close()
	if err := reg.SetFleetBoxStatus("pi", "pi-2", "detached"); err != nil {
		t.Fatal(err)
	}
	enableSidecars(t, fx, "shop", provision.SidecarManifest{Schema: 1, App: "shop", Channel: "edge", Args: []string{"sidecar", "run"}})
	code, _, out := rawReq(t, "POST", sidecarsURL(fx, fx.sqid, "shop"), token, `{"name":"bot"}`)
	if code != 409 || !strings.Contains(out, copiesManaged) {
		t.Fatalf("sidecar: %d %s", code, out)
	}
}

// An app with no instance cannot be set above one copy (R13 closed up
// front, SR-4-C77), so a first rootfs instance is created at one copy,
// and the create is not refused as replicated.
func TestCopiesEmptyRootfsAppRefusesCount(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "copies-first-rootfs", "pi-1", "pi-2")
	fx.srv.consoleBuild = release.StatelessReplicasFloor
	piBeat(t, fx, "pi-1", true, time.Now(), release.StatelessReplicasFloor)
	piBeat(t, fx, "pi-2", false, time.Now(), release.StatelessReplicasFloor)
	m := release.Manifest{Schema: 1, App: "shop", Version: "v1", Kind: release.KindRootfs, Stateless: true, Processes: map[string]release.Process{"web": {Command: []string{"bin/web"}}}, Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile}}}
	if err := release.Ship(context.Background(), fx.rel, fx.sqid, m, map[string][]byte{release.RootfsArtifactKey: []byte("rootfs image")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(context.Background(), fx.rel, fx.priv, fx.sqid, "shop", "edge", "v1"); err != nil {
		t.Fatal(err)
	}
	// R13 closed up front (Task 5 fix round 1): an app with no instance
	// cannot be set to copies above 1, so a first rootfs instance is never
	// created into two copies; it is created at one, deployed, then raised
	// through the copies door, which checks every box.
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 409 || !strings.Contains(out, copiesNoInstances) {
		t.Fatalf("count on an empty app: %d %s", code, out)
	}
	code, out := createShop(t, fx, token, `{"host":"first.example.com","channel":"edge"}`)
	if strings.Contains(out, copiesCreateAtCopies) {
		t.Fatalf("create at copies 1 refused as replicated: %d %s", code, out)
	}
}
