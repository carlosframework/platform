package console

import (
	"bytes"
	"context"
	"html"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
)

// ---- final review finding 2: a policy write lands on the app it was for ----

// nameWaits is closed the first time a name-freeing path is about to wait
// for the policy lock of (accountID, app) (the appNameLocks TEST SEAM).
func nameWaits(st *Store, accountID int64, app string) <-chan struct{} {
	ch := make(chan struct{})
	var once sync.Once
	st.setAppNameWaiting(func(a int64, n string) {
		if a == accountID && n == app {
			once.Do(func() { close(ch) })
		}
	})
	return ch
}

// pausePoint is a one-shot pause: the first caller of hit signals paused and
// waits for resume.
type pausePoint struct {
	once   sync.Once
	paused chan struct{}
	resume chan struct{}
}

func newPausePoint() *pausePoint {
	return &pausePoint{paused: make(chan struct{}), resume: make(chan struct{})}
}

func (p *pausePoint) hit() {
	p.once.Do(func() {
		close(p.paused)
		<-p.resume
	})
}

// putResult is a PUT run in the background.
type putResult struct {
	status int
	out    string
}

func (fx *policyFx) putAsync(t *testing.T, app, body string, hdr map[string]string) <-chan putResult {
	ch := make(chan putResult, 1)
	go func() {
		st, _, out := policyReq(t, fx.consoleFixture, http.MethodPut, app, fx.owner, body, hdr)
		ch <- putResult{st, out}
	}()
	return ch
}

// purgeAndRecreate is a person's "Delete now" on the Trash page, through the
// real purge door, then a create of the same name through the CLI door.
// trashKass must have run. Safe off the test goroutine: failures are
// reported with t.Errorf.
func purgeAndRecreate(t *testing.T, fx *policyFx, c *http.Client, csrf string) {
	if st, _, body := postGated(t, fx.consoleFixture, c, fx.u("/trash/delete"),
		url.Values{"csrf": {csrf}, "app": {"kass"}, "confirm": {"kass"}}); st != http.StatusSeeOther {
		t.Errorf("delete now = %d:\n%s", st, body)
		return
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", map[string]string{"name": "kass"}, fx.owner); st != http.StatusOK {
		t.Errorf("recreate = %d %v", st, out)
	}
}

// wantCleanSuccessor checks the recreated kass carries nothing of its
// predecessor's grant: no object at the key, and a GET that shows nothing.
func wantCleanSuccessor(t *testing.T, fx *policyFx) {
	t.Helper()
	if !fx.hasApp(t, "kass") {
		t.Fatal("kass was not recreated")
	}
	fx.noObject(t, "kass")
	if g := fx.get(t, "kass"); len(g.Policy.EgressAllow) != 0 || g.Policy.DefaultSize != "" || g.ETag != "" {
		t.Fatalf("the recreated app's policy = %+v etag %q, want empty", g.Policy, g.ETag)
	}
}

const firstGrant = `{"egress_allow":["10.0.5.20"],"default_size":"xlarge"}`

// The reviewer's interleaving: a first grant has found the app, and before
// it takes the policy lock the app is trashed, purged and its name created
// again. The write is refused and writes nothing; the new app starts empty.
// Fails without policyStillTheApp.
func TestPolicyGrantAdmittedBeforeAPurgeAndRecreateIsRefused(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-stale-before-lock")
	fx.leased()
	c := newBrowser(t)
	signUp(t, fx.consoleFixture, c, "code-policy-stale-before-lock-web")
	csrf := sessionToken(t, fx.consoleFixture, c)
	p := newPausePoint()
	fx.srv.policyBeforeLock = func(_, app string) {
		if app == "kass" {
			p.hit()
		}
	}

	res := fx.putAsync(t, "kass", firstGrant, policyCreate)
	<-p.paused
	trashKass(t, fx.consoleFixture, "paul@keymail.dev", time.Now())
	purgeAndRecreate(t, fx, c, csrf)
	close(p.resume)
	r := <-res
	if r.status != http.StatusConflict || errorOf(t, r.out) != policyAppReplacedMsg {
		t.Fatalf("PUT = %d %s, want 409 %q", r.status, r.out, policyAppReplacedMsg)
	}
	wantCleanSuccessor(t, fx)
	if row := fx.row(t, "kass"); row.Revision != 0 {
		t.Fatalf("the refused write recorded %+v", row)
	}
	if evs := fx.policyEvents(t, "kass"); len(evs) != 0 {
		t.Fatalf("the refused write was audited: %+v", evs)
	}
}

