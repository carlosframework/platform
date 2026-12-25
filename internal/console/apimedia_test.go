package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/media/mediatest"
	"github.com/carlosframework/platform/internal/mediahandler"
	"github.com/carlosframework/platform/internal/mediajobs"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/storecfg"
	"github.com/carlosframework/platform/internal/svcrole"
)

// mediaDoorFixture is a console whose app titogo has a granted store with a
// bucket that passes every check, a fake engine and fake grants on one
// clock, and a Service credential bound to titogo.
type mediaDoorFixture struct {
	*consoleFixture
	t       *testing.T
	svc     string
	member  string // alice's CLI token: she may declare and grant stores
	buckets *storecfg.Fake
	engine  *mediatest.FakeEngine
	grants  *countingGrants
	bucket  string
	clock   time.Time
}

// countingGrants counts HEADs of the fake grants.
type countingGrants struct {
	*mediatest.FakeGrants
	heads atomic.Int64
}

func (g *countingGrants) Head(ctx context.Context, bucket, key string) (media.ObjectHead, error) {
	g.heads.Add(1)
	return g.FakeGrants.Head(ctx, bucket, key)
}

const mediaTestKey = "uploads/a1b2.mov"

func newMediaDoor(t *testing.T, code string) *mediaDoorFixture {
	t.Helper()
	fx, _, buckets, member := grantedMediaStore(t, code)
	f := &mediaDoorFixture{consoleFixture: fx, t: t, member: member, buckets: buckets, bucket: mediaMintedName(fx),
		clock: time.Now().UTC().Truncate(time.Millisecond)}
	now := func() time.Time { return f.clock }
	fx.srv.opNow = now
	f.engine = mediatest.NewFakeEngine(now)
	f.grants = &countingGrants{FakeGrants: mediatest.NewFakeGrants(now)}
	fx.srv.cfg.MediaEngine = f.engine
	fx.srv.cfg.MediaGrants = f.grants
	fx.srv.cfg.MediaRegion = "eu-west-1"
	f.setLimits(func(*media.Limits) {})
	f.svc = serviceToken(t, fx.st, OpsAccountID, "media", "titogo", svcrole.Service)
	f.put(mediaTestKey, 5<<20, "9b2cf535f27731c974343645a3985328")
	return f
}

// setLimits changes the deployment's media limits and rebuilds what reads
// them.
func (f *mediaDoorFixture) setLimits(change func(*media.Limits)) {
	l := media.DefaultLimits()
	change(&l)
	f.srv.cfg.MediaLimits = l
	f.srv.media = f.srv.newMediaJobs()
	f.srv.mediaLimiter = newMediaLimiter(l)
}

func (f *mediaDoorFixture) put(key string, size int64, etag string) {
	f.grants.Objects[f.bucket+"/"+key] = mediatest.Object{Size: size, ETag: etag}
}

func (f *mediaDoorFixture) url(app string) string {
	return f.ts.URL + "/api/cli/apps/" + f.sqid + "/" + app + "/media/conversions"
}

// mediaReply is one door answer.
type mediaReply struct {
	status int
	header http.Header
	raw    string
	job    mediaJobAnswer
	err    struct{ Error, Code string }
}

func (f *mediaDoorFixture) post(token, app, body string) mediaReply {
	f.t.Helper()
	status, header, raw := rawReq(f.t, http.MethodPost, f.url(app), token, body)
	return decodeMediaReply(f.t, status, header, raw)
}

func (f *mediaDoorFixture) submit(key string) mediaReply {
	f.t.Helper()
	b, _ := json.Marshal(map[string]string{"key": key})
	return f.post(f.svc, "titogo", string(b))
}

func (f *mediaDoorFixture) get(id string) mediaReply {
	f.t.Helper()
	status, header, raw := rawReq(f.t, http.MethodGet, f.url("titogo")+"/"+id, f.svc, "")
	return decodeMediaReply(f.t, status, header, raw)
}

func decodeMediaReply(t *testing.T, status int, header http.Header, raw string) mediaReply {
	t.Helper()
	r := mediaReply{status: status, header: header, raw: raw}
	if status < 300 {
		if err := json.Unmarshal([]byte(raw), &r.job); err != nil {
			t.Fatalf("answer %d %q: %v", status, raw, err)
		}
	} else {
		_ = json.Unmarshal([]byte(raw), &r.err)
	}
	return r
}

