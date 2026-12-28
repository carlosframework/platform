package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// File seeds on a region (#1139 Task 5): the import door's begin and
// upload, with "kind":"file" in the create body's import object.

const fileHost = "push.shop.example.com"

// newFileSeedFixture is the import fixture with the seeds floor and the
// region's box at the file seed protocol.
func newFileSeedFixture(t *testing.T) fromFixture {
	t.Helper()
	f := newImportFixture(t)
	publishFileFloor(t, f.fx.rel)
	seedReadyBox(t, f.fx, "kass-1", "", seeds.FileSeedProtocol, "v0.27.0", "v0.27.0", "nested", false)
	return f
}

func publishFileFloor(t *testing.T, st release.Store) {
	t.Helper()
	if err := seeds.PublishFloor(context.Background(), st, seeds.Floor{Min: seeds.FileSeedProtocol, MinRelease: "v0.27.0"}); err != nil {
		t.Fatal(err)
	}
}

func fileSeedBody(host, sha string, n int64) string {
	body, _ := json.Marshal(map[string]any{"host": host, "import": map[string]any{"kind": "file", "sha256": sha, "bytes": n}})
	return string(body)
}

// beginFile begins a file seed of host for body, requires its 201 with a
// reserving file record, and returns the record.
func (f fromFixture) beginFile(t *testing.T, host string, body []byte) *provision.Record {
	t.Helper()
	code, out := f.create(t, fileSeedBody(host, sha256Of(body), int64(len(body))))
	if code != http.StatusCreated {
		t.Fatalf("begin = %d %v", code, out)
	}
	rec, err := f.record(t, host)
	if err != nil || rec.Seed == nil {
		t.Fatalf("record after begin = %+v, %v", rec, err)
	}
	return rec
}

func requireFileState(t *testing.T, rec *provision.Record, id, state, reason string) {
	t.Helper()
	if rec.Seed == nil || rec.Seed.ID != id || rec.Seed.Kind != seeds.KindFile || rec.Seed.State != state || rec.Seed.Reason != reason {
		t.Fatalf("record %s seed = %+v; want file %s %s with reason %q", rec.Host, rec.Seed, id, state, reason)
	}
}

func TestFileSeedBeginRegionWritesReservingRecord(t *testing.T) {
	f := newFileSeedFixture(t)
	body, sha := sqliteBytes(t)
	code, out := f.create(t, fileSeedBody(fileHost, sha, int64(len(body))))
	if code != http.StatusCreated {
		t.Fatalf("begin = %d %v", code, out)
	}
	if _, ok := out["verify_token"]; ok {
		t.Fatalf("a file seed's begin answered a verify token: %v", out)
	}
	rec, err := f.record(t, fileHost)
	if err != nil {
		t.Fatal(err)
	}
	s := rec.Seed
	if s == nil || s.Kind != seeds.KindFile || s.State != seeds.StateReserving || !seeds.ValidID(s.ID) ||
		s.SHA256 != sha || s.Bytes != int64(len(body)) || s.Replaces != "" || s.VerifyHash != "" ||
		s.By != "alice@keymail.dev" || s.At.IsZero() || s.Reason != "" {
		t.Fatalf("record seed = %+v", s)
	}
	seed, _ := out["seed"].(map[string]any)
	if out["host"] != fileHost || seed == nil || seed["id"] != s.ID || seed["state"] != seeds.StateReserving || seed["kind"] != seeds.KindFile {
		t.Fatalf("201 body = %v", out)
	}
	f.requireNothingUploaded(t)
	f.requireClean(t)
}

func TestFileSeedUploadRegionPutsSnapshotAndPublishes(t *testing.T) {
	f := newFileSeedFixture(t)
	body, _ := sqliteBytes(t)
	begun := f.beginFile(t, fileHost, body)
	rec := f.uploaded(t, fileHost, body)
	requireFileState(t, rec, begun.Seed.ID, seeds.StateReady, "")
	got, _, err := f.data.Get(context.Background(), seeds.SnapshotKey(fileHost, begun.Seed.ID))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("snapshot = %d bytes, %v; want the upload", len(got), err)
	}
	if keys, _ := f.data.List(context.Background(), seeds.Prefix); len(keys) != 1 {
		t.Fatalf("seeds/ = %v; want the one snapshot", keys)
	}
	f.requireClean(t)
	// Ready is the end of the door's part: a second upload is refused.
	if code, out := uploadImport(t, f, fileHost, body); code != http.StatusConflict ||
		str(t, out, "error") != "push.shop.example.com is ready. It takes an upload only while it waits for one." {
		t.Fatalf("second upload = %d %v", code, out)
	}
}

