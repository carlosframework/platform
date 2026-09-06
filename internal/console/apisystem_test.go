package console

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/publicrelease"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// systemFeed serves a signed fake release from an httptest server and
// points the fixture's console at it.
func systemFeed(t *testing.T, fx *consoleFixture, assets map[string][]byte) {
	t.Helper()
	pub, priv, _ := ed25519.GenerateKey(nil)
	var sums strings.Builder
	for name, body := range assets {
		s := sha256.Sum256(body)
		fmt.Fprintf(&sums, "%s  %s\n", hex.EncodeToString(s[:]), name)
	}
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(sums.String())))
	mux := http.NewServeMux()
	mux.HandleFunc("/latest.txt", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, "v0.18.0") })
	mux.HandleFunc("/dl/v0.18.0/SHA256SUMS.txt", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, sums.String()) })
	mux.HandleFunc("/dl/v0.18.0/SHA256SUMS.txt.sig", func(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, sig) })
	for name, body := range assets {
		body := body
		mux.HandleFunc("/dl/v0.18.0/"+name, func(w http.ResponseWriter, r *http.Request) { w.Write(body) })
	}
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	fx.srv.cfg.SystemFeed = publicrelease.Feed{LatestURL: ts.URL + "/latest.txt", DownloadBase: ts.URL + "/dl", PubKey: base64.StdEncoding.EncodeToString(pub)}
}

func waitJob(t *testing.T, fx *consoleFixture, token, id string) map[string]any {
	t.Helper()
	for i := 0; i < 100; i++ {
		st, out := getJSON(t, fx.ts.URL+"/api/cli/system/jobs/"+id, token)
		if st != http.StatusOK {
			t.Fatalf("job = %d %v", st, out)
		}
		if out["done"] == true {
			return out
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("job never finished")
	return nil
}

func seedBox(t *testing.T, fx *consoleFixture, label, platform, channel, rel string) {
	t.Helper()
	b := status.CollectBox(nil, status.Probes{Release: rel, Platform: platform, SystemChannel: channel}, time.Now())
	b.Label = label
	if err := status.WriteBox(context.Background(), fx.rel, b); err != nil {
		t.Fatal(err)
	}
}

func TestSystemDoorsAreForOpsOwnersOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "member@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := cliToken(t, fx, "member@keymail.dev", "code-sys-member")
	// The refusal is the BARE 404 the operator doors give — raw, not
	// jsonError'd — so it is byte-identical to what a path that does not
	// exist answers. That identity is the point: a member must not be able
	// to learn that this deployment has a system surface at all, and the
	// nonexistent path below is the baseline every refusal is measured
	// against, which is why the assertions read the body and not just the
	// status.
	_, want := getRaw(t, fx.ts.URL+"/api/cli/system/no-such-door", member)
	for _, u := range []string{"/api/cli/system/status", "/api/cli/system/jobs/deadbeef"} {
		st, body := getRaw(t, fx.ts.URL+u, member)
		if st != http.StatusNotFound || body != want {
			t.Errorf("GET %s as a member = %d %q, want 404 %q", u, st, body, want)
		}
	}
	for _, u := range []string{"/api/cli/system/update", "/api/cli/system/rollback"} {
		st, body := postRaw(t, fx.ts.URL+u, map[string]string{"channel": "canary"}, member)
		if st != http.StatusNotFound || body != want {
			t.Errorf("POST %s as a member = %d %q, want 404 %q", u, st, body, want)
		}
	}
	if st, _ := getRaw(t, fx.ts.URL+"/api/cli/system/status", "not-a-token"); st == http.StatusOK {
		t.Error("unauthenticated status answered 200")
	}
}

// TestSystemDoorsWithoutABucketRefuse: Config.Releases == nil is a legal
// deployment shape, and every door here reads or writes the bucket. An owner
// on such a console must get a sentence, not the nil-interface panic
// status.LoadBoxes and release.GetSystemPointer would otherwise give.
func TestSystemDoorsWithoutABucketRefuse(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-nobucket")
	fx.srv.cfg.Releases = nil
	if st, out := getJSON(t, fx.ts.URL+"/api/cli/system/status", owner); st != http.StatusServiceUnavailable {
		t.Errorf("status without a bucket = %d %v, want 503", st, out)
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "canary"}, owner); st != http.StatusServiceUnavailable {
		t.Errorf("update without a bucket = %d %v, want 503", st, out)
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/rollback", map[string]string{"channel": "canary"}, owner); st != http.StatusServiceUnavailable {
		t.Errorf("rollback without a bucket = %d %v, want 503", st, out)
	}
}