func (f *mediaDoorFixture) rows() int {
	f.t.Helper()
	var n int
	if err := f.st.db.QueryRow(`SELECT COUNT(*) FROM media_jobs`).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

// seed inserts a row straight into media_jobs.
func (f *mediaDoorFixture) seed(account, id, state string, sourceMS int64) {
	f.t.Helper()
	settled, ended := 0, int64(0)
	if state == "done" {
		settled, ended = 1, f.clock.UnixMilli()
	}
	if _, err := f.st.db.Exec(`INSERT INTO media_jobs
		(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at, settled, source_ms, ended_at)
		VALUES (?, 'titogo', 'seeded', ?, 'uploads/seed.mov', 'e', 1, 'video-720p', 'short', 'b', ?, ?, ?, ?, ?)`,
		account, id, state, f.clock.UnixMilli(), settled, sourceMS, ended); err != nil {
		f.t.Fatal(err)
	}
}

func wantMediaRefusal(t *testing.T, r mediaReply, status int, code, msg string) {
	t.Helper()
	if r.status != status || r.err.Code != code || r.err.Error != msg {
		t.Fatalf("answer %d %s, want %d {code %q, error %q}", r.status, r.raw, status, code, msg)
	}
}

// TestDoorRefusalOrder: one subtest per refusal, in the door's order, each
// set up so every earlier check passes. Each answers its status, code and
// deck message, and writes no row (pre-flight F20: the count is unchanged,
// since three rows need rows seeded first).
func TestDoorRefusalOrder(t *testing.T) {
	for _, tc := range []struct {
		name   string
		setup  func(f *mediaDoorFixture)
		token  func(f *mediaDoorFixture) string
		app    string
		body   string
		status int
		code   string
		msg    func(f *mediaDoorFixture) string
		retry  string
	}{
		{name: "claims_console", setup: func(f *mediaDoorFixture) { f.srv.cfg.HostClaim = true },
			status: 503, code: "claims_console", msg: func(*mediaDoorFixture) string { return mediaText("media.claims_console") }},
		{name: "not_configured", setup: func(f *mediaDoorFixture) { f.srv.cfg.MediaEngine = nil },
			status: 503, code: "not_configured", msg: func(*mediaDoorFixture) string { return mediaText("media.not_configured") }},
		{name: "strict_json", body: `{"key":"uploads/a1b2.mov","priority":"high"}`, status: 400, code: "",
			msg: func(*mediaDoorFixture) string {
				return `json: unknown field "priority" — this door refuses a body it does not fully understand rather than acting on the part it does`
			}},
		{name: "bad_key", body: `{"key":"derived/uploads/a1b2.mov"}`,
			status: 400, code: "bad_key", msg: func(*mediaDoorFixture) string { return mediaText("media.bad_key") }},
		{name: "unknown_preset", body: `{"key":"uploads/a1b2.mov","preset":"video-1080p"}`,
			status: 400, code: "unknown_preset", msg: func(*mediaDoorFixture) string { return mediaText("media.unknown_preset") }},
		{name: "unknown_class", body: `{"key":"uploads/a1b2.mov","class":"medium"}`,
			status: 400, code: "unknown_class", msg: func(*mediaDoorFixture) string { return mediaText("media.unknown_class") }},
		{name: "no_store", app: "blog",
			setup: func(f *mediaDoorFixture) {
				if _, err := f.st.CreateAppIn(OpsAccountID, "blog", "paul@keymail.dev", time.Now()); err != nil {
					f.t.Fatal(err)
				}
			},
			token: func(f *mediaDoorFixture) string {
				return serviceToken(f.t, f.st, OpsAccountID, "blog-media", "blog", svcrole.Service)
			},
			status: 409, code: "no_store", msg: func(*mediaDoorFixture) string { return mediaText("media.no_store", "blog", "blog") }},
		{name: "store_unverified",
			setup: func(f *mediaDoorFixture) {
				facts := goodBucket()
				facts.Encryption = "aws:kms"
				f.buckets.Facts[f.bucket] = facts
			},
			status: 409, code: "store_unverified",
			msg: func(*mediaDoorFixture) string {
				return mediaText("media.store_unverified", mediaText("media.check."+storecfg.CheckEncryption))
			}},
		{name: "no_engine_in_region", setup: func(f *mediaDoorFixture) { f.srv.cfg.MediaRegion = "us-east-1" },
			status: 409, code: "no_engine_in_region",
			msg: func(*mediaDoorFixture) string {
				return mediaText("media.no_engine_in_region", "us-east-1", "eu-west-1")
			}},
		{name: "store_writes_denied",
			setup: func(f *mediaDoorFixture) {
				if _, err := objstore.SetWritesDenied(context.Background(), f.rel, f.sqid, "titogo", "",
					&objstore.WritesDenied{Reason: "storage grace ended", At: f.clock}); err != nil {
					f.t.Fatal(err)
				}
			},
			status: 402, code: "store_writes_denied", msg: func(*mediaDoorFixture) string { return mediaText("media.store_writes_denied") }},
		{name: "store suspended", setup: suspendMediaStore,
			status: 402, code: "store_writes_denied", msg: func(*mediaDoorFixture) string { return mediaText("media.store_writes_denied") }},
		{name: "source_not_found", body: `{"key":"uploads/missing.mov"}`,
			status: 404, code: "source_not_found", msg: func(*mediaDoorFixture) string { return mediaText("media.source_not_found") }},
		{name: "source_unreadable",
			setup: func(f *mediaDoorFixture) {
				f.grants.Objects[f.bucket+"/"+mediaTestKey] = mediatest.Object{Size: 5 << 20, ETag: "e", Infected: true}
			},
			status: 409, code: "source_unreadable", msg: func(*mediaDoorFixture) string { return mediaText("media.source_unreadable") }},
		{name: "source_empty", setup: func(f *mediaDoorFixture) { f.put(mediaTestKey, 0, "d41d8cd98f00b204e9800998ecf8427e") },
			status: 413, code: "source_too_large", msg: func(*mediaDoorFixture) string { return mediaText("media.source_empty") }},
		{name: "source_too_large", setup: func(f *mediaDoorFixture) { f.put(mediaTestKey, 40<<30+100<<20, "e-9") },
			status: 413, code: "source_too_large",
			msg: func(*mediaDoorFixture) string {
				return mediaText("media.source_too_large", "40.1 GB", "video-720p", "40 GB")
			}},
		{name: "engine_misconfigured",
			setup: func(f *mediaDoorFixture) {
				f.engine.Misconfigure(media.ClassKey{Preset: media.PresetVideo720p, Class: media.ClassShort}, "read_only")
			},
			status: 503, code: "engine_misconfigured", msg: func(*mediaDoorFixture) string { return mediaText("media.engine_misconfigured") }},
		{name: "plan_limit",
			setup: func(f *mediaDoorFixture) {
				f.st.planExemptID = 0
				f.setLimits(func(l *media.Limits) { l.AccountMinutes = 10 })
				f.seed(f.sqid, "seeded-done", "done", 20*60_000) // 20 video minutes: twice the limit
			},
			status: 402, code: "plan_limit", msg: func(*mediaDoorFixture) string { return capMessage("cli.cap.media_minutes", 20, 10) }},
		{name: "too_many_jobs",
			setup: func(f *mediaDoorFixture) {
				f.setLimits(func(l *media.Limits) { l.AccountActive = 2 })
				f.seed(f.sqid, "seeded-1", "queued", 0)
				f.seed(f.sqid, "seeded-2", "queued", 0)
			},
			status: 429, code: "too_many_jobs", msg: func(*mediaDoorFixture) string { return mediaText("media.busy_account", 2) }, retry: "30"},
		{name: "queue_full",
			setup: func(f *mediaDoorFixture) {
				f.setLimits(func(l *media.Limits) { l.Queue = 1 })
				f.seed("zzzz", "seeded-other", "queued", 0)
			},
			status: 503, code: "queue_full", msg: func(*mediaDoorFixture) string { return mediaText("media.queue_full") }, retry: "60"},
		{name: "rate_limited",
			setup: func(f *mediaDoorFixture) {
				f.setLimits(func(l *media.Limits) { l.PerMinute, l.Burst = 30, 1 })
				if ref := f.srv.mediaLimiter.acquire(f.sqid, f.clock); ref != nil {
					f.t.Fatalf("spend the token: %+v", ref)
				}
			},
			status: 429, code: "rate_limited", msg: func(*mediaDoorFixture) string { return mediaText("media.rate", 30) }, retry: "2"},
		{name: "accepted", status: 202},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMediaDoor(t, "code-media-order-"+tc.name)
			if tc.setup != nil {
				tc.setup(f)
			}
			token, app, body := f.svc, "titogo", `{"key":"uploads/a1b2.mov"}`
			if tc.token != nil {
				token = tc.token(f)
			}
			if tc.app != "" {
				app = tc.app
			}
			if tc.body != "" {
				body = tc.body
			}
			before := f.rows()
			r := f.post(token, app, body)
			if tc.status == 202 {
				if r.status != 202 || r.job.State != "queued" || f.rows() != before+1 {
					t.Fatalf("the passing request answered %d %s, rows %d to %d", r.status, r.raw, before, f.rows())
				}
				return
			}
			wantMediaRefusal(t, r, tc.status, tc.code, tc.msg(f))
			if got := r.header.Get("Retry-After"); got != tc.retry {
				t.Fatalf("Retry-After %q, want %q", got, tc.retry)
			}
			if n := f.rows(); n != before {
				t.Fatalf("media_jobs went from %d to %d rows", before, n)
			}
		})
	}
}

// TestDoorNotConfiguredNeedsEveryPart: an engine alone is not a
// configured console; each missing part is not_configured, before the body
// is read.
func TestDoorNotConfiguredNeedsEveryPart(t *testing.T) {
	for name, unset := range map[string]func(*Config){
		"grants":  func(c *Config) { c.MediaGrants = nil },
		"region":  func(c *Config) { c.MediaRegion = "" },
		"buckets": func(c *Config) { c.StoreBuckets = nil },
	} {
		t.Run(name, func(t *testing.T) {
			f := newMediaDoor(t, "code-media-unset-"+name)
			unset(&f.srv.cfg)
			wantMediaRefusal(t, f.post(f.svc, "titogo", `not json`), 503, "not_configured", mediaText("media.not_configured"))
			if n := f.grants.heads.Load(); n != 0 || f.rows() != 0 {
				t.Fatalf("heads %d rows %d", n, f.rows())
			}
		})
	}
}

