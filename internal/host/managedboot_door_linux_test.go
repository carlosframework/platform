//go:build linux

package host

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"testing/iotest"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The console records a managed box's credential in the registry as it
// answers the trade, and the edge serves the store door from the snapshot
// its 2 s registry poll last loaded. Until that poll the door answers the
// box's valid credential 404, as it answers every refusal. These tests hold
// the box to waiting for it.

// doorFixture is a managed box in front of a real edge's store door. The
// trade adds the box's credential to the registry, as the console does, and
// the edge reloads once poll has passed on the boot's clock.
func doorFixture(t *testing.T, poll time.Duration) *mbFixture {
	t.Helper()
	f := newMBFixture(t)
	reg := openTestRegistry(t)
	if err := reg.UpsertFleet(registry.Fleet{Name: "shop", Account: "ab12"}); err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := base64.StdEncoding.DecodeString(f.in.Frozen.ReleasePubkey)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableStatic(f.dir, pub, t.TempDir())
	e.EnableTunnels(edge.NewTunnelHub(u.Hostname(), nil))
	if err = e.Reload(); err != nil {
		t.Fatal(err)
	}
	f.enrol = func(http.ResponseWriter, int) bool {
		hash := sha256.Sum256([]byte(mbtTunnelToken))
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: "shop", Label: "box-1", TokenHash: hex.EncodeToString(hash[:]), Status: "active"}); err != nil {
			t.Error(err)
		}
		return false
	}
	loaded := false
	f.onSleep = func(now time.Time) {
		if loaded || now.Before(f.start.Add(poll)) {
			return
		}
		loaded = true
		if err := e.Reload(); err != nil {
			t.Error(err)
		}
	}
	f.openStoreFn = func(env map[string]string) (release.Store, error) {
		// The committed tunnel names a real host; the test's edge is here.
		return mbDoorStore(map[string]string{"CARLOS_FLEET": env["CARLOS_FLEET"], "CARLOS_FLEET_BOX": env["CARLOS_FLEET_BOX"],
			"CARLOS_TUNNEL_TOKEN": env["CARLOS_TUNNEL_TOKEN"], "CARLOS_TUNNEL_URL": srv.URL})
	}
	return f
}

func TestManagedBootWaitsForTheEdgeToLoadItsCredential(t *testing.T) {
	f := doorFixture(t, 2*time.Second)
	if err := f.boot(""); err != nil {
		t.Fatalf("a box that asked before the edge's poll died: %v (crumbs %v)", err, f.crumbs)
	}
	f.assertSucceeded()
	if f.enrols() != 1 {
		t.Errorf("%d enrolments, want 1", f.enrols())
	}
	if f.sleptFor == 0 || f.sleptFor > 10*time.Second {
		t.Errorf("waited %s for a 2 s poll", f.sleptFor)
	}
}

// failure is the last two breadcrumbs: the step a failed boot stopped at,
// then its code.
func (f *mbFixture) failure() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.crumbs[max(0, len(f.crumbs)-2):])
}

func TestManagedBootStoreDoorNeverReady(t *testing.T) {
	f := doorFixture(t, time.Hour)
	if err := f.boot(""); !errors.Is(err, errManagedBootDoor) {
		t.Fatalf("err %v", err)
	}
	if want := []string{managedboot.StepStoreDoor, managedboot.CodeBootstrapFailed}; !slices.Equal(f.failure(), want) {
		t.Errorf("crumbs %v, want %v", f.crumbs, want)
	}
	if f.sleptFor < mbDoorWait-mbDoorPauseMax || f.sleptFor > mbDoorWait {
		t.Errorf("waited %s, want about %s", f.sleptFor, mbDoorWait)
	}
	// Two reads a try must stay far below the edge's 60 not-founds a minute.
	if n := len(f.logs); n > 30 {
		t.Errorf("%d tries", n)
	}
	if f.count("bootstrap") != 0 || f.exists(mbCompleteMarker) {
		t.Error("something ran without a release")
	}
	f.assertNotAdmitted()
}

