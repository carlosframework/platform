package console

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The sign-in gate's shared console fixture (plan "Fixtures", pre-flight
// rulings F1 and F7), built here and used by Tasks 9 to 18.

const (
	signinFxAcctID     = int64(7) // sqid bah
	signinFxApp        = "shop"
	signinFxAppsDomain = "oncarlos.com"
	signinFxBox        = "box-1"
	signinFxOwner      = "paul@keymail.dev"
	signinFxMember     = "alice@keymail.dev"
)

// signinFxOpts are newSigninFx's choices. The zero value is the production
// shape: a real S3 store over s3fake (atomic conditional writes), plain HTTP.
type signinFxOpts struct {
	// TLS serves the console as https://console.test over a CA minted for
	// the test (consoleFixtureOptions.TLS).
	TLS bool
	// DirStore puts the console on the fixture's seeded DirStore, which
	// promises no atomic conditional write: the store the sign-in gate
	// refuses.
	DirStore bool
	// S3Wrap wraps the S3 client's HTTP doer before the console or any
	// reader is built (perfLatency.Wrap).
	S3Wrap func(awss3.HTTPClient) awss3.HTTPClient
	// Tweak edits the console's Config after the fixture's own settings.
	Tweak func(*Config)
}

// signinFx is a console the sign-in gate can run on: the lifetimes gate on
// (on the lifetimes clock, which advance moves), a customer account bah
// with paul its owner and alice a member, the static app shop whose one
// record is at shop.bah.oncarlos.com, a mesh key, one box's edges file and
// heartbeat, and the console's sign-in keys made as serve makes them.
type signinFx struct {
	*consoleFixture
	clock      *lifetimesClock
	acctID     int64
	acct       string // the account's sqid
	app        string
	host       string // the app's one record, <app>.<sqid>.<apps domain>
	appsDomain string
	owner      string
	member     string
}

// useSigninClock points the lifetimes clock (lifetimesNow) at a clock
// starting at the wall clock's current second, for the life of the test,
// so a fresh fixture's clock and every box's real one agree until advance
// moves it.
func useSigninClock(t *testing.T) *lifetimesClock {
	t.Helper()
	c := &lifetimesClock{t: time.Now().UTC().Truncate(time.Second)}
	old := lifetimesNow
	lifetimesNow = c.Now
	t.Cleanup(func() { lifetimesNow = old })
	return c
}

