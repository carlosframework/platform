package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// The release read doors (#1389 item 1): a pipeline reads a shipped
// release's manifest and artifacts so another console can ship the same
// bytes.

// streamReleases makes the fixture's store stream as S3 does: the artifact
// door reads with release.OpenObjectStreaming and never buffers.
func streamReleases(t *testing.T, fx *consoleFixture) {
	t.Helper()
	d, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("fixture store is %T, not *deletableStore", fx.rel)
	}
	d.streams.Store(true)
}

// releaseFixture is deployFixture over a streaming store.
func releaseFixture(t *testing.T) (fx *consoleFixture, person, deploy string) {
	t.Helper()
	fx, person, deploy = deployFixture(t)
	streamReleases(t, fx)
	return fx, person, deploy
}

func releaseReadURL(fx *consoleFixture, app, rest string) string {
	return fx.ts.URL + "/api/cli/apps/bab/" + app + "/releases/" + rest
}

func TestAPIReleaseManifestReturnsStoredBytes(t *testing.T) {
	fx, _, tok := releaseFixture(t)
	status, h, body := rawReq(t, http.MethodGet, releaseReadURL(fx, "hello", "v1/manifest"), tok, "")
	if status != http.StatusOK {
		t.Fatalf("manifest = %d %s, want 200", status, body)
	}
	if ct := h.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", ct)
	}
	_, raw, err := release.GetManifestRaw(context.Background(), fx.rel, "bab", "hello", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal([]byte(body), raw) {
		t.Fatalf("manifest body is not the stored bytes:\n got %q\nwant %q", body, raw)
	}
}

func TestAPIReleaseArtifactStreamsBytes(t *testing.T) {
	fx, _, tok := releaseFixture(t)
	status, h, body := rawReq(t, http.MethodGet, releaseReadURL(fx, "hello", "v1/artifacts/linux-arm64"), tok, "")
	if status != http.StatusOK || body != "bin v1" {
		t.Fatalf("artifact = %d %q, want 200 %q", status, body, "bin v1")
	}
	sum := sha256.Sum256([]byte("bin v1"))
	if got := h.Get("Content-Length"); got != "6" {
		t.Fatalf("Content-Length = %q, want 6", got)
	}
	if got := h.Get("X-Content-SHA256"); got != hex.EncodeToString(sum[:]) {
		t.Fatalf("X-Content-SHA256 = %q, want %q", got, hex.EncodeToString(sum[:]))
	}
	if ct := h.Get("Content-Type"); ct != "application/octet-stream" {
		t.Fatalf("Content-Type = %q, want application/octet-stream", ct)
	}
}

func TestAPIReleaseArtifactRefusesWhatTheManifestDoesNotName(t *testing.T) {
	fx, _, tok := releaseFixture(t)
	for _, c := range []struct {
		rest string
		want int
	}{
		{"v1/artifacts/manifest.json", http.StatusNotFound},
		{"v1/artifacts/linux-amd64", http.StatusNotFound},
		{"v1/artifacts/..%2Fv2%2Flinux-arm64", http.StatusNotFound},
		{"v9/manifest", http.StatusNotFound},
		{"v9/artifacts/linux-arm64", http.StatusNotFound},
		// "..bad" passes release.ValidVersion (one segment, no slash, so it
		// cannot climb out); it is simply not a release.
		{"..bad/manifest", http.StatusNotFound},
		{"bad!v/manifest", http.StatusBadRequest},
	} {
		status, _, body := rawReq(t, http.MethodGet, releaseReadURL(fx, "hello", c.rest), tok, "")
		if status != c.want {
			t.Errorf("%s = %d %s, want %d", c.rest, status, body, c.want)
		}
	}
}

