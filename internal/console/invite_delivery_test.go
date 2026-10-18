package console

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeConsoleMail struct {
	mu   sync.Mutex
	err  error
	sent []string // to|body
}

func (f *fakeConsoleMail) Send(_ context.Context, to, _, body string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.sent = append(f.sent, to+"|"+body)
	return nil
}

// sentCopy reads sent under the lock: Send runs on the server's goroutine.
func (f *fakeConsoleMail) sentCopy() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.sent...)
}

// inviteFlashAfter reads the flash cookie the last redirect set.
func inviteFlashAfter(t *testing.T, c *http.Client, base string) (kind, msg string) {
	t.Helper()
	u, _ := url.Parse(base)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == flashCookie {
			v, _ := url.QueryUnescape(ck.Value)
			kind, msg, _ = strings.Cut(v, "|")
			return kind, msg
		}
	}
	return "", ""
}

func TestInviteDelivery(t *testing.T) {
	cases := []struct {
		name      string
		to        string
		keymail   func(fx *consoleFixture)
		mail      *fakeConsoleMail // nil: no email fallback configured
		wantKind  string
		wantInMsg string // a fragment that identifies the outcome
		wantFed   bool
		wantMail  bool
	}{
		{name: "keymail delivers", to: "sam@keymail.dev", mail: &fakeConsoleMail{},
			wantKind: "ok", wantInMsg: "Keymail", wantFed: true},
		{name: "no mailbox, email delivers", to: "sam@gmail.com", mail: &fakeConsoleMail{},
			wantKind: "ok", wantInMsg: "emailed", wantMail: true},
		{name: "keymail fails, email delivers", to: "sam@keymail.dev", mail: &fakeConsoleMail{},
			keymail:  func(fx *consoleFixture) { fx.fk.powBits = maxFederationPowBits + 1 },
			wantKind: "ok", wantInMsg: "emailed", wantMail: true},
		// A recipient who blocked the console said no; email to the same
		// address would go round them. Straight to the hand-off.
		{name: "blocked is final", to: "sam@keymail.dev", mail: &fakeConsoleMail{},
			keymail:  func(fx *consoleFixture) { fx.fk.blocked["console@"+OriginHost(fx.ts.URL)] = true },
			wantKind: "err", wantInMsg: "/invite/"},
		{name: "both fail", to: "sam@gmail.com", mail: &fakeConsoleMail{err: ErrConsoleMailNotReady},
			wantKind: "err", wantInMsg: "/invite/"},
		{name: "no email configured", to: "sam@gmail.com",
			wantKind: "err", wantInMsg: "/invite/"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx := newConsoleFixture(t)
			if c.keymail != nil {
				c.keymail(fx)
			}
			if c.mail != nil {
				fx.srv.consoleMail = c.mail
			}
			owner := newBrowser(t)
			signUp(t, fx, owner, "code-owner")
			csrf := sessionToken(t, fx, owner)
			st, _, _ := postForm(t, owner, fx.u("/invite"), url.Values{"csrf": {csrf}, "address": {c.to}})
			if st != http.StatusSeeOther {
				t.Fatalf("invite = %d", st)
			}
			kind, msg := inviteFlashAfter(t, owner, fx.ts.URL)
			if kind != c.wantKind || !strings.Contains(msg, c.wantInMsg) {
				t.Fatalf("flash = %q %q, want %q containing %q", kind, msg, c.wantKind, c.wantInMsg)
			}
			pending, _ := fx.st.PendingInvites(OpsAccountID)
			if len(pending) != 1 {
				t.Fatalf("invite row missing: %+v", pending)
			}
			link := "/invite/" + pending[0].Token
			if got := strings.Contains(strings.Join(fx.fk.fedBodies(), "\n"), link); got != c.wantFed {
				t.Errorf("delivered by keymail = %v, want %v", got, c.wantFed)
			}
			var sent []string
			if c.mail != nil {
				sent = c.mail.sentCopy()
			}
			mailed := strings.Contains(strings.Join(sent, "\n"), c.to+"|") &&
				strings.Contains(strings.Join(sent, "\n"), link)
			if mailed != c.wantMail {
				t.Errorf("emailed = %v, want %v", mailed, c.wantMail)
			}
			if !c.wantMail && len(sent) != 0 {
				t.Errorf("email sent when it should not have been: %v", sent)
			}
		})
	}
}

