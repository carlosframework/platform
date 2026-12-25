package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/storecfg"
)

// uploadsFixture is a console whose app titogo has a granted store with a
// bucket that passes every check, and alice's CLI token (a member).
type uploadsFixture struct {
	*consoleFixture
	t       *testing.T
	prov    *objstore.MemProvisioner
	buckets *storecfg.Fake
	token   string
	bucket  string
}

func newUploads(t *testing.T, code string) *uploadsFixture {
	t.Helper()
	fx, prov, buckets, token := grantedMediaStore(t, code)
	return &uploadsFixture{consoleFixture: fx, t: t, prov: prov, buckets: buckets, token: token, bucket: mediaMintedName(fx)}
}

func (u *uploadsFixture) url() string { return storeURL(u.consoleFixture, "titogo") + "/uploads" }

// uploadsReply is one answer of either door.
type uploadsReply struct {
	status int
	raw    string
	ans    uploadsAnswer
	err    struct{ Error, Code string }
}

func (u *uploadsFixture) do(method, body string) uploadsReply {
	u.t.Helper()
	status, _, raw := rawReq(u.t, method, u.url(), u.token, body)
	r := uploadsReply{status: status, raw: raw}
	if status == http.StatusOK {
		if err := json.Unmarshal([]byte(raw), &r.ans); err != nil {
			u.t.Fatalf("answer %q: %v", raw, err)
		}
	} else {
		_ = json.Unmarshal([]byte(raw), &r.err)
	}
	return r
}

func (u *uploadsFixture) enable(origins ...string) uploadsReply {
	u.t.Helper()
	body := map[string]any{"enabled": true}
	if origins != nil {
		body["origins"] = origins
	}
	b, _ := json.Marshal(body)
	return u.do(http.MethodPost, string(b))
}

func (u *uploadsFixture) disable() uploadsReply {
	u.t.Helper()
	return u.do(http.MethodPost, `{"enabled":false}`)
}

func (u *uploadsFixture) status() uploadsReply {
	u.t.Helper()
	return u.do(http.MethodGet, "")
}

func (u *uploadsFixture) facts() storecfg.Facts { return u.buckets.Facts[u.bucket] }

func (u *uploadsFixture) setFacts(change func(*storecfg.Facts)) {
	f := u.buckets.Facts[u.bucket]
	change(&f)
	u.buckets.Facts[u.bucket] = f
}

// user is the store's IAM user, whose policy the regrant rewrites.
func (u *uploadsFixture) user() string { return objstore.UserName(u.sqid, "titogo") }

// stalePolicy makes the user's recorded policy one that predates the
// multipart actions, so a test can see whether the grant re-ran.
func (u *uploadsFixture) stalePolicy() {
	mu := u.prov.Users[u.user()]
	mu.Policy = "stale"
	u.prov.Users[u.user()] = mu
}

func (u *uploadsFixture) wantOK(r uploadsReply) {
	u.t.Helper()
	if r.status != http.StatusOK {
		u.t.Fatalf("status %d %s", r.status, r.raw)
	}
}

func (u *uploadsFixture) wantRefused(r uploadsReply, status int, code, msg string) {
	u.t.Helper()
	if r.status != status || r.err.Code != code || r.err.Error != msg {
		u.t.Fatalf("got %d %s, want %d %s %q", r.status, r.raw, status, code, msg)
	}
}

func uploadsUnverified(check string) string {
	return mediaText("media.store_unverified", mediaText("media.check."+check))
}

// foreignCORS is a CORS rule someone set by hand: any origin may PUT.
func foreignCORS() []byte {
	return storecfg.CanonicalCORS([]storecfg.CORSRule{{AllowedMethods: []string{"PUT"}, AllowedOrigins: []string{"*"}}})
}

// foreignLifecycle is a lifecycle rule someone set by hand: it expires
// every object after a week.
func foreignLifecycle() []byte {
	return storecfg.CanonicalLifecycle([]storecfg.LifecycleRule{{ID: "expire", Status: "Enabled", Other: []string{"expiration"}}})
}

