package console

// The platform-host door (apiplatformhost.go, platform accounts spec §6.3):
// a Publish credential gives a static app its first host. The door writes
// nothing of its own (Astra r1-4): every write is the instance-create
// handler's, so a refused request leaves the manifest, the audit trail and
// the serial as they were.

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/svcrole"
)

// platformHostFixture is the ops account with a platform apps domain and a
// fresh app, site, that has no instances manifest and no records.
func platformHostFixture(t *testing.T) *consoleFixture {
	t.Helper()
	fx := newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	if _, err := fx.st.CreateAppIn(OpsAccountID, "site", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	return fx
}

func platformHostURL(fx *consoleFixture, app string) string {
	return fx.ts.URL + "/api/cli/apps/" + fx.sqid + "/" + app + "/platform-host"
}

func platformHostOf(fx *consoleFixture, app string) string {
	return app + "." + fx.sqid + ".oncarlos.test"
}

// manifestAbsent reports whether app has no instances manifest.
func manifestAbsent(t *testing.T, fx *consoleFixture, app string) bool {
	t.Helper()
	_, err := provision.GetManifest(context.Background(), fx.rel, fx.sqid, app)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read the manifest: %v", err)
	}
	return errors.Is(err, os.ErrNotExist)
}

func TestPublishCredentialListsInstances(t *testing.T) {
	fx := platformHostFixture(t)
	tok := serviceToken(t, fx.st, OpsAccountID, "ci", "", svcrole.Publish)
	status, _, out := rawReq(t, http.MethodGet, instancesURL(fx, fx.sqid, "site"), tok, "")
	if status != http.StatusOK {
		t.Fatalf("publish lists instances = %d %s, want 200", status, out)
	}
}

func TestPlatformHostDoorMintsTheAppsStaticHost(t *testing.T) {
	fx := platformHostFixture(t)
	tok := serviceToken(t, fx.st, OpsAccountID, "ci", "", svcrole.Publish)
	status, _, out := rawReq(t, http.MethodPost, platformHostURL(fx, "site"), tok, `{"channel":"edge","message":"first host"}`)
	if status != http.StatusCreated {
		t.Fatalf("platform-host = %d %s, want 201", status, out)
	}
	host := platformHostOf(fx, "site")
	var reply provision.Record
	if err := json.Unmarshal([]byte(out), &reply); err != nil {
		t.Fatal(err)
	}
	if reply.Host != host || reply.Kind != "static" || reply.Channel != "edge" {
		t.Fatalf("reply = %+v, want the create door's record for %s, static on edge", reply, host)
	}
	rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "site", host)
	if err != nil {
		t.Fatalf("record: %v", err)
	}
	if rec.Kind != "static" || rec.Channel != "edge" || rec.Host != host {
		t.Fatalf("record = %+v, want static at %s on edge", rec, host)
	}
	if !manifestAbsent(t, fx, "site") {
		t.Fatal("the door wrote an instances manifest; it must write none (Astra r1-4)")
	}
}

