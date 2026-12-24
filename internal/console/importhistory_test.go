package console

import (
	"bytes"
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	boxlayout "github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

func activeImport(t *testing.T) fromFixture {
	t.Helper()
	f := newImportFixture(t)
	const v = "v1.0.0"
	if err := seeds.PublishFloor(t.Context(), f.fx.rel, seeds.Floor{Min: seeds.ImportReuseProtocol, MinRelease: v}); err != nil {
		t.Fatal(err)
	}
	seedReadyBox(t, f.fx, "kass-1", "", seeds.ImportReuseProtocol, v, v, "nested", false)
	forceHostsMode(t, f.fx.srv, provision.HostsModeActive)
	return f
}

func importMark(t *testing.T, f fromFixture) *provision.HostUse {
	t.Helper()
	u, err := readHostMark(t.Context(), f.fx.srv, importHost)
	if err != nil || u == nil {
		t.Fatalf("history: %+v %v", u, err)
	}
	return u
}

func recordLegacyName(t *testing.T, f fromFixture, u provision.HostUse) {
	t.Helper()
	u.Host = importHost
	if ok, err := provision.MarkHostUsed(t.Context(), f.fx.rel, u); err != nil || !ok {
		t.Fatalf("legacy mark: %v %v", ok, err)
	}
}

func releaseBody() string {
	return strings.Replace(importBody(importHost, importSHA, 4096, importAddr), `"import":{`, `"import":{"release_for":"ticket:OPS-42",`, 1)
}

// Drive the HTTP doors and actual snapshot store. The box's rollback,
// swap and first replication acknowledgements are the only simulated steps.
func TestImportHistoryAbortRetryCommit(t *testing.T) {
	lifetimesFor(t, func(t *testing.T, on func(*testing.T, markCase)) {
		f := activeImport(t)
		on(t, markCase{fx: f.fx})
		body, sha := sqliteBytes(t)
		first := f.begun(t, importHost, body)
		if u := importMark(t, f); u.Import == nil || u.Import.ID != first.Seed.ID || u.Import.RolledBack {
			t.Fatalf("first mark: %+v", u)
		}
		requireImportState(t, f.uploaded(t, importHost, body), first.Seed.ID, seeds.StateUploaded, "")
		if code, out := postImport(t, f, importHost, "abort"); code != 200 || out["state"] != "aborted" {
			t.Fatalf("abort: %d %v", code, out)
		}
		if code, _ := beginImport(t, f, importHost, sha, int64(len(body))); code != 409 {
			t.Fatalf("early retry: %d", code)
		}
		f.setSeed(t, provision.SeedRolledBack(first.Seed.ID))
		if code, out := postImport(t, f, importHost, "abort"); code != 200 || out["state"] != "rolled-back" {
			t.Fatalf("finish: %d %v", code, out)
		}
		f.requireRecordGone(t, importHost)
		if !importMark(t, f).Import.RolledBack {
			t.Fatal("missing rollback evidence")
		}
		for _, input := range []string{
			`{"host":"` + importHost + `"}`,
			importBody(importHost, importSHA, int64(len(body)), importAddr),
			importBody(importHost, sha, int64(len(body)), "127.0.0.1:8800"),
		} {
			if code, out := f.create(t, input); code != 409 {
				t.Fatalf("other create: %d %v", code, out)
			}
		}
		retry := f.begun(t, importHost, body)
		id := retry.Seed.ID
		if u := importMark(t, f); id == first.Seed.ID || u.Import.ID != id || u.Import.RolledBack {
			t.Fatalf("retry: %+v", u)
		}
		if err := f.fx.srv.noteImportRollback(t.Context(), first.Host, first.Seed.ID); err != nil || importMark(t, f).Import.RolledBack {
			t.Fatal("stale rollback changed the new mark", err)
		}
		requireImportState(t, f.uploaded(t, importHost, body), id, seeds.StateUploaded, "")
		if code, out := postImport(t, f, importHost, "stopped"); code != 200 {
			t.Fatalf("stopped: %d %v", code, out)
		}
		f.setSeed(t, provision.SeedSwapped(id))
		f.setSeed(t, provision.SeedPlace(id))
		if code, out := postImport(t, f, importHost, "commit"); code != 200 || out["state"] != "committed" {
			t.Fatalf("commit: %d %v", code, out)
		}
		if err := f.data.Delete(t.Context(), seeds.SnapshotKey(importHost, id)); err != nil {
			t.Fatal(err)
		}
		if code, out := deleteInstance(t, f, importHost); code != 200 {
			t.Fatalf("delete: %d %v", code, out)
		}
		if code, out := beginImport(t, f, importHost, sha, int64(len(body))); code != 409 {
			t.Fatalf("replayed committed import: %d %v", code, out)
		}
	})
}

func TestImportHistoryRelease(t *testing.T) {
	for _, old := range []provision.HostUse{
		{Kind: "inventory", Source: "box:one"},
		{Kind: "instance", Source: "create", Account: "bab", App: fromApp},
		{Kind: "instance", Source: "create", Account: "other", App: fromApp},
	} {
		t.Run(old.Kind+old.Account, func(t *testing.T) {
			f := activeImport(t)
			recordLegacyName(t, f, old)
			if code, _ := beginImport(t, f, importHost, importSHA, 4096); code != 409 {
				t.Fatalf("no release: %d", code)
			}
			if code, _ := f.create(t, releaseBody()); code != 404 {
				t.Fatalf("member release: %d", code)
			}
			f.fx.srv.cfg.SystemOperators = []string{"alice@keymail.dev"}
			if code, _ := f.create(t, strings.Replace(releaseBody(), "ticket:OPS-42", " ", 1)); code != 400 {
				t.Fatalf("blank evidence: %d", code)
			}
			code, out := f.create(t, releaseBody())
			if old.Account == "other" {
				if code != 409 {
					t.Fatalf("different owner: %d %v", code, out)
				}
				return
			}
			rec, _ := f.requireBegun(t, code, out, importHost)
			u := importMark(t, f)
			if u.Kind != old.Kind || u.Source != old.Source || u.Account != old.Account || u.Import == nil || u.Import.ID != rec.Seed.ID || u.Import.Evidence != "ticket:OPS-42" || u.Import.ReleasedBy != rec.Seed.By || u.Import.ReleasedAt == nil {
				t.Fatalf("release: %+v %+v", u, u.Import)
			}
			if code, out := deleteInstance(t, f, importHost); code != 200 {
				t.Fatalf("rollback: %d %v", code, out)
			}
			if code, _ := f.create(t, releaseBody()); code != 409 {
				t.Fatal("reused a release")
			}
			if code, _ := f.create(t, `{"host":"`+importHost+`"}`); code != 409 {
				t.Fatal("ordinary create accepted")
			}
			f.fx.srv.cfg.SystemOperators = nil
			if code, out := beginImport(t, f, importHost, importSHA, 4096); code != 201 {
				t.Fatalf("retry: %d %v", code, out)
			}
		})
	}
}

type unreadableImportData struct{ release.Store }

func (unreadableImportData) ListPage(context.Context, string, string, int) ([]string, error) {
	return nil, errors.New("listing failed")
}

func TestImportHistoryChecksBothPaths(t *testing.T) {
	for _, path := range []string{"release", "retry"} {
		t.Run(path, func(t *testing.T) {
			f := activeImport(t)
			input := importBody(importHost, importSHA, 4096, importAddr)
			if path == "release" {
				f.fx.srv.cfg.SystemOperators = []string{"alice@keymail.dev"}
				recordLegacyName(t, f, provision.HostUse{Kind: "inventory", Source: "box:one"})
				input = releaseBody()
			} else {
				code, out := f.create(t, input)
				f.requireBegun(t, code, out, importHost)
				if code, _ := deleteInstance(t, f, importHost); code != 200 {
					t.Fatal(code)
				}
			}
			key := provision.HostsUsedKey(importHost)
			_, etag, _ := f.fx.rel.Get(t.Context(), key)
			refuse := func(want int) {
				t.Helper()
				if code, out := f.create(t, input); code != want {
					t.Fatalf("got %d %v want %d", code, out, want)
				}
				f.requireRecordGone(t, importHost)
				if _, now, err := f.fx.rel.Get(t.Context(), key); err != nil || now != etag {
					t.Fatal("history changed on refusal", err)
				}
			}
			for _, k := range []string{"instances/@/0000/db.ltx", "instances/@/g-old/head.json", "instances/@/files/manifest.json", "instances/@/files/key.sealed", "instances/@/unknown", "moves/@/staged", "moves/@offline/@/op/files.sealed", "seeds/@/old/snapshot.db"} {
				k = strings.Replace(k, "@/", importHost+"/", 1)
				if _, err := f.data.Put(t.Context(), k, []byte("held"), ""); err != nil {
					t.Fatal(err)
				}
				refuse(http.StatusConflict)
				if err := f.data.Delete(t.Context(), k); err != nil {
					t.Fatal(err)
				}
			}
			f.fx.srv.cfg.SeedData = unreadableImportData{f.data}
			refuse(http.StatusServiceUnavailable)
			f.fx.srv.cfg.SeedData = f.data
			if _, err := f.data.Put(t.Context(), "instances/"+importHost+"x/other", []byte("held"), ""); err != nil {
				t.Fatal(err)
			}
			if code, out := f.create(t, input); code != 201 {
				t.Fatalf("clean: %d %v", code, out)
			}
		})
	}
}

// Exercise the real record, registry, route swap and journal across the
// console/box boundary. An unknown file appears after the operator release.
// The box must leave it and the legacy route intact, even on abort.
func TestImportHistoryE2EReleaseAndSwap(t *testing.T) {
	f := activeImport(t)
	f.fx.srv.cfg.SystemOperators = []string{"alice@keymail.dev"}
	recordLegacyName(t, f, provision.HostUse{Kind: "inventory", Source: "box:kass-1"})
	box := newLtBox(t)
	legacy := registry.Route{Host: importHost, Kind: "service", Addr: importAddr, App: fromApp, Account: "bab", Channel: "stable", Status: "ready"}
	if err := box.reg.Upsert(legacy); err != nil {
		t.Fatal(err)
	}
	cfg := provision.ReconcileConfig{DataDir: box.dd, Layout: func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil },
		Seeds: &provision.SeedHooks{Data: f.data, EnvBefore: activator.SeedEnvBefore,
			CheckImport: func(ctx context.Context, dir, host, id string) (bool, error) {
				if clear, err := provision.ImportStorageClear(ctx, f.data, "instances", host, id); err != nil || !clear {
					return false, err
				}
				return boxlayout.ImportPathsClear(dir, host)
			}}}
	pass := func() *registry.Route {
		t.Helper()
		if err := provision.Reconcile(t.Context(), f.fx.rel, box.reg, cfg); err != nil {
			t.Fatal(err)
		}
		rt, err := box.reg.Get(importHost)
		if err != nil || rt == nil {
			t.Fatal("route gone", err)
		}
		return rt
	}
	body, sha := sqliteBytes(t)
	begin := func(release bool) string {
		t.Helper()
		input := importBody(importHost, sha, int64(len(body)), importAddr)
		if release {
			input = strings.Replace(input, `"import":{`, `"import":{"release_for":"ticket:OPS-42",`, 1)
		}
		code, out := f.create(t, input)
		rec, _ := f.requireBegun(t, code, out, importHost)
		requireImportState(t, f.uploaded(t, importHost, body), rec.Seed.ID, seeds.StateUploaded, "")
		if code, out := postImport(t, f, importHost, "stopped"); code != 200 {
			t.Fatalf("stopped: %d %v", code, out)
		}
		return rec.Seed.ID
	}
	begin(true)
	dir := filepath.Dir(provision.NestedDBPath(box.dd, importHost))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "unknown")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if rt := pass(); rt.Addr != importAddr || rt.ImportGate != "" {
		t.Fatal("replaced route over unknown files")
	}
	if rec, err := f.record(t, importHost); err != nil || rec.Seed.State != seeds.StateRefused {
		t.Fatalf("expected refusal: %+v %v", rec, err)
	}
	if code, out := postImport(t, f, importHost, "abort"); code != 200 {
		t.Fatalf("abort: %d %v", code, out)
	}
	pass()
	if code, out := postImport(t, f, importHost, "abort"); code != 200 || out["state"] != "rolled-back" {
		t.Fatalf("finish: %d %v", code, out)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "keep" {
		t.Fatal("lost file", err)
	}
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	id := begin(false)
	if rt := pass(); rt.Addr != "" || rt.ImportGate == "" {
		t.Fatal("clean import did not swap")
	}
	if j, err := box.reg.ImportJournal(importHost); err != nil || j == nil || j.SeedID != id {
		t.Fatal("missing journal", err)
	}
	f.setSeed(t, provision.SeedPlace(id))
	if code, out := postImport(t, f, importHost, "commit"); code != 200 {
		t.Fatalf("commit: %d %v", code, out)
	}
	if rt := pass(); rt.ImportGate != "" || rt.Addr != "" || !rt.Provisioned {
		t.Fatal("did not commit")
	}
}