// A box that got here late stops inside the console's readiness limit, so
// its breadcrumb is there for the console's last reading.
func TestManagedBootStoreDoorLateStart(t *testing.T) {
	f := doorFixture(t, time.Hour)
	f.clock = f.start.Add(18 * time.Minute)
	if err := f.boot(""); !errors.Is(err, errManagedBootDoor) {
		t.Fatalf("err %v", err)
	}
	if limit := f.start.Add(20 * time.Minute); !f.clock.Before(limit) {
		t.Errorf("gave up at %s, past the limit %s", f.clock, limit)
	}
	if want := []string{managedboot.StepStoreDoor, managedboot.CodeBootstrapFailed}; !slices.Equal(f.failure(), want) {
		t.Errorf("crumbs %v, want %v", f.crumbs, want)
	}
}

// A stop while the box waits is not an outcome, and the next boot goes on
// from the commit without a second trade.
func TestManagedBootStoppedAtTheStoreDoor(t *testing.T) {
	f := doorFixture(t, 2*time.Second)
	f.cancel = true
	if err := f.boot(""); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if len(f.crumbs) != 0 {
		t.Errorf("a stop left breadcrumbs %v", f.crumbs)
	}
	f.cancel = false
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	f.assertSucceeded()
	if f.enrols() != 1 {
		t.Errorf("%d enrolments, want 1", f.enrols())
	}
}

// A store that answered is believed: a release it served and the box
// refused is never asked for again.
func TestManagedBootRefusedReleaseIsFinal(t *testing.T) {
	f := newMBFixture(t)
	f.fresh()
	f.publishSigned([]byte("tampered"), f.binary, "router", "stable", "linux-arm64", f.priv)
	if err := f.boot(""); err == nil || errors.Is(err, errManagedBootDoor) {
		t.Fatalf("err %v", err)
	}
	if f.sleptFor != 0 {
		t.Errorf("waited %s on a refused release", f.sleptFor)
	}
	if want := []string{managedboot.StepRelease, managedboot.CodeBootstrapFailed}; !slices.Equal(f.failure(), want) {
		t.Errorf("crumbs %v, want %v", f.crumbs, want)
	}
}

// mbCutStore serves an artifact body that breaks off, cuts times.
type mbCutStore struct {
	release.Store
	cuts int
}

func (s *mbCutStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	body, etag, err := release.OpenObject(ctx, s.Store, key)
	if err != nil || s.cuts == 0 {
		return body, etag, err
	}
	s.cuts--
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(io.LimitReader(body, 5), iotest.ErrReader(io.ErrUnexpectedEOF)), body}, etag, nil
}

func TestManagedBootArtifactCutOff(t *testing.T) {
	f := newMBFixture(t)
	s := &mbCutStore{Store: f.dir, cuts: 2}
	f.openStoreFn = func(map[string]string) (release.Store, error) { return s, nil }
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	f.assertSucceeded()
	if s.cuts != 0 || f.sleptFor != 15*time.Second {
		t.Errorf("cuts left %d, waited %s, want 0 and 15s (5 and 10)", s.cuts, f.sleptFor)
	}
}

// stallStore starts an artifact body and never ends it: only the caller's
// context does, as an HTTP response's body behaves.
type stallStore struct{ release.Store }

func (s stallStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	body, etag, err := release.OpenObject(ctx, s.Store, key)
	if err != nil {
		return nil, "", err
	}
	return struct {
		io.Reader
		io.Closer
	}{io.MultiReader(io.LimitReader(body, 5), readerFunc(func([]byte) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	})), body}, etag, nil
}

func TestManagedBootArtifactStalls(t *testing.T) {
	old := mbDoorWait
	mbDoorWait = 200 * time.Millisecond
	t.Cleanup(func() { mbDoorWait = old })
	f := newMBFixture(t)
	f.openStoreFn = func(map[string]string) (release.Store, error) { return stallStore{f.dir}, nil }
	if err := f.boot(""); !errors.Is(err, errManagedBootDoor) {
		t.Fatalf("err %v", err)
	}
	if want := []string{managedboot.StepStoreDoor, managedboot.CodeBootstrapFailed}; !slices.Equal(f.failure(), want) {
		t.Errorf("crumbs %v, want %v", f.crumbs, want)
	}
}