// newSigninFx builds the fixture o describes. Never parallel: the S3 store
// and the TLS transport are set through the process (t.Setenv,
// http.DefaultTransport).
func newSigninFx(t *testing.T, o signinFxOpts) *signinFx {
	t.Helper()
	ctx := context.Background()
	clock := useSigninClock(t)
	opts := consoleFixtureOptions{WithKey: true, TLS: o.TLS, Tweak: func(c *Config) {
		c.ReservePlatformDomains = true
		c.AppsDomain = signinFxAppsDomain
		if o.Tweak != nil {
			o.Tweak(c)
		}
	}}
	if !o.DirStore {
		opts.S3 = &perfLatency{Wrap: o.S3Wrap}
	}
	cf := newConsoleFixtureWith(t, opts)
	fx := &signinFx{consoleFixture: cf, clock: clock, acctID: signinFxAcctID, acct: domains.Sqid(signinFxAcctID),
		app: signinFxApp, appsDomain: signinFxAppsDomain, owner: signinFxOwner, member: signinFxMember}
	fx.host = fx.app + "." + fx.acct + "." + fx.appsDomain
	now := clock.Now()
	if err := cf.st.CreateAccount(fx.acctID, fx.acct, "Shop", fx.owner, now); err != nil {
		t.Fatal(err)
	}
	if err := WriteAccountManifest(ctx, cf.rel, fx.acctID, fx.acct, "Shop", now); err != nil {
		t.Fatal(err)
	}
	if err := cf.st.AddMember(fx.acctID, fx.member, RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if _, err := cf.st.CreateAppIn(fx.acctID, fx.app, fx.owner, now); err != nil {
		t.Fatal(err)
	}
	// The mesh key, as the housekeeper mints it (internal/edge mesh.go):
	// 32 random bytes, hex.
	mesh := make([]byte, 32)
	if _, err := rand.Read(mesh); err != nil {
		t.Fatal(err)
	}
	if _, err := cf.rel.Put(ctx, edgeproof.MeshKeyObject, []byte(hex.EncodeToString(mesh)), ""); err != nil {
		t.Fatal(err)
	}
	// box-1: a current box with no CARLOS_REGION (no placement key), the
	// shared pool and inbound, its edges file from the box agent's writer.
	writeBoxEdges(t, cf.rel, signinFxBox, nil)
	fx.heartbeat(t)
	turnLifetimesOn(t, cf.srv, clock)
	life, err := cf.st.AppLife(fx.acctID, fx.app)
	if err != nil || life == nil {
		t.Fatalf("app life: %v %v", life, err)
	}
	rec := provision.Record{Schema: 1, Host: fx.host, Slug: fx.app, App: fx.app, Account: fx.acct,
		Channel: "stable", Kind: "static", CreatedAt: now, CreatedBy: fx.owner}
	if _, err := cf.srv.createRecordWithLifetime(onCtx(t, cf.srv), testSigninHold(cf.srv), rec, life.Lifetime); err != nil {
		t.Fatalf("create the app's record: %v", err)
	}
	// As serve does before it starts the sign-in workers.
	if err := cf.st.InitSigninSecret(ctx); err != nil {
		t.Fatal(err)
	}
	return fx
}

// heartbeat writes the box's status report at the lifetimes clock's time,
// with the production writer: running SigninGateFloor, with no carlos.prev
// and no open system apply (writeBoxReport, signin_floor_test.go).
func (fx *signinFx) heartbeat(t *testing.T) {
	t.Helper()
	writeBoxReport(t, fx.rel, signinFxBox, release.SigninGateFloor, sfDone, fx.clock.Now())
}

// advance moves the lifetimes clock by d and writes the box's heartbeat at
// the new time, so a test that waits 65 minutes still has a box that
// reported within the last ten.
func (fx *signinFx) advance(t *testing.T, d time.Duration) time.Time {
	t.Helper()
	now := fx.clock.Advance(d)
	fx.heartbeat(t)
	return now
}

// reopen builds a second console over fx's database, bucket and keys.
func (fx *signinFx) reopen(t *testing.T, gated bool, tweak func(*Config)) *consoleFixture {
	t.Helper()
	return newConsoleFixtureWith(t, consoleFixtureOptions{
		Releases: fx.rel,
		Reopen:   &consoleReopen{Path: fx.dbPath, Gated: gated},
		Tweak: func(c *Config) {
			c.Key, c.ReleasePub, c.Registry = fx.priv, fx.pub, fx.regPath
			c.ReservePlatformDomains, c.AppsDomain = true, fx.appsDomain
			if tweak != nil {
				tweak(c)
			}
		},
	})
}

func TestSigninFixture(t *testing.T) {
	ctx := context.Background()
	fx := newSigninFx(t, signinFxOpts{TLS: true})

	// The store: a real S3 store over s3fake, which honours If-Match.
	if !release.HasAtomicConditionalPut(fx.srv.cfg.Releases) {
		t.Fatalf("the console's store %T promises no atomic conditional put", fx.srv.cfg.Releases)
	}
	if _, err := fx.srv.cfg.Releases.Put(ctx, "control/signin-fixture-probe", []byte("a"), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.cfg.Releases.Put(ctx, "control/signin-fixture-probe", []byte("b"), `"not-the-etag"`); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("a Put on a stale etag = %v, want ErrCASConflict", err)
	}
	// The lifetimes gate is on, and the app's one record is on the sqid host.
	if !fx.srv.lifetimesOn() {
		t.Fatal("lifetimes are not on")
	}
	if fx.host != "shop.bah.oncarlos.com" {
		t.Fatalf("host %q", fx.host)
	}
	recs, _, err := provision.ListRecords(ctx, fx.rel, fx.acct, fx.app, 10)
	if err != nil || len(recs) != 1 || recs[0].Host != fx.host || recs[0].Kind != "static" {
		t.Fatalf("records %+v %v, want the one static record on %s", recs, err, fx.host)
	}
	// The keys are made, as serve makes them.
	if s, a := signinKeys(t, fx.st); len(s) != 32 || len(a) != 32 {
		t.Fatal("the fixture made no sign-in keys")
	}
	// The mesh key, the edges file and the heartbeat.
	for _, key := range []string{edgeproof.MeshKeyObject, "control/edges/" + signinFxBox + ".json", "status/boxes/" + signinFxBox + ".json"} {
		if _, _, err := fx.rel.Get(ctx, key); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}

	// TLS on the logical origin.
	if fx.ts.URL != signinConsoleOrigin || fx.srv.cfg.Origin != signinConsoleOrigin {
		t.Fatalf("ts.URL %q, Origin %q, want both %q", fx.ts.URL, fx.srv.cfg.Origin, signinConsoleOrigin)
	}
	res, err := http.Get(fx.ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.TLS == nil || res.StatusCode != http.StatusOK {
		t.Fatalf("healthz = %d, TLS %v", res.StatusCode, res.TLS != nil)
	}
	// The helpers that build on fx.ts.URL: signUp (its OAuth assertion
	// included) through signInPaul, sessionToken, cliToken and rawReq.
	fx.setUser(fx.owner)
	c := signInPaul(t, fx.consoleFixture)
	if sessionToken(t, fx.consoleFixture, c) == "" {
		t.Fatal("no session")
	}
	if code, _, _ := get(t, c, fx.ts.URL+"/a/"+fx.acct+"/apps/"+fx.app); code != http.StatusOK {
		t.Fatalf("the owner's app page = %d", code)
	}
	token := cliToken(t, fx.consoleFixture, fx.member, "code-signin-fixture-member")
	code, _, body := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/"+fx.acct+"/"+fx.app+"/instances", token, "")
	if code != http.StatusOK || !strings.Contains(body, fx.host) {
		t.Fatalf("the member's instance list = %d %s", code, body)
	}

	// fx.addDial adds a host: a second TLS listener under the apps domain.
	app := newTLSAppListener(t, fx)
	fx.addDial(t, "*."+fx.appsDomain, app)
	res, err = http.Get("https://" + fx.host + "/")
	if err != nil {
		t.Fatal(err)
	}
	got := new(bytes.Buffer)
	_, _ = got.ReadFrom(res.Body)
	res.Body.Close()
	if got.String() != "app "+fx.host {
		t.Fatalf("the dialled app answered %q", got.String())
	}

	// advance moves the lifetimes clock and the heartbeat with it.
	before := fx.clock.Now()
	at := fx.advance(t, 65*time.Minute)
	if !at.Equal(before.Add(65*time.Minute)) || !lifetimesNow().Equal(at) {
		t.Fatalf("advance: %v then %v, lifetimesNow %v", before, at, lifetimesNow())
	}
	boxes, _, err := status.LoadBoxesComplete(ctx, fx.rel)
	if err != nil || len(boxes) != 1 || !boxes[0].GeneratedAt.Equal(at) {
		t.Fatalf("heartbeat after advance %+v %v, want generated at %v", boxes, err, at)
	}

	// Reopen: a claims console over the same database, bucket and keys,
	// built with OpenGated, HostClaim and ConfigureClaimRuntime as serve
	// builds it.
	floorPub := fx.pub
	claimActorWorld(t, fx.rel, fx.priv, floorPub)
	versions := leasetest.NewVersionedBucket()
	versions.AddBucket(claimFxBucket)
	cl := fx.reopen(t, true, func(c *Config) {
		c.HostClaim, c.HostConsoleID, c.Bucket, c.DBVersions = true, claimFxConsole, claimFxBucket, versions
	})
	if !cl.st.claimGated() || cl.srv.cfg.ClaimAuthority == nil || !cl.srv.claimRuntimeConfigured {
		t.Fatal("the reopened console is not a configured claims console")
	}
	if s, _ := signinKeys(t, cl.st); len(s) != 32 {
		t.Fatal("the claims console does not see the sign-in console's keys")
	}
	if role, err := cl.st.Role(fx.acctID, fx.member); err != nil || role != RoleMember {
		t.Fatalf("the claims console's database: alice is %q %v", role, err)
	}
	if !bytes.Equal(cl.srv.cfg.ReleasePub, fx.pub) {
		t.Fatal("the claims console has other keys")
	}
	// Starting it as serve does leaves the keys as they are.
	s1, a1 := signinKeys(t, cl.st)
	if err := cl.st.InitSigninSecret(ctx); err != nil {
		t.Fatal(err)
	}
	if s2, a2 := signinKeys(t, cl.st); !bytes.Equal(s1, s2) || !bytes.Equal(a1, a2) {
		t.Fatal("a claims console's start replaced the keys")
	}

	// The DirStore choice: the same world on a store with no atomic
	// conditional write.
	t.Run("DirStore", func(t *testing.T) {
		d := newSigninFx(t, signinFxOpts{DirStore: true})
		if release.HasAtomicConditionalPut(d.srv.cfg.Releases) {
			t.Fatalf("the DirStore fixture's store %T promises atomic conditional puts", d.srv.cfg.Releases)
		}
		if !d.srv.lifetimesOn() || d.ts.URL == signinConsoleOrigin {
			t.Fatal("the DirStore fixture is not a plain lifetimes console")
		}
		if s, _ := signinKeys(t, d.st); len(s) != 32 {
			t.Fatal("the DirStore fixture made no sign-in keys")
		}
	})
}

// newTLSAppListener serves "app <host>" over TLS from fx's CA, as an edge
// for the apps domain would, and answers its address.
func newTLSAppListener(t *testing.T, fx *signinFx) string {
	t.Helper()
	ts := newSigninTLSServer(t, fx.ca, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("app " + r.Host))
	}))
	return ts.Listener.Addr().String()
}