func TestImportHistoryRequiresNewBoxProtocol(t *testing.T) {
	f := newImportFixture(t)
	forceHostsMode(t, f.fx.srv, provision.HostsModeActive)
	f.fx.srv.cfg.SystemOperators = []string{"alice@keymail.dev"}
	recordLegacyName(t, f, provision.HostUse{Kind: "inventory", Source: "box:kass-1"})
	if code, out := f.create(t, releaseBody()); code != 409 || !strings.Contains(str(t, out, "error"), "protocol 5") {
		t.Fatalf("old protocol: %d %v", code, out)
	}
	if importMark(t, f).Import != nil {
		t.Fatal("consumed release before the floor")
	}
}

// Both imports are committed in the home region after an abort. The same
// covered UK destination is safe only for the name that was fresh.
func TestImportHistoryMoveAfterRetry(t *testing.T) {
	for _, tc := range []struct {
		name     string
		released bool
	}{
		{"operator release", true},
		{"fresh name", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := activeImport(t)
			putSeedEdges(t, f.fx, "uk-box", ukEdges)
			putSeedHeartbeat(t, f.fx, "uk-box", "nested", false, time.Now())
			forceHostsMode(t, f.fx.srv, provision.HostsModeActive)
			body, sha := sqliteBytes(t)
			input := importBody(importHost, sha, int64(len(body)), importAddr)
			if tc.released {
				recordLegacyName(t, f, provision.HostUse{Kind: "inventory", Source: "box:kass-1"})
				f.fx.srv.cfg.SystemOperators = []string{"alice@keymail.dev"}
				input = strings.Replace(input, `"import":{`, `"import":{"release_for":"ticket:OPS-42",`, 1)
			}
			code, out := f.create(t, input)
			first, _ := f.requireBegun(t, code, out, importHost)
			if code, out := postImport(t, f, importHost, "abort"); code != 200 {
				t.Fatalf("abort: %d %v", code, out)
			}
			f.setSeed(t, provision.SeedRolledBack(first.Seed.ID))
			if code, out := postImport(t, f, importHost, "abort"); code != 200 || out["state"] != "rolled-back" {
				t.Fatalf("finish: %d %v", code, out)
			}
			f.fx.srv.cfg.SystemOperators = nil
			id := f.begun(t, importHost, body).Seed.ID
			requireImportState(t, f.uploaded(t, importHost, body), id, seeds.StateUploaded, "")
			if code, out := postImport(t, f, importHost, "stopped"); code != 200 {
				t.Fatalf("stopped: %d %v", code, out)
			}
			f.setSeed(t, provision.SeedSwapped(id))
			f.setSeed(t, provision.SeedPlace(id))
			if code, out := postImport(t, f, importHost, "commit"); code != 200 {
				t.Fatalf("commit: %d %v", code, out)
			}
			if got := importMark(t, f).Import.Evidence != ""; got != tc.released {
				t.Fatalf("release evidence after retry = %t", got)
			}
			rec, err := f.record(t, importHost)
			if err != nil {
				t.Fatal(err)
			}
			// The rule every door that starts a move asks first.
			ref := f.fx.srv.moveTransferRefusal(context.Background(), "test", rec, "uk")
			if tc.released {
				if ref == nil || ref.status != http.StatusConflict || !strings.Contains(ref.msg, "home region only") {
					t.Fatalf("move to uk of a released name: %+v, want the 409 naming the home region", ref)
				}
			} else if ref != nil {
				t.Fatalf("move to uk of a fresh name was refused: %+v", ref)
			}
		})
	}
}

