package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// TestMoveOfflineAgainstTheRealDoors drives `carlos move offline start` and
// `status` through moveMain against a real console.Server: the stub tests
// type the status view by hand, and this one ties the CLI's view structs to
// the JSON the console writes (next, waiting, failed, items, reports, left).
// The boxes are played by reports written where the real boxes write them.
func TestMoveOfflineAgainstTheRealDoors(t *testing.T) {
	const (
		host = "acme.shop.example.com"
		addr = "paul@keymail.dev"
	)
	tmp := t.TempDir()
	rel := release.NewDirStore(filepath.Join(tmp, "store"))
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
	if err := cst.SetOperator(addr, true); err != nil {
		t.Fatal(err)
	}
	secrets, err := ecdh.P256().NewPrivateKey(bytes.Repeat([]byte{1}, 32))
	if err != nil {
		t.Fatal(err)
	}
	fp := appconfig.KeyFingerprint(secrets.PublicKey())

	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	srv, err = console.NewServer(console.Config{
		Origin:     ts.URL,
		Keymail:    "http://keymail.invalid",
		Registry:   filepath.Join(tmp, "registry.db"),
		Releases:   rel,
		ReleasePub: pub,
		Key:        priv,
		AppScheme:  "http",
		SecretsPub: base64.StdEncoding.EncodeToString(secrets.PublicKey().Bytes()),
	}, cst)
	if err != nil {
		t.Fatal(err)
	}
	if err := cst.AddMember(console.OpsAccountID, addr, console.RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "shop", addr, time.Now()); err != nil {
		t.Fatal(err)
	}
	token, _ := e2eDeviceLogin(t, ts.URL, cst, addr, "offline@laptop")
	ctx := context.Background()

	// A hibernating instance in ie, and the two regions' boxes published.
	if err := provision.PutManifest(ctx, rel, release.OpsAccount, "shop",
		provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/cli/apps/"+release.OpsAccount+"/shop/instances",
		strings.NewReader(`{"host":"`+host+`","region":"ie"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("create the instance = %d", res.StatusCode)
	}
	for _, b := range []struct{ box, placement, aws, bucket string }{
		{"ie-box", "ie", "eu-west-1", "data-ie"},
		{"uk-box", "uk", "eu-west-2", "data-uk"},
	} {
		body, _ := json.Marshal(map[string]any{
			"v": 1, "box": b.box, "box_id": b.box, "eip": "1.2.3.4", "region": b.aws, "placement": b.placement,
			"data_bucket": b.bucket, "hibernation_configured": true, "serves_shared_pool": true,
			"accepts_inbound": true, "secrets_key_fp": fp,
			"capabilities": []string{"region-ha-1", "offline-move-1"}, "hosts": map[string]any{},
		})
		if _, err := rel.Put(ctx, "control/edges/"+b.box+".json", body, ""); err != nil {
			t.Fatal(err)
		}
		if err := status.WriteBox(ctx, rel, status.Box{Label: b.box, GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{}}); err != nil {
			t.Fatal(err)
		}
	}

	run := func(c context.Context, args ...string) (int, string) {
		var out bytes.Buffer
		deps := moveDeps{
			session: func(string) (*apiSession, error) {
				return &apiSession{c: newConsoleClient(ts.URL, token), console: ts.URL, address: addr}, nil
			},
			euid: func() int { return 1000 },
			poll: 20 * time.Millisecond,
		}
		args = append(append([]string{"offline"}, args...), "--host", host, "--account", release.OpsAccount, "--app", "shop")
		code := moveMain(c, args, &out, deps)
		return code, out.String()
	}
	put := func(id, box, role, phase string, edit func(*moves.OfflineReport)) {
		t.Helper()
		r := moves.OfflineReport{V: moves.OfflineReportVersion, Op: id, Host: host, Box: box, Role: role, Phase: phase,
			At: time.Now().UTC(), Held: true, Fenced: true, Quiesced: true}
		if edit != nil {
			edit(&r)
		}
		body, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		key := moves.OfflineReportKey(host, id, role, box)
		_, etag, _ := rel.Get(ctx, key)
		if _, err := rel.Put(ctx, key, body, etag); err != nil {
			t.Fatal(err)
		}
	}

	// start waits for the source box; it runs on while the test plays it.
	ctxStart, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	type result struct {
		code int
		out  string
	}
	started := make(chan result, 1)
	go func() {
		code, out := run(ctxStart, "start", "--to", "uk")
		started <- result{code, out}
	}()
	var id string
	for deadline := time.Now().Add(20 * time.Second); id == "" && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if rec, err := provision.GetRecord(ctx, rel, release.OpsAccount, "shop", host); err == nil && rec.Move != nil {
			id = rec.Move.ID
		}
	}
	if id == "" {
		t.Fatal("start never moved the record")
	}

	// status, before the box has reported: the console's own waiting sentence.
	code, out := run(ctx, "status")
	wantWait := "Waiting for ie-box in ie to confirm it has stopped " + host + ". " + host + " is offline."
	wantLines(t, out, "Moving "+host+" from ie to uk.", wantWait, "Item class is ok.", "Item db is waiting.")
	if code != 0 {
		t.Fatalf("status exit %d:\n%s", code, out)
	}

	// The box reports; start's next poll sees next == seal.
	put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseStopped, nil)
	select {
	case r := <-started:
		if r.code != 0 {
			t.Fatalf("start exit %d:\n%s", r.code, r.out)
		}
		wantLines(t, r.out, "Moving "+host+" from ie to uk.", host+" is offline from now until the move opens or is aborted.",
			"Every box in ie has stopped "+host+". Run carlos move offline seal --host "+host+" to copy it.")
	case <-time.After(20 * time.Second):
		t.Fatal("start never finished")
	}
	code, out = run(ctx, "status")
	wantLines(t, out, "Every box in ie has stopped "+host+". Run carlos move offline seal --host "+host+" to copy it.",
		"ie-box is stopped as the source.")
	if code != 0 {
		t.Fatalf("status exit %d:\n%s", code, out)
	}

	// A target that says it failed sets the view's failed flag and its check.
	put(id, "uk-box", moves.OfflineRoleTarget, moves.OfflinePhaseFailed, func(r *moves.OfflineReport) {
		r.Items = map[string]moves.Check{"config": {OK: false, Reason: "the app settings differ"}}
	})
	code, out = run(ctx, "status")
	if code != 4 {
		t.Fatalf("status of a failed move exit %d, want 4:\n%s", code, out)
	}
	wantLines(t, out, "uk could not take "+host+": the app settings differ. Run carlos move offline abort --host "+host+" to move it back.")

	// A source box that left a path in place says so, with its reason.
	put(id, "ie-box", moves.OfflineRoleSource, moves.OfflinePhaseParked, func(r *moves.OfflineReport) {
		r.Retired = []moves.RetiredPath{{Path: "/opt/carlos/live/" + host, Action: moves.RetiredLeft, Reason: "a root-owned directory"}}
	})
	_, out = run(ctx, "status")
	wantLines(t, out, "ie-box left /opt/carlos/live/"+host+" in place: a root-owned directory.")
}