func TestUploadsOriginsTable(t *testing.T) {
	for _, tc := range []struct {
		origin string
		want   string // "" refused
	}{
		{"https://shop.example.com", "https://shop.example.com"},
		{"http://localhost:3000", "http://localhost:3000"},
		{"https://Shop.Example.com", "https://shop.example.com"},
		{"http://localhost:65535", "http://localhost:65535"},
		{"http://localhost:1", "http://localhost:1"},
		{"http://shop.example.com", ""},
		{"https://*.example.com", ""},
		{"https://shop.example.com/", ""},
		{"https://shop.example.com:8443", ""},
		{"https://shop.example.com?x=1", ""},
		{"https://user@shop.example.com", ""},
		{"https://", ""},
		{"https://shop..example.com", ""},
		{"https://-shop.example.com", ""},
		{"https://shop.example.com.", ""},
		{"https://" + strings.Repeat("a", 64) + ".example.com", ""},
		{"https://vidéo.example.com", ""},
		{"*", ""},
		{"shop.example.com", ""},
		{"http://localhost", ""},
		{"http://localhost:", ""},
		{"http://localhost:0", ""},
		{"http://localhost:65536", ""},
		{"http://localhost:03000", ""},
		{"http://localhost:+300", ""},
		{"http://localhost:3000/", ""},
		{"https://localhost:3000", ""},
		{"http://127.0.0.1:3000", ""},
	} {
		got, ok := uploadsOrigin(tc.origin)
		if ok != (tc.want != "") || (ok && got != tc.want) {
			t.Errorf("uploadsOrigin(%q) = %q, %v; want %q", tc.origin, got, ok, tc.want)
		}
	}

	nine := []string{}
	for i := range 9 {
		nine = append(nine, "https://s"+string(rune('a'+i))+".example.com")
	}
	if _, code, msg := uploadsOrigins(nine); code != "too_many_origins" || msg != "uploads accept at most 8 origins" {
		t.Fatalf("nine origins: %q %q", code, msg)
	}
	// Repeats are dropped before counting: eight distinct, given twice.
	twice := append(append([]string{}, nine[:8]...), nine[:8]...)
	twice[0] = strings.ToUpper(twice[0])
	got, code, _ := uploadsOrigins(twice)
	if code != "" || len(got) != 8 || !slices.IsSorted(got) {
		t.Fatalf("eight given twice: %v %q", got, code)
	}

	// At the door: nothing is read or written for a refused origin.
	u := newUploads(t, "code-uploads-origins")
	before, etag := rawStoreRecord(t, u.consoleFixture)
	u.wantRefused(u.enable("https://*.example.com"), http.StatusBadRequest, "bad_origin",
		`"https://*.example.com" is not an origin uploads accept. use https:// and a host, or http://localhost:<port>`)
	u.wantRefused(u.enable(nine...), http.StatusBadRequest, "too_many_origins", "uploads accept at most 8 origins")
	after, etag2 := rawStoreRecord(t, u.consoleFixture)
	if !bytes.Equal(before, after) || etag != etag2 || len(u.buckets.Calls) != 0 {
		t.Fatalf("a refused origin touched the store: calls %v", u.buckets.Calls)
	}
}

func TestUploadsEnableWritesOneRuleEach(t *testing.T) {
	u := newUploads(t, "code-uploads-enable")
	u.stalePolicy()
	r := u.enable("https://shop.example.com", "http://localhost:3000", "https://shop.example.com")
	u.wantOK(r)
	want := []string{"http://localhost:3000", "https://shop.example.com"}
	if !r.ans.Enabled || !slices.Equal(r.ans.Origins, want) || !r.ans.BucketMatches || r.ans.Mismatch != "" {
		t.Fatalf("answer = %+v", r.ans)
	}

	f := u.facts()
	var cors []storecfg.CORSRule
	if err := json.Unmarshal(f.CORS, &cors); err != nil || len(cors) != 1 {
		t.Fatalf("CORS = %s (%v), want one rule", f.CORS, err)
	}
	c := cors[0]
	if !slices.Equal(c.AllowedOrigins, want) || !slices.Equal(c.AllowedMethods, []string{"GET", "HEAD", "PUT"}) ||
		!slices.Equal(c.AllowedHeaders, []string{"*"}) || !slices.Equal(c.ExposeHeaders, []string{"ETag"}) || c.MaxAgeSeconds != 3600 {
		t.Fatalf("CORS rule = %+v", c)
	}
	var lc []storecfg.LifecycleRule
	if err := json.Unmarshal(f.Lifecycle, &lc); err != nil || len(lc) != 1 {
		t.Fatalf("lifecycle = %s (%v), want one rule", f.Lifecycle, err)
	}
	if l := lc[0]; l.ID != storecfg.UploadsLifecycleID || l.Prefix != "" || l.Status != "Enabled" ||
		l.AbortIncompleteMultipartUploadDays != 1 || len(l.Other) != 0 {
		t.Fatalf("lifecycle rule = %+v", l)
	}

	rec := storedRecord(t, u.consoleFixture, "titogo")
	up := rec.Conversion.Uploads
	if up == nil || !slices.Equal(up.Origins, want) || up.CORSHash != storecfg.Hash(f.CORS) ||
		up.LifecycleHash != storecfg.Hash(f.Lifecycle) || up.By != "alice@keymail.dev" || up.At.IsZero() {
		t.Fatalf("recorded uploads = %+v", up)
	}
	if !storecfg.ValidIncarnation(rec.Conversion.Incarnation) || rec.Conversion.VerifiedAt == nil {
		t.Fatalf("conversion block = %+v", rec.Conversion)
	}
	auditedBy(t, u.consoleFixture, "titogo", "store-uploads-enable", "alice@keymail.dev",
		"enabled browser uploads from http://localhost:3000, https://shop.example.com (cli)")
	if p := u.prov.PolicyFor(u.user()); !strings.Contains(p, "s3:AbortMultipartUpload") || !strings.Contains(p, "s3:ListMultipartUploadParts") {
		t.Fatalf("the grant did not re-run: policy %q", p)
	}
	if n := u.buckets.CallCount("PutUploads"); n != 1 {
		t.Fatalf("PutUploads calls = %d", n)
	}

	// Status agrees, and a second enable with other origins replaces the
	// platform's own rule (its hash is the recorded one).
	if s := u.status(); s.status != http.StatusOK || !s.ans.Enabled || !s.ans.BucketMatches || !slices.Equal(s.ans.Origins, want) {
		t.Fatalf("status = %d %s", s.status, s.raw)
	}
	u.wantOK(u.enable("https://www.shop.example.com"))
	if got := u.facts().CORS; !bytes.Equal(got, storecfg.UploadsCORS([]string{"https://www.shop.example.com"})) {
		t.Fatalf("CORS after update = %s", got)
	}
	if up := storedRecord(t, u.consoleFixture, "titogo").Conversion.Uploads; up.CORSHash != storecfg.Hash(u.facts().CORS) {
		t.Fatalf("record after update = %+v", up)
	}
}

