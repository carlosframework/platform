package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// The ship door's rootfs releases (rootfs apps Plan 1 Task 8), app shop in
// account bab.

type rootfsShipFx struct {
	fx    *consoleFixture
	token string
	acct  string // the account's sqid in the door's URL; "" is bab
}

// rootfsShipFixture is a console with the app shop, a token, a scratch pool
// with room to spare and the ship budget lifted.
func rootfsShipFixture(t *testing.T) rootfsShipFx {
	t.Helper()
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-"+strings.ReplaceAll(t.Name(), "/", "-"))
	liftShipBudget(fx)
	scratch := filepath.Join(t.TempDir(), "scratch", "seeds")
	if err := clearSeedScratch(scratch); err != nil {
		t.Fatal(err)
	}
	fx.srv.seedScratch = newSeedScratch(scratch, func(string) (int64, error) { return 64 << 30, nil })
	return rootfsShipFx{fx: fx, token: token}
}

func (f rootfsShipFx) url(app string) string {
	acct := f.acct
	if acct == "" {
		acct = "bab"
	}
	return f.fx.ts.URL + "/api/cli/apps/" + acct + "/" + app + "/releases"
}

// otherAccount is the same console seen from a second account, bac, with
// the app named and a token of its owner alice.
func (f rootfsShipFx) otherAccount(t *testing.T, app string) rootfsShipFx {
	t.Helper()
	now := time.Now()
	if err := f.fx.st.CreateAccount(2, "bac", "widgets", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.fx.st.CreateAppIn(2, app, "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, f.fx, "alice@keymail.dev", "code-alice-"+strings.ReplaceAll(t.Name(), "/", "-"))
	return rootfsShipFx{fx: f.fx, token: token, acct: "bac"}
}

func (f rootfsShipFx) addApp(t *testing.T, app string) {
	t.Helper()
	if _, err := f.fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
}

// assertScratchEmpty: no spool outlives its request.
func (f rootfsShipFx) assertScratchEmpty(t *testing.T) {
	t.Helper()
	if ents, _ := os.ReadDir(f.fx.srv.seedScratch.dir()); len(ents) != 0 {
		t.Fatalf("scratch left behind: %v", ents)
	}
}

// assertNothingWritten: the app's prefix in the bucket is empty.
func (f rootfsShipFx) assertNothingWritten(t *testing.T, app string) {
	t.Helper()
	keys, err := f.fx.rel.List(context.Background(), "apps/bab/"+app+"/")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Fatalf("written under %s: %v", app, keys)
	}
}

// metaOf is a meta part with exactly fields.
func metaOf(t *testing.T, fields map[string]any) shipPart {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return shipPart{name: "meta", body: raw}
}

// rootfsFields is the meta `carlos ship --rootfs` sends, as a map a test can
// change before it is encoded.
func rootfsFields(version string, size int, hibernate bool) map[string]any {
	return map[string]any{"version": version, "kind": "rootfs", "rootfs_size": size,
		"hibernate": hibernate, "processes": map[string]any{"web": map[string]any{"command": []string{"bin/web"}}}}
}

// rootfsMeta is the meta part `carlos ship --rootfs` sends.
func rootfsMeta(t *testing.T, version string, size int, hibernate bool) shipPart {
	t.Helper()
	return metaOf(t, rootfsFields(version, size, hibernate))
}

func wantRefusal(t *testing.T, what string, status int, out map[string]any, wantStatus int, wantMsg string) {
	t.Helper()
	if status != wantStatus || str(t, out, "error") != wantMsg {
		t.Fatalf("%s = %d %q, want %d %q", what, status, str(t, out, "error"), wantStatus, wantMsg)
	}
}

func TestAPIShipRootfsHappy(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 3<<20)
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}})
	if status != http.StatusCreated {
		t.Fatalf("ship = %d %v", status, out)
	}
	sum := sha256.Sum256(img)
	if str(t, out, "result") != "shipped" || str(t, out, "version") != "0.1.0-1" {
		t.Fatalf("body = %v", out)
	}
	arts, _ := out["artifacts"].(map[string]any)
	if a, _ := arts[release.RootfsArtifactKey].(map[string]any); len(arts) != 1 || a["sha256"] != hex.EncodeToString(sum[:]) || a["size"] != float64(len(img)) {
		t.Fatalf("artifacts = %v", out["artifacts"])
	}
	m, err := release.GetManifest(context.Background(), fx.fx.rel, "bab", "shop", "0.1.0-1")
	if err != nil {
		t.Fatal(err)
	}
	a := m.Artifacts[release.RootfsArtifactKey]
	if m.Kind != release.KindRootfs || len(m.Artifacts) != 1 || a.File != release.RootfsArtifactFile || a.Size != int64(len(img)) || a.SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("manifest = %+v", m)
	}
	if m.Processes["web"].Command[0] != "bin/web" || m.Hibernate || m.JIT {
		t.Fatalf("processes/hibernate/jit = %+v %v %v", m.Processes, m.Hibernate, m.JIT)
	}
	if !strings.HasPrefix(m.BuiltBy, "console-api ") {
		t.Fatalf("built by = %q", m.BuiltBy)
	}
	rc, _, err := release.OpenObject(context.Background(), fx.fx.rel, release.ArtifactKey("bab", "shop", "0.1.0-1", release.RootfsArtifactFile))
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := io.ReadAll(rc)
	rc.Close()
	if !bytes.Equal(stored, img) {
		t.Fatal("the stored image is not the bytes shipped")
	}
	evs, err := fx.fx.st.Events(OpsAccountID, "shop", 10)
	if err != nil || len(evs) == 0 || evs[0].Action != "ship" || evs[0].Detail != "shipped 0.1.0-1 (cli, rootfs)" {
		t.Fatalf("activity = %+v, %v", evs, err)
	}
	fx.assertScratchEmpty(t)
}

