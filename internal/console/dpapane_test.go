package console

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// The Data processing agreement section of account settings and the
// owner-only POST that accepts it (dpapane.go, spec §3.2, §3.3).

const dpaFragmentV2 = "<section><h2>Data processing, version 2</h2><p>We now also <em>encrypt</em> backups.</p></section>\n"

// dpaPublish publishes a dpa version with body straight into the store.
func dpaPublish(t *testing.T, fx *consoleFixture, version, body string, at time.Time) int64 {
	t.Helper()
	eff := at
	id, err := fx.st.PublishLegalDocument(t.Context(), LegalDocument{
		Kind: "dpa", Version: version,
		URL:     "https://example.com/dpa/" + version + "/",
		BodyURL: "https://example.com/dpa/" + version + "/body.html",
		Body:    body, SHA256: oplDigest([]byte(body)), Summary: "We added a subprocessor for email.",
		PublishedAt: at, EffectiveAt: &eff, PublishedBy: "paul@keymail.dev",
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// dpaLetterhead sets a letterhead whose company name is entity.
func dpaLetterhead(t *testing.T, fx *consoleFixture, entity string) int64 {
	t.Helper()
	id, err := fx.st.SetLetterhead(t.Context(), Letterhead{
		Entity: entity, RegisteredOffice: "1 Main Street, Dublin", CompanyNumber: "123456",
		Signatory: "For and on behalf of " + entity, PrivacyAddress: "privacy@example.com",
		CreatedBy: "paul@keymail.dev", CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// dpaWorld is a published dpa (version "1", the operator page's fragment)
// and a letterhead.
func dpaWorld(t *testing.T, fx *consoleFixture) (docID, lhID int64) {
	t.Helper()
	docID = dpaPublish(t, fx, "1", oplFragment, time.Now().Add(-time.Hour))
	lhID = dpaLetterhead(t, fx, "Example Hosting Limited")
	return docID, lhID
}

var dpaHiddenRE = regexp.MustCompile(`name="(document_id|sha256|letterhead_id)" value="([^"]*)"`)

// dpaHidden is the pane form's hidden binding fields as rendered.
func dpaHidden(t *testing.T, body string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range dpaHiddenRE.FindAllStringSubmatch(body, -1) {
		out[m[1]] = m[2]
	}
	if len(out) != 3 {
		t.Fatalf("pane form carries %v, want document_id, sha256 and letterhead_id:\n%s", out, body)
	}
	return out
}

// dpaPost is a valid acceptance form bound to the hidden fields of a GET.
func dpaPost(csrf string, hidden map[string]string) url.Values {
	v := url.Values{
		"csrf": {csrf}, "legal_name": {"Shop Limited"}, "address": {"1 Main Street\nDublin"},
		"country": {"IE"}, "signer_name": {"Ada Lovelace"}, "signer_role": {"Director"},
	}
	for k, val := range hidden {
		v.Set(k, val)
	}
	return v
}

func dpaSettings(t *testing.T, fx *consoleFixture, c *http.Client) string {
	t.Helper()
	status, _, body := get(t, c, fx.u("/settings"))
	if status != http.StatusOK {
		t.Fatalf("settings = %d:\n%s", status, body)
	}
	return body
}

func dpaRows(t *testing.T, fx *consoleFixture) int {
	t.Helper()
	var n int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM dpa_acceptances`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// dpaFreshAs records a fresh step-up for c's session as addr.
func dpaFreshAs(t *testing.T, fx *consoleFixture, c *http.Client, addr string) {
	t.Helper()
	if err := fx.st.RecordStepUp(sessionToken(t, fx, c), addr, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
}

// dpaMail captures what the console delivers.
type dpaMail struct {
	mu   sync.Mutex
	sent []struct{ to, subject, body string }
}

func dpaCaptureMail(fx *consoleFixture) *dpaMail {
	m := &dpaMail{}
	fx.srv.sendFederated = func(_ context.Context, to, subject, body string) (string, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.sent = append(m.sent, struct{ to, subject, body string }{to, subject, body})
		return "", nil
	}
	return m
}

func TestDPAPaneHiddenWithoutLetterhead(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	dpaPublish(t, fx, "1", oplFragment, time.Now().Add(-time.Hour))
	body := dpaSettings(t, fx, c)
	if strings.Contains(body, "Data processing agreement") || strings.Contains(body, "document_id") {
		t.Fatalf("the pane renders with no letterhead:\n%s", body)
	}

	// And with a letterhead but no dpa document.
	fx2 := newConsoleFixture(t)
	c2 := signInPaul(t, fx2)
	dpaLetterhead(t, fx2, "Example Hosting Limited")
	if body := dpaSettings(t, fx2, c2); strings.Contains(body, "Data processing agreement") {
		t.Fatalf("the pane renders with no dpa document:\n%s", body)
	}
}

func TestDPAPaneShowsAgreement(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	docID, lhID := dpaWorld(t, fx)
	body := dpaSettings(t, fx, c)
	text := oplText(body)
	for _, want := range []string{
		"<h2>" + oplDeck(t, "DPA-C01") + "</h2>",
		oplDeck(t, "DPA-C02"),
		"<h3>" + oplDeck(t, "DPA-C03", "version", "1") + "</h3>",
		oplDeck(t, "DPA-C04"), oplDeck(t, "DPA-C05"), oplDeck(t, "DPA-C06"), oplDeck(t, "DPA-C08"),
		oplDeck(t, "DPA-C09"), oplDeck(t, "DPA-C10"), oplDeck(t, "DPA-C11"), oplDeck(t, "DPA-C13"),
		oplDeck(t, "DPA-C14"),
		`placeholder="` + oplDeck(t, "DPA-C07") + `"`, `placeholder="` + oplDeck(t, "DPA-C12") + `"`,
		`<option value="IE">Ireland</option>`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("settings lacks %q", want)
		}
	}
	// The stored fragment, as markup, in the scrolling box, with the newline
	// straight after it.
	if !strings.Contains(body, `<div class="agreement">`+oplFragment+"\n</div>") {
		t.Errorf("the agreement body is not rendered as stored inside .agreement:\n%s", body)
	}
	h := dpaHidden(t, body)
	if h["document_id"] != itoa64(docID) || h["letterhead_id"] != itoa64(lhID) || h["sha256"] != oplDigest([]byte(oplFragment)) {
		t.Errorf("hidden binding = %v, want doc %d, letterhead %d and the fragment's digest", h, docID, lhID)
	}
	// Countries are sorted by name: Åland Islands sits with the As.
	if a, i, j := strings.Index(text, ">Afghanistan<"), strings.Index(text, ">Åland Islands<"), strings.Index(text, ">Albania<"); a < 0 || !(a < i && i < j) {
		t.Errorf("Afghanistan (%d), Åland Islands (%d), Albania (%d) are out of order", a, i, j)
	}
	if i, j := strings.Index(text, ">Ireland<"), strings.Index(text, ">Iceland<"); i < j {
		t.Errorf("Ireland (%d) should follow Iceland (%d)", i, j)
	}
}

// A body that fails the canonical check at render time renders nothing.
func TestDPAPaneRefusesNonCanonicalBody(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	dpaPublish(t, fx, "1", "<p onclick=\"x()\">Bad</p>", time.Now().Add(-time.Hour))
	dpaLetterhead(t, fx, "Example Hosting Limited")
	body := dpaSettings(t, fx, c)
	if strings.Contains(body, "onclick") || strings.Contains(body, "document_id") {
		t.Fatalf("a non-canonical body was rendered:\n%s", body)
	}
}

func TestDPAPaneMember(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	dpaWorld(t, fx)
	member, _ := signInAs(t, fx, "kim@keymail.dev", "code-dpa-member")
	body := oplText(dpaSettings(t, fx, member))
	if !strings.Contains(body, oplDeck(t, "DPA-C26")) {
		t.Errorf("a member sees no 'none' line:\n%s", body)
	}
	if strings.Contains(body, "document_id") || strings.Contains(body, "We process") {
		t.Errorf("a member sees the form or the agreement:\n%s", body)
	}
}

func TestDPAAccept(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	docID, lhID := dpaWorld(t, fx)
	mail := dpaCaptureMail(fx)
	dpaFreshAs(t, fx, c, "paul@keymail.dev")

	h := dpaHidden(t, dpaSettings(t, fx, c))
	status, loc, body := postForm(t, c, fx.u("/dpa/accept"), dpaPost(csrf, h))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("accept = %d -> %q, want 303 -> settings:\n%s", status, loc, body)
	}
	live, err := fx.st.LiveDPA(t.Context(), OpsAccountID)
	if err != nil || live == nil {
		t.Fatalf("no live acceptance: %v", err)
	}
	if live.DocumentID != docID || live.LetterheadID != lhID || live.AcceptedBy != "paul@keymail.dev" ||
		live.AcceptedIP != "127.0.0.1" || live.LegalName != "Shop Limited" || live.Address != "1 Main Street\nDublin" ||
		live.Country != "IE" || live.SignerName != "Ada Lovelace" || live.SignerRole != "Director" {
		t.Errorf("acceptance row = %+v", live)
	}
	if n := dpaRows(t, fx); n != 1 {
		t.Errorf("%d acceptance rows, want 1", n)
	}

	page := oplText(dpaSettings(t, fx, c))
	if !strings.Contains(page, `<p class="banner">`+oplDeck(t, "DPA-C20")+`</p>`) {
		t.Errorf("no accepted banner:\n%s", page)
	}
	date := live.AcceptedAt.UTC().Format("2 January 2006")
	if !strings.Contains(page, oplDeck(t, "DPA-C21", "version", "1", "legal_name", "Shop Limited", "date", date,
		"signer_name", "Ada Lovelace", "signer_role", "Director")) {
		t.Errorf("no in-force line:\n%s", page)
	}
	if !strings.Contains(page, `<a class="btn btn-secondary" href="`+fx.path("/settings/dpa")+`">`+oplDeck(t, "DPA-C25")+`</a>`) {
		t.Errorf("no record link:\n%s", page)
	}
	if strings.Contains(page, "document_id") {
		t.Errorf("the form still shows once a DPA is in force")
	}

	audits := oplAudits(t, fx, "dpa.accept")
	if len(audits) != 1 || audits[0].App != "" || audits[0].Address != "paul@keymail.dev" ||
		!strings.Contains(audits[0].Detail, "version 1") || strings.Contains(audits[0].Detail, "Main Street") ||
		strings.Contains(audits[0].Detail, "Shop Limited") {
		t.Errorf("audit rows = %+v", audits)
	}

	mail.mu.Lock()
	defer mail.mu.Unlock()
	if len(mail.sent) != 1 {
		t.Fatalf("%d deliveries, want 1", len(mail.sent))
	}
	m := mail.sent[0]
	if m.to != "paul@keymail.dev" || m.subject != oplDeck(t, "DPA-C42", "legal_name", "Shop Limited") {
		t.Errorf("delivery to %q subject %q", m.to, m.subject)
	}
	for _, want := range []string{"version 1", "https://example.com/dpa/1/", oplDigest([]byte(oplFragment)),
		fx.ts.URL + fx.path("/settings/dpa")} {
		if !strings.Contains(m.body, want) {
			t.Errorf("confirmation lacks %q:\n%s", want, m.body)
		}
	}
}

func TestDPAAcceptMemberGets404(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	dpaWorld(t, fx)
	owner := signInPaul(t, fx)
	h := dpaHidden(t, dpaSettings(t, fx, owner))
	member, memberCSRF := signInAs(t, fx, "kim@keymail.dev", "code-dpa-404-member")
	stranger, strangerCSRF := signInAs(t, fx, "eve@keymail.dev", "code-dpa-404-stranger")
	dpaFreshAs(t, fx, member, "kim@keymail.dev")
	dpaFreshAs(t, fx, stranger, "eve@keymail.dev")
	_, _, unrouted := get(t, owner, fx.ts.URL+"/no/such/path")

	ms, mloc, mbody := postForm(t, member, fx.u("/dpa/accept"), dpaPost(memberCSRF, h))
	ss, sloc, sbody := postForm(t, stranger, fx.u("/dpa/accept"), dpaPost(strangerCSRF, h))
	if ms != http.StatusNotFound || ss != http.StatusNotFound || mbody != sbody || mbody != unrouted || mloc != "" || sloc != "" {
		t.Fatalf("member = %d %q %q, non-member = %d %q %q; want the byte-identical 404 %q",
			ms, mloc, mbody, ss, sloc, sbody, unrouted)
	}
	if n := dpaRows(t, fx); n != 0 {
		t.Fatalf("%d rows after refused posts", n)
	}

	// Bad CSRF from the owner is refused before anything else.
	if status, loc, _ := postForm(t, owner, fx.u("/dpa/accept"), dpaPost("wrong", h)); status != http.StatusForbidden ||
		strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("bad CSRF = %d -> %q, want 403", status, loc)
	}
}

func TestDPAAcceptValidation(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	dpaWorld(t, fx)
	dpaFreshAs(t, fx, c, "paul@keymail.dev")
	h := dpaHidden(t, dpaSettings(t, fx, c))

	long := strings.Repeat("é", 201)
	for _, tc := range []struct {
		name, field, value, want, kept string
	}{
		{"empty legal name", "legal_name", "   ", oplDeck(t, "DPA-C15"), "Ada Lovelace"},
		{"long legal name", "legal_name", long, oplDeck(t, "DPA-C16", "n", "200"), long},
		{"unknown country", "country", "ZZ", oplDeck(t, "DPA-C17"), "Shop Limited"},
		{"long role", "signer_role", strings.Repeat("r", 101), oplDeck(t, "DPA-C16", "n", "100"), "Shop Limited"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := dpaPost(csrf, h)
			form.Set(tc.field, tc.value)
			status, _, body := postForm(t, c, fx.u("/dpa/accept"), form)
			text := oplText(body)
			if status != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400:\n%s", status, body)
			}
			if !strings.Contains(text, `<p class="error" id="dpa-`) || !strings.Contains(text, tc.want) {
				t.Errorf("no field error %q:\n%s", tc.want, body)
			}
			if !strings.Contains(text, tc.kept) {
				t.Errorf("typed value %q not kept", tc.kept)
			}
			if !strings.Contains(text, "1 Main Street\nDublin</textarea>") {
				t.Errorf("address not kept")
			}
			if n := dpaRows(t, fx); n != 0 {
				t.Fatalf("%d rows after a refused form", n)
			}
		})
	}
}

func TestDPAAcceptStaleDocument(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	dpaWorld(t, fx)
	dpaFreshAs(t, fx, c, "paul@keymail.dev")
	h := dpaHidden(t, dpaSettings(t, fx, c))
	v2 := dpaPublish(t, fx, "2", dpaFragmentV2, time.Now())

	status, _, body := postForm(t, c, fx.u("/dpa/accept"), dpaPost(csrf, h))
	dpaAssertChanged(t, fx, status, body, v2)
}

// dpaAssertChanged checks a refused acceptance: nothing recorded, and the
// pane in its "changed" state offering v2 with the typed values kept.
func dpaAssertChanged(t *testing.T, fx *consoleFixture, status int, body string, v2 int64) {
	t.Helper()
	if status != http.StatusConflict {
		t.Fatalf("status = %d, want 409:\n%s", status, body)
	}
	if n := dpaRows(t, fx); n != 0 {
		t.Fatalf("%d rows recorded for a stale form", n)
	}
	text := oplText(body)
	if !strings.Contains(text, `<p class="error">`+oplDeck(t, "DPA-C18")+`</p>`) {
		t.Errorf("no 'changed' line:\n%s", body)
	}
	if v2 > 0 && (!strings.Contains(body, dpaFragmentV2) || dpaHidden(t, body)["document_id"] != itoa64(v2)) {
		t.Errorf("the pane does not offer version 2:\n%s", body)
	}
	if !strings.Contains(text, `value="Shop Limited"`) {
		t.Errorf("typed values not kept")
	}
}

func TestDPAAcceptStaleLetterhead(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	dpaWorld(t, fx)
	dpaFreshAs(t, fx, c, "paul@keymail.dev")
	h := dpaHidden(t, dpaSettings(t, fx, c))
	lh2 := dpaLetterhead(t, fx, "Example Hosting Group Limited")

	status, _, body := postForm(t, c, fx.u("/dpa/accept"), dpaPost(csrf, h))
	dpaAssertChanged(t, fx, status, body, 0)
	if dpaHidden(t, body)["letterhead_id"] != itoa64(lh2) {
		t.Errorf("the pane is not bound to the new letterhead")
	}
	if text := oplText(body); !strings.Contains(text, "Example Hosting Group Limited, 1 Main Street, Dublin.") ||
		strings.Contains(text, "Example Hosting Limited,") {
		t.Errorf("the re-rendered pane does not name the new letterhead's processor:\n%s", body)
	}
}

func TestDPAAcceptStaleAfterStepUpReplay(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	dpaWorld(t, fx)
	h := dpaHidden(t, dpaSettings(t, fx, c))

	status, loc, body := postForm(t, c, fx.u("/dpa/accept"), dpaPost(csrf, h))
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("accept without a fresh step-up = %d -> %q, want a redirect into Keymail:\n%s", status, loc, body)
	}
	if n := dpaRows(t, fx); n != 0 {
		t.Fatalf("%d rows before the step-up", n)
	}
	v2 := dpaPublish(t, fx, "2", dpaFragmentV2, time.Now())
	status, _, body = completeStepUp(t, fx, c, loc)
	dpaAssertChanged(t, fx, status, body, v2)
}

func TestDPAAcceptTwiceShowsInForce(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	dpaWorld(t, fx)
	paul := signInPaul(t, fx)
	paulCSRF := sessionToken(t, fx, paul)
	kim, kimCSRF := signInAs(t, fx, "kim@keymail.dev", "code-dpa-kim")
	dpaFreshAs(t, fx, paul, "paul@keymail.dev")
	dpaFreshAs(t, fx, kim, "kim@keymail.dev")
	hp := dpaHidden(t, dpaSettings(t, fx, paul))
	hk := dpaHidden(t, dpaSettings(t, fx, kim))

	if status, _, body := postForm(t, kim, fx.u("/dpa/accept"), dpaPost(kimCSRF, hk)); status != http.StatusSeeOther {
		t.Fatalf("kim's accept = %d:\n%s", status, body)
	}
	status, loc, body := postForm(t, paul, fx.u("/dpa/accept"), dpaPost(paulCSRF, hp))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("second accept = %d -> %q, want 303 -> settings:\n%s", status, loc, body)
	}
	if n := dpaRows(t, fx); n != 1 {
		t.Fatalf("%d rows after two owners accepted, want 1", n)
	}
	live, _ := fx.st.LiveDPA(t.Context(), OpsAccountID)
	if live == nil || live.AcceptedBy != "kim@keymail.dev" {
		t.Fatalf("live = %+v, want kim's", live)
	}
	page := oplText(dpaSettings(t, fx, paul))
	if !strings.Contains(page, `<p class="banner">`+oplDeck(t, "DPA-C19")+`</p>`) {
		t.Errorf("no 'already' banner:\n%s", page)
	}
	if !strings.Contains(page, oplDeck(t, "DPA-C25")) || strings.Contains(page, "document_id") {
		t.Errorf("the pane is not in force:\n%s", page)
	}
}