// The reconcile.go contract the door stands on: a record whose app has no
// instances manifest is served all the same ("the manifest only governs the
// API door").
func TestPlatformHostRecordServesWithoutAManifest(t *testing.T) {
	fx := platformHostFixture(t)
	tok := serviceToken(t, fx.st, OpsAccountID, "ci", "", svcrole.Publish)
	if status, _, out := rawReq(t, http.MethodPost, platformHostURL(fx, "site"), tok, `{"channel":"edge"}`); status != http.StatusCreated {
		t.Fatalf("platform-host = %d %s", status, out)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := provision.Reconcile(context.Background(), fx.rel, reg,
		provision.ReconcileConfig{DataDir: t.TempDir()}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	host := platformHostOf(fx, "site")
	got, err := reg.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("the record never became a route: a manifest-less record must still serve")
	}
	if got.Kind != "static" || got.Channel != "edge" || got.App != "site" || got.Account != fx.sqid {
		t.Fatalf("route = %+v, want site's static route on edge", *got)
	}
	if !manifestAbsent(t, fx, "site") {
		t.Fatal("an instances manifest appeared")
	}
}

func TestPlatformHostDoorLeavesAnExistingManifestAlone(t *testing.T) {
	fx := platformHostFixture(t)
	m := provision.Manifest{Schema: 1, App: "site", Domain: fx.sqid + ".oncarlos.test", Channel: "beta"}
	if err := provision.PutManifest(context.Background(), fx.rel, fx.sqid, "site", m); err != nil {
		t.Fatal(err)
	}
	key := provision.ManifestKey(fx.sqid, "site")
	before, etagBefore, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	tok := serviceToken(t, fx.st, OpsAccountID, "ci", "", svcrole.Publish)
	if status, _, out := rawReq(t, http.MethodPost, platformHostURL(fx, "site"), tok, `{"channel":"edge"}`); status != http.StatusCreated {
		t.Fatalf("platform-host = %d %s", status, out)
	}
	after, etagAfter, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) || etagAfter != etagBefore {
		t.Fatalf("the manifest changed:\n before %s (%s)\n after  %s (%s)", before, etagBefore, after, etagAfter)
	}
	rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "site", platformHostOf(fx, "site"))
	if err != nil || rec.Channel != "edge" || rec.Kind != "static" {
		t.Fatalf("record = %+v, %v; want static on the channel sent", rec, err)
	}
}

func TestPlatformHostDoorRoles(t *testing.T) {
	for _, tc := range []struct {
		role svcrole.Role
		want int
	}{
		{svcrole.Publish, http.StatusCreated},
		{svcrole.Admin, http.StatusCreated},
		{svcrole.Deploy, http.StatusForbidden},
		{svcrole.Instance, http.StatusForbidden},
		{svcrole.Operate, http.StatusForbidden},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			fx := platformHostFixture(t)
			var tok string
			switch tc.role {
			case svcrole.Deploy:
				var err error
				tok, err = fx.st.NewServicePrincipalScoped(OpsAccountID, "ci", "site", svcrole.Deploy, []string{"edge"}, nil, "paul@keymail.dev", time.Now())
				if err != nil {
					t.Fatal(err)
				}
			case svcrole.Instance:
				tok = serviceToken(t, fx.st, OpsAccountID, "ci", "site", tc.role)
			default:
				tok = serviceToken(t, fx.st, OpsAccountID, "ci", "", tc.role)
			}
			status, _, out := rawReq(t, http.MethodPost, platformHostURL(fx, "site"), tok, `{"channel":"edge"}`)
			if status != tc.want || (tc.want == http.StatusForbidden && !strings.Contains(out, "this door needs one of")) {
				t.Fatalf("%s at platform-host = %d %s, want %d", tc.role, status, out, tc.want)
			}
			_, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "site", platformHostOf(fx, "site"))
			if wrote := err == nil; wrote != (tc.want == http.StatusCreated) {
				t.Fatalf("%s: record written = %v, want %v", tc.role, wrote, tc.want == http.StatusCreated)
			}
		})
	}
}

// platformHostState is what a refused request must leave as it was: the
// manifest's absence, the app's audit rows and control/serial.
type platformHostState struct {
	manifestAbsent bool
	events         []Event
	serial, etag   string
}

func platformHostSnapshot(t *testing.T, fx *consoleFixture) platformHostState {
	t.Helper()
	events, err := fx.st.EventsContext(context.Background(), OpsAccountID, "site", 1000)
	if err != nil {
		t.Fatal(err)
	}
	st := platformHostState{manifestAbsent: manifestAbsent(t, fx, "site"), events: events}
	b, etag, err := fx.rel.Get(context.Background(), "control/serial")
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		t.Fatal(err)
	default:
		st.serial, st.etag = string(b), etag
	}
	return st
}

func TestPlatformHostDoorRefusalsWriteNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, fx *consoleFixture)
		body  string
		want  int
		msg   string // a substring of the refusal
	}{
		{name: "control plane", want: http.StatusForbidden, msg: "site is the control plane", body: `{"channel":"edge"}`,
			setup: func(t *testing.T, fx *consoleFixture) {
				if err := fx.st.SetAppControlPlane(OpsAccountID, "site", true); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "bad channel", want: http.StatusBadRequest, msg: "invalid channel name", body: `{"channel":"Not A Channel"}`},
		{name: "no channel", want: http.StatusBadRequest, msg: "invalid channel name", body: `{}`},
		{name: "a field it does not take", want: http.StatusBadRequest, msg: `unknown field \"host\"`, body: `{"channel":"edge","host":"other.bab.oncarlos.test"}`},
		{name: "channel head not static", want: http.StatusUnprocessableEntity, msg: "channel edge serves v1, which isn’t a static site", body: `{"channel":"edge"}`,
			setup: func(t *testing.T, fx *consoleFixture) {
				shipVersion(t, fx, "site", "v1")
				seedChannel(t, fx, "site", "edge", "v1")
			}},
		{name: "running things cap", want: http.StatusConflict, msg: `"code":"cap"`, body: `{"channel":"edge"}`,
			setup: func(t *testing.T, fx *consoleFixture) {
				// The app's first instance comes with it, so this is its second.
				capsInstance(t, fx, atRunningCap(t, fx, 3), "site", "first.example.com")
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := platformHostFixture(t)
			if tc.setup != nil {
				tc.setup(t, fx)
			}
			tok := serviceToken(t, fx.st, OpsAccountID, "ci", "", svcrole.Publish)
			before := platformHostSnapshot(t, fx)
			if !before.manifestAbsent {
				t.Fatal("setup wrote a manifest")
			}
			status, _, out := rawReq(t, http.MethodPost, platformHostURL(fx, "site"), tok, tc.body)
			if status != tc.want || !strings.Contains(out, tc.msg) {
				t.Fatalf("platform-host = %d %s, want %d with %s", status, out, tc.want, tc.msg)
			}
			after := platformHostSnapshot(t, fx)
			if !after.manifestAbsent {
				t.Error("a refused request wrote an instances manifest")
			}
			if !reflect.DeepEqual(after.events, before.events) {
				t.Errorf("a refused request wrote audit rows:\n before %+v\n after  %+v", before.events, after.events)
			}
			if after.serial != before.serial || after.etag != before.etag {
				t.Errorf("a refused request bumped control/serial: %q (%s) -> %q (%s)", before.serial, before.etag, after.serial, after.etag)
			}
			if _, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "site", platformHostOf(fx, "site")); err == nil {
				t.Error("a refused request wrote a record")
			}
		})
	}
}

// TestDefaultManifestKeyIsReadOnlyByInstanceManifest: the in-memory default
// manifest is admission for one request, so exactly two places may touch
// its key: apiplatformhost.go, which declares it and sets it
// (withDefaultManifest, called only by handleAPIPlatformHost), and
// instanceManifest, which reads it. Any other reader would let the absent
// manifest's stand-in govern something it was never checked for.
func TestDefaultManifestKeyIsReadOnlyByInstanceManifest(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var keyAt, setterAt []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			where := f + ":<top level>"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				where = f + ":" + fn.Name.Name
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok {
					return true
				}
				switch id.Name {
				case "defaultManifestKey":
					if !slices.Contains(keyAt, where) {
						keyAt = append(keyAt, where)
					}
				case "withDefaultManifest":
					if !slices.Contains(setterAt, where) {
						setterAt = append(setterAt, where)
					}
				}
				return true
			})
		}
	}
	slices.Sort(keyAt)
	slices.Sort(setterAt)
	wantKey := []string{"apiinstances.go:instanceManifest", "apiplatformhost.go:<top level>", "apiplatformhost.go:withDefaultManifest"}
	if !reflect.DeepEqual(keyAt, wantKey) {
		t.Errorf("defaultManifestKey appears in %q, want only %q", keyAt, wantKey)
	}
	wantSetter := []string{"apiplatformhost.go:handleAPIPlatformHost", "apiplatformhost.go:withDefaultManifest"}
	if !reflect.DeepEqual(setterAt, wantSetter) {
		t.Errorf("withDefaultManifest appears in %q, want only its declaration and handleAPIPlatformHost: %q", setterAt, wantSetter)
	}
}