// R1-3: a region file seed is --from-shaped, so the import's one-box rule
// is not its rule, at begin or at the upload's re-check.
func TestFileSeedRegionTwoBoxesBeginThroughUpload(t *testing.T) {
	f := newFileSeedFixture(t)
	seedReadyBox(t, f.fx, "kass-2", "", seeds.FileSeedProtocol, "v0.27.0", "v0.27.0", "nested", false)
	body, _ := sqliteBytes(t)
	begun := f.beginFile(t, fileHost, body)
	requireFileState(t, f.uploaded(t, fileHost, body), begun.Seed.ID, seeds.StateReady, "")
	// An import in the same region still refuses the second box.
	code, out := beginImport(t, f, importHost, importSHA, 10)
	if code != http.StatusConflict || str(t, out, "error") != "the home region has more than one box. An import needs a region with one box for now." {
		t.Fatalf("import begin = %d %v", code, out)
	}
}

// A length or sha256 mismatch aborts a file seed at once with FS-17 (Paul,
// 2026-11-20); an import's keeps SD-N51 and stays waiting.
func TestFileSeedUploadMismatchAborts(t *testing.T) {
	for _, row := range []struct {
		name string
		mk   func(*testing.T) fromFixture
	}{
		{"region", newFileSeedFixture},
		{"fleet", newFleetFileFixture},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := row.mk(t)
			body, _ := sqliteBytes(t)
			begun := f.beginFile(t, fileHost, body)
			short := body[:len(body)-1]
			if code, out := uploadImport(t, f, fileHost, short); code != http.StatusUnprocessableEntity || str(t, out, "error") != fileSeedMismatchCopy {
				t.Fatalf("mismatched upload = %d %v, want 422 FS-17", code, out)
			}
			rec, err := f.record(t, fileHost)
			if err != nil {
				t.Fatal(err)
			}
			requireFileState(t, rec, begun.Seed.ID, seeds.StateAborted, fileSeedMismatchCopy)
			f.requireNothingUploaded(t)
			f.requireNoFleetSnapshot(t)
			f.requireClean(t)
			// The right file now is refused: the seed has gone.
			if code, out := uploadImport(t, f, fileHost, body); code != http.StatusConflict ||
				str(t, out, "error") != "push.shop.example.com is aborted. It takes an upload only while it waits for one." {
				t.Fatalf("upload after the abort = %d %v", code, out)
			}
		})
	}
	t.Run("import keeps waiting", func(t *testing.T) {
		f := newImportFixture(t)
		body, _ := sqliteBytes(t)
		begun := f.begun(t, importHost, body)
		if code, out := uploadImport(t, f, importHost, body[:len(body)-1]); code != http.StatusUnprocessableEntity || str(t, out, "error") != importMismatch {
			t.Fatalf("import mismatch = %d %v", code, out)
		}
		rec, _ := f.record(t, importHost)
		requireImportState(t, rec, begun.Seed.ID, seeds.StateAwaitingUpload, "")
	})
}

func TestFileSeedUploadBadDatabaseAborts(t *testing.T) {
	f := newFileSeedFixture(t)
	junk := bytes.Repeat([]byte("j"), 100)
	begun := f.beginFile(t, fileHost, junk)
	requireFileState(t, f.uploaded(t, fileHost, junk), begun.Seed.ID, seeds.StateAborted, importNotADB)
	f.requireNothingUploaded(t)
	f.requireClean(t)
}

