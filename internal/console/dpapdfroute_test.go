package console

import (
	"bytes"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// The DPA PDF download (dpapdfroute.go, spec §3.8): the route, the record
// page's button and the confirmation email's PDF line.

// dpaPDFDeck is a PDF deck row's text with its {names} filled from kv.
func dpaPDFDeck(t *testing.T, id string, kv ...string) string {
	t.Helper()
	for _, r := range parseDPAPDFCopyDeck(t) {
		if r.ID == id {
			s := r.New
			for i := 0; i+1 < len(kv); i += 2 {
				s = strings.ReplaceAll(s, "{"+kv[i]+"}", kv[i+1])
			}
			return s
		}
	}
	t.Fatalf("no deck row %s", id)
	return ""
}

// dpaFakeEngine is a PDF engine that records each index.html it is sent
// and answers status, with "%PDF-1.7 test" when that is 200.
type dpaFakeEngine struct {
	mu     sync.Mutex
	index  []string
	status int
}

func (e *dpaFakeEngine) sent() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.index...)
}

// dpaPDFEngineFor starts a fake engine and points the console at it.
func dpaPDFEngineFor(t *testing.T, fx *consoleFixture) *dpaFakeEngine {
	t.Helper()
	e := &dpaFakeEngine{status: http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/forms/chromium/convert/html" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		var index string
		for _, h := range r.MultipartForm.File["files"] {
			if h.Filename != "index.html" {
				continue
			}
			f, err := h.Open()
			if err != nil {
				continue
			}
			b, _ := io.ReadAll(f)
			f.Close()
			index = string(b)
		}
		e.mu.Lock()
		e.index = append(e.index, index)
		status := e.status
		e.mu.Unlock()
		if status != http.StatusOK {
			http.Error(w, "engine trouble", status)
			return
		}
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = io.WriteString(w, "%PDF-1.7 test")
	}))
	t.Cleanup(srv.Close)
	fx.srv.cfg.PDFEngine = srv.URL
	return e
}

// dpaGet is a GET with its headers.
func dpaGet(t *testing.T, c *http.Client, u string) (int, http.Header, string) {
	t.Helper()
	res, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(raw)
}

// dpaMember adds kim as a plain member of the ops account and signs her in.
func dpaMember(t *testing.T, fx *consoleFixture) *http.Client {
	t.Helper()
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	c, _ := signInAs(t, fx, "kim@keymail.dev", "code-"+t.Name()+"-kim")
	return c
}

func TestDPAPDFDownload(t *testing.T) {
	fx := newConsoleFixture(t)
	member := dpaMember(t, fx)
	docID, lhID := dpaWorld(t, fx)
	dpaAcceptFor(t, fx, docID, lhID)
	engine := dpaPDFEngineFor(t, fx)

	status, h, body := dpaGet(t, member, fx.u("/settings/dpa.pdf"))
	if status != http.StatusOK || body != "%PDF-1.7 test" {
		t.Fatalf("download = %d %q", status, body)
	}
	if ct := h.Get("Content-Type"); ct != "application/pdf" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cd, want := h.Get("Content-Disposition"), `attachment; filename="`+dpaPDFDeck(t, "PDF-C15", "version", "1")+`"`; cd != want {
		t.Errorf("Content-Disposition = %q, want %q", cd, want)
	}
	if cc := h.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
	sent := engine.sent()
	if len(sent) != 1 {
		t.Fatalf("engine got %d requests, want 1", len(sent))
	}
	for _, want := range []string{"Version 1", "https://example.com/dpa/1/", oplDigest([]byte(oplFragment)),
		"Shop &lt;Limited&gt;", "Example Hosting Limited"} {
		if !strings.Contains(sent[0], want) {
			t.Errorf("the HTML sent lacks %q", want)
		}
	}
}