// Review Focus 4: the same bytes and meta again are a 200 that writes nothing.
func TestAPIShipRootfsReshipIsANoOp(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 64<<10)
	parts := []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}}
	if status, out := postShip(t, fx.url("shop"), fx.token, parts); status != http.StatusCreated {
		t.Fatalf("first ship = %d %v", status, out)
	}
	before, err := fx.fx.rel.List(context.Background(), "apps/bab/shop/")
	if err != nil {
		t.Fatal(err)
	}
	status, out := postShip(t, fx.url("shop"), fx.token, parts)
	if status != http.StatusOK || str(t, out, "result") != "shipped" || str(t, out, "version") != "0.1.0-1" {
		t.Fatalf("re-ship = %d %v, want 200", status, out)
	}
	after, err := fx.fx.rel.List(context.Background(), "apps/bab/shop/")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(before, ",") != strings.Join(after, ",") {
		t.Fatalf("the re-ship wrote: %v then %v", before, after)
	}
	vers, _, err := release.VersionCandidates(context.Background(), fx.fx.rel, "bab", "shop", 20)
	if err != nil || len(vers) != 1 {
		t.Fatalf("versions = %v, %v; want one manifest", vers, err)
	}
	fx.assertScratchEmpty(t)
}

// A re-ship of a version with other processes or jit is C29. Hibernation is
// fixed per app, so the kind check refuses that re-ship first, before the
// image is read, with the first ship's sentence (RFS-1-C82).
func TestAPIShipRootfsReshipWithOtherProcessesIsAConflict(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 64<<10)
	if status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}}); status != http.StatusCreated {
		t.Fatalf("first ship = %d %v", status, out)
	}
	c29 := "version 0.1.0-1 was already shipped with different processes, hibernation or jit. versions are immutable, so ship under a new version"

	other := rootfsFields("0.1.0-1", len(img), false)
	other["processes"] = map[string]any{"web": map[string]any{"command": []string{"bin/other"}}}
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{metaOf(t, other), {name: "rootfs-linux-arm64", body: img}})
	wantRefusal(t, "other processes", status, out, http.StatusConflict, c29)

	jit := rootfsFields("0.1.0-1", len(img), false)
	jit["jit"] = true
	status, out = postShip(t, fx.url("shop"), fx.token, []shipPart{metaOf(t, jit), {name: "rootfs-linux-arm64", body: img}})
	wantRefusal(t, "jit", status, out, http.StatusConflict, c29)

	status, out = postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), true), {name: "rootfs-linux-arm64", body: img}})
	hib := (&release.HibernateConflictError{App: "shop", HaveVersion: "0.1.0-1", Hibernate: false, FirstShip: true}).Error()
	wantRefusal(t, "hibernate", status, out, http.StatusConflict, hib)

	m, err := release.GetManifest(context.Background(), fx.fx.rel, "bab", "shop", "0.1.0-1")
	if err != nil || m.Processes["web"].Command[0] != "bin/web" || m.JIT || m.Hibernate {
		t.Fatalf("stored manifest = %+v, %v; want the first ship's", m, err)
	}
	fx.assertScratchEmpty(t)
}

// R11: jit is per release.
func TestAPIShipRootfsCarriesJIT(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 32<<10)
	jit := rootfsFields("0.1.0-1", len(img), false)
	jit["jit"] = true
	if status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{metaOf(t, jit), {name: "rootfs-linux-arm64", body: img}}); status != http.StatusCreated {
		t.Fatalf("ship with jit = %d %v", status, out)
	}
	if status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-2", len(img), false), {name: "rootfs-linux-arm64", body: img}}); status != http.StatusCreated {
		t.Fatalf("ship without jit = %d %v", status, out)
	}
	for ver, want := range map[string]bool{"0.1.0-1": true, "0.1.0-2": false} {
		m, err := release.GetManifest(context.Background(), fx.fx.rel, "bab", "shop", ver)
		if err != nil || m.JIT != want {
			t.Fatalf("%s: jit = %v, %v; want %v", ver, m.JIT, err, want)
		}
	}
}

