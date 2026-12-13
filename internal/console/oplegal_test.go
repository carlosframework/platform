package console

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"html"
	"image"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The operator's legal page (/fleet/legal, oplegal.go): publishing legal
// documents, the letterhead, and the accepted DPAs.

const oplFragment = "<section><h2>Data processing</h2><p>We process <strong>your</strong> data.</p></section>\n"

// oplDeck is a DPA deck row's approved text with its placeholders filled
// from kv (placeholder name, value, ...).
func oplDeck(t *testing.T, id string, kv ...string) string {
	t.Helper()
	for _, r := range parseDPACopyDeck(t) {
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

// oplText is a page body as a reader sees it: entities decoded.
func oplText(body string) string { return html.UnescapeString(body) }

// oplSite is a TLS server for the documents an operator publishes, with the
// console's legal client pointed at it. hits counts its requests.
func oplSite(t *testing.T, fx *consoleFixture, pages map[string]string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		b, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, b)
	}))
	t.Cleanup(srv.Close)
	fx.srv.legalHTTP = legalTestClient(srv)
	return srv, &hits
}

// oplFresh records a fresh step-up for c's session.
func oplFresh(t *testing.T, fx *consoleFixture, c *http.Client) {
	t.Helper()
	if err := fx.st.RecordStepUp(sessionToken(t, fx, c), "paul@keymail.dev", time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
}

// oplPublish posts the publish form as c with c's CSRF token.
func oplPublish(t *testing.T, fx *consoleFixture, c *http.Client, kv ...string) (int, string, string) {
	t.Helper()
	v := url.Values{"csrf": {sessionToken(t, fx, c)}}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return postForm(t, c, fx.ts.URL+"/fleet/legal/publish", v)
}

// oplLetterheadFields is a complete letterhead form without a logo.
func oplLetterheadFields() map[string]string {
	return map[string]string{
		"entity":    "Shop Limited",
		"office":    "1 Main Street, Dublin",
		"number":    "123456",
		"vat":       "IE1234567X",
		"signatory": "For and on behalf of Shop Limited",
		"privacy":   "privacy@example.com",
		"footer":    "Shop is run by Shop Limited.",
	}
}

// oplPostLetterhead posts the letterhead form as multipart, with logo as
// the file part when it is not nil.
func oplPostLetterhead(t *testing.T, fx *consoleFixture, c *http.Client, fields map[string]string, logo []byte) (int, string, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("csrf", sessionToken(t, fx, c))
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if logo != nil {
		fw, err := mw.CreateFormFile("logo", "logo")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(logo)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	res, err := c.Post(fx.ts.URL+"/fleet/legal/letterhead", mw.FormDataContentType(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, res.Header.Get("Location"), string(b)
}

// oplPNG is a small real PNG.
func oplPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func oplDocs(t *testing.T, fx *consoleFixture, kind string) []LegalDocument {
	t.Helper()
	docs, err := fx.st.LegalDocuments(t.Context(), kind)
	if err != nil {
		t.Fatal(err)
	}
	return docs
}

func oplAudits(t *testing.T, fx *consoleFixture, action string) []FeedRow {
	t.Helper()
	rows, err := fx.st.ActivityFeed(ActivityFilter{AccountID: OpsAccountID, Actions: []string{action}}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestOpLegalNonOperator404(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx) // signed in, not an operator
	csrf := sessionToken(t, fx, c)
	if status, _, body := get(t, c, fx.ts.URL+"/fleet/legal"); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("GET /fleet/legal = %d %q", status, body)
	}
	for _, p := range []string{"/fleet/legal/publish", "/fleet/legal/letterhead"} {
		status, _, body := postForm(t, c, fx.ts.URL+p, url.Values{"csrf": {csrf}, "kind": {"dpa"}, "entity": {"x"}})
		if status != http.StatusNotFound || body != "404 page not found\n" {
			t.Errorf("POST %s = %d %q", p, status, body)
		}
		// A wrong method answers as a missing route does, for everyone.
		status, _, body = get(t, c, fx.ts.URL+p)
		if status != http.StatusNotFound || body != "404 page not found\n" {
			t.Errorf("GET %s = %d %q", p, status, body)
		}
	}
	// Nothing about the body is looked at before the operator gate: a bad
	// token, no token, an oversize body and a broken multipart body all get
	// the same 404.
	for _, p := range []string{"/fleet/legal/publish", "/fleet/legal/letterhead"} {
		for name, req := range map[string]struct{ ct, body string }{
			"bad token":   {"application/x-www-form-urlencoded", "csrf=wrong&kind=dpa"},
			"no token":    {"application/x-www-form-urlencoded", "kind=dpa"},
			"oversize":    {"application/x-www-form-urlencoded", "csrf=" + url.QueryEscape(csrf) + "&kind=dpa&pad=" + strings.Repeat("x", 2<<20)},
			"multipart":   {"multipart/form-data; boundary=zz", "--zz\r\nbroken"},
			"no boundary": {"multipart/form-data", "csrf=" + url.QueryEscape(csrf)},
		} {
			status, body := oplRawPost(t, c, fx.ts.URL+p, req.ct, req.body)
			if status != http.StatusNotFound || body != "404 page not found\n" {
				t.Errorf("POST %s (%s) = %d %q", p, name, status, body)
			}
		}
	}
	// Signed out, too.
	anon := newBrowser(t)
	if status, _, _ := get(t, anon, fx.ts.URL+"/fleet/legal"); status != http.StatusNotFound {
		t.Fatalf("anonymous GET = %d", status)
	}
	if n := len(oplDocs(t, fx, "dpa")); n != 0 {
		t.Fatalf("%d dpa rows", n)
	}
	if lh, _ := fx.st.CurrentLetterhead(t.Context()); lh != nil {
		t.Fatal("a letterhead was stored")
	}
}

func TestOpLegalPublishDPA(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	oplFresh(t, fx, c)
	srv, _ := oplSite(t, fx, map[string]string{"/dpa/1/agreement.html": oplFragment})

	status, loc, body := oplPublish(t, fx, c, "kind", "dpa", "version", "1",
		"url", srv.URL+"/dpa/1/", "body_url", srv.URL+"/dpa/1/agreement.html", "summary", "The first agreement.")
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/fleet/legal") {
		t.Fatalf("publish = %d %q %s", status, loc, body)
	}
	docs := oplDocs(t, fx, "dpa")
	if len(docs) != 1 {
		t.Fatalf("%d dpa rows, want 1", len(docs))
	}
	d := docs[0]
	if d.Version != "1" || d.URL != srv.URL+"/dpa/1/" || d.BodyURL != srv.URL+"/dpa/1/agreement.html" || d.Summary != "The first agreement." {
		t.Fatalf("row = %+v", d)
	}
	if d.Body != oplFragment || d.SHA256 != oplDigest([]byte(oplFragment)) {
		t.Fatalf("body %q sha %s, want the served bytes and their digest", d.Body, d.SHA256)
	}
	if d.NeedsNotice || d.EffectiveAt == nil || !d.EffectiveAt.Equal(d.PublishedAt) {
		t.Fatalf("first dpa: needs_notice %v effective %v published %v", d.NeedsNotice, d.EffectiveAt, d.PublishedAt)
	}
	if d.PublishedBy != "paul@keymail.dev" {
		t.Fatalf("published by %q", d.PublishedBy)
	}
	if a := oplAudits(t, fx, "legal.publish"); len(a) != 1 || a[0].Detail != "dpa 1" || a[0].Address != "paul@keymail.dev" {
		t.Fatalf("audit = %+v", a)
	}

	// The page lists it and says it was published.
	_, _, page := get(t, c, fx.ts.URL+loc)
	text := oplText(page)
	if !strings.Contains(text, oplDeck(t, "DPA-C71", "kind", "data processing agreement", "version", "1")) {
		t.Fatalf("no done banner:\n%s", page)
	}
	if !strings.Contains(page, d.SHA256[:16]) {
		t.Fatal("the published versions table has no fingerprint")
	}
	if strings.Contains(page, "We process") {
		t.Fatal("the agreement body is shown on the operator page")
	}

	// The same version again is refused, and nothing is added.
	status, _, body = oplPublish(t, fx, c, "kind", "dpa", "version", "1",
		"url", srv.URL+"/dpa/1/", "body_url", srv.URL+"/dpa/1/agreement.html", "summary", "Again.")
	if status != http.StatusConflict || !strings.Contains(oplText(body), oplDeck(t, "DPA-C70")) {
		t.Fatalf("duplicate = %d %s", status, body)
	}
	if n := len(oplDocs(t, fx, "dpa")); n != 1 {
		t.Fatalf("%d dpa rows after a duplicate", n)
	}
}

func TestOpLegalDPAPageMustBeHTTPS(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	oplFresh(t, fx, c)
	srv, hits := oplSite(t, fx, map[string]string{"/dpa/1/agreement.html": oplFragment})
	for _, page := range []string{"http://example.com/dpa/1/", "javascript:alert(1)", "/dpa/1/"} {
		status, _, body := oplPublish(t, fx, c, "kind", "dpa", "version", "1", "url", page,
			"body_url", srv.URL+"/dpa/1/agreement.html", "summary", "First.")
		if status != http.StatusBadRequest || !strings.Contains(body, legalErrForm) {
			t.Errorf("page %q = %d", page, status)
		}
	}
	if n := len(oplDocs(t, fx, "dpa")); n != 0 || hits.Load() != 0 {
		t.Fatalf("%d dpa rows, %d fetches", n, hits.Load())
	}
}

func TestOpLegalPublishRefusesNonCanonical(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	oplFresh(t, fx, c)
	srv, _ := oplSite(t, fx, map[string]string{"/dpa/1/agreement.html": "<p>Hi</p><script>alert(1)</script>"})
	status, _, body := oplPublish(t, fx, c, "kind", "dpa", "version", "1",
		"url", srv.URL+"/dpa/1/", "body_url", srv.URL+"/dpa/1/agreement.html", "summary", "First.")
	if status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", status)
	}
	if !strings.Contains(oplText(body), "element <script>") {
		t.Fatalf("the refusal does not name the element:\n%s", body)
	}
	if strings.Contains(body, "<script>alert") {
		t.Fatal("the fetched body was echoed")
	}
	if n := len(oplDocs(t, fx, "dpa")); n != 0 {
		t.Fatalf("%d dpa rows, want none", n)
	}
	// The form keeps what was typed.
	if !strings.Contains(body, `value="`+srv.URL+`/dpa/1/agreement.html"`) {
		t.Fatal("the form lost the agreement address")
	}
}

func TestOpLegalFirstPrivacyIsBaseline(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	oplFresh(t, fx, c)
	const policy = "<html><body>Privacy policy</body></html>"
	srv, _ := oplSite(t, fx, map[string]string{"/privacy/1/": policy, "/privacy/2/": policy + " ", "/privacy/3/": policy + "  "})

	_, _, page := get(t, c, fx.ts.URL+"/fleet/legal?kind=privacy")
	text := oplText(page)
	if !strings.Contains(text, oplDeck(t, "DPA-C64")) || !strings.Contains(text, oplDeck(t, "DPA-C65")) {
		t.Fatalf("the first privacy form does not offer the baseline:\n%s", page)
	}
	if strings.Contains(text, oplDeck(t, "DPA-C63")) {
		t.Fatal("the baseline form offers a no-notice change")
	}
	if !regexp.MustCompile(`<input[^>]*name="effective"[^>]*required`).MatchString(page) {
		t.Fatal("the baseline form does not require an effective date")
	}

	// Without the date it is refused.
	status, _, _ := oplPublish(t, fx, c, "kind", "privacy", "version", "1", "url", srv.URL+"/privacy/1/", "summary", "As it is.")
	if status != http.StatusBadRequest || len(oplDocs(t, fx, "privacy")) != 0 {
		t.Fatalf("no date = %d", status)
	}

	status, loc, body := oplPublish(t, fx, c, "kind", "privacy", "version", "1", "url", srv.URL+"/privacy/1/",
		"summary", "As it is.", "effective", "2025-05-01")
	if status != http.StatusSeeOther {
		t.Fatalf("baseline = %d %q %s", status, loc, body)
	}
	docs := oplDocs(t, fx, "privacy")
	if len(docs) != 1 {
		t.Fatalf("%d privacy rows", len(docs))
	}
	d := docs[0]
	want := time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC)
	if d.NeedsNotice || d.EffectiveAt == nil || !d.EffectiveAt.Equal(want) {
		t.Fatalf("baseline: needs_notice %v effective %v, want false %v", d.NeedsNotice, d.EffectiveAt, want)
	}
	if d.SHA256 != oplDigest([]byte(policy)) || d.Body != "" || d.BodyURL != "" {
		t.Fatalf("baseline row = %+v", d)
	}

	// Now a row exists: no baseline, and the no-notice box is offered.
	_, _, page = get(t, c, fx.ts.URL+"/fleet/legal?kind=privacy")
	text = oplText(page)
	if strings.Contains(text, oplDeck(t, "DPA-C64")) || !strings.Contains(text, oplDeck(t, "DPA-C63")) {
		t.Fatalf("the later privacy form is wrong:\n%s", page)
	}

	// A later version waits for its notice; a no-notice one applies now.
	if status, _, body := oplPublish(t, fx, c, "kind", "privacy", "version", "2", "url", srv.URL+"/privacy/2/",
		"summary", "We changed it.", "effective", "2025-01-01"); status != http.StatusSeeOther {
		t.Fatalf("later = %d %s", status, body)
	}
	if status, _, body := oplPublish(t, fx, c, "kind", "privacy", "version", "3", "url", srv.URL+"/privacy/3/",
		"summary", "A typo.", "no_notice", "on"); status != http.StatusSeeOther {
		t.Fatalf("no notice = %d %s", status, body)
	}
	byVersion := map[string]LegalDocument{}
	for _, d := range oplDocs(t, fx, "privacy") {
		byVersion[d.Version] = d
	}
	if d := byVersion["2"]; !d.NeedsNotice || d.EffectiveAt != nil {
		t.Fatalf("later: needs_notice %v effective %v, want true nil", d.NeedsNotice, d.EffectiveAt)
	}
	if d := byVersion["3"]; d.NeedsNotice || d.EffectiveAt == nil || !d.EffectiveAt.Equal(d.PublishedAt) {
		t.Fatalf("no notice: needs_notice %v effective %v published %v", d.NeedsNotice, d.EffectiveAt, d.PublishedAt)
	}
}

func TestOpLegalLaterDPAEffectiveFloor(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	oplFresh(t, fx, c)
	pages := map[string]string{}
	for _, v := range []string{"1", "2", "3"} {
		pages["/dpa/"+v+"/agreement.html"] = "<p>Version " + v + "</p>"
	}
	srv, _ := oplSite(t, fx, pages)
	publish := func(version string, kv ...string) (int, string) {
		t.Helper()
		args := append([]string{"kind", "dpa", "version", version, "url", srv.URL + "/dpa/" + version + "/",
			"body_url", srv.URL + "/dpa/" + version + "/agreement.html", "summary", "Changes."}, kv...)
		status, _, body := oplPublish(t, fx, c, args...)
		return status, body
	}
	if status, body := publish("1"); status != http.StatusSeeOther {
		t.Fatalf("v1 = %d %s", status, body)
	}

	// The later form offers a date already past the floor.
	_, _, page := get(t, c, fx.ts.URL+"/fleet/legal?kind=dpa")
	floorDay := time.Now().UTC().Add(35 * 24 * time.Hour)
	if !strings.Contains(page, `value="`+floorDay.AddDate(0, 0, 1).Format("2006-01-02")+`"`) {
		t.Fatalf("the later dpa form does not offer the first date past the floor:\n%s", page)
	}

	early := time.Now().UTC().AddDate(0, 0, 30).Format("2006-01-02")
	status, body := publish("2", "effective", early)
	if status != http.StatusBadRequest || !strings.Contains(oplText(body), oplDeck(t, "DPA-C67")) {
		t.Fatalf("30 days = %d %s", status, body)
	}
	// The floor day itself starts before 35 days have passed.
	if status, _ := publish("2", "effective", floorDay.Format("2006-01-02")); status != http.StatusBadRequest {
		t.Fatalf("the floor day itself = %d, want 400", status)
	}
	if n := len(oplDocs(t, fx, "dpa")); n != 1 {
		t.Fatalf("%d dpa rows after refusals", n)
	}

	later := time.Now().UTC().AddDate(0, 0, 36)
	if status, body := publish("2", "effective", later.Format("2006-01-02")); status != http.StatusSeeOther {
		t.Fatalf("36 days = %d %s", status, body)
	}
	if status, body := publish("3", "no_notice", "on", "effective", early); status != http.StatusSeeOther {
		t.Fatalf("no notice = %d %s", status, body)
	}
	byVersion := map[string]LegalDocument{}
	for _, d := range oplDocs(t, fx, "dpa") {
		byVersion[d.Version] = d
	}
	d2 := byVersion["2"]
	wantEff := time.Date(later.Year(), later.Month(), later.Day(), 0, 0, 0, 0, time.UTC)
	if !d2.NeedsNotice || d2.EffectiveAt == nil || !d2.EffectiveAt.Equal(wantEff) ||
		d2.EffectiveAt.Before(d2.PublishedAt.Add(35*24*time.Hour)) {
		t.Fatalf("v2: needs_notice %v effective %v published %v", d2.NeedsNotice, d2.EffectiveAt, d2.PublishedAt)
	}
	if d3 := byVersion["3"]; d3.NeedsNotice || d3.EffectiveAt == nil || !d3.EffectiveAt.Equal(d3.PublishedAt) {
		t.Fatalf("v3: needs_notice %v effective %v", d3.NeedsNotice, d3.EffectiveAt)
	}
}

func TestOpLegalLetterhead(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	oplFresh(t, fx, c)

	_, _, page := get(t, c, fx.ts.URL+"/fleet/legal")
	if !strings.Contains(oplText(page), oplDeck(t, "DPA-C46")) {
		t.Fatalf("no letterhead, and the page does not say why no pane renders:\n%s", page)
	}

	fields := oplLetterheadFields()
	status, loc, body := oplPostLetterhead(t, fx, c, fields, nil)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/fleet/legal") {
		t.Fatalf("save = %d %q %s", status, loc, body)
	}
	lh, err := fx.st.CurrentLetterhead(t.Context())
	if err != nil || lh == nil {
		t.Fatalf("letterhead %v %v", lh, err)
	}
	if lh.Entity != fields["entity"] || lh.RegisteredOffice != fields["office"] || lh.CompanyNumber != fields["number"] ||
		lh.VATNumber != fields["vat"] || lh.Signatory != fields["signatory"] || lh.PrivacyAddress != fields["privacy"] ||
		lh.Footer != fields["footer"] || lh.Logo != nil || lh.LogoType != "" || lh.CreatedBy != "paul@keymail.dev" {
		t.Fatalf("stored %+v", lh)
	}
	if a := oplAudits(t, fx, "legal.letterhead"); len(a) != 1 || a[0].Detail != "letterhead "+itoa64(lh.ID) {
		t.Fatalf("audit = %+v", a)
	}
	_, _, page = get(t, c, fx.ts.URL+loc)
	if strings.Contains(oplText(page), oplDeck(t, "DPA-C46")) {
		t.Fatal("the no-letterhead notice outlived the letterhead")
	}
	if !strings.Contains(oplText(page), oplDeck(t, "DPA-C84")) {
		t.Fatal("no saved banner")
	}
	if !strings.Contains(page, `value="Shop Limited"`) {
		t.Fatal("the form does not show the current letterhead")
	}

	first := lh.ID
	big := append(oplPNG(t), make([]byte, 200<<10)...)
	big = big[:200<<10+1]
	for name, logo := range map[string][]byte{
		"svg with script": []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"png over 200 KB": big,
		"neither":         []byte("GIF89a"),
	} {
		status, _, body := oplPostLetterhead(t, fx, c, fields, logo)
		if status != http.StatusBadRequest || !strings.Contains(oplText(body), oplDeck(t, "DPA-C83")) {
			t.Errorf("%s = %d %s", name, status, body)
		}
	}
	if lh, _ := fx.st.CurrentLetterhead(t.Context()); lh.ID != first {
		t.Fatal("a refused logo saved a letterhead")
	}

	// A good SVG is kept, and a later save without a logo keeps it.
	svg := []byte(`<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 10 10"><defs><path id="p" d="M0 0h10v10z"/></defs><use xlink:href="#p" fill="url(#g)"/></svg>`)
	if status, _, body := oplPostLetterhead(t, fx, c, fields, svg); status != http.StatusSeeOther {
		t.Fatalf("svg = %d %s", status, body)
	}
	if lh, _ := fx.st.CurrentLetterhead(t.Context()); !bytes.Equal(lh.Logo, svg) || lh.LogoType != "image/svg+xml" {
		t.Fatalf("svg stored as %q %q", lh.Logo, lh.LogoType)
	}
	fields["footer"] = ""
	if status, _, body := oplPostLetterhead(t, fx, c, fields, nil); status != http.StatusSeeOther {
		t.Fatalf("resave = %d %s", status, body)
	}
	if lh, _ := fx.st.CurrentLetterhead(t.Context()); !bytes.Equal(lh.Logo, svg) || lh.Footer != "" {
		t.Fatalf("resave lost the logo or kept the footer: %+v", lh)
	}

	// A missing required field is refused.
	delete(fields, "entity")
	if status, _, _ := oplPostLetterhead(t, fx, c, fields, nil); status != http.StatusBadRequest {
		t.Fatalf("no entity = %d", status)
	}
}