func TestSystemUpdateMirrorsSignsAndBumps(t *testing.T) {
	fx := newConsoleFixture(t)
	arm := []byte("ELF arm64")
	systemFeed(t, fx, map[string][]byte{"carlos-linux-arm64": arm, "carlos-linux-amd64": []byte("ELF amd64")})
	seedBox(t, fx, "ie", "linux-arm64", "canary", "v0.17.0")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-owner")
	before, _, _ := release.ReadSerial(context.Background(), fx.rel)
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "canary", "spread": "2m"}, owner)
	if st != http.StatusOK {
		t.Fatalf("update = %d %v", st, out)
	}
	job := waitJob(t, fx, owner, str(t, out, "job"))
	if job["error"] != "" {
		t.Fatalf("job failed: %v", job)
	}
	p, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "canary")
	if err != nil {
		t.Fatal(err)
	}
	if p.Current.Version != "v0.18.0" || p.Spread != "2m0s" || p.Current.Source != "release:v0.18.0" {
		t.Fatalf("pointer = %+v", p)
	}
	a, ok := p.Current.Artifacts["linux-arm64"]
	if !ok {
		t.Fatalf("no arm64 artifact: %+v", p.Current.Artifacts)
	}
	if _, ok := p.Current.Artifacts["linux-amd64"]; ok {
		t.Fatal("mirrored a platform no box reports")
	}
	body, etag, err := fx.rel.Get(context.Background(), a.Key)
	if err != nil || !bytes.Equal(body, arm) {
		t.Fatalf("artifact not mirrored: %v", err)
	}
	s := sha256.Sum256(arm)
	if a.SHA256 != hex.EncodeToString(s[:]) {
		t.Fatalf("sha = %s", a.SHA256)
	}
	after, _, _ := release.ReadSerial(context.Background(), fx.rel)
	if after.Serial == before.Serial {
		t.Fatal("serial not bumped")
	}
	// A second promote of the same version to stable copies nothing and
	// refuses different bytes under the same version.
	st, out = postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "stable", "version": "v0.18.0"}, owner)
	if st != http.StatusOK {
		t.Fatalf("second update = %d %v", st, out)
	}
	if job := waitJob(t, fx, owner, str(t, out, "job")); job["error"] != "" {
		t.Fatalf("second job: %v", job)
	}
	// Overwrite the object out from under the pointer — a CAS-guarded Put
	// with the etag we just read, because an empty ifMatch is create-only
	// and would refuse an existing key. A re-promote of that version must
	// then refuse: versions are immutable.
	if _, err := fx.rel.Put(context.Background(), a.Key, []byte("different"), etag); err != nil {
		t.Fatalf("overwrite the mirrored artifact: %v", err)
	}
	st, out = postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "canary", "version": "v0.18.0"}, owner)
	if st != http.StatusOK {
		t.Fatalf("re-promote = %d %v", st, out)
	}
	job = waitJob(t, fx, owner, str(t, out, "job"))
	if e, _ := job["error"].(string); e == "" || !strings.Contains(e, "immutable") {
		t.Fatalf("re-promote over different bytes: %v", job)
	}
}