func TestFileSeedRefusesPool(t *testing.T) {
	f := newFileSeedFixture(t)
	m := fromManifest(false)
	m.Pool = "shared"
	enableInstances(t, f.fx, fromApp, m)
	code, out := f.create(t, fileSeedBody(fileHost, importSHA, 10))
	if code != http.StatusConflict || str(t, out, "error") != "shop places its instances in a pool, so it cannot take a seeded instance." {
		t.Fatalf("= %d %v", code, out)
	}
	f.requireNoRecord(t, fileHost)
}

// fleetSeedCreate posts body for shop on a fleet-placed world and requires
// the --from and import placement refusal, with nothing written. A file
// seed is admitted on a fleet since slice 3 (seedfilefleet_test.go).
func fleetSeedCreate(t *testing.T, body string) {
	t.Helper()
	fx, token, reg := d1World(t, "code-fs-fleet", "pi-1")
	putFleetRecord(t, fx, "shop", "a.example.com", nil)
	code, _, raw := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "shop"), token, body)
	if code != http.StatusConflict || errorOf(t, raw) != "shop places its instances in a pool or on a fleet, so it cannot take a seeded instance." {
		t.Fatalf("seeded create = %d %s; want 409 with the seed placement refusal", code, raw)
	}
	noShopRecord(t, fx, "b.example.com")
	if boxRow(t, reg, "pi-1").LabelledAt != 0 {
		t.Fatal("a seeded create marked a box")
	}
}

func TestFromOnFleetStillRefuses(t *testing.T) {
	fleetSeedCreate(t, `{"host":"b.example.com","from":{"host":"a.example.com"}}`)
}

func TestFileSeedRefusesAnotherRegion(t *testing.T) {
	f := newFileSeedFixture(t)
	seedReadyBox(t, f.fx, "far-1", "us", seeds.FileSeedProtocol, "v0.27.0", "v0.27.0", "nested", false)
	code, out := f.create(t, `{"host":"push.shop.example.com","region":"us","import":{"kind":"file","sha256":"`+importSHA+`","bytes":10}}`)
	if code != http.StatusConflict || str(t, out, "error") != "a seeded instance runs in this console’s region, the home region. To run push.shop.example.com elsewhere, create it here and then run carlos move." {
		t.Fatalf("= %d %v", code, out)
	}
	f.requireNoRecord(t, fileHost)
}

func TestFileSeedRefusesHARegion(t *testing.T) {
	f := newFileSeedFixture(t)
	f.fx.srv.cfg.HomeRegion = "ie"
	f.fx.srv.cfg.HARegions = []string{"ie"}
	code, out := f.create(t, fileSeedBody(fileHost, importSHA, 10))
	if code != http.StatusConflict || str(t, out, "error") != "ie has high availability turned on. seeded instances are not available there yet" {
		t.Fatalf("= %d %v", code, out)
	}
	f.requireNoRecord(t, fileHost)
}

func TestFileSeedBeginShapeAndKind(t *testing.T) {
	f := newFileSeedFixture(t)
	for _, c := range []struct {
		body string
		code int
		want string
	}{
		{fileSeedBody(fileHost, importSHA, 0), http.StatusBadRequest, importSizeRule},
		{fileSeedBody(fileHost, importSHA, 4294967297), http.StatusRequestEntityTooLarge, importSizeRule},
		{fileSeedBody(fileHost, "ABC", 10), http.StatusBadRequest, "sha256 must be 64 lowercase hex characters"},
		{`{"host":"push.shop.example.com","import":{"kind":"zip","sha256":"` + importSHA + `","bytes":10,"replaces":"127.0.0.1:1"}}`, http.StatusBadRequest, fileSeedKindCopy},
	} {
		if code, out := f.create(t, c.body); code != c.code || str(t, out, "error") != c.want {
			t.Errorf("%s = %d %v, want %d %q", c.body, code, out, c.code, c.want)
		}
		f.requireNoRecord(t, fileHost)
	}
}