func TestUploadsDefaultOriginsArePrinted(t *testing.T) {
	u := newUploads(t, "code-uploads-default")
	route := func(host string, mod func(*registry.Route)) registry.Route {
		r := registry.Route{Host: host, Kind: "instance", Status: "ready", App: "titogo", Account: u.sqid, Platform: true}
		if mod != nil {
			mod(&r)
		}
		return r
	}
	// No ready platform hostname: refused, nothing written.
	u.addRoute(t, route("custom.example.com", func(r *registry.Route) { r.Platform = false }))
	u.addRoute(t, route("pending.example.com", func(r *registry.Route) { r.Status = "pending" }))
	u.addRoute(t, route("canary.example.com", func(r *registry.Route) { r.Canary = true }))
	u.addRoute(t, route("side.example.com", func(r *registry.Route) { r.Kind = "sidecar" }))
	u.addRoute(t, route("other.example.com", func(r *registry.Route) { r.App = "other" }))
	before, _ := rawStoreRecord(t, u.consoleFixture)
	u.wantRefused(u.enable(), http.StatusConflict, "no_hosts",
		"this app has no ready platform hostname yet. name the origins with --origin")
	if after, _ := rawStoreRecord(t, u.consoleFixture); !bytes.Equal(before, after) || len(u.buckets.Calls) != 0 {
		t.Fatalf("no_hosts touched the store: %v", u.buckets.Calls)
	}

	u.addRoute(t, route("www.shop.example.com", nil))
	u.addRoute(t, route("shop.example.com", nil))
	r := u.enable()
	u.wantOK(r)
	want := []string{"https://shop.example.com", "https://www.shop.example.com"}
	if !slices.Equal(r.ans.Origins, want) {
		t.Fatalf("default origins = %v, want %v", r.ans.Origins, want)
	}
	if got := storedRecord(t, u.consoleFixture, "titogo").Conversion.Uploads.Origins; !slices.Equal(got, want) {
		t.Fatalf("recorded = %v", got)
	}
	if !bytes.Equal(u.facts().CORS, storecfg.UploadsCORS(want)) {
		t.Fatalf("CORS = %s", u.facts().CORS)
	}
}

// The helper both the scan callback and the default origins use (pre-flight
// F25) admits only ready platform routes of the app.
func TestUploadsDefaultHostsShareTheCallbackFilter(t *testing.T) {
	for _, tc := range callbackHostCases() {
		t.Run(tc.name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			fx.srv.cfg.AppsDomain = "carlosapp.dev"
			for _, r := range tc.routes {
				fx.addRoute(t, r)
			}
			hosts, err := fx.srv.appReadyPlatformHosts(objstore.AppRef{Account: fixtureAcct, App: fixtureApp})
			if err != nil {
				t.Fatal(err)
			}
			want := []string{}
			for _, r := range tc.routes {
				if readyPlatformRoute(r, objstore.AppRef{Account: fixtureAcct, App: fixtureApp}) {
					want = append(want, r.Host)
				}
			}
			slices.Sort(want)
			if !slices.Equal(hosts, want) || (tc.want != "" && !slices.Contains(hosts, tc.want)) || (tc.want == "" && len(hosts) != 0) {
				t.Fatalf("hosts = %v, want %v (callback %q)", hosts, want, tc.want)
			}
		})
	}
}