// TestDPAPaneCopy renders the pane's parameterised rows filled in.
func TestDPAPaneCopy(t *testing.T) {
	at := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ got, want string }{
		{dpaAgreementHeading("3"), oplDeck(t, "DPA-C03", "version", "3")},
		{dpaTooLongText(200), oplDeck(t, "DPA-C16", "n", "200")},
		{dpaInForceText("3", "Shop Limited", at, "Ada Lovelace", "Director"),
			oplDeck(t, "DPA-C21", "version", "3", "legal_name", "Shop Limited", "date", "25 November 2026",
				"signer_name", "Ada Lovelace", "signer_role", "Director")},
		{dpaPendingText("4", at.AddDate(0, 1, 9), "We added a subprocessor for email."),
			oplDeck(t, "DPA-C22", "version", "4", "date", "3 January 2027", "summary", "We added a subprocessor for email.")},
		{dpaPendingLinkText("4"), oplDeck(t, "DPA-C23", "version", "4")},
		{dpaObjectText("privacy@example.com"), oplDeck(t, "DPA-C24", "privacy_address", "privacy@example.com")},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}

	// The in-force pane with a pending version, end to end.
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	docID, lhID := dpaWorld(t, fx)
	if _, err := fx.st.AcceptDPA(t.Context(), DPAAcceptance{AccountID: OpsAccountID, DocumentID: docID, LetterheadID: lhID,
		LegalName: "Shop Limited", Address: "1 Main Street", Country: "IE", SignerName: "Ada Lovelace",
		SignerRole: "Director", AcceptedBy: "paul@keymail.dev", AcceptedIP: "127.0.0.1", AcceptedAt: at}); err != nil {
		t.Fatal(err)
	}
	eff := time.Now().AddDate(0, 0, 40).UTC()
	if _, err := fx.st.PublishLegalDocument(t.Context(), LegalDocument{Kind: "dpa", Version: "2", URL: "https://example.com/dpa/2/",
		Body: dpaFragmentV2, SHA256: oplDigest([]byte(dpaFragmentV2)), Summary: "We added a subprocessor for email.",
		PublishedAt: time.Now(), EffectiveAt: &eff, NeedsNotice: true, PublishedBy: "paul@keymail.dev"}); err != nil {
		t.Fatal(err)
	}
	page := oplText(dpaSettings(t, fx, c))
	for _, want := range []string{
		oplDeck(t, "DPA-C21", "version", "1", "legal_name", "Shop Limited", "date", "25 November 2026",
			"signer_name", "Ada Lovelace", "signer_role", "Director"),
		oplDeck(t, "DPA-C22", "version", "2", "date", eff.Format("2 January 2006"), "summary", "We added a subprocessor for email."),
		`<a href="https://example.com/dpa/2/">` + oplDeck(t, "DPA-C23", "version", "2") + `</a>`,
		oplDeck(t, "DPA-C24", "privacy_address", "privacy@example.com"),
	} {
		if !strings.Contains(page, want) {
			t.Errorf("in-force pane lacks %q:\n%s", want, page)
		}
	}
}