// markerBarrierStore holds each Put of the app's kind marker until two have
// arrived, or 10 s have passed (preflight 3.6), so two first ships race on
// the create-only put.
type markerBarrierStore struct {
	release.Store
	t       *testing.T
	key     string
	mu      sync.Mutex
	arrived int
	open    chan struct{}
	once    sync.Once
}

func (s *markerBarrierStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == s.key {
		s.mu.Lock()
		s.arrived++
		if s.arrived == 2 {
			s.once.Do(func() { close(s.open) })
		}
		s.mu.Unlock()
		select {
		case <-s.open:
		case <-time.After(10 * time.Second):
			s.t.Errorf("only one ship reached the kind marker within 10 s")
			s.once.Do(func() { close(s.open) })
		}
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// Finding 9, through the real door: a binary and a rootfs first ship to the
// empty app, both past the door's kind check, race at publication. One
// wins; the other is refused naming the winner and writes nothing.
func TestAPIShipFirstShipsOfTwoKindsAtOnce(t *testing.T) {
	fx := rootfsShipFixture(t)
	fx.fx.srv.cfg.Releases = &markerBarrierStore{Store: fx.fx.srv.cfg.Releases, t: t,
		key: release.AppKindMarkerKey("bab", "shop"), open: make(chan struct{})}
	bin := randomBytes(t, 4<<10)
	img := randomBytes(t, 64<<10)
	bodies := [2][]shipPart{
		{metaPart(t, "0.1.0-1", "binary"), {name: "linux-arm64", body: bin}},
		{rootfsMeta(t, "0.1.0-2", len(img), false), {name: "rootfs-linux-arm64", body: img}},
	}
	var ans [2]uploadResult
	var wg sync.WaitGroup
	for i := range bodies {
		wg.Go(func() { ans[i] = postShipErr(fx.url("shop"), fx.token, bodies[i]) })
	}
	wg.Wait()
	for _, a := range ans {
		if a.err != nil {
			t.Fatalf("ship: %v", a.err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	win, lose := 0, 1
	if ans[0].status != http.StatusCreated {
		win, lose = 1, 0
	}
	if ans[win].status != http.StatusCreated || ans[lose].status != http.StatusConflict {
		t.Fatalf("answers = %+v, want one 201 and one 409", ans)
	}
	kinds := [2]string{"binary", release.KindRootfs}
	vers := [2]string{"0.1.0-1", "0.1.0-2"}
	want := (&release.KindConflictError{App: "shop", Have: kinds[win], HaveVersion: vers[win], Want: kinds[lose], FirstShip: true}).Error()
	if got := str(t, ans[lose].out, "error"); got != want {
		t.Fatalf("loser = %q, want %q", got, want)
	}
	ctx := context.Background()
	got, _, err := release.VersionCandidates(ctx, fx.fx.rel, "bab", "shop", 20)
	if err != nil || len(got) != 1 || got[0] != vers[win] {
		t.Fatalf("versions = %v, %v; want only %s", got, err, vers[win])
	}
	if m, err := release.GetManifest(ctx, fx.fx.rel, "bab", "shop", vers[win]); err != nil || m.Kind != kinds[win] {
		t.Fatalf("winner's manifest = %+v, %v", m, err)
	}
	keys, err := fx.fx.rel.List(ctx, "apps/bab/shop/releases/"+vers[lose]+"/")
	if err != nil || len(keys) != 0 {
		t.Fatalf("the loser wrote %v (%v)", keys, err)
	}
	fx.assertScratchEmpty(t)
}

// countingBody counts the bytes the door reads from the request body.
type countingBody struct {
	io.ReadCloser
	n atomic.Int64
}

func (c *countingBody) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// postShipUnread is a ship whose meta part is followed by a file part named
// part that never ends before the answer (preflight 3.2): the body is a pipe
// that writes the meta, then up to 8 MiB of the part, then blocks until the
// answer arrives. It reports the answer, how many body bytes the door had
// read when it answered (counted on the server), and how many the meta part
// took on the wire with its framing.
func postShipUnread(t *testing.T, f rootfsShipFx, app string, meta shipPart, part string) (int, map[string]any, int64, int64) {
	t.Helper()
	var counted atomic.Pointer[countingBody]
	f.fx.srv.shipBodyWrap = func(rc io.ReadCloser) io.ReadCloser {
		c := &countingBody{ReadCloser: rc}
		counted.Store(c)
		return c
	}
	t.Cleanup(func() { f.fx.srv.shipBodyWrap = nil })

	pr, pw := io.Pipe()
	wire := &countingWriter{w: pw}
	mw := multipart.NewWriter(wire)
	var metaBytes atomic.Int64
	answered := make(chan struct{})
	go func() {
		fw, err := mw.CreateFormFile(meta.name, meta.name)
		if err == nil {
			_, err = fw.Write(meta.body)
		}
		if err != nil {
			pw.CloseWithError(err)
			return
		}
		metaBytes.Store(wire.n)
		fw, err = mw.CreateFormFile(part, part)
		chunk := make([]byte, 64<<10)
		for sent := 0; err == nil && sent < 8<<20; sent += len(chunk) {
			_, err = fw.Write(chunk)
		}
		if err == nil {
			<-answered
		}
	}()
	req, err := http.NewRequest(http.MethodPost, f.url(app), pr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+f.token)
	client := &http.Client{Timeout: 30 * time.Second}
	res, err := client.Do(req)
	close(answered)
	pw.CloseWithError(errors.New("answered"))
	if err != nil {
		t.Fatalf("the door did not answer before the body: %v", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	c := counted.Load()
	if c == nil {
		t.Fatal("the door never took the body")
	}
	return res.StatusCode, out, c.n.Load(), metaBytes.Load()
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// wantRefusedUnread is postShipUnread's assertion: the refusal, with no
// more than 64 KiB past the meta read.
func wantRefusedUnread(t *testing.T, f rootfsShipFx, what, app string, meta shipPart, part string, wantStatus int, wantMsg string) {
	t.Helper()
	status, out, read, metaLen := postShipUnread(t, f, app, meta, part)
	wantRefusal(t, what, status, out, wantStatus, wantMsg)
	if read > metaLen+64<<10 {
		t.Fatalf("%s: the door read %d bytes, the meta is %d: it read the body", what, read, metaLen)
	}
}

// Review Focus 3: the kind check refuses before any upload byte is read.
func TestAPIShipRefusesABinaryReleaseToARootfsAppBeforeTheBody(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 32<<10)
	if status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}}); status != http.StatusCreated {
		t.Fatalf("rootfs ship = %d %v", status, out)
	}
	c19 := (&release.KindConflictError{App: "shop", Have: release.KindRootfs, HaveVersion: "0.1.0-1", Want: "binary"}).Error()
	wantRefusedUnread(t, fx, "binary to a rootfs app", "shop", metaPart(t, "0.1.0-2", "binary"), "linux-arm64", http.StatusConflict, c19)
	c20 := (&release.HibernateConflictError{App: "shop", HaveVersion: "0.1.0-1", Hibernate: false}).Error()
	wantRefusedUnread(t, fx, "hibernation on", "shop", rootfsMeta(t, "0.1.0-2", 8<<20, true), "rootfs-linux-arm64", http.StatusConflict, c20)

	fx.addApp(t, "blog")
	if status, out := postShip(t, fx.url("blog"), fx.token, []shipPart{metaPart(t, "0.1.0-1", "binary"), {name: "linux-arm64", body: img}}); status != http.StatusCreated {
		t.Fatalf("binary ship = %d %v", status, out)
	}
	c18 := (&release.KindConflictError{App: "blog", Have: "binary", HaveVersion: "0.1.0-1", Want: release.KindRootfs}).Error()
	wantRefusedUnread(t, fx, "rootfs to a binary app", "blog", rootfsMeta(t, "0.1.0-2", 8<<20, false), "rootfs-linux-arm64", http.StatusConflict, c18)

	fx.addApp(t, "cafe")
	for _, ver := range []string{"0.1.0-1", "0.1.0-2"} {
		if status, out := postShip(t, fx.url("cafe"), fx.token, []shipPart{rootfsMeta(t, ver, len(img), true), {name: "rootfs-linux-arm64", body: img}}); status != http.StatusCreated {
			t.Fatalf("hibernating ship %s = %d %v", ver, status, out)
		}
	}
	c21 := (&release.HibernateConflictError{App: "cafe", HaveVersion: "0.1.0-2", Hibernate: true}).Error()
	wantRefusedUnread(t, fx, "hibernation off", "cafe", rootfsMeta(t, "0.1.0-3", 8<<20, false), "rootfs-linux-arm64", http.StatusConflict, c21)
	fx.assertScratchEmpty(t)
}

// A first ship that fixed the kind and never published still fixes it.
func TestAPIShipRefusesAfterAnUnpublishedFirstShip(t *testing.T) {
	fx := rootfsShipFixture(t)
	body, err := json.Marshal(release.AppKindMarker{Schema: 1, Account: "bab", App: "shop", Kind: "binary", Version: "0.1.0-1", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.fx.rel.Put(context.Background(), release.AppKindMarkerKey("bab", "shop"), body, ""); err != nil {
		t.Fatal(err)
	}
	c80 := (&release.KindConflictError{App: "shop", Have: "binary", HaveVersion: "0.1.0-1", Want: release.KindRootfs, FirstShip: true}).Error()
	wantRefusedUnread(t, fx, "rootfs after a binary first ship", "shop", rootfsMeta(t, "0.1.0-2", 8<<20, false), "rootfs-linux-arm64", http.StatusConflict, c80)
	if status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{metaPart(t, "0.1.0-1", "binary"), {name: "linux-arm64", body: randomBytes(t, 1024)}}); status != http.StatusCreated {
		t.Fatalf("binary ship of the first ship's version = %d %v", status, out)
	}
}

func TestAPIShipRootfsDeclaredTooBigIsRefusedBeforeTheBody(t *testing.T) {
	old := apiShipMaxBytesRootfs
	apiShipMaxBytesRootfs = 1 << 20
	defer func() { apiShipMaxBytesRootfs = old }()
	fx := rootfsShipFixture(t)
	wantRefusedUnread(t, fx, "2 MiB declared", "shop", rootfsMeta(t, "0.1.0-1", 2<<20, false), "rootfs-linux-arm64", http.StatusRequestEntityTooLarge,
		"the rootfs image is over 2 GiB, the most one release can carry. make the image smaller and ship again")
	fx.assertNothingWritten(t, "shop")
}

// paddedRootfsBody is a ship body whose meta part carries pad bytes of
// whitespace after its JSON, so a test can place the body's end exactly.
// It reports the body, its content type, and where the image's bytes start.
func paddedRootfsBody(t *testing.T, meta shipPart, pad int, img []byte) ([]byte, string, int) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.SetBoundary("rootfs-ship-test-boundary"); err != nil {
		t.Fatal(err)
	}
	fw, err := mw.CreateFormFile(meta.name, meta.name)
	if err != nil {
		t.Fatal(err)
	}
	fw.Write(meta.body)
	fw.Write(bytes.Repeat([]byte(" "), pad))
	fw, err = mw.CreateFormFile("rootfs-linux-arm64", "rootfs-linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	start := buf.Len()
	fw.Write(img)
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), mw.FormDataContentType(), start
}

func postRawShip(t *testing.T, u, token string, body []byte, contentType string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

func TestAPIShipRootfsPartLongerOrShorterThanDeclared(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 256<<10)
	c28 := "the rootfs part does not match the size the request declared, so nothing was shipped"
	for name, part := range map[string][]byte{"longer": append(bytes.Clone(img), 'x'), "shorter": img[:len(img)-1]} {
		status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: part}})
		wantRefusal(t, name, status, out, http.StatusBadRequest, c28)
	}
	fx.assertNothingWritten(t, "shop")
	fx.assertScratchEmpty(t)

	// Past the declared size the body limit drops to the meta's budget, the
	// image and the framing: a body whose image ends one byte past that is
	// cut short while the image is read.
	meta := rootfsMeta(t, "0.1.0-1", len(img), false)
	_, _, start := paddedRootfsBody(t, meta, 0, img)
	limit := apiShipMetaMaxBytes + int64(len(img)) + apiShipFramingBytes
	pad := int(limit+1) - len(img) - start
	body, ct, start := paddedRootfsBody(t, meta, pad, img)
	if int64(start+len(img)) != limit+1 {
		t.Fatalf("the image ends at %d, want %d", start+len(img), limit+1)
	}
	status, out := postRawShip(t, fx.url("shop"), fx.token, body, ct)
	wantRefusal(t, "one byte past the limit", status, out, http.StatusRequestEntityTooLarge, "upload too large")
	fx.assertNothingWritten(t, "shop")
	fx.assertScratchEmpty(t)
}

func TestAPIShipRootfsRefusesAnotherPartName(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 4<<10)
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "linux-arm64", body: img}})
	wantRefusal(t, "linux-arm64 part", status, out, http.StatusBadRequest, `a rootfs release ships exactly one file part, named "rootfs-linux-arm64"`)
	fx.assertNothingWritten(t, "shop")
	fx.assertScratchEmpty(t)
}