func TestDPAPDFUsesAcceptedIDs(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	docID, lhID := dpaWorld(t, fx)
	dpaAcceptFor(t, fx, docID, lhID)
	// A newer letterhead and a newer version, already effective, published
	// after the acceptance.
	dpaLetterhead(t, fx, "Newer Hosting Limited")
	dpaPublish(t, fx, "2", dpaFragmentV2, time.Now().Add(-time.Minute))
	engine := dpaPDFEngineFor(t, fx)

	status, h, _ := dpaGet(t, c, fx.u("/settings/dpa.pdf"))
	if status != http.StatusOK {
		t.Fatalf("download = %d", status)
	}
	if cd := h.Get("Content-Disposition"); !strings.Contains(cd, dpaPDFDeck(t, "PDF-C15", "version", "1")) {
		t.Errorf("Content-Disposition = %q, want version 1's name", cd)
	}
	sent := engine.sent()
	if len(sent) != 1 {
		t.Fatalf("engine got %d requests, want 1", len(sent))
	}
	for _, want := range []string{"https://example.com/dpa/1/", "Example Hosting Limited", oplDigest([]byte(oplFragment))} {
		if !strings.Contains(sent[0], want) {
			t.Errorf("the HTML sent lacks the accepted %q", want)
		}
	}
	for _, bad := range []string{"Newer Hosting", "example.com/dpa/2/", oplDigest([]byte(dpaFragmentV2)), "version 2"} {
		if strings.Contains(sent[0], bad) {
			t.Errorf("the HTML sent carries the current %q, not the accepted one", bad)
		}
	}
}

func TestDPAPDFGates(t *testing.T) {
	fx := newConsoleFixture(t)
	member := dpaMember(t, fx)
	owner := signInPaul(t, fx)
	stranger, _ := signInAs(t, fx, "eve@keymail.dev", "code-dpa-pdf-stranger")
	docID, lhID := dpaWorld(t, fx)
	engine := dpaPDFEngineFor(t, fx)

	// No acceptance in force: the record page's 404 for a member, and the
	// same for an owner (whose record page is the "none yet" page instead).
	_, _, recordMember := get(t, member, fx.u("/settings/dpa"))
	_, _, unrouted := get(t, member, fx.ts.URL+"/no/such/path")
	if recordMember != unrouted {
		t.Fatalf("the record page's member 404 is not the plain one")
	}
	for name, c := range map[string]*http.Client{"member": member, "owner": owner} {
		if s, _, b := get(t, c, fx.u("/settings/dpa.pdf")); s != http.StatusNotFound || b != recordMember {
			t.Errorf("%s with no acceptance = %d, want the record page's 404", name, s)
		}
	}

	dpaAcceptFor(t, fx, docID, lhID)
	// A non-member: the byte-identical 404.
	if s, _, b := get(t, stranger, fx.u("/settings/dpa.pdf")); s != http.StatusNotFound || b != unrouted {
		t.Errorf("non-member = %d, want the byte-identical 404", s)
	}
	// Signed out: no page either.
	if s, _, _ := get(t, newBrowser(t), fx.u("/settings/dpa.pdf")); s == http.StatusOK {
		t.Errorf("signed out = %d", s)
	}
	if n := len(engine.sent()); n != 0 {
		t.Fatalf("engine called %d times by refused requests", n)
	}

	// Over the write limit: the DPA pages' refusal, and no engine call.
	fx.srv.cli.write = newRateLimiter(1, time.Hour)
	if !fx.srv.allowWrite(Principal{Address: "kim@keymail.dev"}, time.Now()) {
		t.Fatal("the fresh limiter refused the first write")
	}
	s, _, b := get(t, member, fx.u("/settings/dpa.pdf"))
	if s != http.StatusTooManyRequests || !strings.Contains(oplText(b), dpaRateLimitText) {
		t.Errorf("over the limit = %d, want 429 with %q:\n%s", s, dpaRateLimitText, b)
	}
	if n := len(engine.sent()); n != 0 {
		t.Errorf("engine called %d times over the limit", n)
	}
}

func TestDPAPDFNoEngine(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	docID, lhID := dpaWorld(t, fx)
	dpaAcceptFor(t, fx, docID, lhID)

	_, _, page := get(t, c, fx.u("/settings/dpa"))
	if strings.Contains(page, dpaPDFDeck(t, "PDF-C16")) || strings.Contains(page, "dpa.pdf") {
		t.Errorf("record page offers the PDF with no engine:\n%s", page)
	}
	if !strings.Contains(page, `<button type="button" onclick="window.print()">`) {
		t.Errorf("print is not the main button with no engine:\n%s", page)
	}
	status, _, body := get(t, c, fx.u("/settings/dpa.pdf"))
	_, _, unrouted := get(t, c, fx.ts.URL+"/no/such/path")
	if status != http.StatusNotFound || body != unrouted {
		t.Errorf("no engine = %d, want the plain 404", status)
	}
}