// R2-2's one storage prerequisite: begin and upload ask the same question
// and give the import's refusal.
func TestFileSeedNeedsADataBucket(t *testing.T) {
	const noData = "this console has no data bucket set up, so it cannot create a seeded instance."
	f := newFileSeedFixture(t)
	body, _ := sqliteBytes(t)
	f.beginFile(t, fileHost, body)
	data := f.fx.srv.cfg.SeedData
	f.fx.srv.cfg.SeedData = nil
	if code, out := uploadImport(t, f, fileHost, body); code != http.StatusServiceUnavailable || str(t, out, "error") != noData {
		t.Fatalf("upload = %d %v", code, out)
	}
	code, out := f.create(t, fileSeedBody("other.shop.example.com", importSHA, 10))
	if code != http.StatusServiceUnavailable || str(t, out, "error") != noData {
		t.Fatalf("begin = %d %v", code, out)
	}
	f.requireNoRecord(t, "other.shop.example.com")
	f.fx.srv.cfg.SeedData = data
	f.fx.srv.cfg.HibernateBucket = ""
	if code, out := f.create(t, fileSeedBody("other.shop.example.com", importSHA, 10)); code != http.StatusServiceUnavailable || str(t, out, "error") != noData {
		t.Fatalf("begin without a bucket = %d %v", code, out)
	}
}

func TestFileSeedReadyRefusesFloorBelowFileProtocol(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	publishSeedsFloorFx(t, fx, "v0.27.0")
	seedReadyBox(t, fx, "kass-1", "", seeds.FileSeedProtocol, "v0.27.0", "v0.27.0", "nested", false)
	ref := fx.srv.seedFileReady(ctx, "")
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != "This deployment’s seeds floor does not allow seed files yet. An operator publishes it again with carlos system seeds-floor publish." {
		t.Fatalf("a floor at protocol %d: %+v", seeds.RequiredProtocol, ref)
	}
	publishFileFloor(t, fx.rel)
	if ref := fx.srv.seedFileReady(ctx, ""); ref != nil {
		t.Fatalf("a floor at the file protocol: %+v", ref)
	}
}

func TestFileSeedReadyNamesBoxBelowFileProtocol(t *testing.T) {
	fx := newConsoleFixture(t)
	publishFileFloor(t, fx.rel)
	seedReadyBox(t, fx, "kass-1", "", seeds.FileSeedProtocol, "v0.27.0", "v0.27.0", "nested", false)
	seedReadyBox(t, fx, "kass-2", "", seeds.FileSeedProtocol-1, "v0.27.0", "v0.27.0", "nested", false)
	ref := fx.srv.seedFileReady(context.Background(), "")
	if ref == nil || ref.Status != http.StatusConflict ||
		ref.Msg != "kass-2 in the home region are below the seeds floor. Roll the platform there, then publish the seeds floor again." {
		t.Fatalf("a box below the file protocol: %+v", ref)
	}
}

// The doors that were there before keep protocol 1.
func TestSeedRegionReadyUnchangedForImport(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	publishSeedsFloorFx(t, fx, "v0.27.0")
	seedReadyBox(t, fx, "kass-1", "", seeds.RequiredProtocol, "v0.27.0", "v0.27.0", "nested", false)
	if ref := fx.srv.seedRegionReady(ctx, "", true); ref != nil {
		t.Fatalf("an import at protocol %d: %+v", seeds.RequiredProtocol, ref)
	}
	if ref := fx.srv.seedRegionReady(ctx, "", false); ref != nil {
		t.Fatalf("a --from at protocol %d: %+v", seeds.RequiredProtocol, ref)
	}
	if ref := fx.srv.seedFileReady(ctx, ""); ref == nil {
		t.Fatal("a file seed admitted below its protocol")
	}
}

// Stopped, commit and abort are an import's: a file seed gets SD-N59 there
// and its record is unchanged.
func TestImportGateRefusesFileOutsideUpload(t *testing.T) {
	f := newFileSeedFixture(t)
	body, _ := sqliteBytes(t)
	begun := f.beginFile(t, fileHost, body)
	for _, verb := range []string{"stopped", "commit", "abort"} {
		if code, out := postImport(t, f, fileHost, verb); code != http.StatusConflict || str(t, out, "error") != "push.shop.example.com is not an import." {
			t.Errorf("%s = %d %v, want 409 SD-N59", verb, code, out)
		}
	}
	rec, _ := f.record(t, fileHost)
	requireFileState(t, rec, begun.Seed.ID, seeds.StateReserving, "")
}

