// The shared fixture for copying a release between consoles (#1389 item 1):
// each copyConsole is a REAL console.Server over its own dir store, built as
// TestE2ECLIThroughConsole builds its one, so a pull and a ship run through
// the same doors and gates a pipeline meets.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// copyOwner owns the fixture's account and mints its credentials.
const copyOwner = "paul@keymail.dev"

// copyConsole is one in-process console and what a test reads behind it.
type copyConsole struct {
	url      string
	storeDir string // the dir store's root: a release key is a path under it
	st       *console.Store
	rel      release.Store
	pub      ed25519.PublicKey
}

// newCopyConsole starts a console with app created in the ops account.
func newCopyConsole(t *testing.T, app string) copyConsole {
	t.Helper()
	tmp := t.TempDir()
	storeDir := filepath.Join(tmp, "store")
	relStore := release.NewDirStore(storeDir)
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })

	// The origin must equal the listener's own URL, which only exists after
	// the listener starts.
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	srv, err = console.NewServer(console.Config{
		Origin:         ts.URL,
		Keymail:        "http://keymail.invalid",
		Registry:       filepath.Join(tmp, "registry.db"),
		Releases:       relStore,
		ReleasePub:     pub,
		Key:            priv,
		AppScheme:      "http",
		SeedScratchDir: filepath.Join(tmp, "seeds"),
	}, cst)
	if err != nil {
		t.Fatal(err)
	}
	if err := cst.AddMember(console.OpsAccountID, copyOwner, console.RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, app, copyOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	return copyConsole{url: ts.URL, storeDir: storeDir, st: cst, rel: relStore, pub: pub}
}