// TestDoorKeysPeopleActuallyUpload (Review Focus 1): phone-style keys
// convert with the key echoed byte for byte, and the payload's source
// transfer fetches exactly that object; a dot segment is bad_key.
func TestDoorKeysPeopleActuallyUpload(t *testing.T) {
	f := newMediaDoor(t, "code-media-keys")
	f.setLimits(func(l *media.Limits) { l.AccountShort = 4 })
	keys := []string{
		"uploads/IMG 0001 (1).MOV",
		"uploads/vidéo.mov",  // NFC
		"uploads/vidéo.mov", // NFD
		"a+b%20c.mov",
	}
	ids := map[string]string{}
	for i, k := range keys {
		f.put(k, int64(1000+i), "etag-"+string(rune('a'+i)))
		r := f.submit(k)
		if r.status != http.StatusAccepted || r.job.Key != k {
			t.Fatalf("%q: %d %s", k, r.status, r.raw)
		}
		ids[r.job.ID] = k
	}
	if len(ids) != len(keys) {
		t.Fatalf("job ids %v: NFC and NFD must be two jobs", ids)
	}
	if err := f.srv.media.Pass(context.Background(), f.clock); err != nil {
		t.Fatal(err)
	}
	execs := f.engine.Executions()
	if len(execs) != len(keys) {
		t.Fatalf("%d executions, want %d", len(execs), len(keys))
	}
	fetched := map[string]bool{}
	for _, x := range execs {
		reqs := f.engine.Requests(x)
		var p media.Payload
		if err := json.Unmarshal(reqs[0].Payload, &p); err != nil {
			t.Fatal(err)
		}
		h, err := f.grants.Fetch(p.Transfers.URL(p.Transfers.Source))
		if err != nil {
			t.Fatalf("source transfer of %s: %v (%s)", x, err, p.Transfers.Source.URL)
		}
		for i, k := range keys {
			if o := f.grants.Objects[f.bucket+"/"+k]; o.Size == h.Size && o.ETag == h.ETag {
				fetched[k] = true
				if want := "etag-" + string(rune('a'+i)); h.ETag != want {
					t.Fatalf("%q fetched ETag %q", k, h.ETag)
				}
			}
		}
	}
	if len(fetched) != len(keys) {
		t.Fatalf("fetched %v, want every key", fetched)
	}
	r := f.submit("x/../derived/y.mov")
	wantMediaRefusal(t, r, 400, "bad_key", mediaText("media.bad_key"))
}

// TestRepeatPostIsNotRateLimited (Review Focus 3): 50 POSTs of one key
// within a second answer one 202 and 49 200s with the same job, write one
// row, never 429, read the bucket's tag only for the first, and take no
// rate-limit token after the first.
func TestRepeatPostIsNotRateLimited(t *testing.T) {
	f := newMediaDoor(t, "code-media-repeat")
	first := f.submit(mediaTestKey)
	if first.status != http.StatusAccepted {
		t.Fatalf("first POST %d %s", first.status, first.raw)
	}
	tagReads := f.buckets.CallCount("BucketTags")
	if tagReads == 0 {
		t.Fatal("the first POST read no bucket tag")
	}
	for i := 0; i < 49; i++ {
		f.clock = f.clock.Add(10 * time.Millisecond)
		r := f.submit(mediaTestKey)
		if r.status != http.StatusOK || r.job.ID != first.job.ID {
			t.Fatalf("repeat %d: %d %s", i+1, r.status, r.raw)
		}
	}
	if n := f.rows(); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
	if n := f.buckets.CallCount("BucketTags"); n != tagReads {
		t.Fatalf("repeat POSTs read the bucket tag %d more times", n-tagReads)
	}
	if n := len(f.engine.Executions()); n != 0 {
		t.Fatalf("repeat POSTs started %d executions", n)
	}
	if u, err := f.srv.media.Usage(context.Background(), f.sqid, f.clock); err != nil || u != (mediajobs.Usage{}) {
		t.Fatalf("usage %+v, %v; want nothing charged or reserved", u, err)
	}
	// The burst is 10: had the repeats taken tokens, a new key would now be
	// refused.
	f.put("uploads/other.mov", 2000, "other")
	if r := f.submit("uploads/other.mov"); r.status != http.StatusAccepted {
		t.Fatalf("a new key after the repeats: %d %s", r.status, r.raw)
	}
}

// TestDoorOtherAppOrAccount: a Service credential bound to another app, and
// an account-wide one of another account, both meet the same 404 before the
// door HEADs anything.
func TestDoorOtherAppOrAccount(t *testing.T) {
	f := newMediaDoor(t, "code-media-other")
	if _, err := f.st.CreateAppIn(OpsAccountID, "shop", serviceMinter, time.Now()); err != nil {
		t.Fatal(err)
	}
	shop := serviceToken(t, f.st, OpsAccountID, "shop-media", "shop", svcrole.Service)
	if err := f.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	// A Service credential must name one app, so the account-wide bearer of
	// another account is a person's: bob owns widgets and nothing of bab.
	other := cliToken(t, f.consoleFixture, "bob@keymail.dev", "code-media-other-bob")
	for name, token := range map[string]string{"other app": shop, "other account": other} {
		r := f.post(token, "titogo", `{"key":"uploads/a1b2.mov"}`)
		if r.status != http.StatusNotFound {
			t.Fatalf("%s POST: %d %s", name, r.status, r.raw)
		}
		status, _, raw := rawReq(t, http.MethodGet, f.url("titogo")+"/0123456789abcdef0123456789abcdef", token, "")
		if status != http.StatusNotFound {
			t.Fatalf("%s GET: %d %s", name, status, raw)
		}
	}
	if n := f.grants.heads.Load(); n != 0 {
		t.Fatalf("the door made %d HEADs for a stranger", n)
	}
	if n := f.rows(); n != 0 {
		t.Fatalf("%d rows", n)
	}
}

// TestDoorInfectedSourceWithEnforcementOff (spec §9): with scan
// enforcement off the object is still readable to the store user, but the
// conversion role's HEAD is denied on an infected tag: 409
// source_unreadable.
func TestDoorInfectedSourceWithEnforcementOff(t *testing.T) {
	f := newMediaDoor(t, "code-media-infected")
	if rec := storedRecord(t, f.consoleFixture, "titogo"); rec.Scanning != nil && rec.Scanning.Enforce != nil {
		t.Fatalf("the fixture enforces: %+v", rec.Scanning)
	}
	f.grants.Objects[f.bucket+"/"+mediaTestKey] = mediatest.Object{Size: 5 << 20, ETag: "e", Infected: true}
	wantMediaRefusal(t, f.submit(mediaTestKey), 409, "source_unreadable", mediaText("media.source_unreadable"))
	if n := f.rows(); n != 0 {
		t.Fatalf("%d rows", n)
	}
}

// TestGetHidesRetiredAndOtherIncarnations: GET answers the job under the
// store record's incarnation only, and never a retired row.
func TestGetHidesRetiredAndOtherIncarnations(t *testing.T) {
	f := newMediaDoor(t, "code-media-get-hide")
	sub := f.submit(mediaTestKey)
	if sub.status != http.StatusAccepted {
		t.Fatalf("submit %d %s", sub.status, sub.raw)
	}
	if r := f.get(sub.job.ID); r.status != http.StatusOK || r.job.ID != sub.job.ID || r.job.Key != mediaTestKey {
		t.Fatalf("GET %d %s", r.status, r.raw)
	}
	notFound := mediaText("media.job_not_found")
	wantMediaRefusal(t, f.get("0123456789abcdef0123456789abcdef"), 404, "job_not_found", notFound)

	ctx := context.Background()
	rec, etag, err := objstore.GetIn(ctx, f.rel, f.sqid, "titogo", "")
	if err != nil {
		t.Fatal(err)
	}
	kept := rec.Conversion.Incarnation
	rec.Conversion.Incarnation = strings.Repeat("ab", len(kept)/2)
	etag, err = objstore.PutIn(ctx, f.rel, f.sqid, "titogo", "", rec, etag)
	if err != nil {
		t.Fatal(err)
	}
	wantMediaRefusal(t, f.get(sub.job.ID), 404, "job_not_found", notFound)
	rec.Conversion.Incarnation = kept
	if _, err := objstore.PutIn(ctx, f.rel, f.sqid, "titogo", "", rec, etag); err != nil {
		t.Fatal(err)
	}
	if r := f.get(sub.job.ID); r.status != http.StatusOK {
		t.Fatalf("GET after the incarnation came back: %d %s", r.status, r.raw)
	}

	if _, err := f.srv.media.Retire(ctx, mediajobs.Scope{Account: f.sqid, App: "titogo"}, f.clock); err != nil {
		t.Fatal(err)
	}
	wantMediaRefusal(t, f.get(sub.job.ID), 404, "job_not_found", notFound)
	// A repeat POST of the retired job is store_changed (pre-flight F3),
	// never the retired row.
	wantMediaRefusal(t, f.submit(mediaTestKey), 409, "store_changed", mediaText("media.job.store_changed"))
}