func TestOldConsoleShapeRefusesFileBegin(t *testing.T) {
	ref := importShapeRefusal(seedImportReq{Kind: seeds.KindFile, SHA256: importSHA, Bytes: 10})
	if ref == nil || ref.Status != http.StatusBadRequest || ref.Msg != "replaces must name the address the import takes over, as host:port" {
		t.Fatalf("an old console's shape check of a file begin = %+v", ref)
	}
}

func TestSeedsPassAbortsStuckFileReservation(t *testing.T) {
	f := newSweepFixture(t)
	now := time.Now()
	live := f.seeded(t, "live.shop.example.com", seeds.KindFile, seeds.StateReserving, now.Add(-10*time.Minute))
	stuck := f.seeded(t, "stuck.shop.example.com", seeds.KindFile, seeds.StateReserving, now.Add(-seedFileReserveTTL-time.Minute))
	ready := f.seeded(t, "ready.shop.example.com", seeds.KindFile, seeds.StateReady, now.Add(-2*time.Hour))
	liveKey := f.snapshot(t, "live.shop.example.com", live, 10*time.Minute)
	stuckKey := f.snapshot(t, "stuck.shop.example.com", stuck, 90*time.Minute)
	readyKey := f.snapshot(t, "ready.shop.example.com", ready, 90*time.Minute)
	f.pass(now)
	if got := f.state(t, "live.shop.example.com"); got != seeds.StateReserving || !f.snapshotExists(t, liveKey) {
		t.Fatalf("a live file reservation = %s", got)
	}
	if got := f.state(t, "stuck.shop.example.com"); got != seeds.StateAborted || f.snapshotExists(t, stuckKey) {
		t.Fatalf("a stuck file reservation = %s, snapshot kept %v", got, f.snapshotExists(t, stuckKey))
	}
	if got := f.state(t, "ready.shop.example.com"); got != seeds.StateReady || !f.snapshotExists(t, readyKey) {
		t.Fatalf("a ready file seed = %s", got)
	}
}

// The sweep must never abort a file seed whose upload is still inside the
// door's own deadlines (plan G7): the TTL is past their sum, and a
// --from reservation keeps its hour.
func TestSeedStaleFileReservingOutlivesUploadBudget(t *testing.T) {
	budget := importUploadReadDeadline + importCheckDeadline + seedUploadDeadline
	if seedFileReserveTTL <= budget {
		t.Fatalf("seedFileReserveTTL %s does not outlast the upload's budget %s", seedFileReserveTTL, budget)
	}
	now := time.Now()
	file := func(age time.Duration) *provision.SeedSource {
		return &provision.SeedSource{ID: "sd_x", Kind: seeds.KindFile, State: seeds.StateReserving, At: now.Add(-age)}
	}
	if seedStale(file(budget+time.Minute), now) {
		t.Fatal("a file seed just past the upload's budget was judged stale")
	}
	if !seedStale(file(seedFileReserveTTL+time.Minute), now) {
		t.Fatal("a file seed past seedFileReserveTTL was not judged stale")
	}
	replica := &provision.SeedSource{ID: "sd_y", Kind: seeds.KindReplica, State: seeds.StateReserving, At: now.Add(-seedReserveTTL - time.Minute)}
	if !seedStale(replica, now) {
		t.Fatal("a --from reservation past its hour was not judged stale")
	}
}

// A begin that fails after its record is written aborts the seed with the
// refusal as its reason; the record is never deleted (a box may hold a row).
func TestFileSeedBeginStoreFailureAbortsNotDeletes(t *testing.T) {
	f := newFileSeedFixture(t)
	enableInstances(t, f.fx, fromApp, fromManifest(true))
	// Another environment's store already uses the name the walk derives.
	if _, err := objstore.PutIn(context.Background(), f.fx.rel, "bab", fromApp, "staging", grantedStore("carlos-bab-shop-old"), ""); err != nil {
		t.Fatal(err)
	}
	const want = "another store already uses this instance's storage names (app and environment names are joined with \"-\"), so the instance was not created. use a different host name"
	code, out := f.create(t, fileSeedBody(importHost, importSHA, 10))
	if code != http.StatusConflict || str(t, out, "error") != want {
		t.Fatalf("= %d %v", code, out)
	}
	rec, err := f.record(t, importHost)
	if err != nil || rec.Seed == nil {
		t.Fatalf("record = %+v, %v; want it kept, aborted", rec, err)
	}
	requireFileState(t, rec, rec.Seed.ID, seeds.StateAborted, want)
}

