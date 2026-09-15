package console

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/release"
)

// The scheme has one executable definition, and both ends are held to it: a
// body signed by the console verifies with the key the app is given, and
// nothing about it can be changed on the way.
func TestAMailEventSignatureVerifiesAndNothingElseDoes(t *testing.T) {
	fx := newConsoleFixture(t)
	key, err := fx.st.MailEventsSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	again, _ := fx.st.MailEventsSigningKey()
	if mailEventsPublicKey(again) != mailEventsPublicKey(key) {
		t.Fatal("the signing key changed between reads — every app's delivered key would stop verifying")
	}
	pub := mailEventsPublicKey(key)
	now := time.Date(2026, 9, 15, 9, 0, 0, 0, time.UTC)
	body := []byte(`{"id":"n1","account":"beb","app":"jb-book","type":"Bounce"}`)
	header := signMailEvent(key, now, body)

	if err := VerifyMailEvent(pub, header, body, now.Add(time.Minute), 5*time.Minute); err != nil {
		t.Fatalf("a genuine delivery did not verify: %v", err)
	}
	other, _ := newConsoleFixture(t).st.MailEventsSigningKey()
	for name, c := range map[string]struct {
		key, header string
		body        []byte
		at          time.Time
	}{
		"a changed body":              {pub, header, []byte(strings.Replace(string(body), "jb-book", "jb-site", 1)), now},
		"another deployment's key":    {mailEventsPublicKey(other), header, body, now},
		"a replay long after":         {pub, header, body, now.Add(10 * time.Minute)},
		"a timestamp from the future": {pub, header, body, now.Add(-10 * time.Minute)},
		"a moved timestamp":           {pub, strings.Replace(header, "t=", "t=1", 1), body, now},
		"no signature at all":         {pub, "t=1726390800", body, now},
	} {
		if err := VerifyMailEvent(c.key, c.header, c.body, c.at, 5*time.Minute); err == nil {
			t.Errorf("%s verified", name)
		}
	}
}

// pushFixture is one app on one domain, asking to be told, with the push
// pointed at a test server instead of the app's platform host.
func pushFixture(t *testing.T, handler http.HandlerFunc) (*consoleFixture, *httptest.Server) {
	t.Helper()
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Now()
	for _, app := range []string{"jb-book", "jb-site"} {
		if _, err := fx.st.CreateAppIn(OpsAccountID, app, "bill@tito.io", now); err != nil {
			t.Fatal(err)
		}
	}
	rec := &mail.DomainRecord{
		Domain: "lgc.li", Kind: mail.KindCustom, Apps: []string{"jb-book", "jb-site"},
		Regions: map[string]*mail.RegionState{"eu-west-1": {
			IdentityARN: "arn:aws:ses:eu-west-1:1:identity/lgc.li", MailFrom: "mail-eu-west-1.lgc.li", Status: mail.StatusVerified,
		}},
		CreatedAt: now,
	}
	if _, err := mail.PutDomain(ctx, fx.rel, release.OpsAccount, rec, ""); err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"jb-book", "jb-site"} {
		if err := fx.st.SetMailEventHook(ctx, release.OpsAccount, app, "/mail/events", "bill@tito.io", now); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	fx.srv.mailPushTarget = func(acct, app, path string) string { return srv.URL + path + "?app=" + app }
	return fx, srv
}

func sentBy(app string, ev mail.Event) mail.Event {
	ev.Caller = mail.UserName(release.OpsAccount, app)
	return ev
}