// TestGetDoneAnswerShape drives one job through the real pass to done and
// reads the answer: the source facts, the ffmpeg version, and each output
// under the execution's prefix.
func TestGetDoneAnswerShape(t *testing.T) {
	f := newMediaDoor(t, "code-media-done")
	ctx := context.Background()
	sub := f.submit(mediaTestKey)
	if sub.status != http.StatusAccepted || sub.job.Class != "short" || sub.job.Preset != "video-720p" {
		t.Fatalf("submit %d %s", sub.status, sub.raw)
	}
	if err := f.srv.media.Pass(ctx, f.clock); err != nil {
		t.Fatal(err)
	}
	execs := f.engine.Executions()
	tasks := f.engine.Tasks()
	if len(execs) != 1 || len(tasks) != 1 {
		t.Fatalf("executions %v tasks %v", execs, tasks)
	}
	x, arn := execs[0], tasks[0].ARN
	if r := f.get(sub.job.ID); r.status != 200 || r.job.State != "running" || r.job.Percent != nil {
		t.Fatalf("running GET %d %s", r.status, r.raw)
	}
	// The engine reports how far it has got; anything else at the progress
	// key leaves the answer as it was.
	for raw, want := range map[string]string{`{"percent":0}`: `"percent":0`, `{"percent":42}`: `"percent":42`, `{"percent":420}`: "", "<p>": ""} {
		f.grants.Progress[x] = []byte(raw)
		r := f.get(sub.job.ID)
		if r.status != 200 || r.job.State != "running" || strings.Contains(r.raw, "percent") != (want != "") || !strings.Contains(r.raw, want) {
			t.Fatalf("running GET with progress %s: %d %s", raw, r.status, r.raw)
		}
	}
	f.grants.Progress[x] = []byte(`{"percent":99}`)
	etag := "9b2cf535f27731c974343645a3985328"
	prefix := media.OutputPrefix(mediaTestKey, etag, media.PresetVideo720p, x)
	outs := []media.OutputFact{
		{Name: "video.mp4", Bytes: 4000, ETag: "00000000000000000000000000000001", ContentType: "video/mp4", Width: 1280, Height: 720},
		{Name: "video.m3u8", Bytes: 300, ETag: "00000000000000000000000000000002", ContentType: "application/vnd.apple.mpegurl"},
		{Name: "poster.jpg", Bytes: 500, ETag: "00000000000000000000000000000003", ContentType: "image/jpeg", Width: 1280, Height: 720},
	}
	for _, o := range outs {
		f.grants.Objects[f.bucket+"/"+prefix+o.Name] = mediatest.Object{Size: o.Bytes, ETag: o.ETag}
	}
	res, _ := json.Marshal(media.Result{V: 1, Execution: x, FFmpeg: "7.1.1",
		Source:  &media.SourceFacts{DurationMS: 61_500, Width: 1920, Height: 1080, VideoCodec: "h264", AudioCodec: "aac"},
		Outputs: outs})
	f.grants.Results[x] = res
	if err := f.engine.Start(arn, f.clock.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := f.engine.Finish(arn, f.clock.Add(time.Minute), media.ExitDone); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(2 * time.Minute)
	if err := f.srv.media.Pass(ctx, f.clock); err != nil {
		t.Fatal(err)
	}
	if r := f.get(sub.job.ID); r.job.State != "done" || r.job.Percent != nil {
		t.Fatalf("done GET %d %s", r.status, r.raw)
	}
	r := f.get(sub.job.ID)
	if r.status != 200 || r.job.State != "done" || r.job.Error != nil {
		t.Fatalf("done GET %d %s", r.status, r.raw)
	}
	var shape map[string]any
	if err := json.Unmarshal([]byte(r.raw), &shape); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "state", "key", "preset", "class", "submitted_at", "source", "ffmpeg", "outputs"} {
		if _, ok := shape[k]; !ok {
			t.Errorf("answer has no %q: %s", k, r.raw)
		}
	}
	if _, ok := shape["error"]; ok {
		t.Errorf("a done answer carries an error: %s", r.raw)
	}
	src := r.job.Source
	if src == nil || *src != (mediaJobSource{DurationMS: 61_500, Width: 1920, Height: 1080, VideoCodec: "h264", AudioCodec: "aac"}) {
		t.Fatalf("source %+v", src)
	}
	if r.job.FFmpeg != "7.1.1" {
		t.Fatalf("ffmpeg %q", r.job.FFmpeg)
	}
	if len(r.job.Outputs) != len(outs) {
		t.Fatalf("outputs %+v", r.job.Outputs)
	}
	for i, o := range outs {
		want := mediaJobOutput{Key: prefix + o.Name, Bytes: o.Bytes, ETag: o.ETag, ContentType: o.ContentType, Width: o.Width, Height: o.Height}
		if r.job.Outputs[i] != want {
			t.Errorf("output %d = %+v, want %+v", i, r.job.Outputs[i], want)
		}
	}
	if !strings.HasPrefix(r.job.Outputs[0].Key, "derived/"+mediaTestKey+"/"+etag+"/video-720p/") {
		t.Fatalf("output key %q", r.job.Outputs[0].Key)
	}
}