func TestAPIShipRootfsRefusesASecondPart(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 4<<10)
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false),
		{name: "rootfs-linux-arm64", body: img}, {name: "rootfs-linux-arm64", body: img}})
	wantRefusal(t, "second part", status, out, http.StatusBadRequest, "too many file parts (max 1 for a rootfs release)")
	fx.assertNothingWritten(t, "shop")
	fx.assertScratchEmpty(t)
}

func TestAPIShipRootfsRefusesBadProcesses(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 4<<10)
	c16 := "malformed processes block. want the processes object: web, any workers, release and console"
	c17 := "processes: null. a rootfs release needs its processes, starting with web"
	for _, c := range []struct {
		name  string
		procs any // nil drops the key
		drop  bool
		want  string
	}{
		{"no web", map[string]any{"worker": map[string]any{"command": []string{"bin/w"}}}, false,
			"the processes declare no web process. a rootfs release needs exactly one, named web"},
		{"unknown key", map[string]any{"web": map[string]any{"comand": []string{"bin/web"}}}, false, c16},
		{"null", nil, false, c17},
		{"absent", nil, true, c17},
	} {
		fields := rootfsFields("0.1.0-1", len(img), false)
		fields["processes"] = c.procs
		if c.drop {
			delete(fields, "processes")
		}
		status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{metaOf(t, fields), {name: "rootfs-linux-arm64", body: img}})
		wantRefusal(t, c.name, status, out, http.StatusBadRequest, c.want)
	}
	fx.assertNothingWritten(t, "shop")
}

