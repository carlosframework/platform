package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// The ship door's expect_artifacts (#1389 item 1): a release copied from
// another console carries the digests it was copied with, and the door
// refuses bytes that differ from them. App shop in account bab.

// expectOf is the expect_artifacts entry for b.
func expectOf(b []byte) map[string]any {
	sum := sha256.Sum256(b)
	return map[string]any{"sha256": hex.EncodeToString(sum[:]), "size": len(b)}
}

// binaryExpectMeta is a binary meta part at ver with expect attached.
func binaryExpectMeta(t *testing.T, ver string, expect map[string]any) shipPart {
	t.Helper()
	fields := map[string]any{"version": ver, "kind": "binary"}
	if expect != nil {
		fields["expect_artifacts"] = expect
	}
	return metaOf(t, fields)
}

// assertNotStored: no manifest for ver and no linux-arm64 artifact either.
func assertNotStored(t *testing.T, f rootfsShipFx, ver string) {
	t.Helper()
	if _, err := release.GetManifest(context.Background(), f.fx.rel, "bab", "shop", ver); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest for %s: err = %v, want not exist", ver, err)
	}
	if _, _, err := f.fx.rel.Get(context.Background(), release.ArtifactKey("bab", "shop", ver, "linux-arm64")); err == nil {
		t.Fatalf("an artifact for %s was stored", ver)
	}
}

func wantErrorContains(t *testing.T, what string, status int, out map[string]any, wantStatus int, want string) {
	t.Helper()
	if status != wantStatus || !strings.Contains(str(t, out, "error"), want) {
		t.Fatalf("%s = %d %v, want %d containing %q", what, status, out, wantStatus, want)
	}
}

func TestAPIShipExpectMatchingShips(t *testing.T) {
	fx := rootfsShipFixture(t)
	bin := randomBytes(t, 4<<10)
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{
		binaryExpectMeta(t, "0.1.0-1", map[string]any{"linux-arm64": expectOf(bin)}),
		{name: "linux-arm64", body: bin},
	})
	if status != http.StatusCreated {
		t.Fatalf("ship = %d %v", status, out)
	}
	m, err := release.GetManifest(context.Background(), fx.fx.rel, "bab", "shop", "0.1.0-1")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(bin)
	a := m.Artifacts["linux-arm64"]
	if a.SHA256 != hex.EncodeToString(sum[:]) || a.Size != int64(len(bin)) {
		t.Fatalf("stored %+v, want the expected digest and size", a)
	}
}

func TestAPIShipExpectRefusesForgedDigest(t *testing.T) {
	fx := rootfsShipFixture(t)
	bin := randomBytes(t, 4<<10)
	other := randomBytes(t, 4<<10)
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{
		binaryExpectMeta(t, "0.1.0-1", map[string]any{"linux-arm64": expectOf(other)}),
		{name: "linux-arm64", body: bin},
	})
	wantErrorContains(t, "forged digest", status, out, http.StatusBadRequest,
		"artifact linux-arm64 does not match the source release, so nothing was stored")
	assertNotStored(t, fx, "0.1.0-1")
}

func TestAPIShipExpectRefusesMissingAndExtraParts(t *testing.T) {
	fx := rootfsShipFixture(t)
	arm := randomBytes(t, 4<<10)
	amd := randomBytes(t, 4<<10)

	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{
		binaryExpectMeta(t, "0.1.0-1", map[string]any{"linux-arm64": expectOf(arm), "linux-amd64": expectOf(amd)}),
		{name: "linux-arm64", body: arm},
	})
	wantErrorContains(t, "missing part", status, out, http.StatusBadRequest,
		"the copied release's linux-amd64 artifact was not sent, so nothing was stored")
	assertNotStored(t, fx, "0.1.0-1")

	status, out = postShip(t, fx.url("shop"), fx.token, []shipPart{
		binaryExpectMeta(t, "0.1.0-2", map[string]any{"linux-arm64": expectOf(arm)}),
		{name: "linux-arm64", body: arm},
		{name: "linux-amd64", body: amd},
	})
	wantErrorContains(t, "extra part", status, out, http.StatusBadRequest,
		"the upload included unexpected artifact linux-amd64, so nothing was stored")
	assertNotStored(t, fx, "0.1.0-2")
}

func TestAPIShipExpectRefusesForgedOnExistingVersion(t *testing.T) {
	fx := rootfsShipFixture(t)
	bin := randomBytes(t, 4<<10)
	if status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{
		binaryExpectMeta(t, "0.1.0-1", nil), {name: "linux-arm64", body: bin},
	}); status != http.StatusCreated {
		t.Fatalf("first ship = %d %v", status, out)
	}
	_, before, err := release.GetManifestRaw(context.Background(), fx.fx.rel, "bab", "shop", "0.1.0-1")
	if err != nil {
		t.Fatal(err)
	}
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{
		binaryExpectMeta(t, "0.1.0-1", map[string]any{"linux-arm64": expectOf(randomBytes(t, 4<<10))}),
		{name: "linux-arm64", body: bin},
	})
	wantErrorContains(t, "forged re-ship", status, out, http.StatusBadRequest,
		"does not match the source release")
	_, after, err := release.GetManifestRaw(context.Background(), fx.fx.rel, "bab", "shop", "0.1.0-1")
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("stored manifest changed:\n%s\n%s", before, after)
	}
}