// With no engine the route is the plain 404 before any read: a failing
// acceptance read is a 500 only once an engine is configured.
func TestDPAPDFNoEngineSkipsReads(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	docID, lhID := dpaWorld(t, fx)
	dpaAcceptFor(t, fx, docID, lhID)
	if _, err := fx.st.db.Exec(`ALTER TABLE dpa_acceptances RENAME TO dpa_acceptances_gone`); err != nil {
		t.Fatal(err)
	}
	status, _, body := get(t, c, fx.u("/settings/dpa.pdf"))
	_, _, unrouted := get(t, c, fx.ts.URL+"/no/such/path")
	if status != http.StatusNotFound || body != unrouted {
		t.Errorf("no engine, failing read = %d, want the plain 404", status)
	}
	dpaPDFEngineFor(t, fx)
	if s, _, _ := get(t, c, fx.u("/settings/dpa.pdf")); s != http.StatusInternalServerError {
		t.Errorf("with an engine the failing read = %d, want 500 (the read must fail for this test to mean anything)", s)
	}
}

func TestDPAPDFEngineFailure(t *testing.T) {
	fx := newConsoleFixture(t)
	member := dpaMember(t, fx)
	docID, lhID := dpaWorld(t, fx)
	dpaAcceptFor(t, fx, docID, lhID)
	engine := dpaPDFEngineFor(t, fx)
	engine.status = http.StatusInternalServerError

	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })

	want := dpaPDFDeck(t, "PDF-C17")
	status, h, body := dpaGet(t, member, fx.u("/settings/dpa.pdf"))
	log.SetOutput(prev)
	if status != http.StatusBadGateway || !strings.Contains(oplText(body), want) {
		t.Fatalf("engine failure = %d, want 502 with %q:\n%s", status, want, body)
	}
	if cd := h.Get("Content-Disposition"); cd != "" || strings.Contains(h.Get("Content-Type"), "pdf") {
		t.Errorf("a failure answers as a download: %q %q", cd, h.Get("Content-Type"))
	}
	// The page is the record, so "print this page" prints the record, and
	// print is the main button with the download beside it.
	page := oplText(body)
	if !strings.Contains(page, "Ada Lovelace, Director (paul@keymail.dev)") {
		t.Errorf("the failure page is not the record:\n%s", body)
	}
	printBtn := `<button type="button" onclick="window.print()">` + oplDeck(t, "DPA-C39") + "</button>"
	download := `<a class="btn btn-secondary" href="` + fx.path("/settings/dpa.pdf") + `">` + dpaPDFDeck(t, "PDF-C16") + "</a>"
	if pi, di := strings.Index(page, printBtn), strings.Index(page, download); pi < 0 || di < 0 || pi > di {
		t.Errorf("the failure page does not lead with print, then the download:\n%s", page)
	}
	line := logs.String()
	if !strings.Contains(line, "dpa pdf "+fx.sqid) || !strings.Contains(line, "engine status 500") {
		t.Errorf("log = %q, want the sqid and the category", line)
	}
	if strings.Contains(line, fx.srv.cfg.PDFEngine) || strings.Contains(line, "engine trouble") || strings.Contains(line, "Shop") {
		t.Errorf("log carries more than the category: %q", line)
	}

	// A stored body that no longer passes canonicalAgreement: the same 502,
	// and the engine is not called.
	fx2 := newConsoleFixture(t)
	c2 := signInPaul(t, fx2)
	bad := dpaPublish(t, fx2, "1", "<section><script>alert(1)</script></section>\n", time.Now().Add(-time.Hour))
	dpaAcceptFor(t, fx2, bad, dpaLetterhead(t, fx2, "Example Hosting Limited"))
	engine2 := dpaPDFEngineFor(t, fx2)
	if s, _, b := get(t, c2, fx2.u("/settings/dpa.pdf")); s != http.StatusBadGateway || !strings.Contains(oplText(b), want) {
		t.Errorf("render failure = %d, want 502 with %q", s, want)
	}
	if n := len(engine2.sent()); n != 0 {
		t.Errorf("engine called %d times for a body that failed the check", n)
	}
}