// TestDPAAcceptEmailCopy renders the confirmation email filled in.
func TestDPAAcceptEmailCopy(t *testing.T) {
	at := time.Date(2026, 11, 25, 9, 5, 0, 0, time.UTC)
	doc := &LegalDocument{Version: "3", URL: "https://example.com/dpa/3/", SHA256: "abc123"}
	lh := &Letterhead{Entity: "Example Hosting Limited", PrivacyAddress: "privacy@example.com"}
	a := DPAAcceptance{LegalName: "Shop Limited", Address: "1 Main Street\nDublin", Country: "IE",
		SignerName: "Ada Lovelace", SignerRole: "Director", AcceptedBy: "ada@example.com", AcceptedAt: at}
	subject, body := dpaAcceptEmail(doc, lh, a, "https://console.example.com/a/bab/settings/dpa", "")
	if want := oplDeck(t, "DPA-C42", "legal_name", "Shop Limited"); subject != want {
		t.Errorf("subject = %q, want %q", subject, want)
	}
	want := strings.ReplaceAll(oplDeck(t, "DPA-C43",
		"version", "3", "entity", "Example Hosting Limited", "legal_name", "Shop Limited",
		"date", "25 November 2026", "time", "09:05", "address", "1 Main Street, Dublin", "country", "Ireland",
		"signer_name", "Ada Lovelace", "signer_role", "Director", "accepted_by", "ada@example.com",
		"url", "https://example.com/dpa/3/", "sha256", "abc123",
		"record_url", "https://console.example.com/a/bab/settings/dpa", "privacy_address", "privacy@example.com"), `\n`, "\n")
	if body != want {
		t.Errorf("body =\n%s\nwant\n%s", body, want)
	}
}