func TestImportHistoryFailedRecordWrite(t *testing.T) {
	f := activeImport(t)
	fail := &failOnceOn{Store: f.fx.rel, key: provision.RecordKey("bab", fromApp, importHost)}
	fail.armed.Store(true)
	f.fx.srv.cfg.Releases = fail
	if code, out := beginImport(t, f, importHost, importSHA, 4096); code != http.StatusBadGateway {
		t.Fatalf("first begin: %d %v", code, out)
	}
	f.requireNoRecord(t, importHost)
	first := importMark(t, f).Import
	if first == nil || !first.RolledBack {
		t.Fatalf("missing rollback: %+v", first)
	}
	code, out := beginImport(t, f, importHost, importSHA, 4096)
	retry, _ := f.requireBegun(t, code, out, importHost)
	if retry.Seed.ID == first.ID || importMark(t, f).Import.RolledBack {
		t.Fatal("failed attempt still owns the binding")
	}
}

func TestImportHistoryReleaseAfterSourceChanged(t *testing.T) {
	f := activeImport(t)
	f.fx.srv.cfg.SystemOperators = []string{"alice@keymail.dev"}
	recordLegacyName(t, f, provision.HostUse{Kind: "inventory", Source: "box:kass-1"})
	code, out := f.create(t, releaseBody())
	first, _ := f.requireBegun(t, code, out, importHost)
	if code, out := deleteInstance(t, f, importHost); code != 200 {
		t.Fatalf("rollback: %d %v", code, out)
	}
	changed := strings.Repeat("b", 64)
	if code, _ := beginImport(t, f, importHost, changed, 4096); code != 409 {
		t.Fatalf("changed snapshot accepted without release: %d", code)
	}
	input := strings.Replace(strings.Replace(releaseBody(), importSHA, changed, 1), "OPS-42", "OPS-43", 1)
	f.fx.srv.cfg.SystemOperators = nil
	if code, _ := f.create(t, input); code != 404 {
		t.Fatalf("member release: %d", code)
	}
	f.fx.srv.cfg.SystemOperators = []string{"alice@keymail.dev"}
	const key = "instances/" + importHost + "/files/0/private-object"
	if _, err := f.data.Put(t.Context(), key, []byte("held"), ""); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	before := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(before)
	code, out = f.create(t, input)
	if code != 409 || !strings.Contains(str(t, out, "error"), "Could not release") || !strings.Contains(logs.String(), "refused (home storage)") {
		t.Fatalf("release with leftovers: %d %v", code, out)
	}
	if strings.Contains(logs.String(), "private-object") || strings.Contains(logs.String(), "OPS-43") {
		t.Fatal("refusal exposed object or evidence reference")
	}
	if prev := importMark(t, f).Import; prev.ID != first.Seed.ID || !prev.RolledBack || prev.Evidence != "ticket:OPS-42" {
		t.Fatalf("lost previous binding: %+v", prev)
	}
	if err := f.data.Delete(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	code, out = f.create(t, input)
	rec, _ := f.requireBegun(t, code, out, importHost)
	if u := importMark(t, f).Import; u.ID != rec.Seed.ID || u.Evidence != "ticket:OPS-43" || u.RolledBack || rec.Seed.SHA256 != changed {
		t.Fatalf("bad new binding: %+v", u)
	}
}