// The controlled interleaving through policyAfterBase: a first grant holds
// the lock having read an absent base; the app is trashed, and its purge and
// a recreate are started. The purge waits for the lock; the grant, checking
// the app again under the lock, finds it trashed and writes nothing; then
// the purge and the recreate finish and the new app starts empty. Fails
// without policyStillTheApp (200, a recorded revision) and, with it gone as
// well as PurgeAppRow's lock (HEAD 540690f4), the new app inherits the grant.
func TestPolicyGrantPausedAfterItsBaseReadOutlivesNoPurge(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-stale-after-base")
	fx.leased()
	c := newBrowser(t)
	signUp(t, fx.consoleFixture, c, "code-policy-stale-after-base-web")
	csrf := sessionToken(t, fx.consoleFixture, c)
	p := newPausePoint()
	fx.srv.policyAfterBase = func(_, app string) {
		if app == "kass" {
			p.hit()
		}
	}
	waiting := nameWaits(fx.st, OpsAccountID, "kass")

	res := fx.putAsync(t, "kass", firstGrant, policyCreate)
	<-p.paused
	trashKass(t, fx.consoleFixture, "paul@keymail.dev", time.Now())
	done := make(chan struct{})
	go func() {
		defer close(done)
		purgeAndRecreate(t, fx, c, csrf)
	}()
	select {
	case <-waiting: // the purge waits for the grant's lock
	case <-done: // a purge that takes no lock
	}
	close(p.resume)
	r := <-res
	<-done
	if r.status != http.StatusConflict || errorOf(t, r.out) != policyAppReplacedMsg {
		t.Fatalf("PUT = %d %s, want 409 %q", r.status, r.out, policyAppReplacedMsg)
	}
	wantCleanSuccessor(t, fx)
	if row := fx.row(t, "kass"); row.Revision != 0 {
		t.Fatalf("the refused write recorded %+v", row)
	}
}

// A purge waits for a publication in flight: the grant has passed its check
// and is writing the object when the app is trashed and its purge and a
// recreate start. The write lands on the app it was for; the purge then
// frees the name and the recreate clears what the write left, so the new
// app starts empty. Fails if PurgeAppRow takes no lock: the recreate lands
// before the write, which then lands on the new app.
func TestAPurgeWaitsForAPolicyPublicationInFlight(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-purge-waits")
	fx.leased()
	c := newBrowser(t)
	signUp(t, fx.consoleFixture, c, "code-policy-purge-waits-web")
	csrf := sessionToken(t, fx.consoleFixture, c)
	hs := &appPolicyHookStore{Store: fx.rel, key: apppolicy.Key(fx.sqid, "kass")}
	fx.srv.cfg.Releases = hs
	p := newPausePoint()
	hs.hook = func(context.Context, int, []byte, string) (bool, string, error) {
		p.hit()
		return false, "", nil
	}
	waiting := nameWaits(fx.st, OpsAccountID, "kass")

	res := fx.putAsync(t, "kass", firstGrant, policyCreate)
	<-p.paused
	trashKass(t, fx.consoleFixture, "paul@keymail.dev", time.Now())
	done := make(chan struct{})
	go func() {
		defer close(done)
		purgeAndRecreate(t, fx, c, csrf)
	}()
	select {
	case <-waiting:
	case <-done:
	}
	close(p.resume)
	r := <-res
	<-done
	if r.status != http.StatusOK {
		t.Fatalf("PUT = %d %s, want 200: the write was for the app it found", r.status, r.out)
	}
	wantCleanSuccessor(t, fx)
}