func TestAPIReleaseReadRoles(t *testing.T) {
	fx, person, deploy := releaseFixture(t)
	manifest := releaseReadURL(fx, "hello", "v1/manifest")
	artifact := releaseReadURL(fx, "hello", "v1/artifacts/linux-arm64")

	publish, err := fx.st.NewServicePrincipalScoped(OpsAccountID, "pub", "hello", svcrole.Publish, nil, nil, "paul@keymail.dev", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{manifest, artifact} {
		if status, _, body := rawReq(t, http.MethodGet, u, publish, ""); status != http.StatusOK {
			t.Errorf("publish %s = %d %s, want 200", u, status, body)
		}
		if status, _, body := rawReq(t, http.MethodGet, u, person, ""); status != http.StatusOK {
			t.Errorf("person %s = %d %s, want 200", u, status, body)
		}
	}

	// Operate gets whatever the releases list gives it: the read doors are
	// release metadata exactly as that list is.
	operate, err := fx.st.NewServicePrincipalScoped(OpsAccountID, "ops", "hello", svcrole.Operate, nil, nil, "paul@keymail.dev", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	listStatus, _, _ := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/bab/hello/releases", operate, "")
	if listStatus == http.StatusOK {
		t.Fatalf("operate on the releases list = 200; the test's premise is gone")
	}
	for _, u := range []string{manifest, artifact} {
		if status, _, body := rawReq(t, http.MethodGet, u, operate, ""); status != listStatus {
			t.Errorf("operate %s = %d %s, want %d (the releases list's answer)", u, status, body, listStatus)
		}
	}

	// The fixture's deploy credential is bound to hello: a sibling app's
	// release, which exists, is the same 404 as no app at all.
	if _, err := fx.st.CreateAppIn(OpsAccountID, "other", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	liftShipBudget(fx)
	if status, out := postShip(t, fx.ts.URL+"/api/cli/apps/bab/other/releases", person,
		[]shipPart{metaPart(t, "v1", "binary"), {name: "linux-arm64", body: []byte("other v1")}}); status != http.StatusCreated {
		t.Fatalf("ship other = %d %v", status, out)
	}
	if status, _, body := rawReq(t, http.MethodGet, releaseReadURL(fx, "other", "v1/manifest"), deploy, ""); status != http.StatusNotFound {
		t.Errorf("deploy bound to hello on other = %d %s, want 404", status, body)
	}
}

func TestAPIReleaseArtifactRootfs(t *testing.T) {
	fx := rootfsShipFixture(t)
	streamReleases(t, fx.fx)
	img := randomBytes(t, 3<<20)
	if status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}}); status != http.StatusCreated {
		t.Fatalf("ship = %d %v", status, out)
	}
	base := fx.fx.ts.URL + "/api/cli/apps/bab/shop/releases/0.1.0-1/artifacts/"
	status, h, body := rawReq(t, http.MethodGet, base+release.RootfsArtifactFile, fx.token, "")
	if status != http.StatusOK || !bytes.Equal([]byte(body), img) {
		t.Fatalf("rootfs artifact = %d (%d bytes), want 200 and the image", status, len(body))
	}
	sum := sha256.Sum256(img)
	if h.Get("X-Content-SHA256") != hex.EncodeToString(sum[:]) {
		t.Fatalf("X-Content-SHA256 = %q", h.Get("X-Content-SHA256"))
	}
	// The manifest's key is not a file name.
	if status, _, body := rawReq(t, http.MethodGet, base+"rootfs-linux-arm64", fx.token, ""); status != http.StatusNotFound {
		t.Fatalf("by the artifact key = %d %s, want 404", status, body)
	}
}

func TestAPIReleaseArtifactBusy(t *testing.T) {
	fx, _, tok := releaseFixture(t)
	for range cap(fx.srv.releaseReads) {
		fx.srv.releaseReads <- struct{}{}
	}
	u := releaseReadURL(fx, "hello", "v1/artifacts/linux-arm64")
	status, h, body := rawReq(t, http.MethodGet, u, tok, "")
	if status != http.StatusTooManyRequests || h.Get("Retry-After") == "" {
		t.Fatalf("full = %d %q %s, want 429 with Retry-After", status, h.Get("Retry-After"), body)
	}
	if want := `{"error":"too many release downloads at once. try again shortly"}` + "\n"; body != want {
		t.Fatalf("full body = %q, want %q", body, want)
	}
	<-fx.srv.releaseReads
	if status, _, body := rawReq(t, http.MethodGet, u, tok, ""); status != http.StatusOK || body != "bin v1" {
		t.Fatalf("after a slot frees = %d %q, want 200", status, body)
	}
}