func TestAPIShipRootfsRefusesCapabilities(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 4<<10)
	fields := rootfsFields("0.1.0-1", len(img), false)
	fields["capabilities"] = json.RawMessage(`{"v":1,"daemon":true}`)
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{metaOf(t, fields), {name: "rootfs-linux-arm64", body: img}})
	wantRefusal(t, "capabilities", status, out, http.StatusBadRequest, release.ErrRootfsCapabilities.Error())
	fx.assertNothingWritten(t, "shop")
}

func TestAPIShipRootfsWithoutASizeIsRefused(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 4<<10)
	c25 := "the request does not say how large the rootfs image is, so nothing was read. update carlos and ship again"
	for name, size := range map[string]any{"absent": nil, "zero": 0, "negative": -1} {
		fields := rootfsFields("0.1.0-1", len(img), false)
		fields["rootfs_size"] = size
		if size == nil {
			delete(fields, "rootfs_size")
		}
		status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{metaOf(t, fields), {name: "rootfs-linux-arm64", body: img}})
		wantRefusal(t, name, status, out, http.StatusBadRequest, c25)
	}
	fx.assertNothingWritten(t, "shop")
}

// Preflight 2.8: rootfs_size on a binary meta is C13 too. jit is not
// refused here: a binary release takes it (#405, apiship_jit_test.go).
func TestAPIShipBinaryWithProcessesIsRefused(t *testing.T) {
	fx := rootfsShipFixture(t)
	for name, extra := range map[string]any{
		"processes":   map[string]any{"web": map[string]any{"command": []string{"bin/web"}}},
		"hibernate":   true,
		"rootfs_size": 1024,
	} {
		fields := map[string]any{"version": "0.1.0-1", "kind": "binary", name: extra}
		status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{metaOf(t, fields), {name: "linux-arm64", body: randomBytes(t, 1024)}})
		wantRefusal(t, name, status, out, http.StatusBadRequest, release.ErrRootfsFieldsOnly.Error())
	}
	fx.assertNothingWritten(t, "shop")
}