func TestOpLegalLogoCheck(t *testing.T) {
	const ns = `xmlns="http://www.w3.org/2000/svg"`
	good := []string{
		`<svg ` + ns + `><rect width="1" height="1" fill="#000"/></svg>`,
		`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">` + "\n" + `<svg ` + ns + `><!-- logo --><g><a href="#x"><text>Shop</text></a></g></svg>`,
		`<svg ` + ns + ` xmlns:xlink="http://www.w3.org/1999/xlink"><use xlink:href="#p"/><rect fill="url( '#g' )"/></svg>`,
		`<svg ` + ns + `><g transform="translate(10 20) rotate(45)"><rect fill="rgb(1,2,3)" stroke="url(#grad)" aria-label="Shop (Ltd)"/></g></svg>`,
		`<svg ` + ns + `><rect transform="matrix(1 0 0 1 0 0) scale(2) skewX(3) skewY(4)" fill="hsla(1,2%,3%,0.5)" stroke="RGBA(0,0,0,1)"/></svg>`,
		// A url target: past whitespace, at most one opening quote, then "#".
		`<svg ` + ns + `><rect mask="url(#a)"/></svg>`,
		`<svg ` + ns + `><rect mask="url('#a')"/></svg>`,
		`<svg ` + ns + `><rect mask='url("#a")'/></svg>`,
		`<svg ` + ns + `><rect mask="url( #a)"/></svg>`,
	}
	for _, s := range good {
		if got := letterheadLogoType([]byte(s)); got != "image/svg+xml" {
			t.Errorf("refused %q", s)
		}
	}
	bad := []string{
		`<svg ` + ns + `><script>alert(1)</script></svg>`,
		`<svg ` + ns + `><SCRIPT>alert(1)</SCRIPT></svg>`,
		`<svg ` + ns + `><foreignObject><div/></foreignObject></svg>`,
		`<svg ` + ns + ` onload="alert(1)"/>`,
		`<svg ` + ns + `><rect ONCLICK="x"/></svg>`,
		`<svg ` + ns + `><a href="https://example.com/">x</a></svg>`,
		`<svg ` + ns + ` xmlns:xlink="http://www.w3.org/1999/xlink"><use xlink:href="https://example.com/a.svg#p"/></svg>`,
		`<svg ` + ns + `><image href="data:image/png;base64,AAAA"/></svg>`,
		`<svg ` + ns + `><style>rect{fill:url(https://example.com/)}</style></svg>`,
		`<svg ` + ns + `><rect style="fill:red"/></svg>`,
		`<svg ` + ns + `><rect fill="url(https://example.com/#g)"/></svg>`,
		`<svg ` + ns + `><a><set attributeName="href" to="javascript:alert(1)"/></a></svg>`,
		`<svg ` + ns + `><animate attributeName="href" values="javascript:alert(1)"/></svg>`,
		`<?xml-stylesheet href="https://example.com/x.css"?><svg ` + ns + `/>`,
		`<!DOCTYPE svg [<!ATTLIST svg onload CDATA "alert(1)">]><svg ` + ns + `/>`,
		`<!DOCTYPE svg [<!ENTITY x "y">]><svg ` + ns + `>&x;</svg>`,
		`<svg ` + ns + `><rect></svg>`,
		`<html><body/></html>`,
		`<svg ` + ns + ` xml:base="https://example.com/"><use href="#p"/></svg>`,
		"",
		"not an image",
		// Elements outside the SVG namespace, attributes in a foreign one,
		// src, and a CSS escape that spells url.
		`<svg ` + ns + ` xmlns:h="http://www.w3.org/1999/xhtml"><h:img src="https://example.com/x.png"/></svg>`,
		`<svg ` + ns + ` xmlns:h="http://www.w3.org/1999/xhtml"><h:meta http-equiv="refresh" content="0;url=https://example.com/"/></svg>`,
		`<svg ` + ns + ` xmlns:h="http://www.w3.org/1999/xhtml"><h:form action="javascript:alert(1)"/></svg>`,
		`<svg xmlns="http://www.w3.org/1999/xhtml"><img src="https://example.com/x.png"/></svg>`,
		`<svg ` + ns + `><rect fill="\75 rl(https://example.com/)"/></svg>`,
		`<svg ` + ns + `><g xmlns="http://www.w3.org/1999/xhtml"><img/></g></svg>`,
		`<svg><rect/></svg>`,
		`<svg ` + ns + ` xmlns:x="urn:x"><rect x:fill="red"/></svg>`,
		`<svg ` + ns + `><rect u:fill="red"/></svg>`,
		`<svg ` + ns + `><image src="https://example.com/x.png"/></svg>`,
		// Only transform, colour and local url functions.
		`<svg ` + ns + `><rect mask="image-set('https://e.com/x.png' 1x)"/></svg>`,
		`<svg ` + ns + `><rect cursor="image-set('https://e.com/x.png' 1x), auto"/></svg>`,
		`<svg ` + ns + `><rect mask="-webkit-image-set('https://e.com/x.png' 1x)"/></svg>`,
		`<svg ` + ns + `><rect fill="src('https://x')"/></svg>`,
		`<svg ` + ns + `><rect mask="cross-fade(url(#a), url(#b))"/></svg>`,
		`<svg ` + ns + `><rect fill="element(#a)"/></svg>`,
		`<svg ` + ns + `><rect fill="u/**/rl(x)"/></svg>`,
		`<svg ` + ns + `><rect fill="image('https://e.com/x.png')"/></svg>`,
		`<svg ` + ns + `><rect fill="URL(https://e.com/x)"/></svg>`,
		// Two quotes of different kinds before the "#": the second is the
		// target's first character, not a fragment.
		`<svg ` + ns + `><rect mask="url(&quot;'#a&quot;)"/></svg>`,
		`<svg ` + ns + `><rect mask="url('&quot;#a')"/></svg>`,
	}
	for _, s := range bad {
		if got := letterheadLogoType([]byte(s)); got != "" {
			t.Errorf("accepted %q as %s", s, got)
		}
	}
	// The url target rule on attribute values as the decoder hands them over.
	for v, want := range map[string]bool{
		`url(#a)`: true, `url('#a')`: true, `url("#a")`: true, `url( #a)`: true, `url( "#a" )`: true,
		`url("'#a")`: false, `url('"#a')`: false, `url(''#a')`: false, `url(' #a')`: false, `url(a#b)`: false,
	} {
		if got := svgFuncsOK(v); got != want {
			t.Errorf("svgFuncsOK(%q) = %v, want %v", v, got, want)
		}
	}
	png := oplPNG(t)
	if got := letterheadLogoType(png); got != "image/png" {
		t.Errorf("png = %q", got)
	}
	exact := append(append([]byte{}, png...), make([]byte, 200<<10-len(png))...)
	if got := letterheadLogoType(exact); got != "image/png" {
		t.Errorf("a 200 KB png = %q", got)
	}
	if got := letterheadLogoType(append(exact, 0)); got != "" {
		t.Errorf("200 KB + 1 = %q", got)
	}
}