// Another owner's acceptance lands after the handler's own LiveDPA check
// and before the insert: the store's unique index refuses the second, and
// the handler answers it as it answers the check, with the in-force pane.
func TestDPAAcceptConcurrentOwnerReachesStoreRefusal(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	docID, lhID := dpaWorld(t, fx)
	paul := signInPaul(t, fx)
	csrf := sessionToken(t, fx, paul)
	dpaFreshAs(t, fx, paul, "paul@keymail.dev")
	h := dpaHidden(t, dpaSettings(t, fx, paul))

	hooked := 0
	fx.srv.dpaAcceptHook = func() {
		hooked++
		if _, err := fx.st.AcceptDPA(context.Background(), DPAAcceptance{AccountID: OpsAccountID, DocumentID: docID,
			LetterheadID: lhID, LegalName: "Kim Limited", Address: "2 Main Street", Country: "IE", SignerName: "Kim",
			SignerRole: "Director", AcceptedBy: "kim@keymail.dev", AcceptedIP: "127.0.0.1", AcceptedAt: time.Now()}); err != nil {
			t.Error(err)
		}
	}
	status, loc, body := postForm(t, paul, fx.u("/dpa/accept"), dpaPost(csrf, h))
	if hooked != 1 {
		t.Fatalf("the hook ran %d times, want 1: the request did not get past the LiveDPA check", hooked)
	}
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("accept = %d -> %q, want 303 -> settings:\n%s", status, loc, body)
	}
	if n := dpaRows(t, fx); n != 1 {
		t.Fatalf("%d rows, want kim's only", n)
	}
	if live, _ := fx.st.LiveDPA(t.Context(), OpsAccountID); live == nil || live.AcceptedBy != "kim@keymail.dev" {
		t.Fatalf("live = %+v, want kim's", live)
	}
	fx.srv.dpaAcceptHook = nil
	page := oplText(dpaSettings(t, fx, paul))
	if !strings.Contains(page, `<p class="banner">`+oplDeck(t, "DPA-C19")+`</p>`) {
		t.Errorf("no 'already' banner:\n%s", page)
	}
	if audits := oplAudits(t, fx, "dpa.accept"); len(audits) != 0 {
		t.Errorf("a refused acceptance was audited: %+v", audits)
	}
}