func TestAPIShipRootfsToATemporaryAppIsRefused(t *testing.T) {
	fx := rootfsShipFixture(t)
	fx.fx.srv.cfg.TemporaryApps = true
	if status, out := createTemporary(t, fx.fx, fx.token, "tmp-shop", 0); status != http.StatusOK {
		t.Fatalf("create temporary = %d %v", status, out)
	}
	img := randomBytes(t, 4<<10)
	status, out := postShip(t, fx.url("tmp-shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}})
	wantRefusal(t, "temporary", status, out, http.StatusConflict,
		"tmp-shop is temporary, so you cannot ship a rootfs release to it. Make it permanent first with: carlos apps keep --app tmp-shop")
	// The temporary app's own pipeline is there; no release and no kind.
	keys, err := fx.fx.rel.List(context.Background(), "apps/bab/tmp-shop/")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		if strings.Contains(k, "/releases/") || k == release.AppKindMarkerKey("bab", "tmp-shop") {
			t.Fatalf("written: %s", k)
		}
	}
}

func TestAPIShipRootfsToAControlPlaneAppIsRefused(t *testing.T) {
	fx := rootfsShipFixture(t)
	if err := fx.fx.st.SetAppControlPlane(OpsAccountID, "shop", true); err != nil {
		t.Fatal(err)
	}
	img := randomBytes(t, 4<<10)
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}})
	wantRefusal(t, "control plane", status, out, http.StatusBadRequest, "shop is a control-plane app, so its releases are binaries only")
	fx.assertNothingWritten(t, "shop")
	fx.assertScratchEmpty(t)
}

func TestAPIShipRootfsWaitsForTheScratchPool(t *testing.T) {
	fx := rootfsShipFixture(t)
	free, ref := fx.fx.srv.seedScratch.reserve("bab/shop", 0)
	if ref != nil {
		t.Fatal(ref.Msg)
	}
	defer free()
	img := randomBytes(t, 4<<10)
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}})
	wantRefusal(t, "pool busy", status, out, http.StatusTooManyRequests, "another copy or upload is running for shop. Try again when it finishes.")
	fx.assertNothingWritten(t, "shop")
	fx.assertScratchEmpty(t)
}