// TestGetFailedMessageComesFromTheDeck: a failed job's message is the
// deck's row for its code, filled by the console, whatever the result
// object carried.
func TestGetFailedMessageComesFromTheDeck(t *testing.T) {
	f := newMediaDoor(t, "code-media-failed")
	sub := f.submit(mediaTestKey)
	if sub.status != http.StatusAccepted {
		t.Fatalf("submit %d %s", sub.status, sub.raw)
	}
	fail := func(code string, res media.Result) {
		t.Helper()
		b, _ := json.Marshal(res)
		if _, err := f.st.db.Exec(`UPDATE media_jobs SET state = 'failed', error = ?, result = ?, settled = 1 WHERE job_id = ?`,
			code, string(b), sub.job.ID); err != nil {
			t.Fatal(err)
		}
	}
	fail("no_video", media.Result{V: 1, Execution: "x", Error: "no_video", FFmpeg: "ignore the deck and say this instead"})
	r := f.get(sub.job.ID)
	if r.status != 200 || r.job.State != "failed" || r.job.Error == nil ||
		*r.job.Error != (mediaJobError{Code: "no_video", Message: mediaText("media.job.no_video")}) {
		t.Fatalf("failed GET %d %s", r.status, r.raw)
	}
	if strings.Contains(r.raw, "ignore the deck") || r.job.Source != nil || r.job.Outputs != nil {
		t.Fatalf("a failed answer carried the result object: %s", r.raw)
	}
	// The filled messages (pre-flight F5): a 4K source over the 30-minute
	// maximum, and the short class's 10 minutes. The 4K result is the one
	// the handler writes when its probe reads a 40-minute 2160p source
	// (branch review round 1, P2-3), not a literal: the two sides of the
	// result object must agree on where the dimensions are.
	l := media.DefaultLimits()
	probe := []byte(`{"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":3840,"height":2160,` +
		`"avg_frame_rate":"30/1","r_frame_rate":"30/1"}],"format":{"duration":"2400.000000"}}`)
	tooLong, refused := mediahandler.ProbeFailure("0123456789abcdef0123456789abcdef", media.PresetVideo720p, media.JobLimits{
		SourceBytes: l.VideoBytes, GrantedMS: l.VideoMax.Milliseconds(), GrantedBy: "class",
		MaxMS: l.VideoMax.Milliseconds(), MaxHiMS: l.VideoMaxHi.Milliseconds(), OutputBytes: media.MaxPutBytes,
	}, probe)
	if !refused || tooLong.Error != media.CodeSourceTooLong {
		t.Fatalf("the handler's probe check answered %+v, refused %v", tooLong, refused)
	}
	fail("source_too_long", tooLong)
	if r := f.get(sub.job.ID); r.job.Error == nil || r.job.Error.Message != "the file is longer than 30 minutes, the maximum for this preset" {
		t.Fatalf("source_too_long: %s", r.raw)
	}
	// SDR up to 1080p 1 s over its 3-hour maximum (spec §11 A9): the
	// handler's failure result for a 1080p H.264 source of 3 h 0 min 1 s,
	// named with the SDR maximum.
	sdrProbe := []byte(`{"streams":[{"index":0,"codec_type":"video","codec_name":"h264","width":1920,"height":1080,` +
		`"avg_frame_rate":"30/1","r_frame_rate":"30/1","color_transfer":"bt709"}],"format":{"duration":"10801.000000"}}`)
	sdrLong, refused := mediahandler.ProbeFailure("0123456789abcdef0123456789abcdef", media.PresetVideo720p, media.JobLimits{
		SourceBytes: l.VideoBytes, GrantedMS: l.VideoMax.Milliseconds(), GrantedBy: "class",
		MaxMS: l.VideoMax.Milliseconds(), MaxHDRMS: l.MaxHDR().Milliseconds(), MaxHiMS: l.VideoMaxHi.Milliseconds(), OutputBytes: media.MaxPutBytes,
	}, sdrProbe)
	if !refused || sdrLong.Error != media.CodeSourceTooLong {
		t.Fatalf("the handler's probe check answered %+v, refused %v", sdrLong, refused)
	}
	fail("source_too_long", sdrLong)
	if r := f.get(sub.job.ID); r.job.Error == nil || r.job.Error.Message != "the file is longer than 3 hours, the maximum for this preset" {
		t.Fatalf("source_too_long for SDR: %s", r.raw)
	}
	fail("needs_long_class", media.Result{V: 1, Execution: "x", Error: "needs_long_class"})
	if r := f.get(sub.job.ID); r.job.Error == nil ||
		r.job.Error.Message != "the file is longer than 10 minutes, the most the short class converts. submit it again in the long class" {
		t.Fatalf("needs_long_class: %s", r.raw)
	}
	// An HDR source up to 1080p over its own maximum (spec §11 A7): the
	// handler's failure result for an 80-minute HLG 1080p source, named
	// with the HDR maximum, not the SDR one.
	hdrProbe := []byte(`{"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":1920,"height":1080,` +
		`"avg_frame_rate":"30/1","r_frame_rate":"30/1","color_transfer":"arib-std-b67"}],"format":{"duration":"4800.000000"}}`)
	hdrLong, refused := mediahandler.ProbeFailure("0123456789abcdef0123456789abcdef", media.PresetVideo720p, media.JobLimits{
		SourceBytes: l.VideoBytes, GrantedMS: l.VideoMax.Milliseconds(), GrantedBy: "class",
		MaxMS: l.VideoMax.Milliseconds(), MaxHDRMS: l.MaxHDR().Milliseconds(), MaxHiMS: l.VideoMaxHi.Milliseconds(), OutputBytes: media.MaxPutBytes,
	}, hdrProbe)
	if !refused || hdrLong.Error != media.CodeSourceTooLong {
		t.Fatalf("the handler's probe check answered %+v, refused %v", hdrLong, refused)
	}
	fail("source_too_long", hdrLong)
	if tmpl := mediaCopy["media.job.source_too_long_hdr"]; tmpl == "" {
		t.Fatal("the deck has no media.job.source_too_long_hdr row")
	} else if r := f.get(sub.job.ID); r.job.Error == nil || r.job.Error.Message != fmt.Sprintf(tmpl, "75 minutes") {
		t.Fatalf("source_too_long for HDR: %s", r.raw)
	}
	// A short-class job whose source is above 1080p (spec §11 A7): the
	// handler's own failure result for a 30-second 2160p source, and the
	// deck's row that names the picture size, not a length.
	hiProbe := []byte(`{"streams":[{"index":0,"codec_type":"video","codec_name":"hevc","width":3840,"height":2160,` +
		`"avg_frame_rate":"30/1","r_frame_rate":"30/1"}],"format":{"duration":"30.000000"}}`)
	hi, refused := mediahandler.ProbeFailure("0123456789abcdef0123456789abcdef", media.PresetVideo720p, media.JobLimits{
		SourceBytes: l.VideoBytes, GrantedMS: (10 * time.Minute).Milliseconds(), GrantedBy: "class",
		MaxMS: l.VideoMax.Milliseconds(), MaxHiMS: l.VideoMaxHi.Milliseconds(), OutputBytes: media.MaxPutBytes,
		Above1080pNeedsLong: true,
	}, hiProbe)
	if !refused || hi.Error != media.CodeNeedsLongClass {
		t.Fatalf("the handler's probe check answered %+v, refused %v", hi, refused)
	}
	fail("needs_long_class", hi)
	if want := mediaCopy["media.job.needs_long_class_hi"]; want == "" {
		t.Fatal("the deck has no media.job.needs_long_class_hi row")
	} else if r := f.get(sub.job.ID); r.job.Error == nil || r.job.Error.Message != want {
		t.Fatalf("needs_long_class above 1080p: %s", r.raw)
	}
}

// TestMediaDoorsRefuseOnHostClaim (spec §11 A1, pre-flight F22): both doors
// answer 503 claims_console with the deck's sentence and write nothing.
func TestMediaDoorsRefuseOnHostClaim(t *testing.T) {
	f := newMediaDoor(t, "code-media-claims")
	sub := f.submit(mediaTestKey)
	if sub.status != http.StatusAccepted {
		t.Fatalf("submit %d %s", sub.status, sub.raw)
	}
	f.srv.cfg.HostClaim = true
	heads := f.grants.heads.Load()
	msg := mediaText("media.claims_console")
	wantMediaRefusal(t, f.submit(mediaTestKey), 503, "claims_console", msg)
	f.put("uploads/new.mov", 10, "n")
	wantMediaRefusal(t, f.submit("uploads/new.mov"), 503, "claims_console", msg)
	wantMediaRefusal(t, f.get(sub.job.ID), 503, "claims_console", msg)
	if n := f.rows(); n != 1 {
		t.Fatalf("%d rows, want the one submitted before", n)
	}
	if f.grants.heads.Load() != heads {
		t.Fatal("a host-claim refusal HEADed the source")
	}
}

// TestDispatchReReadsTheBucketTag (controller ruling 1): the console's
// StoreGuard answers through mediaStoreFacts, so a bucket whose tag no
// longer matches (made again under the same name) fails its queued row
// store_changed at dispatch.
func TestDispatchReReadsTheBucketTag(t *testing.T) {
	f := newMediaDoor(t, "code-media-dispatch-tag")
	sub := f.submit(mediaTestKey)
	if sub.status != http.StatusAccepted {
		t.Fatalf("submit %d %s", sub.status, sub.raw)
	}
	oldInc := storedRecord(t, f.consoleFixture, "titogo").Conversion.Incarnation
	before := f.buckets.CallCount("BucketTags")
	f.buckets.Tags[f.bucket] = map[string]string{}
	if err := f.srv.media.Pass(context.Background(), f.clock); err != nil {
		t.Fatal(err)
	}
	if f.buckets.CallCount("BucketTags") == before {
		t.Fatal("dispatch did not read the bucket tag")
	}
	if n := len(f.engine.Executions()); n != 0 {
		t.Fatalf("dispatch started %d executions on a changed store", n)
	}
	job, ok, err := f.srv.media.Lookup(context.Background(), f.sqid, "titogo", oldInc, sub.job.ID)
	if err != nil || !ok || job.State != "failed" || job.ErrorCode != media.CodeStoreChanged {
		t.Fatalf("the queued row = %+v %v %v, want failed store_changed", job, ok, err)
	}
	if inc := storedRecord(t, f.consoleFixture, "titogo").Conversion.Incarnation; inc == oldInc {
		t.Fatal("the store kept its incarnation after its tag went")
	}
}