// token mints a service credential for app with role. A deploy credential
// may promote to canary and edge.
func (c copyConsole) token(t *testing.T, app string, role svcrole.Role) string {
	t.Helper()
	var rungs []string
	if role == svcrole.Deploy {
		rungs = []string{"canary", "edge"}
	}
	tok, err := c.st.NewServicePrincipalScoped(console.OpsAccountID, "ci-"+string(role), app, role, rungs, nil, copyOwner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// useConsole points the CLI at c as token, the way CI is configured.
func useConsole(t *testing.T, c copyConsole, token string) {
	t.Helper()
	t.Setenv("CARLOS_CONSOLE", c.url)
	t.Setenv("CARLOS_SERVICE_TOKEN", token)
}

// copySource ships shop v12 to a fresh console A, with a label, notes and a
// swap demand for the copy to carry, and pulls it into a new directory
// under A's deploy credential.
func copySource(t *testing.T) (copyConsole, string) {
	t.Helper()
	a := newCopyConsole(t, "shop")
	useConsole(t, a, a.token(t, "shop", svcrole.Publish))
	bin := filepath.Join(t.TempDir(), "shop")
	if err := os.WriteFile(bin, pullPayload, 0o755); err != nil {
		t.Fatal(err)
	}
	buf := captureStdout(t)
	runShip([]string{"--app", "shop", "--account", release.OpsAccount, "--version", "v12",
		"--label", "fixing modals", "--notes", "first cut", "--swap", "hold", "--target", "linux-arm64", bin})
	if !strings.Contains(buf.String(), "shipped shop v12") {
		t.Fatalf("ship stdout = %q, want the shipped line", buf.String())
	}
	dir := filepath.Join(t.TempDir(), "release")
	useConsole(t, a, a.token(t, "shop", svcrole.Deploy))
	if err := runReleasesPull([]string{"v12", "--app", "shop", "--out", dir}); err != nil {
		t.Fatalf("pull: %v", err)
	}
	return a, dir
}

// manifestOf reads app's version from c's store.
func manifestOf(t *testing.T, c copyConsole, app, version string) *release.Manifest {
	t.Helper()
	m, err := release.GetManifest(context.Background(), c.rel, release.OpsAccount, app, version)
	if err != nil {
		t.Fatalf("%s %s: %v", app, version, err)
	}
	return m
}

// noRelease fails when c stores anything for storefront v12: a manifest or
// the linux-arm64 artifact.
func noRelease(t *testing.T, c copyConsole) {
	t.Helper()
	ctx := context.Background()
	if _, err := release.GetManifest(ctx, c.rel, release.OpsAccount, "storefront", "v12"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("storefront v12 manifest on B: err = %v, want not found", err)
	}
	if _, _, err := c.rel.Get(ctx, release.ArtifactKey(release.OpsAccount, "storefront", "v12", "linux-arm64")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("storefront v12 linux-arm64 on B: err = %v, want not found", err)
	}
}

// fromReleaseOptsFor is runShip's options for `--from-release dir --app app`.
func fromReleaseOptsFor(t *testing.T, dir, app string) (*flag.FlagSet, fromReleaseOpts) {
	t.Helper()
	fs := flag.NewFlagSet("ship", flag.ContinueOnError)
	messageFlags := addMutationMessageFlags(fs)
	fs.String("from-release", "", "")
	appName := appFlag(fs, "")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "")
	programChange := fs.Bool("program-change", false, "")
	if err := fs.Parse([]string{"--from-release", dir, "--app", app}); err != nil {
		t.Fatal(err)
	}
	return fs, fromReleaseOpts{dir: dir, app: *appName, console: *consoleFlag, acctRaw: acctRaw, acctIDRaw: acctIDRaw,
		programChange: *programChange, messageFlags: messageFlags}
}

func TestE2EReleaseCopyAcrossConsoles(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a, dir := copySource(t)
	b := newCopyConsole(t, "storefront")
	useConsole(t, b, b.token(t, "storefront", svcrole.Deploy))
	buf := captureStdout(t)
	runShip([]string{"--from-release", dir, "--app", "storefront"})
	if !strings.Contains(buf.String(), "every digest matches the source release") {
		t.Fatalf("ship stdout = %q, want every digest to match", buf.String())
	}
	src, got := manifestOf(t, a, "shop", "v12"), manifestOf(t, b, "storefront", "v12")
	if !reflect.DeepEqual(got.Artifacts, src.Artifacts) {
		t.Fatalf("B's artifacts = %+v, want A's %+v", got.Artifacts, src.Artifacts)
	}
	if got.Label != "fixing modals" || got.Notes != "first cut" || got.Swap != release.DemandHold {
		t.Fatalf("B's label %q notes %q swap %q, want A's", got.Label, got.Notes, got.Swap)
	}
	if got.Label != src.Label || got.Notes != src.Notes || got.Swap != src.Swap {
		t.Fatalf("B's settings differ from A's: %+v vs %+v", got, src)
	}
	if got.App != "storefront" || !strings.HasPrefix(got.BuiltBy, "console-api") {
		t.Fatalf("B's manifest app %q built_by %q, want B's own", got.App, got.BuiltBy)
	}

	runPromote([]string{"--app", "storefront", "v12", "edge"})
	ptr, err := release.Channel(context.Background(), b.rel, b.pub, release.OpsAccount, "storefront", "edge")
	if err != nil {
		t.Fatalf("B's edge channel under B's key: %v", err)
	}
	if ptr.Version != "v12" {
		t.Fatalf("B's edge = %q, want v12", ptr.Version)
	}

	buf.Reset()
	runShip([]string{"--from-release", dir, "--app", "storefront"})
	if !strings.Contains(buf.String(), "already shipped storefront v12") {
		t.Fatalf("second ship stdout = %q, want already shipped", buf.String())
	}
}

func TestE2EReleaseCopyRefusesATamperedFile(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	_, dir := copySource(t)
	path := filepath.Join(dir, "linux-arm64")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	data[0] ^= 0xff
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	b := newCopyConsole(t, "storefront")
	useConsole(t, b, b.token(t, "storefront", svcrole.Deploy))
	err = runShipFromRelease(fromReleaseOptsFor(t, dir, "storefront"))
	if err == nil || !strings.Contains(err.Error(), "does not match manifest.json") {
		t.Fatalf("ship of a tampered dir = %v, want it refused", err)
	}
	noRelease(t, b)
}

func TestE2EReleaseCopyForgedExpectIsRefusedByTheConsole(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	_, dir := copySource(t)
	b := newCopyConsole(t, "storefront")
	pulled, err := os.ReadFile(filepath.Join(dir, "linux-arm64"))
	if err != nil {
		t.Fatal(err)
	}
	other := bytes.Repeat([]byte{0x43}, len(pulled))
	sum := sha256.Sum256(other)
	meta, err := json.Marshal(map[string]any{
		"version": "v12", "kind": "binary",
		"expect_artifacts": map[string]any{"linux-arm64": map[string]any{"sha256": hex.EncodeToString(sum[:]), "size": len(other)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("meta", string(meta)); err != nil {
		t.Fatal(err)
	}
	part, err := mw.CreateFormFile("linux-arm64", "linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(pulled); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, b.url+"/api/cli/apps/"+release.OpsAccount+"/storefront/releases", &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+b.token(t, "storefront", svcrole.Deploy))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("forged expect = %d %s, want 400", res.StatusCode, answer)
	}
	noRelease(t, b)
}

func TestE2EReleaseCopyDifferentBytesUnderTheSameVersion(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	_, dir := copySource(t)
	b := newCopyConsole(t, "storefront")
	useConsole(t, b, b.token(t, "storefront", svcrole.Deploy))
	bin := filepath.Join(t.TempDir(), "storefront")
	if err := os.WriteFile(bin, bytes.Repeat([]byte{0x44}, 512), 0o755); err != nil {
		t.Fatal(err)
	}
	captureStdout(t)
	runShip([]string{"--app", "storefront", "--account", release.OpsAccount, "--version", "v12", "--target", "linux-arm64", bin})
	before := manifestOf(t, b, "storefront", "v12")
	err := runShipFromRelease(fromReleaseOptsFor(t, dir, "storefront"))
	if err == nil || !strings.Contains(err.Error(), "already shipped with different content") {
		t.Fatalf("ship --from-release over different bytes under v12 = %v, want the console's conflict", err)
	}
	if after := manifestOf(t, b, "storefront", "v12"); !reflect.DeepEqual(after, before) {
		t.Fatalf("B's v12 changed: %+v, was %+v", after, before)
	}
}

func TestE2EReleaseCopyRootfs(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a := newCopyConsole(t, "shop")
	image := filepath.Join(t.TempDir(), "rootfs.squashfs")
	if err := os.WriteFile(image, bytes.Repeat([]byte{0x45}, 4<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	seed := release.Manifest{
		App: "shop", Version: "v12", Kind: release.KindRootfs, BuiltBy: "e2e",
		Processes: map[string]release.Process{release.ProcessWeb: {Command: []string{"/bin/web"}}},
		Hibernate: true,
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile}},
	}
	if err := release.ShipSpooled(context.Background(), a.rel, release.OpsAccount, seed, map[string]string{release.RootfsArtifactKey: image}); err != nil {
		t.Fatalf("seed A: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "release")
	useConsole(t, a, a.token(t, "shop", svcrole.Deploy))
	captureStdout(t)
	if err := runReleasesPull([]string{"v12", "--app", "shop", "--out", dir}); err != nil {
		t.Fatalf("pull: %v", err)
	}
	b := newCopyConsole(t, "storefront")
	useConsole(t, b, b.token(t, "storefront", svcrole.Deploy))
	if err := runShipFromRelease(fromReleaseOptsFor(t, dir, "storefront")); err != nil {
		t.Fatalf("ship --from-release rootfs: %v", err)
	}
	src, got := manifestOf(t, a, "shop", "v12"), manifestOf(t, b, "storefront", "v12")
	if !reflect.DeepEqual(got.Artifacts, src.Artifacts) || !reflect.DeepEqual(got.Processes, src.Processes) || got.Hibernate != src.Hibernate {
		t.Fatalf("B's rootfs release = %+v, want A's %+v", got, src)
	}
}

// #1969: an owner with only the released build ships the same files again,
// declared stateless, under a new version. The first version is untouched.
func TestE2EReleaseShippedAgainStateless(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a, dir := copySource(t)
	before := manifestOf(t, a, "shop", "v12")
	buf := captureStdout(t)
	runShip([]string{"--from-release", dir, "--app", "shop", "--version", "v12-stateless", "--stateless"})
	if !strings.Contains(buf.String(), "shipped shop v12-stateless") || !strings.Contains(buf.String(), shipStatelessNote) {
		t.Fatalf("ship stdout = %q, want the new version and what stateless means", buf.String())
	}
	got := manifestOf(t, a, "shop", "v12-stateless")
	if !got.Stateless || !reflect.DeepEqual(got.Artifacts, before.Artifacts) || got.Label != before.Label || got.Notes != before.Notes || got.Swap != before.Swap {
		t.Fatalf("v12-stateless = %+v, want v12's files and settings, stateless: %+v", got, before)
	}
	if after := manifestOf(t, a, "shop", "v12"); !reflect.DeepEqual(after, before) {
		t.Fatalf("v12 changed: %+v, was %+v", after, before)
	}
	runPromote([]string{"--app", "shop", "v12-stateless", "edge"})
	if ptr, err := release.Channel(context.Background(), a.rel, a.pub, release.OpsAccount, "shop", "edge"); err != nil || ptr.Version != "v12-stateless" {
		t.Fatalf("edge = %+v, %v; want v12-stateless", ptr, err)
	}
}

func TestE2ERootfsReleaseShippedAgainStateless(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	a := newCopyConsole(t, "shop")
	image := filepath.Join(t.TempDir(), "rootfs.squashfs")
	if err := os.WriteFile(image, bytes.Repeat([]byte{0x45}, 4<<10), 0o644); err != nil {
		t.Fatal(err)
	}
	seed := release.Manifest{
		App: "shop", Version: "v12", Kind: release.KindRootfs, BuiltBy: "e2e",
		Processes: map[string]release.Process{release.ProcessWeb: {Command: []string{"/bin/web"}}},
		Hibernate: true, JIT: true,
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile}},
	}
	if err := release.ShipSpooled(context.Background(), a.rel, release.OpsAccount, seed, map[string]string{release.RootfsArtifactKey: image}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "release")
	useConsole(t, a, a.token(t, "shop", svcrole.Deploy))
	captureStdout(t)
	if err := runReleasesPull([]string{"v12", "--app", "shop", "--out", dir}); err != nil {
		t.Fatal(err)
	}
	runShip([]string{"--from-release", dir, "--app", "shop", "--version", "v13", "--stateless"})
	src, got := manifestOf(t, a, "shop", "v12"), manifestOf(t, a, "shop", "v13")
	if !got.Stateless || src.Stateless || !reflect.DeepEqual(got.Artifacts, src.Artifacts) || !reflect.DeepEqual(got.Processes, src.Processes) || !got.Hibernate || !got.JIT {
		t.Fatalf("v13 = %+v, want v12's image and settings, stateless: %+v", got, src)
	}
}