func TestAPIShipInvalidKindNamesRootfs(t *testing.T) {
	fx := rootfsShipFixture(t)
	status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{metaPart(t, "0.1.0-1", "oci"), {name: "linux-arm64", body: randomBytes(t, 1024)}})
	wantRefusal(t, "oci", status, out, http.StatusBadRequest, `invalid kind (want "binary", "static" or "rootfs")`)
}

// uploadResult is a ship's answer, or the error that stopped it, as a
// goroutine reports it: only the test goroutine may fail the test.
type uploadResult struct {
	status int
	out    map[string]any
	err    error
}

// postShipErr is postShip for a goroutine.
func postShipErr(u, bearer string, parts []shipPart) uploadResult {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for _, p := range parts {
		fw, err := mw.CreateFormFile(p.name, p.name)
		if err != nil {
			return uploadResult{err: err}
		}
		if _, err := fw.Write(p.body); err != nil {
			return uploadResult{err: err}
		}
	}
	if err := mw.Close(); err != nil {
		return uploadResult{err: err}
	}
	return doShip(u, bearer, &buf, mw.FormDataContentType())
}

func doShip(u, bearer string, body io.Reader, contentType string) uploadResult {
	req, err := http.NewRequest(http.MethodPost, u, body)
	if err != nil {
		return uploadResult{err: err}
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+bearer)
	res, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		return uploadResult{err: err}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return uploadResult{status: res.StatusCode, out: out, err: err}
}

// rootfsUpload is a rootfs ship held mid-image: the meta and the first half
// of the image are sent, and the rest waits for finish or abort.
type rootfsUpload struct {
	pw     *io.PipeWriter
	finish chan struct{}
	done   chan uploadResult
}

func startRootfsUpload(t *testing.T, f rootfsShipFx, app, ver string, img []byte) *rootfsUpload {
	t.Helper()
	meta := rootfsMeta(t, ver, len(img), false)
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	u := &rootfsUpload{pw: pw, finish: make(chan struct{}), done: make(chan uploadResult, 1)}
	go func() {
		err := func() error {
			fw, err := mw.CreateFormFile(meta.name, meta.name)
			if err == nil {
				_, err = fw.Write(meta.body)
			}
			if err == nil {
				fw, err = mw.CreateFormFile(release.RootfsArtifactKey, release.RootfsArtifactKey)
			}
			if err == nil {
				_, err = fw.Write(img[:len(img)/2])
			}
			if err != nil {
				return err
			}
			<-u.finish
			if _, err := fw.Write(img[len(img)/2:]); err != nil {
				return err
			}
			return mw.Close()
		}()
		pw.CloseWithError(err)
	}()
	go func() { u.done <- doShip(f.url(app), f.token, pr, mw.FormDataContentType()) }()
	return u
}

// complete sends the rest of the image and returns the answer.
func (u *rootfsUpload) complete() uploadResult {
	close(u.finish)
	return <-u.done
}

// abort is the client going away mid-image.
func (u *rootfsUpload) abort() uploadResult {
	u.pw.CloseWithError(errors.New("the client went away"))
	close(u.finish)
	return <-u.done
}

// waitFor polls cond for up to 10 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// spooling reports how many uploads have started writing their image into
// the scratch.
func (f rootfsShipFx) spooling() int {
	ents, _ := os.ReadDir(f.fx.srv.seedScratch.dir())
	n := 0
	for _, e := range ents {
		if st, err := os.Stat(filepath.Join(f.fx.srv.seedScratch.dir(), e.Name(), release.RootfsArtifactFile)); err == nil && st.Size() > 0 {
			n++
		}
	}
	return n
}

// waitIdle waits for every ship to give back its slot and its scratch.
func (f rootfsShipFx) waitIdle(t *testing.T) {
	t.Helper()
	waitFor(t, "the ship slots", func() bool { return len(f.fx.srv.shipSem) == 0 })
	waitFor(t, "the scratch to empty", func() bool {
		ents, _ := os.ReadDir(f.fx.srv.seedScratch.dir())
		return len(ents) == 0
	})
}

