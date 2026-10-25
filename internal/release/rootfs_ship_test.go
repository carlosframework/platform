package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// shipCountingStore is a DirStore that counts every Put and PutFrom per key, and
// can hold a Put before it reaches the bucket (hold, when set). Put and
// PutFrom are the only writes a ship makes, so the counts are the whole
// record of what a ship tried to write.
type shipCountingStore struct {
	*DirStore
	mu       sync.Mutex
	puts     map[string]int
	putFroms map[string]int
	hold     func(key string)
}

func newShipCountingStore(t *testing.T) *shipCountingStore {
	return &shipCountingStore{DirStore: NewDirStore(t.TempDir()), puts: map[string]int{}, putFroms: map[string]int{}}
}

func (c *shipCountingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	c.mu.Lock()
	c.puts[key]++
	hold := c.hold
	c.mu.Unlock()
	if hold != nil {
		hold(key)
	}
	return c.DirStore.Put(ctx, key, body, ifMatch)
}

func (c *shipCountingStore) PutFrom(ctx context.Context, key string, body io.ReadSeeker, size int64, ifMatch string) (string, error) {
	c.mu.Lock()
	c.putFroms[key]++
	c.mu.Unlock()
	return c.DirStore.PutFrom(ctx, key, body, size, ifMatch)
}

func (c *shipCountingStore) counts(key string) (puts, putFroms int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.puts[key], c.putFroms[key]
}

// manifestGetFailStore fails every Get of one key with a store error.
type manifestGetFailStore struct {
	*DirStore
	key string
}

var errDiskOnFire = errors.New("disk on fire")

func (f manifestGetFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == f.key {
		return nil, "", errDiskOnFire
	}
	return f.DirStore.Get(ctx, key)
}

// listFailStore hides the DirStore's ListMod (it embeds only Store), so
// VersionCandidates lists through the failing List.
type listFailStore struct{ Store }

func (listFailStore) List(context.Context, string) ([]string, error) { return nil, errDiskOnFire }

func binaryManifest(ver string) Manifest {
	return Manifest{App: "shop", Version: ver, Kind: "binary", Artifacts: map[string]Artifact{adoptPlatform: {}}}
}

func binaryFiles() map[string][]byte { return map[string][]byte{adoptPlatform: []byte("bin")} }

// spooledRootfs is a rootfs manifest for ver whose artifact digest Ship
// fills, and the path of an image file holding body.
func spooledRootfs(t *testing.T, ver string, hibernate bool, body string) (Manifest, map[string]string) {
	t.Helper()
	m := *rootfsManifest()
	m.Version, m.Hibernate = ver, hibernate
	m.Artifacts = map[string]Artifact{RootfsArtifactKey: {File: RootfsArtifactFile}}
	p := filepath.Join(t.TempDir(), RootfsArtifactFile)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return m, map[string]string{RootfsArtifactKey: p}
}

func putMarker(t *testing.T, s Store, mk AppKindMarker) {
	t.Helper()
	raw, err := json.Marshal(mk)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(context.Background(), AppKindMarkerKey(mk.Account, mk.App), raw, ""); err != nil {
		t.Fatal(err)
	}
}

func readMarker(t *testing.T, s Store, acct, app string) *AppKindMarker {
	t.Helper()
	mk, err := readAppKindMarker(context.Background(), s, acct, app)
	if err != nil {
		t.Fatalf("readAppKindMarker: %v", err)
	}
	return mk
}

func TestCheckShipKindRefusesARootfsReleaseToABinaryApp(t *testing.T) {
	s := NewDirStore(t.TempDir())
	putRawRelease(t, s, "bab", "shop", "0.1.0-1", []byte("bin"), "")
	m := rootfsManifest()
	m.Version = "0.1.0-2"
	var ke *KindConflictError
	err := CheckShipKind(context.Background(), s, "bab", m)
	if !errors.As(err, &ke) || ke.Have != "binary" || ke.HaveVersion != "0.1.0-1" || ke.Want != KindRootfs || ke.FirstShip {
		t.Fatalf("err = %v, want a KindConflictError naming the binary 0.1.0-1", err)
	}
	if !strings.HasPrefix(err.Error(), "shop ships binary releases (0.1.0-1 is one), so it cannot take a rootfs release") {
		t.Fatalf("message = %q", err)
	}
}

func TestCheckShipKindRefusesABinaryReleaseToARootfsApp(t *testing.T) {
	for _, want := range []string{"binary", "static"} {
		s := NewDirStore(t.TempDir())
		putRootfsRelease(t, s, "bab", "shop", "0.1.0-1", []byte("image"), false)
		m := binaryManifest("0.1.0-2")
		m.Kind = want
		var ke *KindConflictError
		err := CheckShipKind(context.Background(), s, "bab", &m)
		if !errors.As(err, &ke) || ke.Have != KindRootfs || ke.HaveVersion != "0.1.0-1" || ke.Want != want {
			t.Fatalf("%s: err = %v, want a KindConflictError naming the rootfs 0.1.0-1", want, err)
		}
		if got, wantMsg := err.Error(), "shop ships rootfs releases (0.1.0-1 is one), so it cannot take a "+want+" release. ship that release to another app"; got != wantMsg {
			t.Fatalf("%s: message = %q, want %q", want, got, wantMsg)
		}
	}
}