func TestUploadsDisableRemovesBothRules(t *testing.T) {
	t.Run("the platform's own rules are removed", func(t *testing.T) {
		u := newUploads(t, "code-uploads-disable")
		u.wantOK(u.enable("https://shop.example.com"))
		r := u.disable()
		u.wantOK(r)
		if r.ans.Enabled || !r.ans.BucketMatches || r.ans.Mismatch != "" || r.ans.Origins == nil || len(r.ans.Origins) != 0 {
			t.Fatalf("answer = %s", r.raw)
		}
		if f := u.facts(); f.CORS != nil || f.Lifecycle != nil || u.buckets.CallCount("DeleteUploads") != 1 {
			t.Fatalf("rules left: %s %s", f.CORS, f.Lifecycle)
		}
		if up := storedRecord(t, u.consoleFixture, "titogo").Conversion.Uploads; up != nil {
			t.Fatalf("record kept uploads: %+v", up)
		}
		if s := u.status(); s.status != http.StatusOK || s.ans.Enabled {
			t.Fatalf("status after disable = %s", s.raw)
		}
		auditedBy(t, u.consoleFixture, "titogo", "store-uploads-disable", "alice@keymail.dev", "disabled browser uploads (cli)")
	})
	// Spec §11 A4: on a verified store the platform owns both rules, so an
	// operator's hand edit is removed with them.
	t.Run("an operator's hand edit is removed by disable", func(t *testing.T) {
		u := newUploads(t, "code-uploads-disable-hand")
		u.wantOK(u.enable("https://shop.example.com"))
		u.setFacts(func(f *storecfg.Facts) { f.CORS, f.Lifecycle = foreignCORS(), foreignLifecycle() })
		u.wantOK(u.disable())
		if f := u.facts(); f.CORS != nil || f.Lifecycle != nil {
			t.Fatalf("hand edit left: %s %s", f.CORS, f.Lifecycle)
		}
		if up := storedRecord(t, u.consoleFixture, "titogo").Conversion.Uploads; up != nil {
			t.Fatalf("record kept uploads: %+v", up)
		}
	})
	t.Run("no store: nothing read, nothing written", func(t *testing.T) {
		fx, _, buckets, token := mediaStoreFixture(t, "code-uploads-disable-nostore")
		u := &uploadsFixture{consoleFixture: fx, t: t, buckets: buckets, token: token, bucket: mediaMintedName(fx)}
		r := u.disable()
		u.wantOK(r)
		if r.ans.Enabled || len(u.buckets.Calls) != 0 {
			t.Fatalf("answer %s, calls %v", r.raw, u.buckets.Calls)
		}
	})
	t.Run("a store never verified, with a foreign rule: refused, nothing removed", func(t *testing.T) {
		u := newUploads(t, "code-uploads-disable-unverified")
		u.setFacts(func(f *storecfg.Facts) { f.CORS = foreignCORS() })
		before, _ := rawStoreRecord(t, u.consoleFixture)
		u.wantRefused(u.disable(), http.StatusConflict, "store_unverified", uploadsUnverified("cors"))
		if after, _ := rawStoreRecord(t, u.consoleFixture); !bytes.Equal(before, after) || u.buckets.CallCount("DeleteUploads") != 0 {
			t.Fatal("a refused disable wrote something")
		}
		if !bytes.Equal(u.facts().CORS, foreignCORS()) {
			t.Fatal("a rule on a store the platform never verified was removed")
		}
	})
}

// Spec §11 A4: an operator's hand edit to a verified store's rules is
// overwritten by the next enable. Status, read-only, says the rules changed
// until then.
func TestUploadsHandEditIsOverwrittenByEnable(t *testing.T) {
	u := newUploads(t, "code-uploads-hand-enable")
	u.wantOK(u.enable("https://shop.example.com"))
	u.setFacts(func(f *storecfg.Facts) { f.CORS, f.Lifecycle = foreignCORS(), foreignLifecycle() })
	before, _ := rawStoreRecord(t, u.consoleFixture)
	if s := u.status(); !s.ans.Enabled || s.ans.BucketMatches || s.ans.Mismatch != "lifecycle" {
		t.Fatalf("status of a hand edit = %s", s.raw)
	}
	if after, _ := rawStoreRecord(t, u.consoleFixture); !bytes.Equal(before, after) || u.buckets.CallCount("PutUploads") != 1 {
		t.Fatal("status wrote something")
	}
	want := []string{"https://www.shop.example.com"}
	u.wantOK(u.enable(want...))
	f := u.facts()
	if !bytes.Equal(f.CORS, storecfg.UploadsCORS(want)) || !bytes.Equal(f.Lifecycle, storecfg.UploadsLifecycle()) {
		t.Fatalf("hand edit not overwritten: %s %s", f.CORS, f.Lifecycle)
	}
	if up := storedRecord(t, u.consoleFixture, "titogo").Conversion.Uploads; up.CORSHash != storecfg.Hash(f.CORS) || up.LifecycleHash != storecfg.Hash(f.Lifecycle) {
		t.Fatalf("record = %+v", up)
	}
	if s := u.status(); !s.ans.BucketMatches {
		t.Fatalf("status after the overwrite = %s", s.raw)
	}
}