// The owner is removed as owner after the owner gate and before the insert:
// nothing is recorded, and the answer is the owner gate's byte-identical
// 404. (Deleting or reaping the account in that gap is
// TestAcceptDPAAfterAccountDeletionRefused: the ops account here cannot be
// deleted.)
func TestDPAAcceptOwnerRemovedMidRequest(t *testing.T) {
	fx := newConsoleFixture(t)
	dpaWorld(t, fx)
	paul := signInPaul(t, fx)
	csrf := sessionToken(t, fx, paul)
	dpaFreshAs(t, fx, paul, "paul@keymail.dev")
	h := dpaHidden(t, dpaSettings(t, fx, paul))
	_, _, unrouted := get(t, paul, fx.ts.URL+"/no/such/path")

	fx.srv.dpaAcceptHook = func() {
		if _, err := fx.st.db.Exec(`UPDATE memberships SET role = ? WHERE account_id = ? AND address = ?`,
			RoleMember, OpsAccountID, "paul@keymail.dev"); err != nil {
			t.Error(err)
		}
	}
	status, loc, body := postForm(t, paul, fx.u("/dpa/accept"), dpaPost(csrf, h))
	if status != http.StatusNotFound || loc != "" || body != unrouted {
		t.Fatalf("accept = %d %q %q, want the byte-identical 404 %q", status, loc, body, unrouted)
	}
	if n := dpaRows(t, fx); n != 0 {
		t.Fatalf("%d rows recorded for a removed owner", n)
	}
}