func TestFileSeedBeginSiblingApexAbortsNotDeletes(t *testing.T) {
	f := newFileSeedFixture(t)
	f.fx.srv.cfg.AppsDomain = "apps.example.net"
	m := fromManifest(true)
	m.Domain = "bab.apps.example.net"
	enableInstances(t, f.fx, fromApp, m)
	f.fx.srv.cfg.StoreProvisioner = &apexOnBucket{MemProvisioner: f.fake, f: f, label: "old"}
	const host = "old.bab.apps.example.net"
	const want = "old.bab.apps.example.net is app old's platform apex. That app was created while this instance was being written, so the instance was not kept."
	code, out := f.create(t, fileSeedBody(host, importSHA, 10))
	if code != http.StatusConflict || str(t, out, "error") != want {
		t.Fatalf("= %d %v", code, out)
	}
	rec, err := f.record(t, host)
	if err != nil || rec.Seed == nil {
		t.Fatalf("record = %+v, %v; want it kept, aborted", rec, err)
	}
	requireFileState(t, rec, rec.Seed.ID, seeds.StateAborted, want)
}

// The mismatch abort acts only while the seed still waits: a seed another
// upload published meanwhile is left ready, with no reason.
func TestFileSeedUploadMismatchLeavesAPublishedSeed(t *testing.T) {
	f := newFileSeedFixture(t)
	body, _ := sqliteBytes(t)
	begun := f.beginFile(t, fileHost, body)
	id := begun.Seed.ID
	defer func() { importSpoolHook = nil }()
	importSpoolHook = func(string) {
		if _, err := provision.SetRecordSeed(context.Background(), f.fx.rel, "bab", fromApp, fileHost, provision.SeedPublishFile(id)); err != nil {
			t.Error(err)
		}
	}
	if code, out := uploadImport(t, f, fileHost, body[:len(body)-1]); code != http.StatusUnprocessableEntity || str(t, out, "error") != fileSeedMismatchCopy {
		t.Fatalf("mismatched upload = %d %v, want 422 FS-17", code, out)
	}
	rec, err := f.record(t, fileHost)
	if err != nil {
		t.Fatal(err)
	}
	requireFileState(t, rec, id, seeds.StateReady, "")
}