// The recorded hashes are what re-verification compares with: a store
// whose bucket must be verified again (its incarnation tag is gone) and
// that carries a hand edit is refused, and one carrying the platform's
// recorded rules passes. A store never verified that carries a foreign
// rule is refused at first use (spec §5.2), with nothing written.
func TestUploadsVerificationTellsHandEditsApart(t *testing.T) {
	t.Run("first use with a foreign rule", func(t *testing.T) {
		u := newUploads(t, "code-uploads-first-foreign")
		u.setFacts(func(f *storecfg.Facts) { f.CORS = foreignCORS() })
		before, _ := rawStoreRecord(t, u.consoleFixture)
		u.wantRefused(u.enable("https://shop.example.com"), http.StatusConflict, "store_unverified", uploadsUnverified("cors"))
		if after, _ := rawStoreRecord(t, u.consoleFixture); !bytes.Equal(before, after) || u.buckets.CallCount("PutUploads") != 0 {
			t.Fatal("a refused first use wrote something")
		}
	})
	t.Run("re-verification passes the platform's rules", func(t *testing.T) {
		u := newUploads(t, "code-uploads-reverify-own")
		u.wantOK(u.enable("https://shop.example.com"))
		delete(u.buckets.Tags[u.bucket], storecfg.IncarnationTag)
		u.wantOK(u.enable("https://www.shop.example.com"))
	})
	t.Run("re-verification refuses a hand edit", func(t *testing.T) {
		u := newUploads(t, "code-uploads-reverify-hand")
		u.wantOK(u.enable("https://shop.example.com"))
		u.setFacts(func(f *storecfg.Facts) { f.CORS = foreignCORS() })
		delete(u.buckets.Tags[u.bucket], storecfg.IncarnationTag)
		u.wantRefused(u.enable("https://shop.example.com"), http.StatusConflict, "store_unverified", uploadsUnverified("cors"))
		u.wantRefused(u.disable(), http.StatusConflict, "store_unverified", uploadsUnverified("cors"))
		if !bytes.Equal(u.facts().CORS, foreignCORS()) || u.buckets.CallCount("PutUploads") != 1 || u.buckets.CallCount("DeleteUploads") != 0 {
			t.Fatal("a refused re-verification wrote the bucket")
		}
	})
}

func TestUploadsStatusComparesWithTheRecord(t *testing.T) {
	u := newUploads(t, "code-uploads-status")
	if s := u.status(); s.status != http.StatusOK || s.ans.Enabled || !s.ans.BucketMatches || s.ans.Origins == nil {
		t.Fatalf("off = %s", s.raw)
	}
	if n := u.buckets.CallCount("PutUploads") + u.buckets.CallCount("DeleteUploads") + u.buckets.CallCount("PutBucketTags"); n != 0 {
		t.Fatalf("status wrote the bucket %d times", n)
	}
	// Off, with a rule no record names: the rules changed.
	u.setFacts(func(f *storecfg.Facts) { f.CORS = foreignCORS() })
	if s := u.status(); s.ans.Enabled || s.ans.BucketMatches || s.ans.Mismatch != "cors" {
		t.Fatalf("off with a CORS rule = %s", s.raw)
	}
	u.setFacts(func(f *storecfg.Facts) { f.CORS = nil })
	u.wantOK(u.enable("https://shop.example.com"))
	u.setFacts(func(f *storecfg.Facts) { f.CORS = foreignCORS() })
	if s := u.status(); !s.ans.Enabled || s.ans.BucketMatches || s.ans.Mismatch != "cors" {
		t.Fatalf("hand-changed CORS = %s", s.raw)
	}
	u.setFacts(func(f *storecfg.Facts) {
		f.CORS = storecfg.UploadsCORS([]string{"https://shop.example.com"})
		f.Lifecycle = nil
	})
	if s := u.status(); s.ans.BucketMatches || s.ans.Mismatch != "lifecycle" {
		t.Fatalf("removed lifecycle = %s", s.raw)
	}
	u.setFacts(func(f *storecfg.Facts) { f.Lifecycle = storecfg.UploadsLifecycle(); f.CORS = nil })
	if s := u.status(); s.ans.BucketMatches || s.ans.Mismatch != "cors" {
		t.Fatalf("removed CORS = %s", s.raw)
	}
}