// The pane names the processor from the letterhead its form binds, links
// the version's page, and shows the version's summary, all escaped.
func TestDPAPaneShowsProcessorAndDocument(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	const summary = "We added <b>a</b> subprocessor & a region."
	eff := time.Now().Add(-time.Hour)
	docID, err := fx.st.PublishLegalDocument(t.Context(), LegalDocument{Kind: "dpa", Version: "1",
		URL: "https://example.com/dpa/1/?a=1&b=2", Body: oplFragment, SHA256: oplDigest([]byte(oplFragment)),
		Summary: summary, PublishedAt: eff, EffectiveAt: &eff, PublishedBy: "paul@keymail.dev"})
	if err != nil {
		t.Fatal(err)
	}
	dpaLetterhead(t, fx, "Old Hosting Limited")
	lh := Letterhead{Entity: "Example <Hosting> Limited", RegisteredOffice: "1 Main Street, Dublin",
		CompanyNumber: "123456", VATNumber: "IE999", Signatory: "For Example Hosting Limited",
		PrivacyAddress: "privacy@example.com", CreatedBy: "paul@keymail.dev", CreatedAt: time.Now()}
	lhID, err := fx.st.SetLetterhead(t.Context(), lh)
	if err != nil {
		t.Fatal(err)
	}

	body := dpaSettings(t, fx, c)
	h := dpaHidden(t, body)
	if h["letterhead_id"] != itoa64(lhID) || h["document_id"] != itoa64(docID) {
		t.Fatalf("binding = %v, want document %d and letterhead %d", h, docID, lhID)
	}
	processor := oplDeck(t, "DPA-C36", "entity", lh.Entity, "office", lh.RegisteredOffice, "company_number", "123456") +
		" " + oplDeck(t, "DPA-C37", "vat_number", "IE999")
	for _, want := range []string{
		"<p><strong>" + oplDeck(t, "DPA-C35") + "</strong><br>" + html.EscapeString(processor) + "</p>",
		`<p class="small">` + html.EscapeString(summary) + "</p>",
		`<a href="https://example.com/dpa/1/?a=1&amp;b=2">` + oplDeck(t, "DPA-C23", "version", "1") + "</a>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("the pane lacks %q:\n%s", want, body)
		}
	}
	// Escaped, and the current letterhead's, not the earlier one's.
	if strings.Contains(body, "<Hosting>") || strings.Contains(body, "<b>a</b>") {
		t.Error("the processor or summary is not escaped")
	}
	if strings.Contains(body, "Old Hosting Limited") {
		t.Error("the pane names a letterhead the form does not bind")
	}
	// Above the form, and the agreement still as stored.
	if strings.Index(body, html.EscapeString(processor)) > strings.Index(body, `<form class="dpa-form"`) {
		t.Error("the processor is below the form")
	}
	if !strings.Contains(body, `<div class="agreement">`+oplFragment+"\n</div>") {
		t.Error("the agreement body is not rendered as stored")
	}
}