func TestSystemUpdateFromAnUpload(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-upload")
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	meta, _ := mw.CreateFormField("meta")
	meta.Write([]byte(`{"version":"66587fa","platform":"linux-arm64"}`))
	file, _ := mw.CreateFormFile("file", "carlos-linux-arm64")
	file.Write([]byte("ELF local"))
	mw.Close()
	req, _ := http.NewRequest(http.MethodPut, fx.ts.URL+"/api/cli/system/upload", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+owner)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var up map[string]any
	if res.StatusCode != http.StatusOK {
		t.Fatalf("upload = %d", res.StatusCode)
	}
	if err := json.NewDecoder(res.Body).Decode(&up); err != nil {
		t.Fatal(err)
	}
	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "canary", "upload": up["upload"]}, owner)
	if st != http.StatusOK {
		t.Fatalf("update = %d %v", st, out)
	}
	if job := waitJob(t, fx, owner, str(t, out, "job")); job["error"] != "" {
		t.Fatalf("job: %v", job)
	}
	p, _, err := release.GetSystemPointer(context.Background(), fx.rel, fx.pub, "router", "canary")
	if err != nil || p.Current.Version != "66587fa" || p.Current.Source != "file" {
		t.Fatalf("pointer = %+v %v", p, err)
	}
	// Upload without a platform is refused at the door.
	var buf2 bytes.Buffer
	mw2 := multipart.NewWriter(&buf2)
	m2, _ := mw2.CreateFormField("meta")
	m2.Write([]byte(`{"version":"abc"}`))
	f2, _ := mw2.CreateFormFile("file", "x")
	f2.Write([]byte("x"))
	mw2.Close()
	req2, _ := http.NewRequest(http.MethodPut, fx.ts.URL+"/api/cli/system/upload", &buf2)
	req2.Header.Set("Content-Type", mw2.FormDataContentType())
	req2.Header.Set("Authorization", "Bearer "+owner)
	res2, _ := http.DefaultClient.Do(req2)
	if res2.StatusCode != http.StatusBadRequest {
		t.Fatalf("upload without platform = %d", res2.StatusCode)
	}
}

func TestSystemStatusAndRollback(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-status")
	seedBox(t, fx, "ie", "linux-arm64", "canary", "v1")
	sg := release.RootSigner(fx.priv)
	rel := func(v string) release.SystemRelease {
		return release.SystemRelease{Version: v, Artifacts: map[string]release.SystemArtifact{"linux-arm64": {Key: release.SystemArtifactKey(v, "linux-arm64"), SHA256: strings.Repeat("a", 64)}}}
	}
	release.PromoteSystem(context.Background(), fx.rel, sg, "router", "canary", rel("v1"), release.SystemPromoteOptions{})
	time.Sleep(1100 * time.Millisecond)
	release.PromoteSystem(context.Background(), fx.rel, sg, "router", "canary", rel("v2"), release.SystemPromoteOptions{})
	st, out := getJSON(t, fx.ts.URL+"/api/cli/system/status", owner)
	if st != http.StatusOK {
		t.Fatalf("status = %d %v", st, out)
	}
	boxes := out["boxes"].([]any)
	if len(boxes) != 1 {
		t.Fatalf("boxes = %v", boxes)
	}
	b := boxes[0].(map[string]any)
	if b["label"] != "ie" || b["release"] != "v1" || b["target"] != "v2" || b["channel"] != "canary" {
		t.Fatalf("box row = %v", b)
	}
	time.Sleep(1100 * time.Millisecond)
	st, out = postJSON(t, fx.ts.URL+"/api/cli/system/rollback", map[string]string{"channel": "canary"}, owner)
	if st != http.StatusOK || str(t, out, "version") != "v1" {
		t.Fatalf("rollback = %d %v", st, out)
	}
	if st, out = postJSON(t, fx.ts.URL+"/api/cli/system/rollback", map[string]string{"channel": "canary"}, owner); st != http.StatusConflict {
		t.Fatalf("second rollback = %d %v (nothing left in history)", st, out)
	}
}
