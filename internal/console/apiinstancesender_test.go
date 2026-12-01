package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

const (
	isHost   = "acme.go.tito.io"
	isDomain = "go.tito.io"
)

// mailInstanceDoors is the intent list for the mail role (instance senders
// decision 12): exactly the instance-sender doors.
var mailInstanceDoors = []string{
	"DELETE /api/cli/apps/{account}/{app}/instances/{host}/email",
	"DELETE /api/cli/apps/{account}/{app}/instances/{host}/email/addresses/{address}",
	"GET /api/cli/apps/{account}/{app}/instances/{host}/email",
	"POST /api/cli/apps/{account}/{app}/instances/{host}/email",
	"PUT /api/cli/apps/{account}/{app}/instances/{host}/email/addresses/{address}",
}

func TestMailRoleReachesOnlyTheInstanceSenderDoors(t *testing.T) {
	fx := newConsoleFixture(t)
	var reach []string
	for pattern, set := range fx.srv.cliRoles {
		if set.Permits(svcrole.Mail) {
			reach = append(reach, pattern)
		}
	}
	sort.Strings(reach)
	if !slices.Equal(reach, mailInstanceDoors) {
		t.Errorf("the mail role reaches %q, want exactly %q", reach, mailInstanceDoors)
	}
	for _, pattern := range mailInstanceDoors {
		set := fx.srv.cliRoles[pattern]
		for _, r := range []svcrole.Role{svcrole.Instance, svcrole.Operate, svcrole.Publish, svcrole.Deploy, svcrole.Service} {
			if set.Permits(r) {
				t.Errorf("%s admits %s", pattern, r)
			}
		}
		if !set.Permits(svcrole.Admin) {
			t.Errorf("%s refuses Admin", pattern)
		}
	}
	for _, closed := range []string{
		"POST /api/cli/apps/{account}/{app}/email/pause",
		"POST /api/cli/apps/{account}/{app}/email/per-instance",
		"GET /api/cli/apps/{account}/{app}/email/events",
		"POST /api/cli/apps/{account}/{app}/email/credentials",
		"POST /api/cli/apps/{account}/{app}/email/submission",
	} {
		if fx.srv.cliRoles[closed].Permits(svcrole.Mail) {
			t.Errorf("mail reaches %s", closed)
		}
	}
}

// instanceSenderFixture: titogo with one instance, switched to submission,
// its app sender granted go.tito.io (verified, titogo's alone), and a mail
// credential bound to titogo.
func instanceSenderFixture(t *testing.T) (*consoleFixture, string, string) {
	fx, mailTok, u, owner := instanceSenderFixtureOwner(t)
	instanceOwnerTokens.Store(fx, owner)
	return fx, mailTok, u
}

var instanceOwnerTokens sync.Map

func instanceFixtureOwnerToken(t *testing.T, fx *consoleFixture) (*consoleFixture, string) {
	t.Helper()
	v, ok := instanceOwnerTokens.Load(fx)
	if !ok {
		t.Fatal("no owner token for this fixture")
	}
	return fx, v.(string)
}