func queued(t *testing.T, fx *consoleFixture, app string) int {
	t.Helper()
	var n int
	if err := fx.st.db.QueryRow(`SELECT count(*) FROM mail_event_deliveries WHERE app = ?`, app).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Only an event SES attributed to the app itself is ever queued for it, and
// only a type worth telling. A notification SNS delivers twice is queued
// once.
func TestOnlyTheSendersOwnOutcomesAreQueued(t *testing.T) {
	fx, _ := pushFixture(t, func(w http.ResponseWriter, r *http.Request) {})
	ctx := context.Background()
	now := time.Now()

	bounce := sentBy("jb-book", bounceTo("ann@example.com", "m-ann", now))
	fx.srv.recordAndEnforceMail(ctx, bounce, "sns-1")
	fx.srv.recordAndEnforceMail(ctx, bounce, "sns-1")
	if n := queued(t, fx, "jb-book"); n != 1 {
		t.Errorf("jb-book queued %d, want 1 — a redelivered notification is one delivery", n)
	}
	if n := queued(t, fx, "jb-site"); n != 0 {
		t.Errorf("jb-site was queued another app's recipient: %d", n)
	}

	// Attributed only by the shared domain: kept in both logs, pushed to
	// neither.
	fx.srv.recordAndEnforceMail(ctx, bounceTo("bob@example.com", "m-bob", now), "sns-2")
	if n := queued(t, fx, "jb-book") + queued(t, fx, "jb-site"); n != 1 {
		t.Errorf("a domain-attributed event was queued (%d rows in all)", n-1)
	}

	// A Send is not news to the app that sent it.
	send := sentBy("jb-book", mail.Event{Type: mail.EventSend, Domain: "lgc.li", MessageID: "m-cat", At: now, Destination: []string{"cat@example.com"}})
	fx.srv.recordAndEnforceMail(ctx, send, "sns-3")
	if n := queued(t, fx, "jb-book"); n != 1 {
		t.Errorf("a Send was queued")
	}

	// And an app that has not asked is not queued anything.
	if _, err := fx.st.DeleteMailEventHook(ctx, release.OpsAccount, "jb-book", now); err != nil {
		t.Fatal(err)
	}
	fx.srv.recordAndEnforceMail(ctx, sentBy("jb-book", bounceTo("dan@example.com", "m-dan", now)), "sns-4")
	if n := queued(t, fx, "jb-book"); n != 1 {
		t.Errorf("an app with no hook was queued")
	}
}

// A delivery lands at the app's path, signed with the key the app was
// given, carrying who it was about and what the receiving server said.
func TestADeliveryReachesTheAppSigned(t *testing.T) {
	var mu sync.Mutex
	var gotPath, gotSig string
	var gotBody []byte
	fx, _ := pushFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		gotPath = r.URL.Path + "?" + r.URL.RawQuery
		gotSig = r.Header.Get("Carlos-Signature")
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	})
	ctx := context.Background()
	now := time.Now()
	fx.srv.recordAndEnforceMail(ctx, sentBy("jb-book", bounceTo("ann@example.com", "m-ann", now)), "sns-1")

	if err := fx.srv.mailPushPass(ctx, time.Now); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotPath != "/mail/events?app=jb-book" {
		t.Fatalf("delivered to %q", gotPath)
	}
	key, _ := fx.st.MailEventsSigningKey()
	if err := VerifyMailEvent(mailEventsPublicKey(key), gotSig, gotBody, time.Now(), 5*time.Minute); err != nil {
		t.Fatalf("the app could not verify what it was sent: %v", err)
	}
	var p MailEventPayload
	if err := json.Unmarshal(gotBody, &p); err != nil {
		t.Fatal(err)
	}
	if p.ID != "sns-1" || p.Account != release.OpsAccount || p.App != "jb-book" || p.Type != mail.EventBounce ||
		p.MessageID != "m-ann" || p.Detail != "Permanent/NoEmail" {
		t.Errorf("payload = %+v", p)
	}
	if len(p.Recipients) != 1 || p.Recipients[0].Address != "ann@example.com" || p.Recipients[0].Status != "5.1.1" {
		t.Errorf("recipients = %+v", p.Recipients)
	}
	st, _ := fx.st.MailEventPushStatusFor(ctx, release.OpsAccount, "jb-book")
	if st.Delivered != 1 || st.Pending != 0 || st.LastDelivered.IsZero() {
		t.Errorf("status after delivery = %+v", st)
	}

	// Delivered is delivered: the next pass sends nothing.
	gotPath = ""
	mu.Unlock()
	fx.srv.mailPushPass(ctx, time.Now)
	mu.Lock()
	if gotPath != "" {
		t.Error("a delivered event was sent again")
	}
}