func TestAPIShipExpectStatic(t *testing.T) {
	fx := rootfsShipFixture(t)
	site := randomBytes(t, 2<<10)
	meta := func(ver string, expect map[string]any) shipPart {
		return metaOf(t, map[string]any{"version": ver, "kind": "static", "expect_artifacts": expect})
	}
	if status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{
		meta("0.1.0-1", map[string]any{"site.tar.gz": expectOf(site)}), {name: "site.tar.gz", body: site},
	}); status != http.StatusCreated {
		t.Fatalf("matching static ship = %d %v", status, out)
	}
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{
		meta("0.1.0-2", map[string]any{"site.tar.gz": expectOf(randomBytes(t, 2<<10))}), {name: "site.tar.gz", body: site},
	})
	wantErrorContains(t, "forged static", status, out, http.StatusBadRequest,
		"artifact site.tar.gz does not match the source release, so nothing was stored")
	if _, err := release.GetManifest(context.Background(), fx.fx.rel, "bab", "shop", "0.1.0-2"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("forged static manifest: err = %v, want not exist", err)
	}
	if _, _, err := fx.fx.rel.Get(context.Background(), release.ArtifactKey("bab", "shop", "0.1.0-2", "site.tar.gz")); err == nil {
		t.Fatal("forged static artifact was stored")
	}
}

func TestAPIShipExpectRootfs(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 1<<20)
	withExpect := func(ver string, size int, e map[string]any) shipPart {
		fields := rootfsFields(ver, size, false)
		fields["expect_artifacts"] = map[string]any{"rootfs-linux-arm64": e}
		return metaOf(t, fields)
	}
	if status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{
		withExpect("0.1.0-1", len(img), expectOf(img)), {name: "rootfs-linux-arm64", body: img},
	}); status != http.StatusCreated {
		t.Fatalf("matching rootfs ship = %d %v", status, out)
	}
	fx.assertScratchEmpty(t)

	fx.addApp(t, "blog")
	forged := expectOf(randomBytes(t, len(img)))
	status, out := postShip(t, fx.url("blog"), fx.token, []shipPart{
		withExpect("0.1.0-1", len(img), forged), {name: "rootfs-linux-arm64", body: img},
	})
	wantErrorContains(t, "forged rootfs", status, out, http.StatusBadRequest,
		"artifact rootfs-linux-arm64 does not match the source release, so nothing was stored")
	fx.assertNothingWritten(t, "blog")
	fx.assertScratchEmpty(t)

	wantRefusedUnread(t, fx, "size disagrees", "blog",
		withExpect("0.1.0-2", 8<<20, map[string]any{"sha256": strings.Repeat("a", 64), "size": 7 << 20}),
		"rootfs-linux-arm64", http.StatusBadRequest,
		"the copied release's rootfs-linux-arm64 artifact is 7340032 bytes, but its rootfs is 8388608 bytes")
	fx.assertNothingWritten(t, "blog")
	fx.assertScratchEmpty(t)
}

func TestAPIShipExpectMalformed(t *testing.T) {
	fx := rootfsShipFixture(t)
	good := strings.Repeat("a", 64)
	cases := []struct {
		what   string
		expect map[string]any
		want   string
	}{
		{"bad hex", map[string]any{"linux-arm64": map[string]any{"sha256": strings.Repeat("A", 64), "size": 10}},
			"the copied release's linux-arm64 artifact needs a 64-character SHA-256 value and a size above zero"},
		{"short hex", map[string]any{"linux-arm64": map[string]any{"sha256": "abc", "size": 10}},
			"the copied release's linux-arm64 artifact needs a 64-character SHA-256 value and a size above zero"},
		{"size zero", map[string]any{"linux-arm64": map[string]any{"sha256": good, "size": 0}},
			"the copied release's linux-arm64 artifact needs a 64-character SHA-256 value and a size above zero"},
		{"rootfs key on a binary", map[string]any{"rootfs-linux-arm64": map[string]any{"sha256": good, "size": 10}},
			"the copied release names an invalid artifact rootfs-linux-arm64 for a binary release"},
		{"path key", map[string]any{"../x": map[string]any{"sha256": good, "size": 10}},
			"the copied release names an invalid artifact ../x for a binary release"},
	}
	for i, c := range cases {
		ver := "0.1.0-" + string(rune('1'+i))
		wantRefusedUnread(t, fx, c.what, "shop", binaryExpectMeta(t, ver, c.expect), "linux-arm64",
			http.StatusBadRequest, c.want)
	}

	// More keys than a binary release's part cap: the extra key is named.
	many := map[string]any{}
	for _, k := range []string{"a-1", "a-2", "a-3", "a-4", "a-5", "a-6", "a-7", "a-8", "a-9"} {
		many[k] = map[string]any{"sha256": good, "size": 10}
	}
	wantRefusedUnread(t, fx, "too many keys", "shop", binaryExpectMeta(t, "0.1.0-9", many), "linux-arm64",
		http.StatusBadRequest, "the copied release names an invalid artifact a-9 for a binary release")
	fx.assertNothingWritten(t, "shop")
}