// The §1 second fault: an owner with no stored grant used to get a false
// success. Delivery no longer reads the inviter's grant at all.
func TestInviteDeliversWithoutTheInvitersGrant(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	if err := fx.st.SetGrantToken("paul@keymail.dev", "", time.Now()); err != nil {
		t.Fatal(err)
	}
	csrf := sessionToken(t, fx, owner)
	postForm(t, owner, fx.u("/invite"), url.Values{"csrf": {csrf}, "address": {"sam@keymail.dev"}})
	if len(fx.fk.fedBodies()) != 1 {
		t.Fatalf("fedBodies = %v, want one delivery", fx.fk.fedBodies())
	}
}

// Review Focus 3: a Keymail that never answers must not swallow the email leg.
func TestInviteFallsBackWhenKeymailHangs(t *testing.T) {
	fx := newConsoleFixture(t)
	mailer := &fakeConsoleMail{}
	fx.srv.consoleMail = mailer
	fx.srv.inviteTimeout = 300 * time.Millisecond
	fx.srv.inviteKeymailShare = 150 * time.Millisecond
	fx.srv.sendFederated = func(ctx context.Context, _, _, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	csrf := sessionToken(t, fx, owner)
	start := time.Now()
	postForm(t, owner, fx.u("/invite"), url.Values{"csrf": {csrf}, "address": {"sam@keymail.dev"}})
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("invite took %v", d)
	}
	if sent := mailer.sentCopy(); len(sent) != 1 {
		t.Fatalf("email leg not tried after a hung keymail: %v", sent)
	}
	if kind, msg := inviteFlashAfter(t, owner, fx.ts.URL); kind != "ok" || !strings.Contains(msg, "emailed") {
		t.Fatalf("flash = %q %q, want ok containing %q", kind, msg, "emailed")
	}
}

// Pins the approved copy (Paul's exact strings) so a future edit is visible
// in a diff rather than discovered by a user.
func TestInviteCopyHelpers(t *testing.T) {
	if got, want := inviteFlashKeymail("sam@keymail.dev"), "Invited sam@keymail.dev. The link is in their Keymail inbox."; got != want {
		t.Errorf("inviteFlashKeymail = %q, want %q", got, want)
	}
	if got, want := inviteFlashEmail("sam@keymail.dev"), "Invited sam@keymail.dev. We emailed them the link."; got != want {
		t.Errorf("inviteFlashEmail = %q, want %q", got, want)
	}
	if got, want := inviteFlashFailed("sam@keymail.dev", "https://console.example/invite/tok"),
		"Invited sam@keymail.dev, but we couldn't deliver the link. Send it to them yourself: https://console.example/invite/tok"; got != want {
		t.Errorf("inviteFlashFailed = %q, want %q", got, want)
	}
	// DRAFTS under copy review (final-review F2): swap the approved text in
	// the helpers and here.
	if got, want := inviteFlashTooManyPending(), "This account already has 20 invites waiting. Revoke some before you send more."; got != want {
		t.Errorf("inviteFlashTooManyPending = %q, want %q", got, want)
	}
	if got, want := inviteFlashTooManyPerHour(), "This account has sent 20 invites in the last hour. Try again later."; got != want {
		t.Errorf("inviteFlashTooManyPerHour = %q, want %q", got, want)
	}
	wantSubject := "You've been invited to an account on the CARLOS platform"
	wantBody := "paul@keymail.dev invited you to the account \"ops\" on the CARLOS platform.\n\n" +
		"Open this link while signed in as sam@keymail.dev to accept. It works once and expires in 7 days:\n\n" +
		"https://console.example/invite/tok\n\n" +
		"If you weren't expecting this, ignore it. Nothing happens without the link."
	gotSubject, gotBody := inviteMessage("paul@keymail.dev", "ops", "sam@keymail.dev", "https://console.example/invite/tok")
	if gotSubject != wantSubject {
		t.Errorf("inviteMessage subject = %q, want %q", gotSubject, wantSubject)
	}
	if gotBody != wantBody {
		t.Errorf("inviteMessage body = %q, want %q", gotBody, wantBody)
	}
}