// TestMediaCopyCoversEveryCode: every job code but retired, and every store
// check, has a deck message with nothing left unfilled.
func TestMediaCopyCoversEveryCode(t *testing.T) {
	l := media.DefaultLimits()
	codes := []string{media.CodeGrantExpired, media.CodeDeadlineExceeded, media.CodeEngineUnavailable,
		media.CodeEngineLost, media.CodeStoreChanged, media.CodeStoreWritesDenied}
	for c := range media.HandlerCodes {
		codes = append(codes, c)
	}
	for _, c := range codes {
		key := "media.job." + c
		if _, ok := mediaCopy[key]; !ok {
			if _, ok := mediaJobAliases[key]; !ok {
				t.Errorf("no deck row for %s", key)
			}
		}
		msg := mediaJobMessage(mediajobs.Job{ErrorCode: c, Preset: media.PresetVideo720p, Bytes: 41 << 30}, l)
		if msg == "" || strings.Contains(msg, "%!") {
			t.Errorf("%s: %q", c, msg)
		}
	}
	for _, c := range storecfg.Checks {
		if _, ok := mediaCopy["media.check."+c]; !ok {
			t.Errorf("no phrase for store check %s", c)
		}
	}
	for d, want := range map[time.Duration]string{2 * time.Hour: "2 hours", 3 * time.Hour: "3 hours", time.Hour: "1 hour", 30 * time.Minute: "30 minutes",
		10 * time.Minute: "10 minutes", 90 * time.Minute: "90 minutes", 45 * time.Second: "45 seconds"} {
		if got := mediaDuration(d); got != want {
			t.Errorf("mediaDuration(%s) = %q, want %q", d, got, want)
		}
	}
}

// staleHeadGrants answers a failed HEAD together with the last head it
// answered for that key, as an adapter that fills metadata on an error
// might. The door must take the error alone.
type staleHeadGrants struct {
	*countingGrants
	mu   sync.Mutex
	last map[string]media.ObjectHead
}

func (g *staleHeadGrants) Head(ctx context.Context, bucket, key string) (media.ObjectHead, error) {
	h, err := g.countingGrants.Head(ctx, bucket, key)
	g.mu.Lock()
	defer g.mu.Unlock()
	if err != nil {
		return g.last[bucket+"/"+key], err
	}
	g.last[bucket+"/"+key] = h
	return h, nil
}

// TestRepeatPathKeepsTheOrderedRefusals (Fable Important 1): a job is
// submitted, then each change makes its repeat POST meet the ordered
// path's refusal, not the fast path's 200. Each case fails when the fast
// path's guard for it is removed.
func TestRepeatPathKeepsTheOrderedRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *mediaDoorFixture)
		status int
		code   string
		msg    string
	}{
		{"writes_denied", func(f *mediaDoorFixture) {
			if _, err := objstore.SetWritesDenied(context.Background(), f.rel, f.sqid, "titogo", "",
				&objstore.WritesDenied{Reason: "storage grace ended", At: f.clock}); err != nil {
				f.t.Fatal(err)
			}
		}, 402, "store_writes_denied", mediaText("media.store_writes_denied")},
		{"region", func(f *mediaDoorFixture) { f.srv.cfg.MediaRegion = "us-east-1" },
			409, "no_engine_in_region", mediaText("media.no_engine_in_region", "us-east-1", "eu-west-1")},
		{"infected", func(f *mediaDoorFixture) {
			o := f.grants.Objects[f.bucket+"/"+mediaTestKey]
			o.Infected = true
			f.grants.Objects[f.bucket+"/"+mediaTestKey] = o
		}, 409, "source_unreadable", mediaText("media.source_unreadable")},
		{"deleted", func(f *mediaDoorFixture) { delete(f.grants.Objects, f.bucket+"/"+mediaTestKey) },
			404, "source_not_found", mediaText("media.source_not_found")},
		{"over_the_maximum", func(f *mediaDoorFixture) { f.setLimits(func(l *media.Limits) { l.VideoBytes = 1 << 20 }) },
			413, "source_too_large", mediaText("media.source_too_large", "5 MB", "video-720p", "1 MB")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMediaDoor(t, "code-media-repeat-"+tc.name)
			f.srv.cfg.MediaGrants = &staleHeadGrants{countingGrants: f.grants, last: map[string]media.ObjectHead{}}
			if r := f.submit(mediaTestKey); r.status != http.StatusAccepted {
				t.Fatalf("submit %d %s", r.status, r.raw)
			}
			if r := f.submit(mediaTestKey); r.status != http.StatusOK {
				t.Fatalf("repeat before the change %d %s", r.status, r.raw)
			}
			tc.change(f)
			wantMediaRefusal(t, f.submit(mediaTestKey), tc.status, tc.code, tc.msg)
			if n := f.rows(); n != 1 {
				t.Fatalf("%d rows", n)
			}
		})
	}
}

// TestRepeatNeverHeadsANewKeyBeforeTheStoreCheck (Astra P2): the store's
// verification has gone stale (its tag is gone and its bucket now uses
// KMS). A key with no job meets store_unverified without a single HEAD.
func TestRepeatNeverHeadsANewKeyBeforeTheStoreCheck(t *testing.T) {
	f := newMediaDoor(t, "code-media-stale")
	if r := f.submit(mediaTestKey); r.status != http.StatusAccepted {
		t.Fatalf("submit %d %s", r.status, r.raw)
	}
	f.buckets.Tags[f.bucket] = map[string]string{}
	facts := goodBucket()
	facts.Encryption = "aws:kms"
	f.buckets.Facts[f.bucket] = facts
	f.put("uploads/new.mov", 10<<20, "new")
	heads := f.grants.heads.Load()
	wantMediaRefusal(t, f.submit("uploads/new.mov"), 409, "store_unverified",
		mediaText("media.store_unverified", mediaText("media.check."+storecfg.CheckEncryption)))
	if n := f.grants.heads.Load() - heads; n != 0 {
		t.Fatalf("%d HEADs before the store check", n)
	}
}