func TestOpLegalRequiresFreshAuth(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	srv, hits := oplSite(t, fx, map[string]string{"/dpa/1/agreement.html": oplFragment})

	status, loc, _ := oplPublish(t, fx, c, "kind", "dpa", "version", "1", "url", srv.URL+"/dpa/1/",
		"body_url", srv.URL+"/dpa/1/agreement.html", "summary", "First.")
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("publish without a step-up = %d %q, want 303 to Keymail", status, loc)
	}
	if n := len(oplDocs(t, fx, "dpa")); n != 0 || hits.Load() != 0 {
		t.Fatalf("parked publish wrote %d rows and fetched %d times", n, hits.Load())
	}
	status, loc, body := completeStepUp(t, fx, c, loc)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/fleet/legal") {
		t.Fatalf("resumed publish = %d %q %s", status, loc, body)
	}
	if docs := oplDocs(t, fx, "dpa"); len(docs) != 1 || docs[0].Body != oplFragment {
		t.Fatalf("resumed publish stored %+v", docs)
	}

	// The letterhead, with a logo that must survive the replay.
	if err := fx.st.ClearStepUp(sessionToken(t, fx, c)); err != nil {
		t.Fatal(err)
	}
	logo := oplPNG(t)
	status, loc, _ = oplPostLetterhead(t, fx, c, oplLetterheadFields(), logo)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("letterhead without a step-up = %d %q, want 303 to Keymail", status, loc)
	}
	if lh, _ := fx.st.CurrentLetterhead(t.Context()); lh != nil {
		t.Fatal("a parked letterhead was stored")
	}
	status, loc, body = completeStepUp(t, fx, c, loc)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/fleet/legal") {
		t.Fatalf("resumed letterhead = %d %q %s", status, loc, body)
	}
	lh, _ := fx.st.CurrentLetterhead(t.Context())
	if lh == nil || !bytes.Equal(lh.Logo, logo) || lh.LogoType != "image/png" || lh.Entity != "Shop Limited" {
		t.Fatalf("resumed letterhead = %+v", lh)
	}
}