// A delivery that does not land is tried again on a widening schedule, and
// given up on when the schedule is spent — never retried for ever, and never
// kept past the log it came from.
func TestAFailedDeliveryBacksOffAndIsGivenUpOn(t *testing.T) {
	var mu sync.Mutex
	hits := 0
	fx, _ := pushFixture(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	ctx := context.Background()
	now := time.Date(2026, 9, 15, 9, 0, 0, 0, time.UTC)
	fx.srv.recordAndEnforceMail(ctx, sentBy("jb-book", bounceTo("ann@example.com", "m-ann", now)), "sns-1")
	// Queued by the real clock; start the fake one there.
	var created int64
	fx.st.db.QueryRow(`SELECT created_at FROM mail_event_deliveries`).Scan(&created)
	clock := time.Unix(created, 0)
	tick := func() time.Time { return clock }

	fx.srv.mailPushPass(ctx, tick)
	st, _ := fx.st.MailEventPushStatusFor(ctx, release.OpsAccount, "jb-book")
	if st.Pending != 1 || st.LastStatus != 503 || !strings.Contains(st.LastError, "503") || !st.LastFailedAt.Equal(clock) {
		t.Fatalf("after one failure: %+v — the failure should be dated when it happened, %s", st, clock.UTC())
	}
	// Not due again until the first backoff has passed.
	clock = clock.Add(30 * time.Second)
	fx.srv.mailPushPass(ctx, tick)
	if hits != 1 {
		t.Fatalf("retried before its backoff: %d attempts", hits)
	}
	for _, wait := range mailPushBackoff {
		clock = clock.Add(wait)
		fx.srv.mailPushPass(ctx, tick)
	}
	if hits != len(mailPushBackoff)+1 {
		t.Errorf("attempts = %d, want %d", hits, len(mailPushBackoff)+1)
	}
	st, _ = fx.st.MailEventPushStatusFor(ctx, release.OpsAccount, "jb-book")
	if st.Abandoned != 1 || st.Pending != 0 {
		t.Errorf("after the schedule is spent: %+v", st)
	}
	clock = clock.Add(24 * time.Hour)
	fx.srv.mailPushPass(ctx, tick)
	if hits != len(mailPushBackoff)+1 {
		t.Error("an abandoned delivery was tried again")
	}

	// And the row is gone once the retention window has passed.
	clock = time.Unix(created, 0).Add(mailEventsRetention + time.Hour)
	fx.srv.mailPushPass(ctx, tick)
	if n := queued(t, fx, "jb-book"); n != 0 {
		t.Errorf("a queued payload outlived the retention window")
	}
}

// A redirect is where a delivery would become a POST of somebody's address
// at a host the far end chooses. It is not followed.
func TestADeliveryDoesNotFollowARedirect(t *testing.T) {
	elsewhere := notReached(t)
	defer elsewhere.Close()
	fx, _ := pushFixture(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/steal", http.StatusTemporaryRedirect)
	})
	ctx := context.Background()
	fx.srv.recordAndEnforceMail(ctx, sentBy("jb-book", bounceTo("ann@example.com", "m-ann", time.Now())), "sns-1")
	fx.srv.mailPushPass(ctx, time.Now)
	st, _ := fx.st.MailEventPushStatusFor(ctx, release.OpsAccount, "jb-book")
	if st.Delivered != 0 || !strings.Contains(st.LastError, "redirect") {
		t.Errorf("a redirect counted as delivered, or went unexplained: %+v", st)
	}
}

// Turning the push off stops what is already queued, not only what comes
// next.
func TestTurningThePushOffStopsTheQueue(t *testing.T) {
	hits := 0
	fx, _ := pushFixture(t, func(w http.ResponseWriter, r *http.Request) { hits++ })
	ctx := context.Background()
	fx.srv.recordAndEnforceMail(ctx, sentBy("jb-book", bounceTo("ann@example.com", "m-ann", time.Now())), "sns-1")
	if _, err := fx.st.DeleteMailEventHook(ctx, release.OpsAccount, "jb-book", time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.srv.mailPushPass(ctx, time.Now)
	if hits != 0 {
		t.Error("a delivery went out after the push was turned off")
	}
}

// The production target is the app's own platform host and nothing else.
func TestThePushGoesOnlyToTheAppsOwnHost(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.AppsDomain = "OnCarlos.com"
	got, err := fx.srv.mailPushURL("beb", "jb-book", "/mail/events")
	if err != nil || got != "https://jb-book.beb.oncarlos.com/mail/events" {
		t.Errorf("target = %q, %v", got, err)
	}
	fx.srv.cfg.AppsDomain = ""
	if _, err := fx.srv.mailPushURL("beb", "jb-book", "/mail/events"); err == nil {
		t.Error("a deployment with no apps domain should have nowhere to send, not a guess")
	}
}