// Every path that frees a name or moves an app onto one waits for the
// name's policy lock and counts the change.
func TestNameFreeingPathsWaitForThePolicyLock(t *testing.T) {
	t.Parallel()
	type world struct {
		fx  *consoleFixture
		run func() // the name-freeing operation
		// lockOn is the name the test holds; changed reports whether the
		// operation has happened.
		lockOn  appNameKey
		changed func(t *testing.T) bool
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T) world
	}{
		{"purge", func(t *testing.T) world {
			fx := newConsoleFixture(t)
			if err := fx.st.TrashAppRow(OpsAccountID, "kass", time.Now()); err != nil {
				t.Fatal(err)
			}
			return world{fx: fx, lockOn: appNameKey{OpsAccountID, "kass"},
				run: func() {
					if err := fx.st.PurgeAppRow(OpsAccountID, "kass"); err != nil {
						t.Errorf("purge: %v", err)
					}
				},
				changed: func(t *testing.T) bool {
					live, trashed, err := fx.st.AppNameState(OpsAccountID, "kass")
					if err != nil {
						t.Fatal(err)
					}
					return !live && !trashed
				}}
		}},
		{"move, the destination's name", func(t *testing.T) world {
			fx := newConsoleFixture(t)
			if err := fx.st.CreateAccount(42, "zzz", "Shop", "paul@keymail.dev", time.Now()); err != nil {
				t.Fatal(err)
			}
			return world{fx: fx, lockOn: appNameKey{42, "kass"},
				run: func() {
					if err := fx.st.MoveApp("kass", OpsAccountID, 42); err != nil {
						t.Errorf("move: %v", err)
					}
				},
				changed: func(t *testing.T) bool {
					has, err := fx.st.HasAppIn(42, "kass")
					if err != nil {
						t.Fatal(err)
					}
					return has
				}}
		}},
		{"rename door, the new name", func(t *testing.T) world {
			fx := newConsoleFixture(t)
			freshApp(t, fx, "sprout")
			c := signInPaul(t, fx)
			form := url.Values{"csrf": {sessionToken(t, fx, c)}, "to": {"sapling"}, "confirmed": {"1"}}
			return world{fx: fx, lockOn: appNameKey{OpsAccountID, "sapling"},
				run: func() {
					if st, loc, body := postForm(t, c, fx.u("/apps/sprout/rename"), form); st != http.StatusSeeOther ||
						loc != fx.path("/apps/sapling/settings") {
						t.Errorf("rename = %d -> %q:\n%s", st, loc, body)
					}
				},
				changed: func(t *testing.T) bool {
					has, err := fx.st.HasAppIn(OpsAccountID, "sapling")
					if err != nil {
						t.Fatal(err)
					}
					return has
				}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := tc.setup(t)
			before := w.fx.st.appName(w.lockOn.accountID, w.lockOn.app).freed.Load()
			waiting := nameWaits(w.fx.st, w.lockOn.accountID, w.lockOn.app)
			mu := w.fx.st.AppPolicyLock(w.lockOn.accountID, w.lockOn.app)
			mu.Lock()
			done := make(chan struct{})
			go func() {
				defer close(done)
				w.run()
			}()
			select {
			case <-waiting:
			case <-done:
				mu.Unlock()
				t.Fatal("the operation finished while the name's policy lock was held")
			}
			if w.changed(t) {
				mu.Unlock()
				t.Fatal("the operation changed the name while the policy lock was held")
			}
			mu.Unlock()
			<-done
			if !w.changed(t) {
				t.Fatal("the operation did not happen after the lock was released")
			}
			if after := w.fx.st.appName(w.lockOn.accountID, w.lockOn.app).freed.Load(); after == before {
				t.Fatal("the operation did not count the name as changed")
			}
		})
	}
}