// Over the write limit, the accept POST and the /fleet/legal POSTs refuse
// with the one deck sentence (DPA-C98), and nothing is written.
func TestDPAWritesThrottled(t *testing.T) {
	fx := newConsoleFixture(t)
	dpaWorld(t, fx)
	c := signInOperator(t, fx)
	csrf := sessionToken(t, fx, c)
	dpaFreshAs(t, fx, c, "paul@keymail.dev")
	h := dpaHidden(t, dpaSettings(t, fx, c))
	fx.srv.cli.write = newRateLimiter(1, time.Hour)
	if !fx.srv.allowWrite(Principal{Address: "paul@keymail.dev"}, time.Now()) {
		t.Fatal("the fresh limiter refused the first write")
	}
	want := oplDeck(t, "DPA-C98")
	if want != dpaRateLimitText {
		t.Fatalf("dpaRateLimitText = %q, the deck says %q", dpaRateLimitText, want)
	}
	for _, tc := range []struct {
		path string
		form url.Values
	}{
		{fx.u("/dpa/accept"), dpaPost(csrf, h)},
		{fx.ts.URL + "/fleet/legal/publish", url.Values{"csrf": {csrf}, "kind": {"dpa"}, "version": {"2"}}},
		{fx.ts.URL + "/fleet/legal/letterhead", url.Values{"csrf": {csrf}, "entity": {"Shop Limited"}}},
	} {
		status, _, body := postForm(t, c, tc.path, tc.form)
		if status != http.StatusTooManyRequests || !strings.Contains(oplText(body), want) {
			t.Errorf("POST %s = %d, want 429 with %q:\n%s", tc.path, status, want, body)
		}
	}
	if n := dpaRows(t, fx); n != 0 {
		t.Errorf("%d acceptance rows after a throttled accept", n)
	}
	if docs, lh := oplDocs(t, fx, "dpa"), dpaCurrentLetterhead(t, fx); len(docs) != 1 || lh.Entity != "Example Hosting Limited" {
		t.Errorf("a throttled publish or letterhead save wrote: %d dpa rows, letterhead %q", len(docs), lh.Entity)
	}
}