func TestUploadsRefusedWithoutConfigurationOrOnClaims(t *testing.T) {
	u := newUploads(t, "code-uploads-config")
	u.srv.cfg.StoreConversion = false
	u.wantRefused(u.enable("https://shop.example.com"), http.StatusServiceUnavailable, "uploads_not_configured",
		"browser uploads are not set up on this deployment")
	u.wantRefused(u.status(), http.StatusServiceUnavailable, "uploads_not_configured",
		"browser uploads are not set up on this deployment")
	u.srv.cfg.StoreConversion = true
	u.srv.cfg.HostClaim = true
	claims := mediaText("media.claims_console")
	u.wantRefused(u.enable("https://shop.example.com"), http.StatusServiceUnavailable, "claims_console", claims)
	u.wantRefused(u.disable(), http.StatusServiceUnavailable, "claims_console", claims)
	u.wantRefused(u.status(), http.StatusServiceUnavailable, "claims_console", claims)
	if len(u.buckets.Calls) != 0 {
		t.Fatalf("refusals touched the bucket: %v", u.buckets.Calls)
	}
}

func TestUploadsRefusesNoStoreAndUnverifiedStore(t *testing.T) {
	fx, _, buckets, token := mediaStoreFixture(t, "code-uploads-nostore")
	u := &uploadsFixture{consoleFixture: fx, t: t, buckets: buckets, token: token, bucket: mediaMintedName(fx)}
	u.wantRefused(u.enable("https://shop.example.com"), http.StatusConflict, "no_store",
		mediaText("media.no_store", "titogo", "titogo"))

	v := newUploads(t, "code-uploads-unverified")
	v.setFacts(func(f *storecfg.Facts) { f.Encryption = "aws:kms" })
	v.wantRefused(v.enable("https://shop.example.com"), http.StatusConflict, "store_unverified", uploadsUnverified("encryption"))
	if n := v.buckets.CallCount("PutUploads"); n != 0 {
		t.Fatalf("PutUploads called %d times", n)
	}
}

// The policy converges before any bucket write, so a failed convergence
// leaves the bucket and the record as they were.
func TestUploadsPolicyFailureWritesNoRules(t *testing.T) {
	u := newUploads(t, "code-uploads-grantfail")
	u.prov.FailNext["EnsureUser"] = errors.New("iam down")
	r := u.enable("https://shop.example.com")
	if r.status != http.StatusInternalServerError {
		t.Fatalf("status = %d %s", r.status, r.raw)
	}
	if n := u.buckets.CallCount("PutUploads"); n != 0 {
		t.Fatalf("PutUploads called %d times after a failed convergence", n)
	}
	if c := storedRecord(t, u.consoleFixture, "titogo").Conversion; c.Uploads != nil {
		t.Fatalf("recorded = %+v", c)
	}
	u.wantOK(u.enable("https://shop.example.com"))
}

// Fable 7: the default origins are held to the same cap as named ones.
func TestUploadsDefaultOriginsAreCapped(t *testing.T) {
	u := newUploads(t, "code-uploads-default-cap")
	for i := range 9 {
		u.addRoute(t, registry.Route{Host: "s" + string(rune('a'+i)) + ".shop.example.com", Kind: "instance",
			Status: "ready", App: "titogo", Account: u.sqid, Platform: true})
	}
	before, _ := rawStoreRecord(t, u.consoleFixture)
	u.wantRefused(u.enable(), http.StatusBadRequest, "too_many_origins", "uploads accept at most 8 origins")
	if after, _ := rawStoreRecord(t, u.consoleFixture); !bytes.Equal(before, after) || len(u.buckets.Calls) != 0 {
		t.Fatalf("a capped enable touched the store: %v", u.buckets.Calls)
	}
}

// Fix round 1, ruling 3: enable converges the policy only. A store whose
// delivery is incomplete keeps its live key and its config as they are, and
// a seed's mark on the declaration stays.
func TestUploadsConvergesThePolicyOnly(t *testing.T) {
	u := newUploads(t, "code-uploads-policy-only")
	ctx := context.Background()
	rec, etag, err := objstore.Get(ctx, u.rel, u.sqid, "titogo")
	if err != nil {
		t.Fatal(err)
	}
	rec.Declared.Seed = "seed-1"
	if _, err := objstore.Put(ctx, u.rel, u.sqid, "titogo", rec, etag); err != nil {
		t.Fatal(err)
	}
	var dropped string
	for name := range appVars(t, u.consoleFixture, "titogo") {
		if strings.HasSuffix(name, "_BUCKET") {
			dropped = name
		}
	}
	if dropped == "" {
		t.Fatal("no delivered bucket variable")
	}
	if _, err := appconfig.Apply(ctx, u.rel, u.sqid, "titogo", nil, []string{dropped}); err != nil {
		t.Fatal(err)
	}
	keyID := storedRecord(t, u.consoleFixture, "titogo").Provisioned.KeyID
	keys := maps.Clone(u.prov.Users[u.user()].Keys)
	vars := appVars(t, u.consoleFixture, "titogo")
	u.stalePolicy()

	u.wantOK(u.enable("https://shop.example.com"))

	after := storedRecord(t, u.consoleFixture, "titogo")
	if after.Provisioned.KeyID != keyID || !maps.Equal(u.prov.Users[u.user()].Keys, keys) {
		t.Fatalf("key changed: %s -> %s, keys %v -> %v", keyID, after.Provisioned.KeyID, keys, u.prov.Users[u.user()].Keys)
	}
	if got := appVars(t, u.consoleFixture, "titogo"); !maps.EqualFunc(got, vars, appconfig.Var.Equal) {
		t.Fatalf("delivered config changed: %v -> %v", vars, got)
	}
	if after.Declared.Seed != "seed-1" {
		t.Fatalf("seed mark = %q", after.Declared.Seed)
	}
	if p := u.prov.PolicyFor(u.user()); !strings.Contains(p, "s3:AbortMultipartUpload") {
		t.Fatalf("policy not converged: %q", p)
	}
}

