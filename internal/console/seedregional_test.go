package console

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/seeds"
)

// A seeded create, an import and a file seed never take over a store
// declared in another region and not yet granted: the seed would declare
// it again with no region, and the member's choice would quietly become
// the deployment's own. Refused before the seed reserves its record, and
// again under the store lock for a declaration that lands in between. The
// declaration, and the backend, are left exactly as they were.

func regionalDeclaration() *objstore.Record {
	return &objstore.Record{Declared: &objstore.Declared{EnvPrefix: "S3", At: time.Now().UTC().Add(-time.Hour), By: "bob@example.com", Region: "eu-west-2"}}
}

func regionalTakeoverRefusal(env string) string {
	return fmt.Sprintf("environment %s has a store declared in eu-west-2. A seeded instance makes its store in this deployment's own region, so choose another host.", env)
}

type seedDoorCase struct {
	fixture func(*testing.T) fromFixture
	host    string
	env     string
	body    string
	// async is the seeded create's copy: the walk runs after a 202, and
	// its refusal is the aborted record's reason.
	async bool
	// keeps is the file seed's under-lock refusal, which keeps its record
	// aborted rather than deleting it.
	keeps bool
}

func seedDoorCases() map[string]seedDoorCase {
	return map[string]seedDoorCase{
		"seeded create": {fixture: func(t *testing.T) fromFixture { return newFromFixture(t, 3) }, host: fromHost, env: "canary", body: fromBody, async: true},
		"import":        {fixture: newImportFixture, host: importHost, env: "old", body: importBody(importHost, importSHA, 10, importAddr)},
		"file seed":     {fixture: newFileSeedFixture, host: importHost, env: "old", body: fileSeedBody(importHost, importSHA, 10), keeps: true},
	}
}

// requireDeclarationKept: env's store record is the planted declaration,
// byte for byte when before is given, and the backend made nothing.
func requireDeclarationKept(t *testing.T, f fromFixture, env string, before []byte) {
	t.Helper()
	raw, _, err := f.fx.rel.Get(context.Background(), objstore.KeyIn("bab", fromApp, env))
	if err != nil {
		t.Fatal(err)
	}
	if before != nil && !bytes.Equal(raw, before) {
		t.Fatalf("store record = %s, want it untouched: %s", raw, before)
	}
	store, _, err := objstore.GetIn(context.Background(), f.fx.rel, "bab", fromApp, env)
	if err != nil || store == nil || store.Declared == nil || store.Declared.Region != "eu-west-2" || store.Declared.By != "bob@example.com" || store.Declared.Seed != "" || store.Grant != nil || store.Provisioned != nil {
		t.Fatalf("store = %+v, %v; want the regional declaration as planted", store, err)
	}
	if len(f.fake.Buckets) != 0 || len(f.fake.Users) != 0 {
		t.Fatalf("backend buckets %v, users %v; want nothing made", f.fake.Buckets, f.fake.Users)
	}
}

func TestSeedRefusesARegionalDeclarationBeforeTheReservation(t *testing.T) {
	for name, c := range seedDoorCases() {
		t.Run(name, func(t *testing.T) {
			f := c.fixture(t)
			enableInstances(t, f.fx, fromApp, fromManifest(true))
			if _, err := objstore.PutIn(context.Background(), f.fx.rel, "bab", fromApp, c.env, regionalDeclaration(), ""); err != nil {
				t.Fatal(err)
			}
			before, _, err := f.fx.rel.Get(context.Background(), objstore.KeyIn("bab", fromApp, c.env))
			if err != nil {
				t.Fatal(err)
			}
			var seen *provision.Record
			f.fx.srv.cfg.Releases = &recordSpy{Store: f.fx.rel, key: provision.RecordKey("bab", fromApp, c.host), seen: &seen}
			code, out := f.create(t, c.body)
			if code != http.StatusConflict || str(t, out, "error") != regionalTakeoverRefusal(c.env) {
				t.Fatalf("= %d %v", code, out)
			}
			if seen != nil {
				t.Fatalf("a record was reserved before the refusal: %+v", seen)
			}
			f.requireNoRecord(t, c.host)
			requireDeclarationKept(t, f, c.env, before)
		})
	}
}

func TestSeedRefusesARegionalDeclarationUnderTheLock(t *testing.T) {
	for name, c := range seedDoorCases() {
		t.Run(name, func(t *testing.T) {
			f := c.fixture(t)
			enableInstances(t, f.fx, fromApp, fromManifest(true))
			f.fx.srv.cfg.Releases = &storeOnRecordWrite{Store: f.fx.rel, key: provision.RecordKey("bab", fromApp, c.host), env: c.env, rec: regionalDeclaration()}
			code, out := f.create(t, c.body)
			want := regionalTakeoverRefusal(c.env)
			switch {
			case c.async:
				if code != http.StatusAccepted {
					t.Fatalf("= %d %v, want the copy begun", code, out)
				}
				f.fx.srv.seedCopies.Wait()
				rec, err := f.record(t, c.host)
				if err != nil {
					t.Fatal(err)
				}
				requireAborted(t, rec, want)
			case c.keeps:
				if code != http.StatusConflict || str(t, out, "error") != want {
					t.Fatalf("= %d %v", code, out)
				}
				rec, err := f.record(t, c.host)
				if err != nil || rec.Seed == nil {
					t.Fatalf("record = %+v, %v; want it kept, aborted", rec, err)
				}
				requireFileState(t, rec, rec.Seed.ID, seeds.StateAborted, want)
			default:
				if code != http.StatusConflict || str(t, out, "error") != want {
					t.Fatalf("= %d %v", code, out)
				}
				f.requireNoRecord(t, c.host)
			}
			requireDeclarationKept(t, f, c.env, nil)
		})
	}
}