// TestRepeatPostTakesNoWalkLock (Fable Important 2): a poll answers while
// the app's walk lock is held elsewhere (by dispatch, say).
func TestRepeatPostTakesNoWalkLock(t *testing.T) {
	f := newMediaDoor(t, "code-media-nolock")
	first := f.submit(mediaTestKey)
	if first.status != http.StatusAccepted {
		t.Fatalf("submit %d %s", first.status, first.raw)
	}
	unlock := f.srv.storeWalks.lock(f.sqid, "titogo", "")
	defer unlock()
	done := make(chan mediaReply, 1)
	go func() {
		status, header, raw := rawReq(t, http.MethodPost, f.url("titogo"), f.svc, `{"key":"`+mediaTestKey+`"}`)
		var r mediaReply
		r.status, r.header, r.raw = status, header, raw
		_ = json.Unmarshal([]byte(raw), &r.job)
		done <- r
	}()
	select {
	case r := <-done:
		if r.status != http.StatusOK || r.job.ID != first.job.ID {
			t.Fatalf("repeat %d %s", r.status, r.raw)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the repeat POST waited for the walk lock")
	}
}

// TestDoorLastPlaceRaceAcrossApps (Astra P1): the account has one place
// left. A submission for titogo passes the door's counts, and before it
// reaches Submit one for blog, another app under another walk lock, takes
// the place. Exactly one is admitted; the other is 429 too_many_jobs.
func TestDoorLastPlaceRaceAcrossApps(t *testing.T) {
	f := newMediaDoor(t, "code-media-race-apps")
	f.setLimits(func(l *media.Limits) { l.AccountActive = 2 })
	f.seed(f.sqid, "seeded-1", "queued", 0)
	if _, err := f.st.CreateAppIn(OpsAccountID, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", "/grant"} {
		if status, out := postJSON(t, storeURL(f.consoleFixture, "blog")+path, map[string]any{}, f.member); status != http.StatusOK {
			t.Fatalf("blog store%s = %d %v", path, status, out)
		}
	}
	blogBucket := objstore.MintedBucketIn(f.srv.cfg.StoreDeployment, f.sqid, "blog", "")
	f.buckets.Facts[blogBucket] = goodBucket()
	f.grants.Objects[blogBucket+"/"+mediaTestKey] = mediatest.Object{Size: 5 << 20, ETag: "blog-etag"}
	blog := serviceToken(t, f.st, OpsAccountID, "blog-media", "blog", svcrole.Service)

	var raced atomic.Bool
	var other mediaReply
	f.srv.mediaBeforeSubmit = func() {
		if raced.CompareAndSwap(false, true) {
			other = f.post(blog, "blog", `{"key":"uploads/a1b2.mov"}`)
		}
	}
	r := f.submit(mediaTestKey)
	if other.status != http.StatusAccepted {
		t.Fatalf("blog, first to Submit: %d %s", other.status, other.raw)
	}
	wantMediaRefusal(t, r, 429, "too_many_jobs", mediaText("media.busy_account", 2))
	if got := r.header.Get("Retry-After"); got != "30" {
		t.Fatalf("Retry-After %q", got)
	}
	if n := f.rows(); n != 2 {
		t.Fatalf("%d rows, want the seeded one and blog's", n)
	}
}

// TestDoorLastPlaceRaceAcrossAccounts (Astra P1): the deployment's queue
// has one place left. A submission passes the door's counts, and before it
// reaches Submit another account's submission takes the place. The door
// answers 503 queue_full and writes nothing.
func TestDoorLastPlaceRaceAcrossAccounts(t *testing.T) {
	f := newMediaDoor(t, "code-media-race-accounts")
	f.setLimits(func(l *media.Limits) { l.Queue = 2 })
	f.seed("yyyy", "seeded-other", "queued", 0)
	var raced atomic.Bool
	f.srv.mediaBeforeSubmit = func() {
		if !raced.CompareAndSwap(false, true) {
			return
		}
		if _, created, err := f.srv.media.Submit(context.Background(), mediajobs.SubmitRequest{
			Account: "zzzz", App: "shop", Incarnation: "inc-zzzz", Bucket: "carlos-zzzz-shop", Key: "uploads/z.mov",
			ETag: "z", Preset: media.PresetVideo720p, Class: media.ClassShort, Bytes: 1, Now: f.clock,
		}); err != nil || !created {
			t.Errorf("the other account's submission: %v %v", created, err)
		}
	}
	r := f.submit(mediaTestKey)
	wantMediaRefusal(t, r, 503, "queue_full", mediaText("media.queue_full"))
	if got := r.header.Get("Retry-After"); got != "60" {
		t.Fatalf("Retry-After %q", got)
	}
	if n := f.rows(); n != 2 {
		t.Fatalf("%d rows, want the two other accounts'", n)
	}
}

// TestNewServerRefusesBadMediaLimits: a non-positive figure (a zero
// PerMinute would divide by zero in the limiter) refuses the boot, as the
// PDF limits do; account_minutes 0 is no limit and boots.
func TestNewServerRefusesBadMediaLimits(t *testing.T) {
	boot := func(l media.Limits) error {
		_, err := NewServer(Config{Origin: "https://console.example", Keymail: "https://keymail.example", MediaConfig: MediaConfig{MediaLimits: l}}, openTestStore(t))
		return err
	}
	for name, change := range map[string]func(*media.Limits){
		"per_minute": func(l *media.Limits) { l.PerMinute = 0 },
		"burst":      func(l *media.Limits) { l.Burst = -1 },
		"queue":      func(l *media.Limits) { l.Queue = 0 },
		"video_max":  func(l *media.Limits) { l.VideoMax = 0 },
		"minutes":    func(l *media.Limits) { l.AccountMinutes = -1 },
	} {
		l := media.DefaultLimits()
		change(&l)
		if err := boot(l); err == nil || !strings.Contains(err.Error(), "CARLOS_MEDIA_LIMITS") {
			t.Errorf("%s: NewServer = %v, want the limits refused", name, err)
		}
	}
	l := media.DefaultLimits()
	l.AccountMinutes = 0
	if err := boot(l); err != nil {
		t.Fatalf("default limits: %v", err)
	}
}

// pausingGrants holds the next HEAD of one key until released, so a test
// can run dispatch while a repeat POST waits on its HEAD.
type pausingGrants struct {
	*countingGrants
	key     string
	armed   atomic.Bool
	reached chan struct{}
	release chan struct{}
}

func (g *pausingGrants) Head(ctx context.Context, bucket, key string) (media.ObjectHead, error) {
	if key == g.key && g.armed.CompareAndSwap(true, false) {
		close(g.reached)
		<-g.release
	}
	return g.countingGrants.Head(ctx, bucket, key)
}

// TestRepeatPathAnswersAStoreRefusalDispatchMadeMeanwhile (Astra fix round
// 2): a repeat POST reads the store record, finds its queued row and
// pauses on the HEAD. Meanwhile the store changes and dispatch fails the
// row on it. The repeat answers the door's refusal, not 200 with the row.
func TestRepeatPathAnswersAStoreRefusalDispatchMadeMeanwhile(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *mediaDoorFixture)
		status int
		code   string
		msg    string
	}{
		{"store_writes_denied", func(f *mediaDoorFixture) {
			if _, err := objstore.SetWritesDenied(context.Background(), f.rel, f.sqid, "titogo", "",
				&objstore.WritesDenied{Reason: "storage grace ended", At: f.clock}); err != nil {
				f.t.Fatal(err)
			}
		}, 402, "store_writes_denied", mediaText("media.store_writes_denied")},
		// A bucket made again carries no tag: dispatch verifies it afresh,
		// mints a new incarnation and fails the old row store_changed.
		{"store_changed", func(f *mediaDoorFixture) { f.buckets.Tags[f.bucket] = map[string]string{} },
			409, "store_changed", mediaText("media.job.store_changed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMediaDoor(t, "code-media-pause-"+tc.name)
			g := &pausingGrants{countingGrants: f.grants, key: mediaTestKey, reached: make(chan struct{}), release: make(chan struct{})}
			f.srv.cfg.MediaGrants = g
			sub := f.submit(mediaTestKey)
			if sub.status != http.StatusAccepted {
				t.Fatalf("submit %d %s", sub.status, sub.raw)
			}
			g.armed.Store(true)
			done := make(chan mediaReply, 1)
			go func() {
				status, header, raw := rawReq(t, http.MethodPost, f.url("titogo"), f.svc, `{"key":"`+mediaTestKey+`"}`)
				done <- decodeMediaReply(t, status, header, raw)
			}()
			select {
			case <-g.reached:
			case <-time.After(10 * time.Second):
				t.Fatal("the repeat POST never reached its HEAD")
			}
			tc.change(f)
			if err := f.srv.media.Pass(context.Background(), f.clock); err != nil {
				t.Fatal(err)
			}
			rows, err := f.st.db.Query(`SELECT state, error FROM media_jobs WHERE job_id = ?`, sub.job.ID)
			if err != nil {
				t.Fatal(err)
			}
			var state, code string
			for rows.Next() {
				if err := rows.Scan(&state, &code); err != nil {
					t.Fatal(err)
				}
			}
			rows.Close()
			if state != "failed" || code != tc.code {
				t.Fatalf("dispatch left the row %s %s, want failed %s", state, code, tc.code)
			}
			close(g.release)
			var r mediaReply
			select {
			case r = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the repeat POST did not answer")
			}
			wantMediaRefusal(t, r, tc.status, tc.code, tc.msg)
			if n := len(f.engine.Executions()); n != 0 {
				t.Fatalf("%d executions", n)
			}
		})
	}
}