// uploadsHookProvisioner runs beforeFirstEnsureUser once, on the first
// EnsureUser it sees (the uploads convergence), and passes every call
// through.
type uploadsHookProvisioner struct {
	objstore.Provisioner
	fired                 atomic.Bool
	beforeFirstEnsureUser func()
}

func (p *uploadsHookProvisioner) EnsureUser(ctx context.Context, name, path, bucketARN string, deny *objstore.DenyTag, mode objstore.DenyMode) (string, error) {
	if p.beforeFirstEnsureUser != nil && p.fired.CompareAndSwap(false, true) {
		p.beforeFirstEnsureUser()
	}
	return p.Provisioner.EnsureUser(ctx, name, path, bucketARN, deny, mode)
}

// interleave runs other in the window between the uploads convergence's
// read of the record and its policy write, and gives it up to half a
// second to finish there. Serialised by the account lock, it cannot: it
// waits, and runs once enable is done. done carries other's error.
func interleave(u *uploadsFixture, other func() error) (done chan error) {
	done = make(chan error, 1)
	u.srv.cfg.StoreProvisioner = &uploadsHookProvisioner{Provisioner: u.prov, beforeFirstEnsureUser: func() {
		finished := make(chan error, 1)
		go func() { finished <- other() }()
		select {
		case err := <-finished:
			done <- err
		case <-time.After(500 * time.Millisecond):
			go func() { done <- <-finished }()
		}
	}}
	return done
}