func TestCheckShipKindRefusesAHibernationChange(t *testing.T) {
	for _, c := range []struct {
		history bool
		want    string
	}{
		{false, "shop's rootfs releases are always on (0.1.0-1 is one), so this release cannot opt into hibernation. ship it without --hibernate, or use a new app"},
		{true, "shop's rootfs releases hibernate (0.1.0-1 is one), so this release must too. ship it with --hibernate, or use a new app"},
	} {
		s := NewDirStore(t.TempDir())
		putRootfsRelease(t, s, "bab", "shop", "0.1.0-1", []byte("image"), c.history)
		m := rootfsManifest()
		m.Version, m.Hibernate = "0.1.0-2", !c.history
		var he *HibernateConflictError
		err := CheckShipKind(context.Background(), s, "bab", m)
		if !errors.As(err, &he) || he.App != "shop" || he.HaveVersion != "0.1.0-1" || he.Hibernate != c.history || he.FirstShip {
			t.Fatalf("history hibernate=%v: err = %v, want a HibernateConflictError", c.history, err)
		}
		if err.Error() != c.want {
			t.Fatalf("message = %q, want %q", err, c.want)
		}
	}
}

func TestCheckShipKindAllowsAFirstReleaseAndTheSameKind(t *testing.T) {
	ctx := context.Background()
	empty := NewDirStore(t.TempDir())
	if err := CheckShipKind(ctx, empty, "bab", rootfsManifest()); err != nil {
		t.Errorf("first release: %v", err)
	}
	bins := NewDirStore(t.TempDir())
	putRawRelease(t, bins, "bab", "shop", "0.1.0-1", []byte("bin"), "")
	for _, kind := range []string{"binary", "static"} {
		m := binaryManifest("0.1.0-2")
		m.Kind = kind
		if err := CheckShipKind(ctx, bins, "bab", &m); err != nil {
			t.Errorf("a %s after binaries: %v", kind, err)
		}
	}
	for _, hib := range []bool{false, true} {
		s := NewDirStore(t.TempDir())
		putRootfsRelease(t, s, "bab", "shop", "0.1.0-1", []byte("image"), hib)
		m := rootfsManifest()
		m.Version, m.Hibernate = "0.1.0-2", hib
		if err := CheckShipKind(ctx, s, "bab", m); err != nil {
			t.Errorf("a rootfs after rootfs, hibernate=%v: %v", hib, err)
		}
	}
}

// A re-ship of the only release's version is compared with that release
// (task review fix round 1): as the other kind or hibernation it is refused
// before ShipSpooled streams an image the manifest's immutability would
// then orphan; as the same kind it passes.
func TestCheckShipKindComparesTheVersionBeingShipped(t *testing.T) {
	ctx := context.Background()
	// A published binary 0.1.0-1 with no marker, as every app has today.
	bins := newShipCountingStore(t)
	if err := Ship(ctx, bins.DirStore, "bab", binaryManifest("0.1.0-1"), binaryFiles()); err != nil {
		t.Fatal(err)
	}
	if err := bins.DirStore.Delete(ctx, AppKindMarkerKey("bab", "shop")); err != nil {
		t.Fatal(err)
	}
	m, paths := spooledRootfs(t, "0.1.0-1", false, "image")
	var ke *KindConflictError
	err := CheckShipKind(ctx, bins, "bab", &m)
	if !errors.As(err, &ke) || ke.FirstShip || ke.Have != "binary" || ke.HaveVersion != "0.1.0-1" ||
		!strings.HasPrefix(err.Error(), "shop ships binary releases (0.1.0-1 is one), so it cannot take a rootfs release") {
		t.Fatalf("rootfs re-ship of a binary version: %v, want C18", err)
	}
	before := len(bins.puts) + len(bins.putFroms)
	if err := ShipSpooled(ctx, bins, "bab", m, paths); !errors.As(err, &ke) || err.Error() != ke.Error() {
		t.Fatalf("ShipSpooled: %v, want the C18 conflict unwrapped", err)
	}
	if n := len(bins.puts) + len(bins.putFroms); n != before {
		t.Fatalf("the refused re-ship wrote %d keys", n-before)
	}
	same := binaryManifest("0.1.0-1")
	if err := CheckShipKind(ctx, bins, "bab", &same); err != nil {
		t.Errorf("binary re-ship of a binary version: %v", err)
	}
	if err := Ship(ctx, bins, "bab", same, binaryFiles()); err != nil {
		t.Errorf("identical binary re-ship: %v", err)
	}

	for _, hib := range []bool{false, true} {
		s := NewDirStore(t.TempDir())
		putRootfsRelease(t, s, "bab", "shop", "0.1.0-1", []byte("image"), hib)
		r := rootfsManifest()
		r.Hibernate = hib
		if err := CheckShipKind(ctx, s, "bab", r); err != nil {
			t.Errorf("rootfs re-ship, hibernate=%v, same setting: %v", hib, err)
		}
		r.Hibernate = !hib
		var he *HibernateConflictError
		if err := CheckShipKind(ctx, s, "bab", r); !errors.As(err, &he) || he.FirstShip || he.Hibernate != hib || he.HaveVersion != "0.1.0-1" {
			t.Errorf("rootfs re-ship, hibernate=%v, flipped: %v, want a HibernateConflictError", hib, err)
		}
	}
}