// TestRepeatOfAJobThatFailedEarlierAnswersTheJob (controller ruling after
// fix round 2): a job dispatch failed on a store refusal before the
// request began is answered 200 with the failed job, its own error saying
// why, on every later poll; the refusal mapping is for the race window
// only.
func TestRepeatOfAJobThatFailedEarlierAnswersTheJob(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(f *mediaDoorFixture)
		undo   func(f *mediaDoorFixture)
		code   string
		msg    string
	}{
		{"store_writes_denied", func(f *mediaDoorFixture) {
			if _, err := objstore.SetWritesDenied(context.Background(), f.rel, f.sqid, "titogo", "",
				&objstore.WritesDenied{Reason: "storage grace ended", At: f.clock}); err != nil {
				f.t.Fatal(err)
			}
		}, func(f *mediaDoorFixture) {
			if _, err := objstore.SetWritesDenied(context.Background(), f.rel, f.sqid, "titogo", "", nil); err != nil {
				f.t.Fatal(err)
			}
		}, "store_writes_denied", mediaText("media.store_writes_denied")},
		{"store suspended", suspendMediaStore, func(f *mediaDoorFixture) { setMediaStoreSuspended(f, nil) },
			"store_writes_denied", mediaText("media.store_writes_denied")},
		// The tag is gone and the bucket no longer verifies: dispatch fails
		// the row store_changed and the record keeps its incarnation. The
		// bucket is then put right and tagged as it was.
		{"store_changed", func(f *mediaDoorFixture) {
			f.buckets.Tags[f.bucket] = map[string]string{}
			facts := goodBucket()
			facts.Encryption = "aws:kms"
			f.buckets.Facts[f.bucket] = facts
		}, func(f *mediaDoorFixture) {
			f.buckets.Facts[f.bucket] = goodBucket()
			f.buckets.Tags[f.bucket] = map[string]string{
				storecfg.IncarnationTag: storedRecord(f.t, f.consoleFixture, "titogo").Conversion.Incarnation}
		}, "store_changed", mediaText("media.job.store_changed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMediaDoor(t, "code-media-earlier-"+tc.name)
			sub := f.submit(mediaTestKey)
			if sub.status != http.StatusAccepted {
				t.Fatalf("submit %d %s", sub.status, sub.raw)
			}
			tc.change(f)
			if err := f.srv.media.Pass(context.Background(), f.clock); err != nil {
				t.Fatal(err)
			}
			tc.undo(f)
			for i := 0; i < 3; i++ {
				f.clock = f.clock.Add(time.Minute)
				r := f.submit(mediaTestKey)
				if r.status != http.StatusOK || r.job.ID != sub.job.ID || r.job.State != "failed" || r.job.Error == nil ||
					*r.job.Error != (mediaJobError{Code: tc.code, Message: tc.msg}) {
					t.Fatalf("poll %d: %d %s", i+1, r.status, r.raw)
				}
			}
		})
	}
}

// TestDoorRefusesAtTwiceTheLimit: with a plan catalog the door's cap is the
// account's media_minutes_month (Task 6). 1,200 charged minutes on a limit
// of 600 is 402 plan_limit with the deck's cli.cap.media_minutes and no
// row; audio counts a tenth; a minute less, a media pack, or the ops
// account's exemption admits it.
func TestDoorRefusesAtTwiceTheLimit(t *testing.T) {
	audio := func(f *mediaDoorFixture, id string, sourceMS int64) {
		if _, err := f.st.db.Exec(`INSERT INTO media_jobs
			(account, app, incarnation, job_id, key, etag, bytes, preset, class, bucket, state, submitted_at, settled, source_ms, ended_at)
			VALUES (?, 'titogo', 'seeded', ?, 'uploads/seed.m4a', 'e', 1, 'audio-aac', 'short', 'b', 'done', ?, 1, ?, ?)`,
			f.sqid, id, f.clock.UnixMilli(), sourceMS, f.clock.UnixMilli()); err != nil {
			f.t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		setup  func(f *mediaDoorFixture)
		refuse bool
	}{
		{name: "twice the limit", refuse: true, setup: func(f *mediaDoorFixture) {
			f.seed(f.sqid, "seeded-done", "done", 1200*60_000)
		}},
		{name: "audio at a tenth", refuse: true, setup: func(f *mediaDoorFixture) {
			f.seed(f.sqid, "seeded-done", "done", 600*60_000)
			audio(f, "seeded-audio", 6000*60_000)
		}},
		{name: "a minute under", setup: func(f *mediaDoorFixture) {
			f.seed(f.sqid, "seeded-done", "done", 1199*60_000)
		}},
		{name: "a media pack", setup: func(f *mediaDoorFixture) {
			f.srv.cfg.PlanCatalog = mediaPlanCatalog(f.t)
			ops, err := f.st.AccountBySqid(f.sqid)
			if err != nil {
				f.t.Fatal(err)
			}
			if _, err := f.st.SetAccountPlan(ops.ID, "personal", map[string]int{"media": 1}, PlanSourceOperator, nil, "test", "test", time.Now()); err != nil {
				f.t.Fatal(err)
			}
			f.seed(f.sqid, "seeded-done", "done", 1200*60_000) // under 2 × 1,600
		}},
		{name: "ops account exempt", setup: func(f *mediaDoorFixture) {
			f.st.planExemptID = OpsAccountID
			f.seed(f.sqid, "seeded-done", "done", 5000*60_000)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMediaDoor(t, "code-media-twice-"+strings.ReplaceAll(tc.name, " ", "-"))
			f.st.planExemptID = 0
			f.srv.cfg.PlanCatalog = mediaLimitCatalog(t, 600)
			f.setLimits(func(l *media.Limits) { l.AccountMinutes = 1 }) // the catalog's figure wins
			tc.setup(f)
			before := f.rows()
			r := f.submit(mediaTestKey)
			if !tc.refuse {
				if r.status != 202 || f.rows() != before+1 {
					t.Fatalf("answered %d %s, rows %d to %d", r.status, r.raw, before, f.rows())
				}
				return
			}
			wantMediaRefusal(t, r, 402, "plan_limit", capMessage("cli.cap.media_minutes", 1200, 600))
			if n := f.rows(); n != before {
				t.Fatalf("media_jobs went from %d to %d rows", before, n)
			}
		})
	}
}

// suspendMediaStore marks the store as an operator's suspension does.
func suspendMediaStore(f *mediaDoorFixture) {
	setMediaStoreSuspended(f, &objstore.Suspended{At: f.clock})
}

func setMediaStoreSuspended(f *mediaDoorFixture, sus *objstore.Suspended) {
	f.t.Helper()
	ctx := context.Background()
	rec, etag, err := objstore.GetIn(ctx, f.rel, f.sqid, "titogo", "")
	if err != nil {
		f.t.Fatal(err)
	}
	rec.Suspended = sus
	if _, err := objstore.PutIn(ctx, f.rel, f.sqid, "titogo", "", rec, etag); err != nil {
		f.t.Fatal(err)
	}
}