// ---- final review finding 3: rename refuses over policy state ------------

// renameSprout posts a confirmed rename of sprout to sapling through the real
// door and returns where it redirected and the page shown there.
func renameSprout(t *testing.T, fx *consoleFixture, c *http.Client) (string, string) {
	t.Helper()
	st, loc, body := postForm(t, c, fx.u("/apps/sprout/rename"),
		url.Values{"csrf": {sessionToken(t, fx, c)}, "to": {"sapling"}, "confirmed": {"1"}})
	if st != http.StatusSeeOther {
		t.Fatalf("rename = %d:\n%s", st, body)
	}
	notACard(t, body)
	_, _, page := get(t, c, fx.ts.URL+loc)
	return loc, page
}

// Final review finding 3, through the real rename door: a rename is refused
// when either name has policy state, a policy object at its key or a
// revision row, and nothing moves. Fails without renamePolicyRefusal: the
// app's policy stays at the old name for the next app to take it.
func TestRenameRefusedWhileEitherNameHasAnAppPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	toMsg := strings.Replace(renamePolicyToMsg, "%s", "sapling", 1)
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, fx *policyFx)
		want string // the flash; "" for a rename that goes ahead
	}{
		{"the app has a policy", func(t *testing.T, fx *policyFx) {
			fx.mustPut(t, "sprout", firstGrant, policyCreate)
		}, renamePolicyFromMsg},
		{"the app has a revision row only", func(t *testing.T, fx *policyFx) {
			wire := signPolicy(t, fx.consoleFixture, apppolicy.Policy{V: 1, Account: fx.sqid, App: "sprout", Revision: 1,
				SignedAt: time.Now().UTC(), DefaultSize: "large"})
			if err := fx.st.RecordAppPolicyContext(ctx, OpsAccountID, "sprout", 1, wire); err != nil {
				t.Fatal(err)
			}
		}, renamePolicyFromMsg},
		{"the new name has an earlier app's policy object", func(t *testing.T, fx *policyFx) {
			seedPredecessorPolicy(t, fx.consoleFixture, "sapling")
		}, toMsg},
		{"the new name has a revision row only", func(t *testing.T, fx *policyFx) {
			wire := signPolicy(t, fx.consoleFixture, apppolicy.Policy{V: 1, Account: fx.sqid, App: "sapling", Revision: 3,
				SignedAt: time.Now().UTC(), DefaultSize: "large"})
			if err := fx.st.RecordAppPolicyContext(ctx, OpsAccountID, "sapling", 3, wire); err != nil {
				t.Fatal(err)
			}
		}, toMsg},
		{"control: neither name has one", func(*testing.T, *policyFx) {}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newPolicyFx(t, "code-rename-policy-"+claimSafeName(tc.name))
			freshApp(t, fx.consoleFixture, "sprout")
			tc.seed(t, fx)
			sproutObj := policyObject(t, fx.consoleFixture, "sprout")
			saplingObj := policyObject(t, fx.consoleFixture, "sapling")
			c := signInPaul(t, fx.consoleFixture)
			loc, page := renameSprout(t, fx.consoleFixture, c)
			if tc.want == "" {
				if loc != fx.path("/apps/sapling/settings") || !fx.hasApp(t, "sapling") || fx.hasApp(t, "sprout") {
					t.Fatalf("rename -> %q; want it done:\n%s", loc, page)
				}
				return
			}
			if loc != fx.path("/apps/sprout/settings") || !strings.Contains(html.UnescapeString(page), tc.want) {
				t.Fatalf("rename -> %q, want the flash %q:\n%s", loc, tc.want, page)
			}
			if !fx.hasApp(t, "sprout") || fx.hasApp(t, "sapling") {
				t.Fatal("the refused rename moved the app")
			}
			if got := policyObject(t, fx.consoleFixture, "sprout"); !bytes.Equal(got, sproutObj) {
				t.Fatalf("sprout's policy object changed: %s", got)
			}
			if got := policyObject(t, fx.consoleFixture, "sapling"); !bytes.Equal(got, saplingObj) {
				t.Fatalf("sapling's policy object changed: %s", got)
			}
		})
	}
}