// Fix round 1: a rootfs upload gives back its ship slot once it holds its
// scratch reservation, so two long uploads (one per account, since the
// pool admits one slot per account) do not turn every other ship away,
// while the reservation still refuses a second upload of the app.
func TestAPIShipRootfsUploadFreesTheShipSlot(t *testing.T) {
	fx := rootfsShipFixture(t)
	fx.addApp(t, "cafe")
	other := fx.otherAccount(t, "blog")
	img := randomBytes(t, 1<<20)
	a := startRootfsUpload(t, fx, "shop", "0.1.0-1", img)
	b := startRootfsUpload(t, other, "blog", "0.1.0-1", img)
	waitFor(t, "two uploads to spool", func() bool { return fx.spooling() == 2 })

	r := postShipErr(fx.url("cafe"), fx.token, []shipPart{metaPart(t, "0.1.0-1", "binary"), {name: "linux-arm64", body: randomBytes(t, 1024)}})
	if r.err != nil || r.status != http.StatusCreated {
		t.Fatalf("binary ship beside two rootfs uploads = %d %v %v, want 201", r.status, r.out, r.err)
	}
	r = postShipErr(fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-2", len(img), false), {name: "rootfs-linux-arm64", body: img}})
	if r.err != nil {
		t.Fatal(r.err)
	}
	wantRefusal(t, "a second upload of shop", r.status, r.out, http.StatusTooManyRequests, "another copy or upload is running for shop. Try again when it finishes.")

	for app, u := range map[string]*rootfsUpload{"shop": a, "blog": b} {
		if r := u.complete(); r.err != nil || r.status != http.StatusCreated {
			t.Fatalf("%s upload = %d %v %v, want 201", app, r.status, r.out, r.err)
		}
	}
	fx.waitIdle(t)
}

// Final review finding 6: an account holds one of the pool's slots at a
// time. A second app of the account is refused while its first upload
// runs, and another account's upload is admitted beside it. The refusal
// names no app, so an app-scoped credential for blog is not told that shop
// exists, and a same-app refusal is unchanged.
func TestAPIShipRootfsAdmitsOneUploadPerAccount(t *testing.T) {
	fx := rootfsShipFixture(t)
	fx.addApp(t, "blog")
	other := fx.otherAccount(t, "cafe")
	img := randomBytes(t, 1<<20)
	a := startRootfsUpload(t, fx, "shop", "0.1.0-1", img)
	waitFor(t, "the first upload to spool", func() bool { return fx.spooling() == 1 })

	r := postShipErr(fx.url("blog"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}})
	if r.err != nil {
		t.Fatal(r.err)
	}
	const perAccount = "another copy or upload is running in this account. try again when it finishes"
	wantRefusal(t, "a second app of the same account", r.status, r.out, http.StatusTooManyRequests, perAccount)
	fx.assertNothingWritten(t, "blog")

	// An app-scoped credential for blog gets the same sentence, and the
	// body does not carry shop's name.
	svc := serviceToken(t, fx.fx.st, OpsAccountID, "shipper", "blog", svcrole.Publish)
	parts := []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}}
	r = postShipErr(fx.url("blog"), svc, parts)
	if r.err != nil {
		t.Fatal(r.err)
	}
	wantRefusal(t, "an app-scoped credential for blog", r.status, r.out, http.StatusTooManyRequests, perAccount)
	if raw, _ := json.Marshal(r.out); strings.Contains(string(raw), "shop") {
		t.Fatalf("the refusal %s names shop", raw)
	}

	// The same app is still refused by name.
	r = postShipErr(fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-2", len(img), false), {name: "rootfs-linux-arm64", body: img}})
	if r.err != nil {
		t.Fatal(r.err)
	}
	wantRefusal(t, "a second upload of shop", r.status, r.out, http.StatusTooManyRequests, "another copy or upload is running for shop. Try again when it finishes.")

	b := startRootfsUpload(t, other, "cafe", "0.1.0-1", img)
	waitFor(t, "the other account's upload to spool", func() bool { return fx.spooling() == 2 })
	for app, u := range map[string]*rootfsUpload{"shop": a, "cafe": b} {
		if r := u.complete(); r.err != nil || r.status != http.StatusCreated {
			t.Fatalf("%s upload = %d %v %v, want 201", app, r.status, r.out, r.err)
		}
	}
	fx.waitIdle(t)
	// With shop's upload done, blog's turn comes.
	if status, out := postShip(t, fx.url("blog"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}}); status != http.StatusCreated {
		t.Fatalf("blog after shop finished = %d %v, want 201", status, out)
	}
	fx.waitIdle(t)
}

// Fix round 1: a client that goes away mid-image leaves no spool, no
// reservation, no ship slot and nothing in the bucket.
func TestAPIShipRootfsClientGoneMidUpload(t *testing.T) {
	fx := rootfsShipFixture(t)
	img := randomBytes(t, 1<<20)
	u := startRootfsUpload(t, fx, "shop", "0.1.0-1", img)
	waitFor(t, "the upload to spool", func() bool { return fx.spooling() == 1 })
	if r := u.abort(); r.err == nil && r.status < 400 {
		t.Fatalf("aborted upload = %d %v, want a failure", r.status, r.out)
	}
	fx.waitIdle(t)
	fx.assertNothingWritten(t, "shop")
	if status, out := postShip(t, fx.url("shop"), fx.token, []shipPart{rootfsMeta(t, "0.1.0-1", len(img), false), {name: "rootfs-linux-arm64", body: img}}); status != http.StatusCreated {
		t.Fatalf("ship after the abort = %d %v, want 201", status, out)
	}
	fx.waitIdle(t)
}