func TestCheckShipKindSkipsAnUnreadableManifestButFailsClosedOnTheStore(t *testing.T) {
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	putRawRelease(t, s, "bab", "shop", "0.1.0-1", []byte("bin"), "")
	if _, err := s.Put(ctx, ManifestKey("bab", "shop", "0.1.0-2"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	m := rootfsManifest()
	m.Version = "0.1.0-3"
	var ke *KindConflictError
	if err := CheckShipKind(ctx, s, "bab", m); !errors.As(err, &ke) || ke.HaveVersion != "0.1.0-1" {
		t.Fatalf("err = %v, want the unreadable 0.1.0-2 skipped for the binary 0.1.0-1", err)
	}
	broken := manifestGetFailStore{DirStore: s, key: ManifestKey("bab", "shop", "0.1.0-1")}
	if err := CheckShipKind(ctx, broken, "bab", m); !errors.Is(err, errDiskOnFire) || !errors.Is(err, ErrAppKindCheck) {
		t.Fatalf("err = %v, want the store error wrapped", err)
	}
}

// Preflight 2.3c, as the controller refined it: an app with a manifest that
// exists but cannot be read or does not validate, and no marker, is refused,
// never given a marker of the incoming kind.
func TestFirstShipRefusesAnAppWhoseManifestsAreUnreadable(t *testing.T) {
	ctx := context.Background()
	for name, body := range map[string]string{
		"not json":    "{not json",
		"invalid":     `{"schema":1,"app":"shop","version":"0.1.0-1","kind":"nonsense","artifacts":{}}`,
		"another app": `{"schema":1,"app":"blog","version":"0.1.0-1","kind":"binary","artifacts":{"linux-arm64":{"file":"linux-arm64","sha256":"` + strings.Repeat("a", 64) + `","size":1}}}`,
	} {
		s := newShipCountingStore(t)
		if _, err := s.DirStore.Put(ctx, ManifestKey("bab", "shop", "0.1.0-1"), []byte(body), ""); err != nil {
			t.Fatal(err)
		}
		// An artifacts-only version beside it does not make the app readable.
		if _, err := s.DirStore.Put(ctx, ArtifactKey("bab", "shop", "0.1.0-0", adoptPlatform), []byte("bin"), ""); err != nil {
			t.Fatal(err)
		}
		m, paths := spooledRootfs(t, "0.1.0-2", false, "image")
		for call, err := range map[string]error{
			"CheckShipKind":     CheckShipKind(ctx, s, "bab", &m),
			"establishShipKind": establishShipKind(ctx, s, "bab", &m),
			"ShipSpooled":       ShipSpooled(ctx, s, "bab", m, paths),
			"Ship":              Ship(ctx, s, "bab", binaryManifest("0.1.0-3"), binaryFiles()),
		} {
			// ErrAppKindCheck is what the ship door maps to RFS-1-C79.
			if !errors.Is(err, errAppKindUnreadable) || !errors.Is(err, ErrAppKindCheck) {
				t.Errorf("%s: %s: err = %v, want errAppKindUnreadable marked ErrAppKindCheck", name, call, err)
			}
		}
		if len(s.puts)+len(s.putFroms) != 0 {
			t.Errorf("%s: writes after the refusal: puts %v, putFroms %v", name, s.puts, s.putFroms)
		}
	}
}

// A version with no manifest object at all (a ship that died before it
// published; the manifest is written last) is not a release: the next first
// ship writes the marker and publishes, of either kind, and the crashed
// version itself can be shipped again.
func TestFirstShipOverAnArtifactsOnlyVersionWritesTheMarker(t *testing.T) {
	ctx := context.Background()
	s := newShipCountingStore(t)
	if _, err := s.DirStore.Put(ctx, ArtifactKey("bab", "shop", "0.1.0-1", adoptPlatform), []byte("bin"), ""); err != nil {
		t.Fatal(err)
	}
	m, paths := spooledRootfs(t, "0.1.0-2", true, "image")
	if err := CheckShipKind(ctx, s, "bab", &m); err != nil {
		t.Fatalf("CheckShipKind: %v", err)
	}
	if err := ShipSpooled(ctx, s, "bab", m, paths); err != nil {
		t.Fatalf("ShipSpooled over an artifacts-only version: %v", err)
	}
	if mk := readMarker(t, s, "bab", "shop"); mk == nil || mk.Kind != KindRootfs || mk.Version != "0.1.0-2" || !mk.Hibernate {
		t.Fatalf("marker = %+v", mk)
	}
	if _, err := GetManifest(ctx, s, "bab", "shop", "0.1.0-2"); err != nil {
		t.Fatalf("not published: %v", err)
	}
	// The crashed version, re-shipped with its own bytes, after the marker.
	r := newShipCountingStore(t)
	if _, err := r.DirStore.Put(ctx, ArtifactKey("bab", "shop", "0.1.0-1", adoptPlatform), []byte("bin"), ""); err != nil {
		t.Fatal(err)
	}
	if err := Ship(ctx, r, "bab", binaryManifest("0.1.0-1"), binaryFiles()); err != nil {
		t.Fatalf("re-ship of the crashed version: %v", err)
	}
	if mk := readMarker(t, r, "bab", "shop"); mk == nil || mk.Kind != "binary" || mk.Version != "0.1.0-1" {
		t.Fatalf("marker = %+v", mk)
	}
}

// Final review finding 1: an app's kind is read from its whole history, not
// its 20 newest versions. Twenty interrupted ships (artifacts, no manifest)
// over a binary release must not make the app look new: a rootfs ship to it
// is refused before a byte is written.
func TestFirstShipLooksPastTwentyArtifactsOnlyVersions(t *testing.T) {
	ctx := context.Background()
	s := newShipCountingStore(t)
	putRawRelease(t, s.DirStore, "bab", "shop", "0.1.0-1", []byte("bin"), "")
	for i := 2; i <= 21; i++ {
		v := fmt.Sprintf("0.1.0-%d", i)
		if _, err := s.DirStore.Put(ctx, ArtifactKey("bab", "shop", v, adoptPlatform), []byte("bin"), ""); err != nil {
			t.Fatal(err)
		}
	}
	m, paths := spooledRootfs(t, "0.1.0-22", true, "image")
	var ke *KindConflictError
	if err := CheckShipKind(ctx, s, "bab", &m); !errors.As(err, &ke) || ke.Have != "binary" || ke.HaveVersion != "0.1.0-1" {
		t.Fatalf("CheckShipKind = %v, want a KindConflictError naming the binary 0.1.0-1", err)
	}
	if err := ShipSpooled(ctx, s, "bab", m, paths); !errors.As(err, &ke) {
		t.Fatalf("ShipSpooled = %v, want a KindConflictError", err)
	}
	if len(s.puts) != 0 || len(s.putFroms) != 0 {
		t.Fatalf("the refused ship wrote: puts %v, putFroms %v", s.puts, s.putFroms)
	}
	if mk := readMarker(t, s, "bab", "shop"); mk != nil {
		t.Fatalf("a marker was written: %+v", mk)
	}
	info, err := AppKind(ctx, s, "bab", "shop")
	if want := (AppKindInfo{Kind: "binary", Version: "0.1.0-1"}); err != nil || info != want {
		t.Fatalf("AppKind = %+v, %v; want %+v", info, err, want)
	}
}

func TestAppKindIsTheNewestValidRelease(t *testing.T) {
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	if info, err := AppKind(ctx, s, "bab", "shop"); err != nil || info != (AppKindInfo{}) {
		t.Fatalf("no release: %+v, %v", info, err)
	}
	putRawRelease(t, s, "bab", "shop", "0.1.0-1", []byte("bin"), "")
	putRootfsRelease(t, s, "bab", "shop", "0.1.0-2", []byte("image"), true)
	want := AppKindInfo{Kind: KindRootfs, Version: "0.1.0-2", Hibernate: true}
	if info, err := AppKind(ctx, s, "bab", "shop"); err != nil || info != want {
		t.Fatalf("AppKind = %+v, %v; want %+v", info, err, want)
	}
	if _, err := s.Put(ctx, ManifestKey("bab", "shop", "0.1.0-3"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	if info, err := AppKind(ctx, s, "bab", "shop"); err != nil || info != want {
		t.Fatalf("with an unreadable newest: %+v, %v; want %+v", info, err, want)
	}
	if _, err := AppKind(ctx, listFailStore{s}, "bab", "shop"); !errors.Is(err, errDiskOnFire) {
		t.Fatalf("a failing List: %v", err)
	}
}

func TestShipSpooledStreamsTheArtifact(t *testing.T) {
	ctx := context.Background()
	s := newShipCountingStore(t)
	m, paths := spooledRootfs(t, "0.1.0-1", false, "the image")
	if err := ShipSpooled(ctx, s, "bab", m, paths); err != nil {
		t.Fatalf("ShipSpooled: %v", err)
	}
	art := ArtifactKey("bab", "shop", "0.1.0-1", RootfsArtifactFile)
	if p, f := s.counts(art); p != 0 || f != 1 {
		t.Errorf("artifact: %d Puts and %d PutFroms, want 0 and 1", p, f)
	}
	if p, f := s.counts(ManifestKey("bab", "shop", "0.1.0-1")); p != 1 || f != 0 {
		t.Errorf("manifest: %d Puts and %d PutFroms, want 1 and 0", p, f)
	}
	got, err := GetManifest(ctx, s, "bab", "shop", "0.1.0-1")
	if err != nil {
		t.Fatalf("GetManifest: %v", err)
	}
	a := got.Artifacts[RootfsArtifactKey]
	if got.Kind != KindRootfs || a.Size != int64(len("the image")) || a.SHA256 != etagOf([]byte("the image")) {
		t.Fatalf("manifest = %+v", got)
	}
	if body, _, err := s.Get(ctx, art); err != nil || string(body) != "the image" {
		t.Fatalf("artifact = %q, %v", body, err)
	}
}

func TestShipSpooledIsIdempotentAndRefusesOtherBytes(t *testing.T) {
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	m, paths := spooledRootfs(t, "0.1.0-1", false, "the image")
	for i := range 2 {
		if err := ShipSpooled(ctx, s, "bab", m, paths); err != nil {
			t.Fatalf("ship %d: %v", i+1, err)
		}
	}
	other, otherPaths := spooledRootfs(t, "0.1.0-1", false, "another image")
	err := ShipSpooled(ctx, s, "bab", other, otherPaths)
	if err == nil || !strings.Contains(err.Error(), "already exists with different content") {
		t.Fatalf("other bytes under the same version: %v", err)
	}
}

func TestShipSpooledRefusesAFileThatDisagreesWithTheManifest(t *testing.T) {
	ctx := context.Background()
	s := newShipCountingStore(t)
	m, paths := spooledRootfs(t, "0.1.0-1", false, "the image")
	m.Artifacts[RootfsArtifactKey] = Artifact{File: RootfsArtifactFile, SHA256: etagOf([]byte("not the image"))}
	if err := ShipSpooled(ctx, s, "bab", m, paths); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Fatalf("err = %v, want a sha256 mismatch", err)
	}
	if len(s.puts)+len(s.putFroms) != 0 {
		t.Fatalf("writes before the refusal: puts %v, putFroms %v", s.puts, s.putFroms)
	}
}

func TestFirstShipWritesTheKindMarker(t *testing.T) {
	ctx := context.Background()
	s := newShipCountingStore(t)
	before := time.Now().Add(-time.Second)
	if err := Ship(ctx, s, "bab", binaryManifest("0.1.0-1"), binaryFiles()); err != nil {
		t.Fatalf("Ship: %v", err)
	}
	mk := readMarker(t, s, "bab", "shop")
	if mk == nil || mk.CreatedAt.Before(before) {
		t.Fatalf("marker = %+v", mk)
	}
	mk.CreatedAt = time.Time{}
	if want := (AppKindMarker{Schema: 1, Account: "bab", App: "shop", Kind: "binary", Version: "0.1.0-1"}); *mk != want {
		t.Fatalf("marker = %+v, want %+v", *mk, want)
	}
	rm, paths := spooledRootfs(t, "0.1.0-1", true, "image")
	rm.App = "blog"
	if err := ShipSpooled(ctx, s, "bab", rm, paths); err != nil {
		t.Fatalf("ShipSpooled: %v", err)
	}
	if mk := readMarker(t, s, "bab", "blog"); mk == nil || mk.Kind != KindRootfs || !mk.Hibernate || mk.Version != "0.1.0-1" || mk.App != "blog" {
		t.Fatalf("rootfs marker = %+v", mk)
	}
	if err := Ship(ctx, s, "bab", binaryManifest("0.1.0-2"), binaryFiles()); err != nil {
		t.Fatalf("second Ship: %v", err)
	}
	rm2, paths2 := spooledRootfs(t, "0.1.0-2", true, "image 2")
	rm2.App = "blog"
	if err := ShipSpooled(ctx, s, "bab", rm2, paths2); err != nil {
		t.Fatalf("second ShipSpooled: %v", err)
	}
	for _, app := range []string{"shop", "blog"} {
		if p, f := s.counts(AppKindMarkerKey("bab", app)); p != 1 || f != 0 {
			t.Errorf("%s marker: %d Puts and %d PutFroms, want exactly one Put", app, p, f)
		}
	}
	old := newShipCountingStore(t)
	putRawRelease(t, old, "bab", "shop", "0.1.0-1", []byte("bin"), "")
	if err := Ship(ctx, old, "bab", binaryManifest("0.1.0-2"), binaryFiles()); err != nil {
		t.Fatalf("Ship over history that predates the marker: %v", err)
	}
	if p, _ := old.counts(AppKindMarkerKey("bab", "shop")); p != 0 {
		t.Errorf("history that predates the marker gained one (%d Puts)", p)
	}
}

func TestCheckShipKindReadsTheMarkerOfAnUnpublishedFirstShip(t *testing.T) {
	ctx := context.Background()
	s := NewDirStore(t.TempDir())
	putMarker(t, s, AppKindMarker{Schema: 1, Account: "bab", App: "shop", Kind: "binary", Version: "0.1.0-1", CreatedAt: time.Now()})
	var ke *KindConflictError
	err := CheckShipKind(ctx, s, "bab", rootfsManifest())
	if !errors.As(err, &ke) || !ke.FirstShip || ke.HaveVersion != "0.1.0-1" || ke.Have != "binary" {
		t.Fatalf("err = %v, want a first-ship KindConflictError", err)
	}
	if !strings.HasPrefix(err.Error(), "shop's first ship, 0.1.0-1, made it an app for binary releases, so it cannot take a rootfs release") {
		t.Fatalf("message = %q", err)
	}
	for _, v := range []string{"0.1.0-1", "0.1.0-2"} {
		m := binaryManifest(v)
		if err := CheckShipKind(ctx, s, "bab", &m); err != nil {
			t.Errorf("binary %s after a binary first ship: %v", v, err)
		}
	}
	r := NewDirStore(t.TempDir())
	putMarker(t, r, AppKindMarker{Schema: 1, Account: "bab", App: "shop", Kind: KindRootfs, Hibernate: true, Version: "0.1.0-1", CreatedAt: time.Now()})
	m := rootfsManifest()
	m.Version = "0.1.0-2"
	err = CheckShipKind(ctx, r, "bab", m)
	if want := "shop's first ship, 0.1.0-1, made its rootfs releases hibernate, so this release must too. ship it with --hibernate, or use a new app"; err == nil || err.Error() != want {
		t.Fatalf("always on after a hibernating first ship: %v, want C83", err)
	}
	a := NewDirStore(t.TempDir())
	putMarker(t, a, AppKindMarker{Schema: 1, Account: "bab", App: "shop", Kind: KindRootfs, Version: "0.1.0-1", CreatedAt: time.Now()})
	m.Hibernate = true
	var he *HibernateConflictError
	err = CheckShipKind(ctx, a, "bab", m)
	if want := "shop's first ship, 0.1.0-1, made its rootfs releases always on, so this release cannot opt into hibernation. ship it without --hibernate, or use a new app"; !errors.As(err, &he) || !he.FirstShip || err.Error() != want {
		t.Fatalf("hibernating after an always-on first ship: %v, want C82", err)
	}
	// C81: a binary to an app whose first ship was rootfs.
	b := binaryManifest("0.1.0-2")
	if err := CheckShipKind(ctx, a, "bab", &b); err == nil || err.Error() != "shop's first ship, 0.1.0-1, made it an app for rootfs releases, so it cannot take a binary release. ship that release to another app" {
		t.Fatalf("binary after a rootfs first ship: %v, want C81", err)
	}
}

func TestCheckShipKindFailsClosedOnABadMarker(t *testing.T) {
	ctx := context.Background()
	good := AppKindMarker{Schema: 1, Account: "bab", App: "shop", Kind: "binary", Version: "0.1.0-1", CreatedAt: time.Now()}
	otherApp, otherSchema, otherAcct := good, good, good
	otherApp.App, otherSchema.Schema, otherAcct.Account = "blog", 2, "kpz"
	bodies := map[string][]byte{"not json": []byte("{not json"), "unknown field": []byte(`{"schema":1,"account":"bab","app":"shop","kind":"binary","version":"0.1.0-1","created_at":"2026-10-24T00:00:00Z","extra":1}`)}
	for name, mk := range map[string]AppKindMarker{"another app": otherApp, "another schema": otherSchema, "another account": otherAcct} {
		raw, err := json.Marshal(mk)
		if err != nil {
			t.Fatal(err)
		}
		bodies[name] = raw
	}
	for name, body := range bodies {
		s := newShipCountingStore(t)
		if _, err := s.DirStore.Put(ctx, AppKindMarkerKey("bab", "shop"), body, ""); err != nil {
			t.Fatal(err)
		}
		m := binaryManifest("0.1.0-1")
		if err := CheckShipKind(ctx, s, "bab", &m); err == nil {
			t.Errorf("%s: CheckShipKind passed", name)
		}
		if err := establishShipKind(ctx, s, "bab", &m); err == nil {
			t.Errorf("%s: establishShipKind passed", name)
		}
		if err := Ship(ctx, s, "bab", m, binaryFiles()); err == nil {
			t.Errorf("%s: Ship passed", name)
		}
		if len(s.puts)+len(s.putFroms) != 0 {
			t.Errorf("%s: writes %v %v", name, s.puts, s.putFroms)
		}
	}
}

// twoPartyBarrier lets two goroutines pass only once both have arrived, or
// after 10 s (preflight 3.6), when it fails the test and lets both go.
type twoPartyBarrier struct {
	mu      sync.Mutex
	arrived int
	open    chan struct{}
	once    sync.Once
}

func (b *twoPartyBarrier) wait(t *testing.T) {
	b.mu.Lock()
	b.arrived++
	if b.arrived == 2 {
		b.once.Do(func() { close(b.open) })
	}
	b.mu.Unlock()
	select {
	case <-b.open:
	case <-time.After(10 * time.Second):
		t.Errorf("only one ship reached the kind marker within 10 s")
		b.once.Do(func() { close(b.open) })
	}
}

// Astra R1 finding 9: two first ships of different kinds, both past their
// reads (no history, no marker), race on the create-only marker. One wins;
// the other writes nothing and is refused naming the winner.
func TestFirstShipsOfTwoKindsRaceOneWinner(t *testing.T) {
	ctx := context.Background()
	marker := AppKindMarkerKey("bab", "shop")
	for i := range 50 {
		s := newShipCountingStore(t)
		bar := &twoPartyBarrier{open: make(chan struct{})}
		s.hold = func(key string) {
			if key == marker {
				bar.wait(t)
			}
		}
		bin := binaryManifest("0.1.0-1")
		rfs, paths := spooledRootfs(t, "0.1.0-2", false, "image")
		var errs [2]error
		var wg sync.WaitGroup
		wg.Go(func() { errs[0] = Ship(ctx, s, "bab", bin, binaryFiles()) })
		wg.Go(func() { errs[1] = ShipSpooled(ctx, s, "bab", rfs, paths) })
		wg.Wait()
		if t.Failed() {
			t.FailNow()
		}
		if (errs[0] == nil) == (errs[1] == nil) {
			t.Fatalf("round %d: errs = %v, want exactly one winner", i, errs)
		}
		winKind, winVer, loseVer, loseFile, loseErr := "binary", "0.1.0-1", "0.1.0-2", RootfsArtifactFile, errs[1]
		if errs[0] != nil {
			winKind, winVer, loseVer, loseFile, loseErr = KindRootfs, "0.1.0-2", "0.1.0-1", adoptPlatform, errs[0]
		}
		var ke *KindConflictError
		if !errors.As(loseErr, &ke) || !ke.FirstShip || ke.Have != winKind || ke.HaveVersion != winVer {
			t.Fatalf("round %d: loser err = %v, want a first-ship conflict naming %s %s", i, loseErr, winKind, winVer)
		}
		if mk := readMarker(t, s, "bab", "shop"); mk == nil || mk.Kind != winKind || mk.Version != winVer {
			t.Fatalf("round %d: marker = %+v, want %s %s", i, mk, winKind, winVer)
		}
		vers, _, err := VersionCandidates(ctx, s, "bab", "shop", 20)
		if err != nil || len(vers) != 1 || vers[0] != winVer {
			t.Fatalf("round %d: versions = %v, %v; want only %s", i, vers, err, winVer)
		}
		for _, k := range []string{ArtifactKey("bab", "shop", loseVer, loseFile), ManifestKey("bab", "shop", loseVer)} {
			if p, f := s.counts(k); p+f != 0 {
				t.Fatalf("round %d: the loser wrote %s", i, k)
			}
		}
		if p, _ := s.counts(marker); p != 2 {
			t.Fatalf("round %d: %d marker Puts, want both ships' one each", i, p)
		}
	}
}

func TestEstablishedKindHonoursAnUnpublishedFirstShip(t *testing.T) {
	ctx := context.Background()
	s := newShipCountingStore(t)
	if info, err := EstablishedKind(ctx, s, "bab", "shop"); err != nil || info != (AppKindInfo{}) {
		t.Fatalf("no release, no marker: %+v, %v", info, err)
	}
	m := rootfsManifest()
	m.Hibernate = true
	if err := EstablishFirstKind(ctx, s, "bab", m); err != nil {
		t.Fatalf("EstablishFirstKind: %v", err)
	}
	if n := len(s.puts) + len(s.putFroms); n != 1 {
		t.Fatalf("EstablishFirstKind made %d writes, want only the marker", n)
	}
	if info, err := EstablishedKind(ctx, s, "bab", "shop"); err != nil || info != (AppKindInfo{Kind: KindRootfs, Version: "0.1.0-1", Hibernate: true}) {
		t.Fatalf("EstablishedKind = %+v, %v", info, err)
	}
	if info, err := AppKind(ctx, s, "bab", "shop"); err != nil || info != (AppKindInfo{}) {
		t.Fatalf("AppKind read the marker: %+v, %v", info, err)
	}
	putRawRelease(t, s, "bab", "blog", "0.1.0-1", []byte("bin"), "")
	ak, err1 := AppKind(ctx, s, "bab", "blog")
	ek, err2 := EstablishedKind(ctx, s, "bab", "blog")
	if err1 != nil || err2 != nil || ek != ak || ak.Kind != "binary" {
		t.Fatalf("published app: AppKind %+v %v, EstablishedKind %+v %v", ak, err1, ek, err2)
	}
	bad := NewDirStore(t.TempDir())
	putMarker(t, bad, AppKindMarker{Schema: 1, Account: "bab", App: "blog", Kind: "binary", Version: "0.1.0-1"})
	if _, err := bad.Put(ctx, AppKindMarkerKey("bab", "shop"), mustGet(t, bad, AppKindMarkerKey("bab", "blog")), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := EstablishedKind(ctx, bad, "bab", "shop"); err == nil {
		t.Fatal("a marker naming another app was believed")
	}
}

func mustGet(t *testing.T, s Store, key string) []byte {
	t.Helper()
	b, _, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEstablishFirstKindThenShipSpooledWritesTheMarkerOnce(t *testing.T) {
	ctx := context.Background()
	s := newShipCountingStore(t)
	m, paths := spooledRootfs(t, "0.1.0-1", false, "image")
	if err := EstablishFirstKind(ctx, s, "bab", &m); err != nil {
		t.Fatalf("EstablishFirstKind: %v", err)
	}
	if err := ShipSpooled(ctx, s, "bab", m, paths); err != nil {
		t.Fatalf("ShipSpooled: %v", err)
	}
	if p, _ := s.counts(AppKindMarkerKey("bab", "shop")); p != 1 {
		t.Fatalf("%d marker Puts, want one", p)
	}
	o := newShipCountingStore(t)
	if err := EstablishFirstKind(ctx, o, "bab", rootfsManifest()); err != nil {
		t.Fatal(err)
	}
	var ke *KindConflictError
	err := Ship(ctx, o, "bab", binaryManifest("0.1.0-2"), binaryFiles())
	if !errors.As(err, &ke) || !ke.FirstShip {
		t.Fatalf("a binary Ship after a rootfs first kind: %v", err)
	}
	if err.Error() != ke.Error() {
		t.Fatalf("Ship wrapped the refusal: %q", err) // preflight 1.17
	}
	if p, _ := o.counts(ArtifactKey("bab", "shop", "0.1.0-2", adoptPlatform)); p != 0 {
		t.Fatal("the refused Ship wrote its artifact")
	}
}

func TestJITIsNotPartOfTheKind(t *testing.T) {
	ctx := context.Background()
	for _, first := range []bool{false, true} {
		s := NewDirStore(t.TempDir())
		m1, p1 := spooledRootfs(t, "0.1.0-1", false, "image 1")
		m1.JIT = first
		if err := ShipSpooled(ctx, s, "bab", m1, p1); err != nil {
			t.Fatalf("jit=%v first ship: %v", first, err)
		}
		raw := mustGet(t, s, AppKindMarkerKey("bab", "shop"))
		if strings.Contains(string(raw), "jit") {
			t.Fatalf("marker carries jit: %s", raw)
		}
		m2, p2 := spooledRootfs(t, "0.1.0-2", false, "image 2")
		m2.JIT = !first
		if err := CheckShipKind(ctx, s, "bab", &m2); err != nil {
			t.Errorf("jit=%v after jit=%v: CheckShipKind %v", !first, first, err)
		}
		if err := establishShipKind(ctx, s, "bab", &m2); err != nil {
			t.Errorf("jit=%v after jit=%v: establishShipKind %v", !first, first, err)
		}
		if err := ShipSpooled(ctx, s, "bab", m2, p2); err != nil {
			t.Errorf("jit=%v after jit=%v: ShipSpooled %v", !first, first, err)
		}
		// The marker alone (no published release) ignores jit too.
		u := NewDirStore(t.TempDir())
		putMarker(t, u, AppKindMarker{Schema: 1, Account: "bab", App: "shop", Kind: KindRootfs, Version: "0.1.0-1", CreatedAt: time.Now()})
		if err := CheckShipKind(ctx, u, "bab", &m2); err != nil {
			t.Errorf("jit=%v against a marker: %v", !first, err)
		}
	}
}

func TestIsRootfsArtifactKey(t *testing.T) {
	if !IsRootfsArtifactKey(ArtifactKey("bab", "shop", "0.1.0-1", RootfsArtifactFile)) {
		t.Error("the rootfs artifact key is not one")
	}
	for _, k := range []string{
		ArtifactKey("bab", "shop", "0.1.0-1", "linux-arm64"),
		ManifestKey("bab", "shop", "0.1.0-1"),
		ArtifactKey("", "shop", "0.1.0-1", RootfsArtifactFile),
		ArtifactKey("bab", "Shop!", "0.1.0-1", RootfsArtifactFile),
		ArtifactKey("bab", "shop", "../x", RootfsArtifactFile),
		"apps/bab/shop/releases/0.1.0-1/x/" + RootfsArtifactFile,
		"apps/bab/shop/channels/0.1.0-1/" + RootfsArtifactFile,
		"ledgers/bab/shop/releases/0.1.0-1/" + RootfsArtifactFile,
		AppKindMarkerKey("bab", "shop"),
	} {
		if IsRootfsArtifactKey(k) {
			t.Errorf("%s counted as a rootfs artifact key", k)
		}
	}
}