// A grant that lands after the rename's first check, while the rename waits
// for the names' policy locks, still refuses the rename: the check runs
// again under the locks. Fails without the second renamePolicyRefusal.
func TestRenameRechecksThePolicyUnderTheLocks(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-rename-policy-recheck")
	freshApp(t, fx.consoleFixture, "sprout")
	var once sync.Once
	fx.st.setAppNameWaiting(func(_ int64, app string) {
		if app == "sapling" || app == "sprout" {
			once.Do(func() {
				st, _, out := policyReq(t, fx.consoleFixture, http.MethodPut, "sprout", fx.owner, firstGrant, policyCreate)
				if st != http.StatusOK {
					t.Errorf("grant during the rename = %d %s", st, out)
				}
			})
		}
	})
	c := signInPaul(t, fx.consoleFixture)
	loc, page := renameSprout(t, fx.consoleFixture, c)
	if loc != fx.path("/apps/sprout/settings") || !strings.Contains(html.UnescapeString(page), renamePolicyFromMsg) {
		t.Fatalf("rename -> %q, want the flash %q:\n%s", loc, renamePolicyFromMsg, page)
	}
	if !fx.hasApp(t, "sprout") || fx.hasApp(t, "sapling") {
		t.Fatal("the rename went ahead over the grant")
	}
	if _, _, etag := fx.stored(t, "sprout"); etag == "" {
		t.Fatal("the grant is gone from sprout's key")
	}
}

func (fx *policyFx) hasApp(t *testing.T, app string) bool {
	t.Helper()
	has, err := fx.st.HasAppIn(OpsAccountID, app)
	if err != nil {
		t.Fatal(err)
	}
	return has
}

// ---- the controller's ruling: MoveApp refuses over policy state -----------

const moveDestID = 4242

