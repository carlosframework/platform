package console

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The DPA record page (dparecord.go, spec §3.3).

// dpaAcceptFor writes a live acceptance for the ops account directly.
func dpaAcceptFor(t *testing.T, fx *consoleFixture, docID, lhID int64) DPAAcceptance {
	t.Helper()
	a := DPAAcceptance{
		AccountID: OpsAccountID, DocumentID: docID, LetterheadID: lhID,
		LegalName: "Shop <Limited>", Address: "1 Main Street\nDublin", Country: "IE",
		SignerName: "Ada Lovelace", SignerRole: "Director", AcceptedBy: "paul@keymail.dev",
		AcceptedIP: "127.0.0.1", AcceptedAt: time.Date(2026, 11, 20, 9, 5, 0, 0, time.UTC),
	}
	if _, err := fx.st.AcceptDPA(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestDPARecordMemberSees(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	docID, lhID := dpaWorld(t, fx)
	dpaAcceptFor(t, fx, docID, lhID)
	// A newer letterhead and a newer, not yet effective version must not
	// leak into the record of what was accepted.
	dpaLetterhead(t, fx, "Newer Hosting Limited")
	const v2Body = "<section><h2>Version two</h2><p>Different text.</p></section>\n"
	dpaPublish(t, fx, "2", v2Body, time.Now().Add(48*time.Hour))
	v2Digest := oplDigest([]byte(v2Body))
	member, _ := signInAs(t, fx, "kim@keymail.dev", "code-dpa-record-member")
	status, _, raw := get(t, member, fx.u("/settings/dpa"))
	if status != http.StatusOK {
		t.Fatalf("record = %d:\n%s", status, raw)
	}
	if strings.Contains(raw, "Shop <Limited>") {
		t.Errorf("legal name not escaped:\n%s", raw)
	}
	body := oplText(raw)
	digest := oplDigest([]byte(oplFragment))
	for _, want := range []string{
		oplDeck(t, "DPA-C27"), oplDeck(t, "DPA-C28"), oplDeck(t, "DPA-C38"),
		"<th>" + oplDeck(t, "DPA-C29") + "</th>", "<th>" + oplDeck(t, "DPA-C35") + "</th>",
		"Shop <Limited><br>1 Main Street<br>Dublin<br>Ireland",
		"Ada Lovelace, Director (paul@keymail.dev)",
		"20 November 2026 at 09:05 UTC",
		`1 (<a href="https://example.com/dpa/1/">example.com/dpa/1/</a>)`,
		`<code title="` + digest + `">` + digest[:4] + "…" + digest[len(digest)-4:] + "</code>",
		"Example Hosting Limited, 1 Main Street, Dublin. Company number 123456.",
		`<a class="btn btn-secondary" href="` + fx.path("/settings") + `">` + oplDeck(t, "DPA-C40") + "</a>",
		`<button type="button" onclick="window.print()">` + oplDeck(t, "DPA-C39") + "</button>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("record lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Newer Hosting") {
		t.Errorf("record shows the current letterhead, not the accepted one")
	}
	for _, bad := range []string{"example.com/dpa/2/", v2Digest, v2Digest[:4] + "…", "VAT number"} {
		if strings.Contains(body, bad) {
			t.Errorf("record shows %q:\n%s", bad, body)
		}
	}
	if !strings.Contains(body, "<td>1</td>") {
		t.Errorf("version in force is not 1:\n%s", body)
	}
}

func TestDPARecordCopy(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	docID := dpaPublish(t, fx, "1", oplFragment, time.Now().Add(-time.Hour))
	lh, err := fx.st.SetLetterhead(t.Context(), Letterhead{
		Entity: "Example Hosting Limited", RegisteredOffice: "1 Main Street, Dublin", CompanyNumber: "123456",
		VATNumber: "IE1234567X", Signatory: "For Example", PrivacyAddress: "privacy@example.com",
		CreatedBy: "paul@keymail.dev", CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	dpaAcceptFor(t, fx, docID, lh)
	_, _, raw := get(t, c, fx.u("/settings/dpa"))
	body := oplText(raw)
	want := oplDeck(t, "DPA-C36", "entity", "Example Hosting Limited", "office", "1 Main Street, Dublin", "company_number", "123456") +
		" " + oplDeck(t, "DPA-C37", "vat_number", "IE1234567X")
	if !strings.Contains(body, "<td>"+want+"</td>") {
		t.Errorf("processor cell is not %q:\n%s", want, body)
	}
}

func TestDPARecordNonMember404(t *testing.T) {
	fx := newConsoleFixture(t)
	docID, lhID := dpaWorld(t, fx)
	dpaAcceptFor(t, fx, docID, lhID)
	stranger, _ := signInAs(t, fx, "eve@keymail.dev", "code-dpa-record-stranger")
	ss, _, sbody := get(t, stranger, fx.u("/settings/dpa"))
	_, _, unrouted := get(t, stranger, fx.ts.URL+"/no/such/path")
	if ss != http.StatusNotFound || sbody != unrouted {
		t.Fatalf("non-member = %d, want the byte-identical 404", ss)
	}
}

func TestDPARecordNoneYet(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	dpaWorld(t, fx)
	owner := signInPaul(t, fx)
	status, _, raw := get(t, owner, fx.u("/settings/dpa"))
	body := oplText(raw)
	if status != http.StatusOK || !strings.Contains(body, oplDeck(t, "DPA-C41")) ||
		!strings.Contains(body, `href="`+fx.path("/settings")+`"`) {
		t.Fatalf("owner none page = %d:\n%s", status, body)
	}
	member, _ := signInAs(t, fx, "kim@keymail.dev", "code-dpa-record-none")
	ms, _, mbody := get(t, member, fx.u("/settings/dpa"))
	_, _, unrouted := get(t, member, fx.ts.URL+"/no/such/path")
	if ms != http.StatusNotFound || mbody != unrouted {
		t.Fatalf("member without a record = %d, want the plain 404", ms)
	}
}

// TestDPAShortDigest: a digest longer than nine characters shows as its first
// four, an ellipsis and its last four; a shorter one, which that would not
// shorten, shows whole.
func TestDPAShortDigest(t *testing.T) {
	for in, want := range map[string]string{
		"":           "",
		"abc":        "abc",
		"abcdefghi":  "abcdefghi",
		"abcdefghij": "abcd…ghij",
		"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef": "0123…cdef",
	} {
		if got := dpaShortDigest(in); got != want {
			t.Errorf("dpaShortDigest(%q) = %q, want %q", in, got, want)
		}
	}
}