// inviteAttempts swaps both delivery legs for counters, so a refusal can
// prove nothing was even tried.
func inviteAttempts(fx *consoleFixture) (fed *int, mailer *fakeConsoleMail) {
	n := 0
	fx.srv.sendFederated = func(context.Context, string, string, string) (string, error) {
		n++
		return "id", nil
	}
	mailer = &fakeConsoleMail{}
	fx.srv.consoleMail = mailer
	return &n, mailer
}

// Final review Important #2: an account cannot pile up more than
// maxPendingInvites unaccepted, unexpired invites.
func TestInviteRefusedAtThePendingCap(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	for i := 0; i < maxPendingInvites; i++ {
		if _, err := fx.st.CreateInvite(OpsAccountID, fmt.Sprintf("p%d@keymail.dev", i), "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	fed, mailer := inviteAttempts(fx)
	csrf := sessionToken(t, fx, owner)
	postForm(t, owner, fx.u("/invite"), url.Values{"csrf": {csrf}, "address": {"sam@keymail.dev"}})
	if kind, msg := inviteFlashAfter(t, owner, fx.ts.URL); kind != "err" || msg != inviteFlashTooManyPending() {
		t.Fatalf("flash = %q %q, want err %q", kind, msg, inviteFlashTooManyPending())
	}
	if pending, _ := fx.st.PendingInvites(OpsAccountID); len(pending) != maxPendingInvites {
		t.Fatalf("pending = %d, want %d (no new row)", len(pending), maxPendingInvites)
	}
	if *fed != 0 || len(mailer.sentCopy()) != 0 {
		t.Fatalf("delivery attempted: keymail %d, email %v", *fed, mailer.sentCopy())
	}
}

// An expired invite no longer counts against the cap.
func TestInvitePendingCapIgnoresExpired(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	old := time.Now().Add(-InviteTTL - time.Hour)
	for i := 0; i < maxPendingInvites; i++ {
		if _, err := fx.st.CreateInvite(OpsAccountID, fmt.Sprintf("p%d@keymail.dev", i), "paul@keymail.dev", old); err != nil {
			t.Fatal(err)
		}
	}
	inviteAttempts(fx)
	csrf := sessionToken(t, fx, owner)
	postForm(t, owner, fx.u("/invite"), url.Values{"csrf": {csrf}, "address": {"sam@keymail.dev"}})
	if kind, msg := inviteFlashAfter(t, owner, fx.ts.URL); kind != "ok" {
		t.Fatalf("flash = %q %q, want ok", kind, msg)
	}
}

// At most maxInvitesPerHour invite rows per account per hour, whatever
// became of them; the window slides.
func TestInviteHourlyLimitSlides(t *testing.T) {
	fx := newConsoleFixture(t)
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	fx.srv.inviteRate.now = func() time.Time { return now }
	fed, mailer := inviteAttempts(fx)
	csrf := sessionToken(t, fx, owner)
	invite := func(to string) (string, string) {
		postForm(t, owner, fx.u("/invite"), url.Values{"csrf": {csrf}, "address": {to}})
		return inviteFlashAfter(t, owner, fx.ts.URL)
	}
	for i := 0; i < maxInvitesPerHour; i++ {
		if kind, msg := invite(fmt.Sprintf("p%d@keymail.dev", i)); kind != "ok" {
			t.Fatalf("invite %d: flash = %q %q, want ok", i, kind, msg)
		}
		// Revoked straight away, so the pending cap is never what refuses.
		pending, _ := fx.st.PendingInvites(OpsAccountID)
		for _, p := range pending {
			if err := fx.st.RevokeInvite(p.Token); err != nil {
				t.Fatal(err)
			}
		}
		now = now.Add(time.Minute)
	}
	*fed = 0
	if kind, msg := invite("late@keymail.dev"); kind != "err" || msg != inviteFlashTooManyPerHour() {
		t.Fatalf("flash = %q %q, want err %q", kind, msg, inviteFlashTooManyPerHour())
	}
	if pending, _ := fx.st.PendingInvites(OpsAccountID); len(pending) != 0 {
		t.Fatalf("a refused invite created a row: %+v", pending)
	}
	if *fed != 0 || len(mailer.sentCopy()) != 0 {
		t.Fatalf("delivery attempted: keymail %d, email %v", *fed, mailer.sentCopy())
	}
	// The first invite went out at 12:00; an hour and a second later it has
	// left the window and one more is allowed.
	now = time.Date(2026, 10, 2, 13, 0, 1, 0, time.UTC)
	if kind, msg := invite("later@keymail.dev"); kind != "ok" {
		t.Fatalf("after the window slid: flash = %q %q, want ok", kind, msg)
	}
}

// The window counts rows created, not deliveries: an invite nobody could
// deliver still used a slot.
func TestInviteWindowCountsUndeliveredInvites(t *testing.T) {
	var w inviteWindow
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return now }
	for i := 0; i < maxInvitesPerHour; i++ {
		if !w.take(7) {
			t.Fatalf("take %d refused", i)
		}
	}
	if w.take(7) {
		t.Fatal("take past the limit allowed")
	}
	if !w.take(8) {
		t.Fatal("another account shares the window")
	}
	now = now.Add(time.Hour + time.Nanosecond)
	if !w.take(7) {
		t.Fatal("window did not slide")
	}
}

// ValidAddress lets through strings an SES To header reads as more than one
// recipient, or as a display name. The invite takes one bare address.
func TestInviteRefusesAnythingButOneBareAddress(t *testing.T) {
	for _, to := range []string{"a@x.com,b@y.com", "x<v@y.com>"} {
		t.Run(to, func(t *testing.T) {
			fx := newConsoleFixture(t)
			owner := newBrowser(t)
			signUp(t, fx, owner, "code-owner")
			fed, mailer := inviteAttempts(fx)
			csrf := sessionToken(t, fx, owner)
			postForm(t, owner, fx.u("/invite"), url.Values{"csrf": {csrf}, "address": {to}})
			if kind, msg := inviteFlashAfter(t, owner, fx.ts.URL); kind != "err" || msg != "That doesn't look like a keymail address." {
				t.Fatalf("flash = %q %q, want the address refusal", kind, msg)
			}
			if pending, _ := fx.st.PendingInvites(OpsAccountID); len(pending) != 0 {
				t.Fatalf("invite row created for %q: %+v", to, pending)
			}
			if *fed != 0 || len(mailer.sentCopy()) != 0 {
				t.Fatalf("delivery attempted for %q", to)
			}
		})
	}
}

// No Keymail mailbox is the ordinary road to email, not a failure: it logs
// as such.
func TestInviteLogsNoMailboxQuietly(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.consoleMail = &fakeConsoleMail{}
	owner := newBrowser(t)
	signUp(t, fx, owner, "code-owner")
	csrf := sessionToken(t, fx, owner)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	postForm(t, owner, fx.u("/invite"), url.Values{"csrf": {csrf}, "address": {"sam@gmail.com"}})
	log.SetOutput(os.Stderr)
	got := buf.String()
	if !strings.Contains(got, "console: invite to sam@gmail.com: no keymail mailbox, trying email") {
		t.Fatalf("log = %q, want the quiet no-mailbox line", got)
	}
	if strings.Contains(got, "by keymail:") {
		t.Fatalf("log = %q, still logs a no-mailbox lookup as a keymail failure", got)
	}
}