// TestPlatformHostDefaultIsBoundToTheAppItWasReadFrom (Astra r1 on Task 12):
// the door reads the manifest and the app's row with no lock, so the app
// can be trashed, purged and recreated under the same name before the
// create runs. The default manifest belongs to the incarnation the door
// admitted, so the create is refused with the family's 404 and writes
// nothing: no record, no manifest, no audit row, no serial bump.
func TestPlatformHostDefaultIsBoundToTheAppItWasReadFrom(t *testing.T) {
	fx := platformHostFixture(t)
	tok := serviceToken(t, fx.st, OpsAccountID, "ci", "", svcrole.Publish)
	var before platformHostState
	fx.srv.platformHostBeforeCreate = func() {
		if err := fx.st.TrashAppRow(OpsAccountID, "site", time.Now()); err != nil {
			t.Error(err)
		}
		if err := fx.st.PurgeAppRow(OpsAccountID, "site"); err != nil {
			t.Error(err)
		}
		if _, err := fx.st.CreateAppIn(OpsAccountID, "site", "paul@keymail.dev", time.Now()); err != nil {
			t.Error(err)
		}
		before = platformHostSnapshot(t, fx)
	}
	status, _, out := rawReq(t, http.MethodPost, platformHostURL(fx, "site"), tok, `{"channel":"edge"}`)
	if status != http.StatusNotFound || out != "404 page not found\n" {
		t.Fatalf("platform-host across a recreate = %d %q, want the stdlib 404", status, out)
	}
	after := platformHostSnapshot(t, fx)
	if !after.manifestAbsent {
		t.Error("a manifest was written")
	}
	if !reflect.DeepEqual(after.events, before.events) {
		t.Errorf("audit rows written:\n before %+v\n after  %+v", before.events, after.events)
	}
	if after.serial != before.serial || after.etag != before.etag {
		t.Errorf("control/serial bumped: %q (%s) -> %q (%s)", before.serial, before.etag, after.serial, after.etag)
	}
	if _, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "site", platformHostOf(fx, "site")); err == nil {
		t.Error("a record was written for the recreated app")
	}
}

// TestPlatformHostBindsABornHAAppsPoolAndRegion (Fable r1 on Task 12): a
// born-HA app with no manifest takes its pool and region from its row,
// in memory (readEnableManifest, haManifestBinding), and the static record
// the door's create writes carries them. The world's HA region is the home,
// the region a static create naming none lands in.
func TestPlatformHostBindsABornHAAppsPoolAndRegion(t *testing.T) {
	w := haEnableWorld(t, "ie", nil)
	w.haApp(t, "haapp", "")
	tok := serviceToken(t, w.st, OpsAccountID, "ci", "", svcrole.Publish)
	u := w.ts.URL + "/api/cli/apps/bab/haapp/platform-host"
	if code, _, out := rawReq(t, http.MethodPost, u, tok, `{"channel":"edge"}`); code != http.StatusCreated {
		t.Fatalf("platform-host = %d %s, want 201", code, out)
	}
	host := haEnableHost("haapp")
	rec, err := provision.GetRecord(context.Background(), w.evidence, "bab", "haapp", host)
	if err != nil || rec.Kind != "static" || rec.Pool != "ha" || rec.Region != "" || rec.Channel != "edge" {
		t.Fatalf("record = %+v %v, want static in pool ha at the home region on edge", rec, err)
	}
	if m, _ := w.manifestOf(t, "haapp"); m != nil {
		t.Fatalf("a manifest was written: %+v", m)
	}
}