func TestFinishFileSeedLeavesRegionReplica(t *testing.T) {
	f := finishFixture(t)
	pages := capturePages(t)
	id := newSeedID(t)
	f.seedRecord(t, fromHost, "canary", id, seeds.KindFile, seeds.StateRolledBack)
	ctx := context.Background()
	if _, err := f.data.Put(ctx, seeds.SnapshotKey(fromHost, id), []byte("snapshot"), ""); err != nil {
		t.Fatal(err)
	}
	keys := f.putReplicaKeys(t, fromHost, 3)
	if err := f.fx.srv.finishSeed(ctx, testSigninHold(f.fx.srv), "bab", fromApp, fromHost, id); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.data.Get(ctx, seeds.SnapshotKey(fromHost, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("snapshot after the finish: %v; want it gone", err)
	}
	if got := replicaKeys(t, f, fromHost); !slices.Equal(got, keys) {
		t.Fatalf("replica after the finish: %v, want it left", got)
	}
	pages.want(t, fromHost)
	f.requireRecordGone(t, fromHost)
}

// The audit rows a file seed leaves: one at begin, one at the upload.
func TestFileSeedAuditRows(t *testing.T) {
	f := newFileSeedFixture(t)
	body, sha := sqliteBytes(t)
	f.beginFile(t, fileHost, body)
	f.uploaded(t, fileHost, body)
	events, err := f.fx.st.Events(OpsAccountID, fromApp, 50)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, e := range events {
		if strings.HasPrefix(e.Action, "instance-seed") || e.Action == "seed-file-uploaded" {
			rows = append(rows, e.Action+" | "+e.Detail)
		}
	}
	want := []string{
		fmt.Sprintf("instance-seed | began seeding %s from a file (%s, %d bytes)", fileHost, sha[:12], len(body)),
		"seed-file-uploaded | uploaded the seed file for " + fileHost,
	}
	if len(rows) != 2 || !containsAll(rows, want) {
		t.Fatalf("audit rows = %q, want %q", rows, want)
	}
}

func containsAll(have, want []string) bool {
	for _, w := range want {
		found := false
		for _, h := range have {
			found = found || h == w
		}
		if !found {
			return false
		}
	}
	return true
}

// The slice 1 review's P2-1: a delete of a file seed still waiting for its
// upload aborts it rather than dropping the record, so the box's rollback
// and the console's finish run, the private store the begin made is torn
// down, and the same --seed-file can be begun again.
func TestDeleteRegionFileSeedReservingAborts(t *testing.T) {
	f := finishFixture(t)
	publishFileFloor(t, f.fx.rel)
	seedReadyBox(t, f.fx, "kass-1", "", seeds.FileSeedProtocol, "v0.27.0", "v0.27.0", "nested", false)
	body, _ := sqliteBytes(t)
	begun := f.beginFile(t, fromHost, body)
	id := begun.Seed.ID
	if store := f.canaryStore(t); store == nil || store.Declared == nil || store.Declared.Seed != id {
		t.Fatalf("canary store = %+v; want the seed's own", store)
	}

	code, out := deleteInstance(t, f, fromHost)
	if code != http.StatusAccepted || out["state"] != "aborting" ||
		out["message"] != "canary.shop.example.com is being deleted. Its hostname is free again once its box has cleaned up, unless other data is stored under it." {
		t.Fatalf("delete = %d %v, want 202 aborting with FS-13", code, out)
	}
	rec, err := f.record(t, fromHost)
	if err != nil {
		t.Fatalf("record after the delete: %v; want it kept, aborted", err)
	}
	requireFileState(t, rec, id, seeds.StateAborted, "")
	if f.canaryStore(t) == nil {
		t.Fatal("the store went before the box rolled back")
	}
	// A second delete before the box's pass answers the same and writes
	// nothing: the record still holds the hostname.
	if code, out := deleteInstance(t, f, fromHost); code != http.StatusAccepted || out["state"] != "aborting" {
		t.Fatalf("second delete = %d %v, want 202 aborting", code, out)
	}
	rec, _ = f.record(t, fromHost)
	requireFileState(t, rec, id, seeds.StateAborted, "")

	// The box rolls back.
	if _, err := provision.SetRecordSeed(context.Background(), f.fx.rel, "bab", fromApp, fromHost, provision.SeedRolledBack(id)); err != nil {
		t.Fatal(err)
	}
	// A delete after the box's pass finishes it: 200, store torn down,
	// record gone.
	if code, out := deleteInstance(t, f, fromHost); code != http.StatusOK || out["result"] != "deleted" {
		t.Fatalf("delete after the rollback = %d %v, want 200", code, out)
	}
	if store := f.canaryStore(t); store != nil {
		t.Fatalf("store after the finish = %+v; want it torn down", store)
	}
	f.requireRecordGone(t, fromHost)
	again := f.beginFile(t, fromHost, body)
	if again.Seed.ID == id {
		t.Fatal("the new seed reused the old id")
	}
}

// A ready file seed takes the ordinary delete, exactly as a ready --from
// seed does.
func TestDeleteRegionFileSeedReadyIsOrdinary(t *testing.T) {
	f := newFileSeedFixture(t)
	body, _ := sqliteBytes(t)
	f.beginFile(t, fileHost, body)
	f.uploaded(t, fileHost, body)
	if code, out := deleteInstance(t, f, fileHost); code != http.StatusOK || out["result"] != "deleted" {
		t.Fatalf("delete = %d %v, want the ordinary 200", code, out)
	}
	f.requireNoRecord(t, fileHost)
}