func TestOpLegalCSRF(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	srv, hits := oplSite(t, fx, map[string]string{"/dpa/1/agreement.html": oplFragment})
	// Without a step-up, a bad token is refused before anything is parked.
	for _, p := range []string{"/fleet/legal/publish", "/fleet/legal/letterhead"} {
		status, _, _ := postForm(t, c, fx.ts.URL+p, url.Values{"csrf": {"wrong"}, "kind": {"dpa"}, "version": {"1"},
			"url": {srv.URL + "/dpa/1/"}, "body_url": {srv.URL + "/dpa/1/agreement.html"}, "summary": {"x"},
			"entity": {"Shop Limited"}, "office": {"1 Main Street"}, "number": {"1"}, "signatory": {"S"}, "privacy": {"privacy@example.com"}})
		if status != http.StatusForbidden {
			t.Errorf("%s with a bad token and no step-up = %d, want 403", p, status)
		}
	}
	var parked int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM pending_actions`).Scan(&parked); err != nil || parked != 0 {
		t.Fatalf("%d pending actions after refused posts (%v), want none", parked, err)
	}
	if n := len(oplDocs(t, fx, "dpa")); n != 0 || hits.Load() != 0 {
		t.Fatalf("%d dpa rows, %d fetches", n, hits.Load())
	}
	if lh, _ := fx.st.CurrentLetterhead(t.Context()); lh != nil {
		t.Fatal("a letterhead was stored")
	}

	oplFresh(t, fx, c)
	for _, p := range []string{"/fleet/legal/publish", "/fleet/legal/letterhead"} {
		status, _, _ := postForm(t, c, fx.ts.URL+p, url.Values{"csrf": {"wrong"}, "kind": {"dpa"}})
		if status != http.StatusForbidden {
			t.Errorf("%s with a bad token = %d, want 403", p, status)
		}
	}
}

func TestOpLegalListsAcceptances(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)

	_, _, page := get(t, c, fx.ts.URL+"/fleet/legal")
	if !strings.Contains(oplText(page), oplDeck(t, "DPA-C93")) {
		t.Fatal("no empty list text")
	}

	now := time.Now().UTC().Truncate(time.Second)
	past := now.Add(-48 * time.Hour)
	v1, err := fx.st.PublishLegalDocument(t.Context(), LegalDocument{Kind: "dpa", Version: "2026-01", URL: "https://example.com/dpa/1/",
		SHA256: "aa", Summary: "One", PublishedAt: past.Add(-time.Hour), EffectiveAt: &past, PublishedBy: "paul@keymail.dev"})
	if err != nil {
		t.Fatal(err)
	}
	// A later version that needed no notice is in force for everyone.
	if _, err := fx.st.PublishLegalDocument(t.Context(), LegalDocument{Kind: "dpa", Version: "2026-02", URL: "https://example.com/dpa/2/",
		SHA256: "bb", Summary: "Two", PublishedAt: past, EffectiveAt: &past, PublishedBy: "paul@keymail.dev"}); err != nil {
		t.Fatal(err)
	}
	lhID, err := fx.st.SetLetterhead(t.Context(), Letterhead{Entity: "Op Limited", RegisteredOffice: "R", CompanyNumber: "1",
		Signatory: "S", PrivacyAddress: "privacy@example.com", CreatedAt: now, CreatedBy: "paul@keymail.dev"})
	if err != nil {
		t.Fatal(err)
	}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %v %v", acct, err)
	}
	if err := fx.st.AddMember(acct.ID, "kim@example.com", RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.AcceptDPA(t.Context(), DPAAcceptance{AccountID: acct.ID, DocumentID: v1, LetterheadID: lhID,
		LegalName: "Shop Limited", Address: "PRIVATE-ADDRESS", Country: "IE", SignerName: "Kim", SignerRole: "Director",
		AcceptedBy: "kim@example.com", AcceptedIP: "192.0.2.1", AcceptedAt: now}); err != nil {
		t.Fatal(err)
	}

	_, _, page = get(t, c, fx.ts.URL+"/fleet/legal")
	// The account's name leads to its row on Accounts, as everywhere else.
	link := `<td><a href="` + opAccountHref(acct.Sqid) + `">` + acct.Name + `</a></td>`
	if !strings.Contains(page, link) {
		t.Errorf("the list lacks %s", link)
	}
	text := oplText(page)
	for _, want := range []string{acct.Name, "Shop Limited", "IE", "kim@example.com",
		"<td co-m-hide>2026-01</td><td co-m-val>2026-02</td>", oplDeck(t, "DPA-C85")} {
		if !strings.Contains(text, want) {
			t.Errorf("the list lacks %q", want)
		}
	}
	if strings.Contains(text, oplDeck(t, "DPA-C93")) {
		t.Error("the empty text shows beside a row")
	}
	if strings.Contains(page, "PRIVATE-ADDRESS") || strings.Contains(page, "192.0.2.1") {
		t.Error("the list shows the customer's address or IP")
	}
}

func TestOpLegalCopy(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	oplFresh(t, fx, c)
	srv, _ := oplSite(t, fx, map[string]string{
		"/dpa/1/agreement.html": oplFragment,
		"/dpa/2/agreement.html": "<p>x</p><div>y</div>",
		"/terms/1/":             "Terms",
	})

	// Fetch: a 404.
	missing := srv.URL + "/dpa/9/agreement.html"
	_, _, body := oplPublish(t, fx, c, "kind", "dpa", "version", "9", "url", srv.URL+"/dpa/9/", "body_url", missing, "summary", "x")
	if want := oplDeck(t, "DPA-C68", "which", missing, "reason", "status 404"); !strings.Contains(oplText(body), want) {
		t.Errorf("fetch error: want %q in\n%s", want, body)
	}
	// Canonical: a div.
	_, _, body = oplPublish(t, fx, c, "kind", "dpa", "version", "2", "url", srv.URL+"/dpa/2/",
		"body_url", srv.URL+"/dpa/2/agreement.html", "summary", "x")
	if want := oplDeck(t, "DPA-C69", "what", "element <div>"); !strings.Contains(oplText(body), want) {
		t.Errorf("canonical error: want %q in\n%s", want, body)
	}
	// Done, for each kind.
	for _, tc := range []struct{ kind, label, version string }{
		{"dpa", "data processing agreement", "1"},
		{"terms", "terms", "2026-11-25"},
	} {
		kv := []string{"kind", tc.kind, "version", tc.version, "summary", "x", "effective", "2025-01-01"}
		if tc.kind == "dpa" {
			kv = append(kv, "url", srv.URL+"/dpa/1/", "body_url", srv.URL+"/dpa/1/agreement.html")
		} else {
			kv = append(kv, "url", srv.URL+"/terms/1/")
		}
		status, loc, body := oplPublish(t, fx, c, kv...)
		if status != http.StatusSeeOther {
			t.Fatalf("%s = %d %s", tc.kind, status, body)
		}
		_, _, page := get(t, c, fx.ts.URL+loc)
		if want := oplDeck(t, "DPA-C71", "kind", tc.label, "version", tc.version); !strings.Contains(oplText(page), want) {
			t.Errorf("done: want %q in\n%s", want, page)
		}
	}
	if got, want := legalPublishedText("privacy", "3"), oplDeck(t, "DPA-C71", "kind", "privacy policy", "version", "3"); got != want {
		t.Errorf("privacy done = %q, want %q", got, want)
	}
}

func itoa64(n int64) string { return strconv.FormatInt(n, 10) }

// oplDigest is the hex SHA-256 of b.
func oplDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// oplRawPost posts body with content type ct as c.
func oplRawPost(t *testing.T, c *http.Client, u, ct, body string) (int, string) {
	t.Helper()
	res, err := c.Post(u, ct, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

// oplSlowSite is oplSite whose page at slow is held: arrived is closed when
// a request for it comes in, and it is answered once release is called.
func oplSlowSite(t *testing.T, fx *consoleFixture, pages map[string]string, slow string) (srv *httptest.Server, arrived <-chan struct{}, release func()) {
	t.Helper()
	in, out := make(chan struct{}), make(chan struct{})
	var inOnce, outOnce sync.Once
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == slow {
			inOnce.Do(func() { close(in) })
			<-out
		}
		_, _ = io.WriteString(w, b)
	}))
	release = func() { outOnce.Do(func() { close(out) }) }
	t.Cleanup(srv.Close)
	t.Cleanup(release) // runs first: a held request must not block Close
	fx.srv.legalHTTP = legalTestClient(srv)
	return srv, in, release
}

// oplPostAsync posts the publish form from another goroutine; the reply
// arrives on the channel as status and body.
func oplPostAsync(fx *consoleFixture, c *http.Client, csrf string, kv ...string) <-chan [2]string {
	v := url.Values{"csrf": {csrf}}
	for i := 0; i+1 < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	done := make(chan [2]string, 1)
	go func() {
		res, err := c.PostForm(fx.ts.URL+"/fleet/legal/publish", v)
		if err != nil {
			done <- [2]string{"error", err.Error()}
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		done <- [2]string{strconv.Itoa(res.StatusCode), string(b)}
	}()
	return done
}

// oplWait waits for ch, or fails after a while.
func oplWait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
	var zero T
	return zero
}

// Two first publications of a kind overlap: A reads an empty kind and
// fetches slowly; B publishes meanwhile. Only one row is the kind's first:
// A, whose form was the first-row form, is refused once B has landed,
// rather than becoming a second row that needed no notice.
func TestOpLegalConcurrentFirstPublish(t *testing.T) {
	for _, tc := range []struct{ kind, mode string }{{"dpa", "first-dpa"}, {"privacy", "baseline"}} {
		t.Run(tc.kind, func(t *testing.T) {
			fx := newConsoleFixture(t)
			c := signInOperator(t, fx)
			oplFresh(t, fx, c)
			srv, arrived, release := oplSlowSite(t, fx, map[string]string{"/a": "<p>Version A</p>", "/b": "<p>Version B</p>"}, "/a")
			form := func(version, path string) []string {
				kv := []string{"kind", tc.kind, "version", version, "url", srv.URL + path, "summary", "As it is.", "mode", tc.mode}
				if tc.kind == "dpa" {
					// A dpa fetches its agreement text; its page is only linked.
					kv[5] = srv.URL + "/dpa/" + version + "/"
					kv = append(kv, "body_url", srv.URL+path)
				} else {
					kv = append(kv, "effective", "2025-05-01")
				}
				return kv
			}

			// The form both operators had open offered the first row.
			_, _, page := get(t, c, fx.ts.URL+"/fleet/legal?kind="+tc.kind)
			if !strings.Contains(page, `name="mode" value="`+tc.mode+`"`) {
				t.Fatalf("the empty kind's form does not carry mode %q:\n%s", tc.mode, page)
			}

			a := oplPostAsync(fx, c, sessionToken(t, fx, c), form("A", "/a")...)
			oplWait(t, arrived, "A's fetch")
			if status, loc, body := oplPublish(t, fx, c, form("B", "/b")...); status != http.StatusSeeOther {
				t.Fatalf("B = %d %q %s", status, loc, body)
			}
			release()
			got := oplWait(t, a, "A's reply")
			if got[0] != strconv.Itoa(http.StatusConflict) || !strings.Contains(got[1], legalErrForm) {
				t.Fatalf("A = %s, want 409 with the form error:\n%s", got[0], got[1])
			}
			docs := oplDocs(t, fx, tc.kind)
			if len(docs) != 1 || docs[0].Version != "B" || docs[0].NeedsNotice {
				t.Fatalf("rows = %+v, want B alone as the first row", docs)
			}
		})
	}
}

// Publications that finish out of the order they started still have one
// order: the id, which every reader uses. v2 (needs notice) starts first
// and fetches slowly; v3 (no notice) starts and lands meanwhile. The form
// offers the highest id, the in-force calculation and the pending line
// agree with it, and published_at follows the ids.
func TestOpLegalOutOfOrderPublicationsAgree(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	oplFresh(t, fx, c)
	var clock atomic.Int64
	base := time.Now().UTC()
	clock.Store(base.UnixNano())
	fx.srv.opNow = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	srv, arrived, release := oplSlowSite(t, fx, map[string]string{
		"/1": "<p>Version 1</p>", "/2": "<p>Version 2</p>", "/3": "<p>Version 3</p>"}, "/2")
	form := func(version string, kv ...string) []string {
		return append([]string{"kind", "dpa", "version", version, "url", srv.URL + "/dpa/" + version + "/",
			"body_url", srv.URL + "/" + version, "summary", "Changes in " + version + "."}, kv...)
	}
	if status, _, body := oplPublish(t, fx, c, form("1", "mode", "first-dpa")...); status != http.StatusSeeOther {
		t.Fatalf("v1 = %d %s", status, body)
	}
	dpaLetterhead(t, fx, "Example Hosting Limited")

	eff := base.AddDate(0, 0, 40).Format("2006-01-02")
	v2 := oplPostAsync(fx, c, sessionToken(t, fx, c), form("2", "mode", "later-dpa", "effective", eff)...)
	oplWait(t, arrived, "v2's fetch")
	clock.Add(int64(time.Minute))
	if status, _, body := oplPublish(t, fx, c, form("3", "mode", "later-dpa", "no_notice", "on")...); status != http.StatusSeeOther {
		t.Fatalf("v3 = %d %s", status, body)
	}
	clock.Add(int64(time.Minute))
	release()
	if got := oplWait(t, v2, "v2's reply"); got[0] != strconv.Itoa(http.StatusSeeOther) {
		t.Fatalf("v2 = %s:\n%s", got[0], got[1])
	}

	docs := oplDocs(t, fx, "dpa")
	if len(docs) != 3 || docs[0].Version != "2" || docs[1].Version != "3" || docs[2].Version != "1" {
		t.Fatalf("newest first = %+v, want 2 (landed last), 3, 1", docs)
	}
	for i := 1; i < len(docs); i++ {
		if docs[i-1].ID <= docs[i].ID || docs[i-1].PublishedAt.Before(docs[i].PublishedAt) {
			t.Fatalf("%s (id %d, %v) is listed before %s (id %d, %v)", docs[i-1].Version, docs[i-1].ID,
				docs[i-1].PublishedAt, docs[i].Version, docs[i].ID, docs[i].PublishedAt)
		}
	}
	newest, err := fx.st.NewestLegalDocument(t.Context(), "dpa")
	if err != nil || newest == nil || newest.ID != docs[0].ID {
		t.Fatalf("newest = %+v, %v, want v2", newest, err)
	}
	// An owner without an acceptance is offered the newest.
	if h := dpaHidden(t, dpaSettings(t, fx, c)); h["document_id"] != itoa64(newest.ID) {
		t.Errorf("the form offers document %s, want %d", h["document_id"], newest.ID)
	}
	// An owner who accepted v1: v3 (no notice) is in force, v2 is pending,
	// and pending is the newest the form offers.
	accepted := DPAAcceptance{AccountID: OpsAccountID, DocumentID: docs[2].ID}
	now := fx.srv.now()
	if in := dpaInForce(accepted, docs, nil, now); in.Version != "3" {
		t.Errorf("in force = %q, want 3", in.Version)
	}
	if p := dpaPending(accepted, docs, nil, now); p == nil || p.ID != newest.ID {
		t.Errorf("pending = %+v, want v2, the newest", p)
	}
}

// TestOpLegalLetterheadRemoveLogo: the remove-logo box shows only while the
// current letterhead has a logo; ticking it saves a new row with none, while
// an acceptance made under the old row keeps that row's logo; an upload
// with the tick is refused; and a step-up's replay keeps the tick.
func TestOpLegalLetterheadRemoveLogo(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	oplFresh(t, fx, c)
	box := `name="remove_logo"`

	fields := oplLetterheadFields()
	if status, _, body := oplPostLetterhead(t, fx, c, fields, nil); status != http.StatusSeeOther {
		t.Fatalf("save = %d %s", status, body)
	}
	_, _, page := get(t, c, fx.ts.URL+"/fleet/legal")
	if strings.Contains(page, box) || strings.Contains(oplText(page), oplDeck(t, "DPA-C99")) {
		t.Fatal("the remove-logo box shows for a letterhead with no logo")
	}

	logo := oplPNG(t)
	if status, _, body := oplPostLetterhead(t, fx, c, fields, logo); status != http.StatusSeeOther {
		t.Fatalf("save with logo = %d %s", status, body)
	}
	old, _ := fx.st.CurrentLetterhead(t.Context())
	if old == nil || !bytes.Equal(old.Logo, logo) {
		t.Fatalf("logo not saved: %+v", old)
	}
	_, _, page = get(t, c, fx.ts.URL+"/fleet/legal")
	if !strings.Contains(page, box) || !strings.Contains(oplText(page), oplDeck(t, "DPA-C99")) {
		t.Fatalf("no remove-logo box beside a logo:\n%s", page)
	}

	// An acceptance made under the letterhead with the logo.
	now := time.Now().UTC().Truncate(time.Second)
	doc, err := fx.st.PublishLegalDocument(t.Context(), LegalDocument{Kind: "dpa", Version: "1", URL: "https://example.com/dpa/1/",
		SHA256: "aa", Summary: "One", PublishedAt: now, EffectiveAt: &now, PublishedBy: "paul@keymail.dev"})
	if err != nil {
		t.Fatal(err)
	}
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %v %v", acct, err)
	}
	if _, err := fx.st.AcceptDPA(t.Context(), DPAAcceptance{AccountID: acct.ID, DocumentID: doc, LetterheadID: old.ID,
		LegalName: "Customer Limited", Address: "1 Road", Country: "IE", SignerName: "Kim", SignerRole: "Director",
		AcceptedBy: "paul@keymail.dev", AcceptedIP: "192.0.2.1", AcceptedAt: now}); err != nil {
		t.Fatal(err)
	}

	// An upload with the tick is refused, and nothing is saved.
	ticked := oplLetterheadFields()
	ticked["remove_logo"] = "on"
	status, _, body := oplPostLetterhead(t, fx, c, ticked, oplPNG(t))
	if status != http.StatusBadRequest || !strings.Contains(oplText(body), legalErrForm) {
		t.Fatalf("upload with the tick = %d %s", status, body)
	}
	if !strings.Contains(body, `name="remove_logo" value="on" checked`) {
		t.Error("the refused form lost the tick")
	}
	if lh, _ := fx.st.CurrentLetterhead(t.Context()); lh.ID != old.ID {
		t.Fatal("an upload with the tick saved a letterhead")
	}

	// The tick alone removes it.
	if status, _, body := oplPostLetterhead(t, fx, c, ticked, nil); status != http.StatusSeeOther {
		t.Fatalf("remove = %d %s", status, body)
	}
	lh, _ := fx.st.CurrentLetterhead(t.Context())
	if lh.ID == old.ID || lh.Logo != nil || lh.LogoType != "" || lh.Entity != fields["entity"] {
		t.Fatalf("after remove: %+v", lh)
	}
	live, err := fx.st.LiveDPA(t.Context(), acct.ID)
	if err != nil || live == nil || live.LetterheadID != old.ID {
		t.Fatalf("live acceptance %+v %v", live, err)
	}
	if was, _ := fx.st.LetterheadByID(t.Context(), live.LetterheadID); was == nil || !bytes.Equal(was.Logo, logo) || was.LogoType != "image/png" {
		t.Fatalf("the earlier acceptance's letterhead lost its logo: %+v", was)
	}
	_, _, page = get(t, c, fx.ts.URL+"/fleet/legal")
	if strings.Contains(page, box) {
		t.Fatal("the remove-logo box outlived the logo")
	}

	// Through a step-up: the replay keeps the tick.
	if status, _, body := oplPostLetterhead(t, fx, c, fields, logo); status != http.StatusSeeOther {
		t.Fatalf("save with logo = %d %s", status, body)
	}
	withLogo, _ := fx.st.CurrentLetterhead(t.Context())
	if err := fx.st.ClearStepUp(sessionToken(t, fx, c)); err != nil {
		t.Fatal(err)
	}
	status, loc, _ := oplPostLetterhead(t, fx, c, ticked, nil)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("remove without a step-up = %d %q, want 303 to Keymail", status, loc)
	}
	if lh, _ := fx.st.CurrentLetterhead(t.Context()); lh.ID != withLogo.ID {
		t.Fatal("a parked remove was stored")
	}
	status, loc, body = completeStepUp(t, fx, c, loc)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, "/fleet/legal") {
		t.Fatalf("resumed remove = %d %q %s", status, loc, body)
	}
	if lh, _ := fx.st.CurrentLetterhead(t.Context()); lh.ID == withLogo.ID || lh.Logo != nil || lh.LogoType != "" {
		t.Fatalf("resumed remove kept the logo: %+v", lh)
	}
}