func instanceSenderFixtureOwner(t *testing.T) (*consoleFixture, string, string, string) {
	t.Helper()
	fx, token := instanceFixture(t, "code-inst-sender")
	enableInstances(t, fx, "titogo", titoManifest())
	u := instancesURL(fx, "bab", "titogo")
	if status, _, out := rawReq(t, http.MethodPost, u, token, `{"host":"`+isHost+`","region":"ie"}`); status != http.StatusCreated {
		t.Fatalf("create instance = %d %s", status, out)
	}
	fx.srv.cfg.MailProvisioner = mail.NewMemProvisioner("1")
	ctx := context.Background()
	now := time.Now()
	app := &mail.Sender{ID: mail.SenderAppID, Scope: mail.ScopeApp, Source: mail.SourceDomain,
		Grant: &mail.GrantBlock{Domains: []string{isDomain}}, Submission: &mailwire.Submission{On: true, At: now}}
	if _, err := mail.PutSender(ctx, fx.rel, "bab", "titogo", app, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := mail.PutDomain(ctx, fx.rel, "bab", &mail.DomainRecord{Domain: isDomain, Kind: mail.KindCustom, Apps: []string{"titogo"},
		Regions: map[string]*mail.RegionState{"eu-west-1": {IdentityARN: "arn:aws:ses:eu-west-1:1:identity/" + isDomain, Status: mail.StatusVerified}}, CreatedAt: now}, ""); err != nil {
		t.Fatal(err)
	}
	mailTok := serviceToken(t, fx.st, OpsAccountID, "onboard", "titogo", svcrole.Mail)
	return fx, mailTok, u, token
}

func TestInstanceSenderDoors(t *testing.T) {
	fx, tok, u := instanceSenderFixture(t)
	base := u + "/" + isHost + "/email"
	status, _, out := rawReq(t, http.MethodPost, base, tok, `{"addresses":["Paul@Go.Tito.io"]}`)
	if status != http.StatusOK {
		t.Fatalf("create = %d %s", status, out)
	}
	var got apiInstanceSenderReply
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Addresses, []string{"paul@go.tito.io"}) || got.State != instanceStateSending {
		t.Fatalf("create reply %+v", got)
	}
	if status, _, out := rawReq(t, http.MethodPut, base+"/addresses/p%C3%A5l@go.tito.io", tok, ""); status != http.StatusBadRequest ||
		!strings.Contains(out, "ASCII") {
		t.Fatalf("non-ASCII = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPut, base+"/addresses/dana@go.tito.io", tok, ""); status != http.StatusOK {
		t.Fatalf("grant = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodGet, base, tok, ""); status != http.StatusOK || !strings.Contains(out, "dana@go.tito.io") {
		t.Fatalf("status = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodDelete, base+"/addresses/dana@go.tito.io", tok, ""); status != http.StatusOK ||
		strings.Contains(out, "dana@") {
		t.Fatalf("revoke = %d %s", status, out)
	}
	// Taken by another instance: the neutral refusal.
	if _, err := mail.CreateInstanceSender(context.Background(), fx.rel, "bab", "titogo", "other.go.tito.io", []string{"taken@go.tito.io"}, "t", time.Now()); err != nil {
		t.Fatal(err)
	}
	if status, _, out := rawReq(t, http.MethodPut, base+"/addresses/taken@go.tito.io", tok, ""); status != http.StatusConflict ||
		!strings.Contains(out, jsonQuote(mailInstanceCopy.AddressTaken)) {
		t.Fatalf("taken = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodDelete, base, tok, ""); status != http.StatusOK {
		t.Fatalf("remove = %d %s", status, out)
	}
	if status, _, _ := rawReq(t, http.MethodGet, base, tok, ""); status != http.StatusNotFound {
		t.Fatalf("status after remove = %d, want 404", status)
	}
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(s)
	return strings.Trim(string(b), `"`)
}

func TestInstanceDeleteRefusedWithSender(t *testing.T) {
	_, tok, u, ownerTok := instanceSenderFixtureOwner(t)
	if status, _, out := rawReq(t, http.MethodPost, u+"/"+isHost+"/email", tok, `{}`); status != http.StatusOK {
		t.Fatalf("create sender = %d %s", status, out)
	}
	status, _, out := rawReq(t, http.MethodDelete, u+"/"+isHost, ownerTok, "")
	if status != http.StatusConflict || !strings.Contains(out, jsonQuote(fmt.Sprintf(mailInstanceCopy.InstanceDeleteHasSender, "titogo", isHost))) {
		t.Fatalf("delete with a sender = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodDelete, u+"/"+isHost+"/email", tok, ""); status != http.StatusOK {
		t.Fatalf("remove sender = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodDelete, u+"/"+isHost, ownerTok, ""); status != http.StatusOK {
		t.Fatalf("delete after removal = %d %s", status, out)
	}
}

func TestMailCredentialNeedsAnApp(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.NewServicePrincipal(OpsAccountID, "onboard", "", svcrole.Mail, "paul@keymail.dev", time.Now()); err == nil {
		t.Fatal("an account-wide mail credential was minted")
	}
}

// The operator pause door's host field, through HTTP: pause-only,
// cap-only and pause plus cap each change only that instance sender; a
// missing sender is 404 and a removing one 409.
func TestEmailPauseHost(t *testing.T) {
	fx, _, u := instanceSenderFixture(t)
	ctx := context.Background()
	fx.srv.cfg.MailOperators = []string{"ops@keymail.dev"}
	op := emailOperatorToken(t, fx, "code-inst-pause-op")
	for _, h := range []string{isHost, "b.go.tito.io"} {
		if _, err := mail.CreateInstanceSender(ctx, fx.rel, "bab", "titogo", h, nil, "t", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	read := func(id string) string {
		raw, _, err := fx.rel.Get(ctx, mail.SenderKey("bab", "titogo", id))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	pauseURL := strings.TrimSuffix(u, "/instances") + "/email/pause"
	for _, c := range []struct {
		name, body string
		paused     bool
		cap        int
	}{
		{"pause only", `{"paused":true,"host":"` + isHost + `"}`, true, 0},
		{"cap only", `{"daily_cap":77,"host":"` + isHost + `"}`, true, 77},
		{"resume and cap", `{"paused":false,"daily_cap":88,"host":"` + isHost + `"}`, false, 88},
	} {
		appBefore, sibBefore := read(mail.SenderAppID), read("b.go.tito.io")
		status, _, out := rawReq(t, http.MethodPost, pauseURL, op, c.body)
		if status != http.StatusOK {
			t.Fatalf("%s: %d %s", c.name, status, out)
		}
		sn, _, err := mail.GetSender(ctx, fx.rel, "bab", "titogo", isHost)
		if err != nil {
			t.Fatal(err)
		}
		if got := mail.EffectivePause(sn) != nil; got != c.paused {
			t.Errorf("%s: paused = %v, want %v", c.name, got, c.paused)
		}
		if c.cap > 0 && sn.Grant.DailyCap != c.cap {
			t.Errorf("%s: cap = %d, want %d", c.name, sn.Grant.DailyCap, c.cap)
		}
		if read(mail.SenderAppID) != appBefore || read("b.go.tito.io") != sibBefore {
			t.Fatalf("%s: the app sender or a sibling changed", c.name)
		}
	}
	if status, _, out := rawReq(t, http.MethodPost, pauseURL, op, `{"paused":true,"host":"none.go.tito.io"}`); status != http.StatusNotFound {
		t.Fatalf("missing sender = %d %s, want 404", status, out)
	}
	now := time.Now()
	sn, etag, _ := mail.GetSender(ctx, fx.rel, "bab", "titogo", "b.go.tito.io")
	sn.Removing = &now
	if _, err := mail.PutSender(ctx, fx.rel, "bab", "titogo", sn, etag); err != nil {
		t.Fatal(err)
	}
	if status, _, out := rawReq(t, http.MethodPost, pauseURL, op, `{"paused":true,"host":"b.go.tito.io"}`); status != http.StatusConflict {
		t.Fatalf("removing sender = %d %s, want 409", status, out)
	}
}

// The domain doors answer a dependency on instance addresses with 409 and
// the count (decision 13), not a retryable 502.
func TestDomainRemoveRefusedForInstanceAddresses(t *testing.T) {
	fx, tok, u := instanceSenderFixture(t)
	if status, _, out := rawReq(t, http.MethodPost, u+"/"+isHost+"/email", tok, `{"addresses":["p@`+isDomain+`"]}`); status != http.StatusOK {
		t.Fatalf("create = %d %s", status, out)
	}
	_, owner := instanceFixtureOwnerToken(t, fx)
	domURL := strings.TrimSuffix(u, "/instances") + "/email/domains/" + isDomain
	status, _, out := rawReq(t, http.MethodDelete, domURL, owner, "")
	want := jsonQuote(fmt.Sprintf(mailInstanceCopy.DomainInUse, 1, isDomain))
	if status != http.StatusConflict || !strings.Contains(out, want) {
		t.Fatalf("domains rm = %d %s, want 409 %q", status, out, want)
	}
}

func TestEmailStatusInstanceEntries(t *testing.T) {
	fx, _, _ := instanceSenderFixture(t)
	ctx := context.Background()
	if _, err := mail.CreateInstanceSender(ctx, fx.rel, "bab", "titogo", isHost, []string{"p@go.tito.io"}, "t", time.Now()); err != nil {
		t.Fatal(err)
	}
	acct, _ := fx.st.AccountBySqid("bab")
	rec, _, err := mail.Get(ctx, fx.rel, "bab", "titogo")
	if err != nil {
		t.Fatal(err)
	}
	out, err := fx.srv.emailReply(ctx, acct, "titogo", rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range out["senders"].([]map[string]any) {
		if e["scope"] != mail.ScopeInstance {
			continue
		}
		if e["active"] != true || e["state"] != instanceStateSending {
			t.Fatalf("an unpaused instance sender reads %v/%v", e["active"], e["state"])
		}
	}
}

// recordingStore records every write's key, method and bodies.
type recordingStore struct {
	release.Store
	mu      sync.Mutex
	targets []hostops.MutationTarget
}

func (r *recordingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	before, _, _ := r.Store.Get(ctx, key)
	r.mu.Lock()
	r.targets = append(r.targets, hostops.MutationTarget{Method: "Put", Key: key, Before: before, After: body})
	r.mu.Unlock()
	return r.Store.Put(ctx, key, body, ifMatch)
}

func (r *recordingStore) Delete(ctx context.Context, key string) error {
	before, _, _ := r.Store.Get(ctx, key)
	r.mu.Lock()
	r.targets = append(r.targets, hostops.MutationTarget{Method: "Delete", Key: key, Before: before})
	r.mu.Unlock()
	return r.Store.Delete(ctx, key)
}

func (r *recordingStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	before, _, _ := r.Store.Get(ctx, key)
	r.mu.Lock()
	r.targets = append(r.targets, hostops.MutationTarget{Method: "Delete", Key: key, Before: before})
	r.mu.Unlock()
	return release.DeleteIfMatch(ctx, r.Store, key, etag)
}

// Every bucket write the four instance-sender operations actually make,
// captured through the production doors, classifies to exactly this app
// (spec test 8.11, address half).
func TestInstanceSenderWritesClassifyToApp(t *testing.T) {
	fx, tok, u := instanceSenderFixture(t)
	rec := &recordingStore{Store: fx.srv.cfg.Releases}
	fx.srv.cfg.Releases = rec
	base := u + "/" + isHost + "/email"
	for _, step := range []struct{ method, url, body string }{
		{http.MethodPost, base, `{"addresses":["p@` + isDomain + `"]}`},
		{http.MethodPut, base + "/addresses/q@" + isDomain, ""},
		{http.MethodDelete, base + "/addresses/p@" + isDomain, ""},
		{http.MethodDelete, base, ""},
	} {
		if status, _, out := rawReq(t, step.method, step.url, tok, step.body); status != http.StatusOK {
			t.Fatalf("%s %s = %d %s", step.method, step.url, status, out)
		}
	}
	if len(rec.targets) == 0 {
		t.Fatal("no writes captured")
	}
	for _, target := range rec.targets {
		c, err := hostops.ClassifyMutation(context.Background(), rec.Store, nil, target)
		if err != nil {
			t.Fatalf("%s %s: %v", target.Method, target.Key, err)
		}
		if len(c.Scopes) != 1 || c.Scopes[0] != (hostops.AppScope{Account: "bab", App: "titogo"}) {
			t.Fatalf("%s %s classifies to %+v", target.Method, target.Key, c.Scopes)
		}
	}
}

// parkGetStore parks the first Get of key until released.
type parkGetStore struct {
	release.Store
	key     string
	once    sync.Once
	arrived chan struct{}
	release chan struct{}
}

func (p *parkGetStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == p.key {
		p.once.Do(func() {
			close(p.arrived)
			<-p.release
		})
	}
	return p.Store.Get(ctx, key)
}

// Whole-branch review R1 P1-1: instance delete and sender create share the
// app lock. With the delete parked inside it (at its "no sender" read), a
// create reaches the lock and waits; when the delete finishes, the create
// re-checks the instance under the lock and is refused 404. Nothing is left
// sending for a retired instance.
func TestInstanceDeleteAndSenderCreateSerialize(t *testing.T) {
	fx, tok, u, owner := instanceSenderFixtureOwner(t)
	base := fx.srv.cfg.Releases
	park := &parkGetStore{Store: base, key: mail.SenderKey("bab", "titogo", isHost),
		arrived: make(chan struct{}), release: make(chan struct{})}
	fx.srv.cfg.Releases = park
	deleted := make(chan int, 1)
	go func() {
		status, _, _ := rawReq(t, http.MethodDelete, u+"/"+isHost, owner, "")
		deleted <- status
	}()
	select {
	case <-park.arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the delete never reached its sender check")
	}
	// The rest of the delete (and the create) run on the real store: the
	// wrapper exists only to park the delete at that one read.
	fx.srv.cfg.Releases = base
	reached := make(chan struct{})
	var once sync.Once
	restore := mail.SetLockAttemptHook(func(key string) {
		if key == "bab/titogo" {
			once.Do(func() { close(reached) })
		}
	})
	defer restore()
	created := make(chan int, 1)
	go func() {
		status, _, out := rawReq(t, http.MethodPost, u+"/"+isHost+"/email", tok, `{"addresses":["p@`+isDomain+`"]}`)
		if status != http.StatusNotFound {
			t.Logf("create answered %d %s", status, out)
		}
		created <- status
	}()
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the create never reached the app lock")
	}
	select {
	case st := <-created:
		t.Fatalf("create finished (%d) while the delete held the lock", st)
	default:
	}
	close(park.release)
	if st := <-deleted; st != http.StatusOK {
		t.Fatalf("delete = %d, want 200", st)
	}
	if st := <-created; st != http.StatusNotFound {
		t.Fatalf("create after the delete = %d, want 404", st)
	}
	if has, _ := mail.HasInstanceSender(context.Background(), base, "bab", "titogo", isHost); has {
		t.Fatal("a sender exists for a retired instance")
	}
}

// Whole-branch review R1 P1-2: in per-instance mode an app-wide operator
// pause holds every instance (InstancesPause, which the mailer reads), and
// resume lifts it.
func TestAppWidePausePerInstanceHoldsInstances(t *testing.T) {
	fx, _, u := instanceSenderFixture(t)
	ctx := context.Background()
	fx.srv.cfg.MailOperators = []string{"ops@keymail.dev"}
	op := emailOperatorToken(t, fx, "code-inst-apppause-op")
	sn, etag, _ := mail.GetSender(ctx, fx.rel, "bab", "titogo", mail.SenderAppID)
	now := time.Now()
	sn.Submission.AppUserReapedAt = &now
	sn.Declared = &mail.Declared{EnvPrefix: mail.DefaultEnvPrefix, From: "noreply@" + isDomain}
	if _, err := mail.PutSender(ctx, fx.rel, "bab", "titogo", sn, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := mail.SetPerInstance(ctx, fx.rel, "bab", "titogo", true, "op", now); err != nil {
		t.Fatal(err)
	}
	pauseURL := strings.TrimSuffix(u, "/instances") + "/email/pause"
	hold := func() *mailwire.Pause {
		sn, _, err := mail.GetSender(ctx, fx.rel, "bab", "titogo", mail.SenderAppID)
		if err != nil {
			t.Fatal(err)
		}
		return sn.InstancesPause
	}
	if status, _, out := rawReq(t, http.MethodPost, pauseURL, op, `{"paused":true}`); status != http.StatusOK {
		t.Fatalf("pause = %d %s", status, out)
	}
	if h := hold(); h == nil || h.Kind != "" {
		t.Fatalf("app-wide pause left instances unheld: %+v", h)
	}
	if status, _, out := rawReq(t, http.MethodPost, pauseURL, op, `{"paused":false}`); status != http.StatusOK {
		t.Fatalf("resume = %d %s", status, out)
	}
	if h := hold(); h != nil {
		t.Fatalf("resume left the hold: %+v", h)
	}
	// A combined pause and cap applies both (R2 P2).
	if status, _, out := rawReq(t, http.MethodPost, pauseURL, op, `{"paused":true,"daily_cap":1234}`); status != http.StatusOK {
		t.Fatalf("pause and cap = %d %s", status, out)
	}
	if h := hold(); h == nil {
		t.Fatal("combined request did not hold the instances")
	}
	app, _, _ := mail.GetSender(ctx, fx.rel, "bab", "titogo", mail.SenderAppID)
	if app.Grant == nil || app.Grant.DailyCap != 1234 {
		t.Fatalf("combined request dropped the cap: %+v", app.Grant)
	}
}

// The other ordering: a create parked inside the app lock (at its instance
// check) makes the delete wait at the lock; the create then succeeds and
// the delete, re-checking under the lock, is refused 409.
func TestSenderCreateThenInstanceDeleteSerialize(t *testing.T) {
	fx, tok, u, owner := instanceSenderFixtureOwner(t)
	base := fx.srv.cfg.Releases
	park := &parkGetStore{Store: base, key: provision.RecordKey("bab", "titogo", isHost),
		arrived: make(chan struct{}), release: make(chan struct{})}
	fx.srv.cfg.Releases = park
	created := make(chan int, 1)
	go func() {
		status, _, _ := rawReq(t, http.MethodPost, u+"/"+isHost+"/email", tok, `{"addresses":["p@`+isDomain+`"]}`)
		created <- status
	}()
	select {
	case <-park.arrived:
	case <-time.After(10 * time.Second):
		t.Fatal("the create never reached its instance check")
	}
	fx.srv.cfg.Releases = base
	reached := make(chan struct{})
	var once sync.Once
	restore := mail.SetLockAttemptHook(func(key string) {
		if key == "bab/titogo" {
			once.Do(func() { close(reached) })
		}
	})
	defer restore()
	deleted := make(chan int, 1)
	go func() {
		status, _, _ := rawReq(t, http.MethodDelete, u+"/"+isHost, owner, "")
		deleted <- status
	}()
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the delete never reached the app lock")
	}
	select {
	case st := <-deleted:
		t.Fatalf("delete finished (%d) while the create held the lock", st)
	default:
	}
	close(park.release)
	if st := <-created; st != http.StatusOK {
		t.Fatalf("create = %d, want 200", st)
	}
	if st := <-deleted; st != http.StatusConflict {
		t.Fatalf("delete after the create = %d, want 409", st)
	}
}