func dpaCurrentLetterhead(t *testing.T, fx *consoleFixture) *Letterhead {
	t.Helper()
	lh, err := fx.st.CurrentLetterhead(t.Context())
	if err != nil || lh == nil {
		t.Fatalf("letterhead %v, %v", lh, err)
	}
	return lh
}

// TestDPAFieldLineSeparators: a single-line field drops U+2028 and U+2029
// (a renderer may break the line there) with the other control and format
// characters; the address keeps its real line breaks.
func TestDPAFieldLineSeparators(t *testing.T) {
	for _, tc := range []struct {
		in    string
		lines bool
		want  string
	}{
		{"Shop Limited", false, "ShopLimited"},
		{"Shop Limited", false, "ShopLimited"},
		{"Shop‮Limited\u0007", false, "ShopLimited"},
		{"Shop\nLimited", false, "ShopLimited"},
		{"1 Main Street\r\nDublin", true, "1 Main Street\nDublin"},
		{"1 Main Street\n\n  Dublin  ", true, "1 Main Street\nDublin"},
	} {
		if got, msg := dpaField(tc.in, 200, tc.lines); got != tc.want || msg != "" {
			t.Errorf("dpaField(%q, lines=%v) = %q %q, want %q", tc.in, tc.lines, got, msg, tc.want)
		}
	}
}