func TestDPARecordDownloadButton(t *testing.T) {
	fx := newConsoleFixture(t)
	member := dpaMember(t, fx)
	docID, lhID := dpaWorld(t, fx)
	dpaAcceptFor(t, fx, docID, lhID)
	dpaPDFEngineFor(t, fx)

	status, _, raw := get(t, member, fx.u("/settings/dpa"))
	if status != http.StatusOK {
		t.Fatalf("record = %d", status)
	}
	body := oplText(raw)
	for _, want := range []string{
		`<a class="btn" href="` + fx.path("/settings/dpa.pdf") + `">` + dpaPDFDeck(t, "PDF-C16") + `</a>`,
		`<button type="button" class="btn-secondary" onclick="window.print()">` + oplDeck(t, "DPA-C39") + "</button>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("record lacks %q:\n%s", want, body)
		}
	}
	if strings.Index(body, dpaPDFDeck(t, "PDF-C16")) > strings.Index(body, oplDeck(t, "DPA-C39")) {
		t.Errorf("Download PDF is not the first button")
	}

	// The owner's "none yet" page has nothing to download.
	fx2 := newConsoleFixture(t)
	c2 := signInPaul(t, fx2)
	dpaWorld(t, fx2)
	dpaPDFEngineFor(t, fx2)
	if _, _, none := get(t, c2, fx2.u("/settings/dpa")); strings.Contains(none, "dpa.pdf") {
		t.Errorf("the none-yet page offers a PDF:\n%s", none)
	}
}

func TestDPAAcceptEmailPDFLine(t *testing.T) {
	at := time.Date(2026, 11, 25, 9, 5, 0, 0, time.UTC)
	doc := &LegalDocument{Version: "3", URL: "https://example.com/dpa/3/", SHA256: "abc123"}
	lh := &Letterhead{Entity: "Example Hosting Limited", PrivacyAddress: "privacy@example.com"}
	a := DPAAcceptance{LegalName: "Shop Limited", Address: "1 Main Street", Country: "IE",
		SignerName: "Ada Lovelace", SignerRole: "Director", AcceptedBy: "ada@example.com", AcceptedAt: at}
	const record = "https://console.example.com/a/bab/settings/dpa"
	const pdf = "https://console.example.com/a/bab/settings/dpa.pdf"
	line := dpaPDFDeck(t, "PDF-C18", "pdf_url", pdf)

	_, with := dpaAcceptEmail(doc, lh, a, record, pdf)
	if !strings.Contains(with, record+"\n"+line+"\n\n") {
		t.Errorf("with an engine, the PDF line %q does not follow the record link:\n%s", line, with)
	}
	_, without := dpaAcceptEmail(doc, lh, a, record, "")
	if strings.Contains(without, "PDF") || strings.Contains(without, "dpa.pdf") {
		t.Errorf("without an engine, the email mentions a PDF:\n%s", without)
	}
	if with != strings.Replace(without, record+"\n", record+"\n"+line+"\n", 1) {
		t.Errorf("the PDF line changes more than its own line:\n%s\n---\n%s", with, without)
	}

	// Through the accept POST: the PDF URL is the console's own origin.
	for _, engine := range []bool{true, false} {
		fx := newConsoleFixture(t)
		c := signInPaul(t, fx)
		csrf := sessionToken(t, fx, c)
		dpaWorld(t, fx)
		if engine {
			dpaPDFEngineFor(t, fx)
		}
		mail := dpaCaptureMail(fx)
		dpaFreshAs(t, fx, c, "paul@keymail.dev")
		h := dpaHidden(t, dpaSettings(t, fx, c))
		if s, _, b := postForm(t, c, fx.u("/dpa/accept"), dpaPost(csrf, h)); s != http.StatusSeeOther {
			t.Fatalf("accept = %d:\n%s", s, b)
		}
		mail.mu.Lock()
		if len(mail.sent) != 1 {
			mail.mu.Unlock()
			t.Fatalf("%d deliveries, want 1", len(mail.sent))
		}
		got := mail.sent[0].body
		mail.mu.Unlock()
		want := dpaPDFDeck(t, "PDF-C18", "pdf_url", fx.srv.cfg.Origin+fx.path("/settings/dpa.pdf"))
		if engine != strings.Contains(got, want) {
			t.Errorf("engine %v: email PDF line present = %v, want %v:\n%s", engine, !engine, engine, got)
		}
	}
}