// moveWorld is the policy fixture with a second account, Second (cdef), that
// kass's routes already deploy from: the state the move door repairs.
func moveWorld(t *testing.T, code string) (*policyFx, *http.Client) {
	t.Helper()
	fx := newPolicyFx(t, code)
	if err := fx.st.CreateAccount(moveDestID, "cdef", "Second", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	stampKassRoutes(t, fx.consoleFixture, "cdef")
	return fx, signInPaul(t, fx.consoleFixture)
}

// moveKass posts a confirmed move of kass through the real door, walking the
// passkey when it is asked for, and returns where it landed and that page.
func moveKass(t *testing.T, fx *policyFx, c *http.Client) (string, string) {
	t.Helper()
	st, loc, body := postGated(t, fx.consoleFixture, c, fx.u("/apps/kass/move"),
		url.Values{"csrf": {sessionToken(t, fx.consoleFixture, c)}, "confirmed": {"1"}})
	if st != http.StatusSeeOther {
		t.Fatalf("move = %d:\n%s", st, body)
	}
	_, _, page := get(t, c, fx.ts.URL+loc)
	return loc, page
}

func (fx *policyFx) kassIn(t *testing.T, accountID int64) bool {
	t.Helper()
	has, err := fx.st.HasAppIn(accountID, "kass")
	if err != nil {
		t.Fatal(err)
	}
	return has
}

// Through the real move door: a move is refused when the app's name has
// policy state in either account, and nothing moves. Fails without
// movePolicyRefusal: the moved app takes up the earlier app's policy at the
// destination, or leaves its own behind.
func TestMoveRefusedWhileEitherNameHasAnAppPolicy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	toMsg := strings.Replace(strings.Replace(movePolicyToMsg, "%s", "kass", 1), "%s", "Second", 1)
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, fx *policyFx)
		want string // the flash; "" for a move that goes ahead
	}{
		{"the destination name has an earlier app's policy object", func(t *testing.T, fx *policyFx) {
			putAtKey(t, fx.rel, "cdef", "kass", signPolicy(t, fx.consoleFixture, apppolicy.Policy{V: 1, Account: "cdef",
				App: "kass", Revision: 1, SignedAt: time.Now().UTC(), DefaultSize: "xlarge", EgressAllow: []string{"10.0.5.20"}}))
		}, toMsg},
		{"the destination name has a revision row only", func(t *testing.T, fx *policyFx) {
			wire := signPolicy(t, fx.consoleFixture, apppolicy.Policy{V: 1, Account: "cdef", App: "kass", Revision: 2,
				SignedAt: time.Now().UTC(), DefaultSize: "large"})
			if err := fx.st.RecordAppPolicyContext(ctx, moveDestID, "kass", 2, wire); err != nil {
				t.Fatal(err)
			}
		}, toMsg},
		{"the app has a policy", func(t *testing.T, fx *policyFx) {
			fx.mustPut(t, "kass", firstGrant, policyCreate)
		}, movePolicyFromMsg},
		{"control: neither name has one", func(*testing.T, *policyFx) {}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx, c := moveWorld(t, "code-move-policy-"+claimSafeName(tc.name))
			tc.seed(t, fx)
			srcObj := policyObject(t, fx.consoleFixture, "kass")
			loc, page := moveKass(t, fx, c)
			if tc.want == "" {
				if loc != "/a/cdef/apps/kass" || !fx.kassIn(t, moveDestID) || fx.kassIn(t, OpsAccountID) {
					t.Fatalf("move -> %q; want it done:\n%s", loc, page)
				}
				return
			}
			if loc != fx.path("/apps/kass/settings") || !strings.Contains(html.UnescapeString(page), tc.want) {
				t.Fatalf("move -> %q, want the flash %q:\n%s", loc, tc.want, page)
			}
			if !fx.kassIn(t, OpsAccountID) || fx.kassIn(t, moveDestID) {
				t.Fatal("the refused move moved the record")
			}
			if got := policyObject(t, fx.consoleFixture, "kass"); !bytes.Equal(got, srcObj) {
				t.Fatalf("kass's policy object changed: %s", got)
			}
		})
	}
}

// A grant that lands after the move door's first check, while the move waits
// for the names' policy locks, still refuses the move: the check runs again
// under the locks. Fails without the check inside MoveAppChecked.
func TestMoveRechecksThePolicyUnderTheLocks(t *testing.T) {
	t.Parallel()
	fx, c := moveWorld(t, "code-move-policy-recheck")
	var once sync.Once
	fx.st.setAppNameWaiting(func(_ int64, app string) {
		if app == "kass" {
			once.Do(func() {
				st, _, out := policyReq(t, fx.consoleFixture, http.MethodPut, "kass", fx.owner, firstGrant, policyCreate)
				if st != http.StatusOK {
					t.Errorf("grant during the move = %d %s", st, out)
				}
			})
		}
	})
	loc, page := moveKass(t, fx, c)
	if loc != fx.path("/apps/kass/settings") || !strings.Contains(html.UnescapeString(page), movePolicyFromMsg) {
		t.Fatalf("move -> %q, want the flash %q:\n%s", loc, movePolicyFromMsg, page)
	}
	if !fx.kassIn(t, OpsAccountID) || fx.kassIn(t, moveDestID) {
		t.Fatal("the move went ahead over the grant")
	}
	if _, _, etag := fx.stored(t, "kass"); etag == "" {
		t.Fatal("the grant is gone from kass's key")
	}
}