// Astra P1-3: enable holds the account lock, as every other writer of the
// store user's policy does, so a Deny another door applies while uploads
// converge survives.
func TestUploadsKeepsADenyAppliedMeanwhile(t *testing.T) {
	t.Run("scan enforcement", func(t *testing.T) {
		u := newUploads(t, "code-uploads-race-scan")
		u.srv.cfg.StoreScanner = objstore.NewMemScanner()
		enableDeploymentScanning(t, u.consoleFixture)
		requestScanning(t, u.consoleFixture, u.token, false)
		if st, out := postJSON(t, scanURL(u.consoleFixture, "titogo")+"/grant", map[string]any{}, u.token); st != http.StatusOK {
			t.Fatalf("scan grant = %d %v", st, out)
		}
		done := interleave(u, func() error {
			req, _ := http.NewRequest(http.MethodPost, scanURL(u.consoleFixture, "titogo")+"/enforce", strings.NewReader(`{"on":true}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+u.token)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				return err
			}
			res.Body.Close()
			if res.StatusCode != http.StatusOK {
				return errors.New(res.Status)
			}
			return nil
		})
		u.wantOK(u.enable("https://shop.example.com"))
		if err := <-done; err != nil {
			t.Fatalf("enforce: %v", err)
		}
		if p := u.prov.PolicyFor(u.user()); !strings.Contains(p, "s3:ExistingObjectTag/") {
			t.Fatalf("the enforcement Deny was lost:\n%s", p)
		}
	})
	t.Run("storage limit", func(t *testing.T) {
		u := newUploads(t, "code-uploads-race-storage")
		u.srv.cfg.PlanCatalog = examplePlanCatalog(t)
		acct := u.account(t)
		st := storageRow(acct, 2_000_000_000, 1_500_000_000, planNow.Add(-10*24*time.Hour))
		st.NoticeAt = planNow.Add(-9 * 24 * time.Hour)
		done := interleave(u, func() error {
			return u.srv.convergeStorageDeny(context.Background(), acct, st, true, planNow)
		})
		u.wantOK(u.enable("https://shop.example.com"))
		if err := <-done; err != nil {
			t.Fatalf("storage convergence: %v", err)
		}
		if rec := storedRecord(t, u.consoleFixture, "titogo"); rec.WritesDenied == nil {
			t.Fatal("the storage convergence did not deny writes")
		}
		if !uploadsPolicyDeniesWrites(t, u.prov.PolicyFor(u.user())) {
			t.Fatalf("the write Deny was lost:\n%s", u.prov.PolicyFor(u.user()))
		}
	})
}

// uploadsPolicyDeniesWrites: the policy holds the unconditional
// s3:PutObject Deny of a store past its storage grace.
func uploadsPolicyDeniesWrites(t *testing.T, doc string) bool {
	t.Helper()
	var p struct {
		Statement []struct {
			Effect    string
			Action    []string
			Condition map[string]any
		}
	}
	if err := json.Unmarshal([]byte(doc), &p); err != nil {
		t.Fatalf("policy %q: %v", doc, err)
	}
	for _, st := range p.Statement {
		if st.Effect == "Deny" && len(st.Action) == 1 && st.Action[0] == "s3:PutObject" && st.Condition == nil {
			return true
		}
	}
	return false
}

// uploadsHookBuckets is the fake with PutUploads replaceable.
type uploadsHookBuckets struct {
	*storecfg.Fake
	put func(ctx context.Context, bucket string, origins []string) error
}

func (b *uploadsHookBuckets) PutUploads(ctx context.Context, bucket string, origins []string) error {
	if b.put != nil {
		return b.put(ctx, bucket, origins)
	}
	return b.Fake.PutUploads(ctx, bucket, origins)
}

// uploadsRecordFailStore fails the store record's writes while armed.
type uploadsRecordFailStore struct {
	release.Store
	key   string
	armed atomic.Bool
}

func (s *uploadsRecordFailStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == s.key && s.armed.Load() {
		return "", errors.New("bucket write failed")
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// Astra round 3 P2: a first enable that wrote the bucket and failed before
// its record leaves rules no record names. Status shows them, and disable
// (spec §11 A4) removes them.
func TestUploadsUnrecordedFirstWrite(t *testing.T) {
	t.Run("the CORS rule lands, the lifecycle rule fails", func(t *testing.T) {
		u := newUploads(t, "code-uploads-unrecorded-partial")
		hb := &uploadsHookBuckets{Fake: u.buckets}
		hb.put = func(_ context.Context, _ string, origins []string) error {
			u.setFacts(func(f *storecfg.Facts) { f.CORS = storecfg.UploadsCORS(origins) })
			return errors.New("lifecycle write failed")
		}
		u.srv.cfg.StoreBuckets = hb
		if r := u.enable("https://shop.example.com"); r.status != http.StatusInternalServerError {
			t.Fatalf("status = %d %s", r.status, r.raw)
		}
		if up := storedRecord(t, u.consoleFixture, "titogo").Conversion.Uploads; up != nil || u.facts().CORS == nil {
			t.Fatalf("record %+v, CORS %s", up, u.facts().CORS)
		}
		if s := u.status(); s.ans.Enabled || s.ans.BucketMatches || s.ans.Mismatch != "cors" {
			t.Fatalf("status of the half write = %s", s.raw)
		}
		u.wantOK(u.disable())
		if f := u.facts(); f.CORS != nil || f.Lifecycle != nil {
			t.Fatalf("rules left: %s %s", f.CORS, f.Lifecycle)
		}
		if s := u.status(); s.ans.Enabled || !s.ans.BucketMatches {
			t.Fatalf("status after disable = %s", s.raw)
		}
	})
	t.Run("both rules land, the record write fails", func(t *testing.T) {
		u := newUploads(t, "code-uploads-unrecorded-record")
		if _, code, _, err := eligible(t, u.consoleFixture); err != nil || code != "" {
			t.Fatalf("verify: %q %v", code, err)
		}
		fs := &uploadsRecordFailStore{Store: u.srv.cfg.Releases, key: objstore.Key(u.sqid, "titogo")}
		u.srv.cfg.Releases = fs
		hb := &uploadsHookBuckets{Fake: u.buckets}
		hb.put = func(ctx context.Context, bucket string, origins []string) error {
			err := hb.Fake.PutUploads(ctx, bucket, origins)
			fs.armed.Store(true)
			return err
		}
		u.srv.cfg.StoreBuckets = hb
		if r := u.enable("https://shop.example.com"); r.status != http.StatusInternalServerError {
			t.Fatalf("status = %d %s", r.status, r.raw)
		}
		fs.armed.Store(false)
		if up := storedRecord(t, u.consoleFixture, "titogo").Conversion.Uploads; up != nil {
			t.Fatalf("record = %+v", up)
		}
		if s := u.status(); s.ans.Enabled || s.ans.BucketMatches || s.ans.Mismatch != "lifecycle" {
			t.Fatalf("status of the unrecorded write = %s", s.raw)
		}
		u.wantOK(u.disable())
		if f := u.facts(); f.CORS != nil || f.Lifecycle != nil {
			t.Fatalf("rules left: %s %s", f.CORS, f.Lifecycle)
		}
	})
}
