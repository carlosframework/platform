package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// The operator's legal page (/fleet/legal, DPA and retention spec §3.1,
// §3.4, §3.6, §3.7): the published versions of the data processing
// agreement, the terms and the privacy policy, a form to publish one, the
// accounts with a DPA in force, and the letterhead. operatorOnly, like every
// /fleet page; both writes also need a fresh step-up.
//
// Publishing fetches the document once with the guarded client
// (legalfetch.go) and pins its SHA-256. A dpa's agreement text must pass
// canonicalAgreement and is stored as fetched; it is never shown here.

// The kinds of legal document, in the order the page offers them, and each
// one's name.
var legalKinds = []string{"dpa", "terms", "privacy"}

var legalKindLabel = map[string]string{
	"dpa":     "Data processing agreement",
	"terms":   "Terms",
	"privacy": "Privacy policy",
}

// The page's messages (DPA copy deck, opl.*).
const (
	legalErrFloor     = "A change that needs notice applies at least 35 days after publishing."
	legalErrExists    = "That version is already published. Give the new one its own version."
	legalErrLogo      = "The logo must be a PNG or SVG under 200 KB, with no scripts or links."
	legalLetterheadOK = "Letterhead saved. New acceptances use it; earlier ones keep theirs."
	// legalErrForm is storeFormCSRF's sentence, for a form missing a field
	// or carrying one the page cannot use.
	legalErrForm = "Could not read the form. Please try again."
)

// legalFetchText is opl.publish.err.fetch: which is the address that could
// not be fetched, reason fetchLegalText's category.
func legalFetchText(which string, reason error) string {
	return "Couldn't fetch " + which + ": " + reason.Error() + "."
}

// legalCanonicalText is opl.publish.err.canonical, with canonicalAgreement's
// error as what.
func legalCanonicalText(what error) string {
	return "The agreement text has " + what.Error() + ", which isn't allowed. It may only use headings, paragraphs, lists, links and emphasis."
}

// legalPublishedText is opl.publish.done. The kind's name sits mid-sentence,
// so its first letter is lowered.
func legalPublishedText(kind, version string) string {
	name := legalKindLabel[kind]
	if r, n := utf8.DecodeRuneInString(name); n > 0 {
		name = string(unicode.ToLower(r)) + name[n:]
	}
	return "Published " + name + " version " + version + "."
}

const (
	// legalNoticeFloor is the least time from publishing a version that
	// needs notice to its effective date: 30 days of notice and 5 for
	// delivery (spec §3.1).
	legalNoticeFloor = 35 * 24 * time.Hour
	// legalFormMax is the most of a /fleet/legal form read: a logo at its
	// limit, as a file or as the base64 a step-up replays, and the fields.
	legalFormMax = 1 << 20
	// letterheadLogoMax is the largest logo, in bytes.
	letterheadLogoMax = 200 << 10
	// legalDateLayout is an <input type="date"> value.
	legalDateLayout = "2006-01-02"
	// legalLogoField carries an uploaded logo as base64 in the form, so a
	// step-up's stash, which keeps only form values, replays it.
	legalLogoField = "logo_data"
	// legalRemoveLogoField is the letterhead form's remove-logo box.
	legalRemoveLogoField = "remove_logo"
)

// Field limits, in characters.
const (
	legalVersionMax = 64
	legalURLMax     = 2048
	legalSummaryMax = 2000
	letterheadMax   = 200
	letterheadLong  = 500
)

// legalDraft is the publish form as typed, shown again when it is refused.
type legalDraft struct {
	Version, URL, BodyURL, Summary, Effective string
	NoNotice                                  bool
}

// legalPublishForm is the publish form for one kind. Mode is "first-dpa"
// (no dpa yet: it applies on publishing), "later-dpa" (an effective date,
// or no notice), "baseline" (no row of a terms or privacy kind yet: only the
// version in force, with the date it took effect) or "later" (notice, or
// none).
type legalPublishForm struct {
	Kind, Mode string
	Tabs       opTabs
	Draft      legalDraft
}

// legalDocRow is one row of the published versions.
type legalDocRow struct {
	Kind, Version, URL, Published, Applies, SHA256, Short string
	id                                                    int64
}

// legalAcceptRow is one account with a DPA in force.
type legalAcceptRow struct {
	Account, Sqid, LegalName, Country, Accepted, InForce, AcceptedBy string
	When                                                             time.Time
}

// AccountHref is the account's row on /fleet/accounts (opAccountHref).
func (r legalAcceptRow) AccountHref() string { return opAccountHref(r.Sqid) }

// legalLetterheadForm is the letterhead form's values: the current
// letterhead, or what was typed when a save is refused. HasLogo is whether
// the current letterhead has a logo, which is when the remove-logo box
// shows; RemoveLogo is that box as posted.
type legalLetterheadForm struct {
	Entity, Office, Number, VAT, Signatory, Privacy, Footer string
	HasLogo, RemoveLogo                                     bool
}

// legalView is the page's data (page.Legal).
type legalView struct {
	NoLetterhead bool
	Docs         []legalDocRow
	Publish      legalPublishForm
	Accepted     []legalAcceptRow
	Letterhead   legalLetterheadForm
}

// legalKindOf is kind when it is a legal kind, else "dpa".
func legalKindOf(kind string) string {
	if legalKindLabel[kind] != "" {
		return kind
	}
	return "dpa"
}

// legalEarliestEffective is the first date a version that needs notice,
// published at now, may apply from: the day after now plus the floor, since
// a day starts at midnight UTC.
func legalEarliestEffective(now time.Time) time.Time {
	floor := now.UTC().Add(legalNoticeFloor)
	day := time.Date(floor.Year(), floor.Month(), floor.Day(), 0, 0, 0, 0, time.UTC)
	if day.Before(floor) {
		day = day.AddDate(0, 0, 1)
	}
	return day
}

// legalView reads the page: every published document, the publish form for
// kind (with draft, when a publish was refused), the live acceptances, and
// the letterhead form (with lh, when a save was refused).
func (s *Server) legalView(ctx context.Context, kind string, draft *legalDraft, lh *legalLetterheadForm) (*legalView, error) {
	v := &legalView{}
	all := map[string][]LegalDocument{}
	for _, k := range legalKinds {
		docs, err := s.store.LegalDocuments(ctx, k)
		if err != nil {
			return nil, err
		}
		all[k] = docs
		for _, d := range docs {
			row := legalDocRow{Kind: legalKindLabel[k], Version: d.Version, URL: d.URL,
				Published: d.PublishedAt.UTC().Format(legalDateLayout), SHA256: d.SHA256, Short: d.SHA256,
				id: d.ID}
			if d.EffectiveAt != nil {
				row.Applies = d.EffectiveAt.UTC().Format(legalDateLayout)
			}
			if len(row.Short) > 16 {
				row.Short = row.Short[:16]
			}
			v.Docs = append(v.Docs, row)
		}
	}
	// Newest first across the kinds, as each kind's own list is: by id,
	// the one order of publication (LegalDocuments).
	sort.Slice(v.Docs, func(i, j int) bool { return v.Docs[i].id > v.Docs[j].id })

	f := legalPublishForm{Kind: kind, Tabs: opTabs{Label: "Document"}}
	for _, k := range legalKinds {
		f.Tabs.Items = append(f.Tabs.Items, opTab{Label: legalKindLabel[k], Href: "/fleet/legal?kind=" + k + "#publish", Current: k == kind})
	}
	switch first := len(all[kind]) == 0; {
	case first && kind == "dpa":
		f.Mode = "first-dpa"
	case first:
		f.Mode = "baseline"
	case kind == "dpa":
		f.Mode = "later-dpa"
	default:
		f.Mode = "later"
	}
	if draft != nil {
		f.Draft = *draft
	} else if f.Mode == "later-dpa" {
		f.Draft.Effective = legalEarliestEffective(s.now()).Format(legalDateLayout)
	}
	v.Publish = f

	live, err := s.store.LiveDPAs(ctx)
	if err != nil {
		return nil, err
	}
	versions := map[int64]string{}
	for _, d := range all["dpa"] {
		versions[d.ID] = d.Version
	}
	now := s.now()
	for _, a := range live {
		v.Accepted = append(v.Accepted, legalAcceptRow{
			Account: a.AccountName, Sqid: a.AccountSqid, LegalName: a.LegalName, Country: a.Country,
			Accepted: versions[a.DocumentID], InForce: dpaInForce(a.DPAAcceptance, all["dpa"], nil, now).Version,
			AcceptedBy: a.AcceptedBy, When: a.AcceptedAt,
		})
	}

	cur, err := s.store.CurrentLetterhead(ctx)
	if err != nil {
		return nil, err
	}
	v.NoLetterhead = cur == nil
	switch {
	case lh != nil:
		v.Letterhead = *lh
	case cur != nil:
		v.Letterhead = legalLetterheadForm{Entity: cur.Entity, Office: cur.RegisteredOffice, Number: cur.CompanyNumber,
			VAT: cur.VATNumber, Signatory: cur.Signatory, Privacy: cur.PrivacyAddress, Footer: cur.Footer}
	}
	v.Letterhead.HasLogo = cur != nil && len(cur.Logo) > 0
	return v, nil
}

// renderLegal writes the page with status, its error notice msg (none when
// empty), and the forms' drafts.
func (s *Server) renderLegal(w http.ResponseWriter, r *http.Request, addr, raw string, status int, kind, msg string, draft *legalDraft, lh *legalLetterheadForm) {
	v, err := s.legalView(r.Context(), legalKindOf(kind), draft, lh)
	if err != nil {
		log.Printf("console: legal page: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	p := s.opPage(addr, raw, "legal")
	if msg != "" {
		p.FlashErr = msg
	} else {
		p.Flash, p.FlashErr = s.takeFlash(w, r)
	}
	p.Legal = v
	s.render(w, status, "ops_legal", p)
}

// handleOpLegal serves the page, operators only.
func (s *Server) handleOpLegal(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	s.renderLegal(w, r, addr, raw, http.StatusOK, r.URL.Query().Get("kind"), "", nil, nil)
}

// legalFormGate is a /fleet/legal write's gates before the step-up, as
// alertOperatorForm orders them: a POST, operatorOnly (the plain 404 for
// anyone else, before any of the body is read), the form read under its
// cap, CSRF, then the write limit. On false it has answered. The caller
// calls requireFreshAuth last.
func (s *Server) legalFormGate(w http.ResponseWriter, r *http.Request) (addr, raw string, ok bool) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return "", "", false
	}
	if addr, raw, ok = s.operatorOnly(w, r); !ok {
		return "", "", false
	}
	r.Body = http.MaxBytesReader(w, r.Body, legalFormMax)
	var err error
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt == "multipart/form-data" {
		err = r.ParseMultipartForm(legalFormMax)
	} else {
		err = r.ParseForm()
	}
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Refused", legalErrForm)
		return "", "", false
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return "", "", false
	}
	if !s.allowWrite(Principal{Address: addr}, time.Now()) {
		s.renderMessage(w, r, http.StatusTooManyRequests, "Refused", dpaRateLimitText)
		return "", "", false
	}
	return addr, raw, true
}

// legalClient is the client documents are fetched with.
func (s *Server) legalClient() *http.Client {
	if s.legalHTTP != nil {
		return s.legalHTTP
	}
	return newLegalHTTPClient()
}

// legalField is v trimmed, and false when it is longer than max characters
// or carries a control character (a line break only when lines is set).
func legalField(v string, max int, lines bool) (string, bool) {
	v = strings.TrimSpace(strings.ReplaceAll(v, "\r\n", "\n"))
	if utf8.RuneCountInString(v) > max || !utf8.ValidString(v) {
		return "", false
	}
	for _, r := range v {
		if unicode.IsControl(r) && !(lines && r == '\n') || unicode.Is(unicode.Cf, r) {
			return "", false
		}
	}
	return v, true
}

// handleOpLegalPublish publishes a version of a legal document (spec §3.1,
// §3.4). Which row it writes depends on the kind and whether one exists:
//
//   - the first dpa applies on publishing, with no notice;
//   - the first terms or privacy row is the version already in force, with
//     the date it took effect, and no notice;
//   - a later row marked as not needing notice applies on publishing;
//   - a later dpa needs notice and names a date at least 35 days on;
//   - a later terms or privacy row needs notice, and its date stays unset
//     until its notices set it (slice 3).
//
// It fetches body_url for a dpa (which must be canonical, and is stored) and
// url otherwise, and pins the bytes' digest. Which of the rows above it is
// is decided after the fetch, in the transaction that inserts it
// (legalPublishDecision).
func (s *Server) handleOpLegalPublish(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.legalFormGate(w, r)
	if !ok {
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	kind := r.PostFormValue("kind")
	d := legalDraft{
		Version: strings.TrimSpace(r.PostFormValue("version")), URL: strings.TrimSpace(r.PostFormValue("url")),
		BodyURL: strings.TrimSpace(r.PostFormValue("body_url")), Summary: r.PostFormValue("summary"),
		Effective: strings.TrimSpace(r.PostFormValue("effective")), NoNotice: r.PostFormValue("no_notice") != "",
	}
	fail := func(status int, msg string) {
		s.renderLegal(w, r, addr, raw, status, kind, msg, &d, nil)
	}
	if legalKindLabel[kind] == "" {
		fail(http.StatusBadRequest, legalErrForm)
		return
	}
	version, okV := legalField(d.Version, legalVersionMax, false)
	pageURL, okU := legalField(d.URL, legalURLMax, false)
	summary, okS := legalField(d.Summary, legalSummaryMax, true)
	bodyURL, okB := legalField(d.BodyURL, legalURLMax, false)
	if kind != "dpa" {
		bodyURL, okB = "", true
	}
	// A dpa's page is never fetched, but the customer's pane links to it.
	if kind == "dpa" && !strings.HasPrefix(pageURL, "https://") {
		okU = false
	}
	if !okV || !okU || !okS || !okB || version == "" || pageURL == "" || summary == "" || (kind == "dpa" && bodyURL == "") {
		fail(http.StatusBadRequest, legalErrForm)
		return
	}

	// A version already there is refused before anything is fetched; the
	// insert's own check covers a publish racing this one.
	existing, err := s.store.LegalDocuments(r.Context(), kind)
	if err != nil {
		log.Printf("console: legal publish: %s documents: %v", kind, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	for _, e := range existing {
		if e.Version == version {
			fail(http.StatusConflict, legalErrExists)
			return
		}
	}

	// Fetch first. Whether this is the kind's first row is decided only
	// after, in the transaction that inserts it (legalPublishDecision): a
	// publish that read an empty kind before a slow fetch must not still
	// count as the first once another has landed.
	fetchURL := pageURL
	if kind == "dpa" {
		fetchURL = bodyURL
	}
	ctx, cancel := context.WithTimeout(r.Context(), legalFetchTimeout)
	defer cancel()
	b, err := fetchLegalText(ctx, s.legalClient(), fetchURL)
	if err != nil {
		fail(http.StatusBadRequest, legalFetchText(fetchURL, err))
		return
	}
	doc := LegalDocument{Kind: kind, Version: version, URL: pageURL, BodyURL: bodyURL, Summary: summary, PublishedBy: addr}
	if kind == "dpa" {
		if !utf8.Valid(b) {
			fail(http.StatusBadRequest, legalCanonicalText(errors.New("text that isn't UTF-8")))
			return
		}
		if err := canonicalAgreement(b); err != nil {
			fail(http.StatusBadRequest, legalCanonicalText(err))
			return
		}
		doc.Body = string(b)
	}
	sum := sha256.Sum256(b)
	doc.SHA256 = hex.EncodeToString(sum[:])

	_, err = s.store.PublishLegalDocumentWith(r.Context(), kind, func(existing []LegalDocument) (LegalDocument, error) {
		return s.legalPublishDecision(doc, d, r.PostFormValue("mode"), existing)
	})
	var refused legalRefusal
	switch {
	case errors.As(err, &refused):
		fail(refused.status, refused.msg)
		return
	case errors.Is(err, ErrLegalVersionExists):
		fail(http.StatusConflict, legalErrExists)
		return
	case err != nil:
		log.Printf("console: legal publish %s %s: %v", kind, version, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	s.auditSystem(addr, "legal.publish", kind+" "+version)
	s.setFlash(w, "ok", legalPublishedText(kind, version))
	http.Redirect(w, r, "/fleet/legal?kind="+url.QueryEscape(kind)+"#versions", http.StatusSeeOther)
}

// legalRefusal is a publish legalPublishDecision refuses: the status and
// the page's error notice.
type legalRefusal struct {
	status int
	msg    string
}

func (e legalRefusal) Error() string { return e.msg }

// legalPublishDecision completes doc, fetched and checked, from the kind's
// documents as they stand in the inserting transaction (existing), the
// form as typed (d) and the form's mode as it was shown: its publish and
// effective dates, and whether it needs notice. A form shown as the kind's
// first ("first-dpa" or "baseline") is refused once a row exists: it was
// filled in for a row that needs no notice, and is not that row any more.
func (s *Server) legalPublishDecision(doc LegalDocument, d legalDraft, mode string, existing []LegalDocument) (LegalDocument, error) {
	first := len(existing) == 0
	if !first && (mode == "first-dpa" || mode == "baseline") {
		return doc, legalRefusal{http.StatusConflict, legalErrForm}
	}
	now := s.now().UTC().Truncate(time.Second)
	doc.PublishedAt = now
	switch {
	case first && doc.Kind == "dpa", !first && d.NoNotice:
		doc.EffectiveAt = &now
	case first:
		eff, err := time.Parse(legalDateLayout, d.Effective)
		if err != nil {
			return doc, legalRefusal{http.StatusBadRequest, legalErrForm}
		}
		doc.EffectiveAt = &eff
	case doc.Kind == "dpa":
		eff, err := time.Parse(legalDateLayout, d.Effective)
		if err != nil {
			return doc, legalRefusal{http.StatusBadRequest, legalErrForm}
		}
		if eff.Before(now.Add(legalNoticeFloor)) {
			return doc, legalRefusal{http.StatusBadRequest, legalErrFloor}
		}
		doc.NeedsNotice, doc.EffectiveAt = true, &eff
	default:
		doc.NeedsNotice = true
	}
	return doc, nil
}

// legalFoldLogo moves an uploaded logo into the form as base64
// (legalLogoField), replacing any value sent there, so the step-up's stash
// replays it. A request that is not multipart keeps the field it sent: that
// is the replay, or a client sending the field itself, and the same check
// applies to both. An oversize upload is refused here, before the step-up.
func (s *Server) legalFoldLogo(w http.ResponseWriter, r *http.Request, addr, raw string) bool {
	if r.MultipartForm == nil {
		return true
	}
	r.PostForm.Del(legalLogoField)
	files := r.MultipartForm.File["logo"]
	if len(files) == 0 || files[0].Size == 0 {
		return true
	}
	f, err := files[0].Open()
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Refused", legalErrForm)
		return false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, letterheadLogoMax+1))
	if err != nil {
		s.renderMessage(w, r, http.StatusBadRequest, "Refused", legalErrForm)
		return false
	}
	if letterheadLogoType(b) == "" {
		lh := legalLetterheadDraft(r)
		s.renderLegal(w, r, addr, raw, http.StatusBadRequest, "", legalErrLogo, nil, &lh)
		return false
	}
	r.PostForm.Set(legalLogoField, base64.RawURLEncoding.EncodeToString(b))
	return true
}

// legalLetterheadDraft is the letterhead form as posted.
func legalLetterheadDraft(r *http.Request) legalLetterheadForm {
	return legalLetterheadForm{
		Entity: r.PostFormValue("entity"), Office: r.PostFormValue("office"), Number: r.PostFormValue("number"),
		VAT: r.PostFormValue("vat"), Signatory: r.PostFormValue("signatory"), Privacy: r.PostFormValue("privacy"),
		Footer: r.PostFormValue("footer"), RemoveLogo: r.PostFormValue(legalRemoveLogoField) != "",
	}
}

// handleOpLegalLetterhead saves a new letterhead (spec §3.6), which becomes
// the current one; acceptances keep the one they were made under. With no
// logo uploaded, the current letterhead's logo is kept, unless the
// remove-logo box is ticked: then the new row has none. A logo and the tick
// together are refused.
func (s *Server) handleOpLegalLetterhead(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.legalFormGate(w, r)
	if !ok {
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	if !s.legalFoldLogo(w, r, addr, raw) {
		return
	}
	// Refused before the step-up, so a form that cannot save never asks for
	// a passkey. A replay meets this check again: it carries both fields.
	if r.PostFormValue(legalRemoveLogoField) != "" && r.PostFormValue(legalLogoField) != "" {
		lh := legalLetterheadDraft(r)
		s.renderLegal(w, r, addr, raw, http.StatusBadRequest, "", legalErrForm, nil, &lh)
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	d := legalLetterheadDraft(r)
	fail := func(msg string) {
		s.renderLegal(w, r, addr, raw, http.StatusBadRequest, "", msg, nil, &d)
	}
	l := Letterhead{CreatedAt: s.now().UTC(), CreatedBy: addr}
	var oks [7]bool
	l.Entity, oks[0] = legalField(d.Entity, letterheadMax, false)
	l.RegisteredOffice, oks[1] = legalField(d.Office, letterheadLong, true)
	l.CompanyNumber, oks[2] = legalField(d.Number, letterheadMax, false)
	l.VATNumber, oks[3] = legalField(d.VAT, letterheadMax, false)
	l.Signatory, oks[4] = legalField(d.Signatory, letterheadMax, false)
	l.Footer, oks[5] = legalField(d.Footer, letterheadLong, false)
	l.PrivacyAddress, oks[6] = canonicalAddress(d.Privacy)
	for _, ok := range oks {
		if !ok {
			fail(legalErrForm)
			return
		}
	}
	if l.Entity == "" || l.RegisteredOffice == "" || l.CompanyNumber == "" || l.Signatory == "" {
		fail(legalErrForm)
		return
	}
	if enc := r.PostFormValue(legalLogoField); enc != "" {
		b, err := base64.RawURLEncoding.DecodeString(enc)
		if err != nil {
			fail(legalErrLogo)
			return
		}
		if l.LogoType = letterheadLogoType(b); l.LogoType == "" {
			fail(legalErrLogo)
			return
		}
		l.Logo = b
	} else if !d.RemoveLogo {
		cur, err := s.store.CurrentLetterhead(r.Context())
		if err != nil {
			log.Printf("console: letterhead: current: %v", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		if cur != nil && len(cur.Logo) > 0 {
			l.Logo, l.LogoType = cur.Logo, cur.LogoType
		}
	}
	id, err := s.store.SetLetterhead(r.Context(), l)
	if err != nil {
		log.Printf("console: letterhead: %v", err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	s.auditSystem(addr, "legal.letterhead", "letterhead "+strconv.FormatInt(id, 10))
	s.setFlash(w, "ok", legalLetterheadOK)
	http.Redirect(w, r, "/fleet/legal#letterhead", http.StatusSeeOther)
}

// pngMagic opens every PNG.
var pngMagic = []byte("\x89PNG\r\n\x1a\n")

// letterheadLogoType is "image/png" or "image/svg+xml" for a logo the
// letterhead may carry, else "". A logo is at most letterheadLogoMax bytes:
// a PNG by its magic bytes, or an SVG that svgLogoOK passes.
func letterheadLogoType(b []byte) string {
	switch {
	case len(b) == 0 || len(b) > letterheadLogoMax:
		return ""
	case bytes.HasPrefix(b, pngMagic):
		return "image/png"
	case svgLogoOK(b):
		return "image/svg+xml"
	}
	return ""
}

// svgRefused are the SVG elements a logo may not use: script and anything
// that embeds another document or styles it (CSS can load URLs), and the
// animation elements, which can set an attribute such as href after this
// check has read it.
var svgRefused = map[string]bool{
	"script": true, "foreignobject": true, "style": true, "iframe": true, "embed": true, "object": true,
	"set": true, "animate": true, "animatemotion": true, "animatetransform": true, "animatecolor": true,
	"handler": true, "listener": true,
}

// The namespaces a logo may use: every element is SVG's, and an attribute
// is in no namespace or in xlink's, xml's or a namespace declaration.
const (
	svgNS   = "http://www.w3.org/2000/svg"
	xlinkNS = "http://www.w3.org/1999/xlink"
	xmlNS   = "http://www.w3.org/XML/1998/namespace"
)

var svgAttrNS = map[string]bool{"": true, xlinkNS: true, xmlNS: true, "xmlns": true}

// svgLogoOK is true for well-formed UTF-8 XML whose root is svg and whose
// every element is in the SVG namespace (an XHTML img or meta inside would
// load a URL), with no refused element, no attribute in another namespace,
// no on*, style or src attribute, no xml:base, no backslash in any value (a
// CSS escape could spell url), every href (xlink:href included) a fragment
// reference ("#..."), and every function call in an attribute one of
// svgFuncs (svgFuncsOK). A processing instruction other
// than the XML declaration (xml-stylesheet loads CSS) and a DOCTYPE with an
// internal subset (which can add attributes or entities this check would
// not see) are refused. Unknown entities fail the strict parse.
func svgLogoOK(b []byte) bool {
	if !utf8.Valid(b) {
		return false
	}
	dec := xml.NewDecoder(bytes.NewReader(b))
	dec.Strict = true
	root := ""
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return root == "svg"
		}
		if err != nil {
			return false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Space != svgNS {
				return false
			}
			name := strings.ToLower(t.Name.Local)
			if root == "" {
				root = name
				if root != "svg" {
					return false
				}
			}
			if svgRefused[name] {
				return false
			}
			for _, a := range t.Attr {
				key := strings.ToLower(a.Name.Local)
				switch {
				case !svgAttrNS[a.Name.Space], strings.ContainsRune(a.Value, '\\'):
					return false
				case strings.HasPrefix(key, "on"), key == "style", key == "base", key == "src":
					return false
				case key == "href" && !strings.HasPrefix(a.Value, "#"):
					return false
				case !svgFuncsOK(a.Value):
					return false
				}
			}
		case xml.ProcInst:
			if t.Target != "xml" {
				return false
			}
		case xml.Directive:
			d := strings.TrimSpace(string(t))
			if !strings.HasPrefix(d, "DOCTYPE") || strings.Contains(d, "[") {
				return false
			}
		}
	}
}

// svgFuncs are the functions an attribute value may call: transforms,
// colours, and url, whose target must be a fragment. Any other (image-set,
// src, image, cross-fade, element and the rest) may load a URL.
var svgFuncs = map[string]bool{
	"translate": true, "rotate": true, "scale": true, "matrix": true, "skewx": true, "skewy": true,
	"rgb": true, "rgba": true, "hsl": true, "hsla": true, "url": true,
}

// svgFuncsOK is true when v holds no CSS comment and every function call in
// it (an identifier straight before "(", ignoring case) is in svgFuncs, with
// each url( target a fragment reference (svgURLTargetOK).
func svgFuncsOK(v string) bool {
	v = strings.ToLower(v)
	if strings.Contains(v, "/*") {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] != '(' {
			continue
		}
		start := i
		for start > 0 && svgIdentByte(v[start-1]) {
			start--
		}
		name := v[start:i]
		if name == "" {
			continue
		}
		if !svgFuncs[name] {
			return false
		}
		if name == "url" && !svgURLTargetOK(v[i+1:]) {
			return false
		}
	}
	return true
}

// svgURLTargetOK is true when rest, what follows "url(", is a fragment
// reference: past whitespace and at most one opening quote, a "#". A second
// quote is the target's first character, so "url(\"'#a\")" is not one.
func svgURLTargetOK(rest string) bool {
	rest = strings.TrimLeft(rest, " \t\r\n\f")
	if rest != "" && (rest[0] == '\'' || rest[0] == '"') {
		rest = rest[1:]
	}
	return strings.HasPrefix(rest, "#")
}

// svgIdentByte is a byte a CSS function name may hold. Anything not ASCII
// counts too, so a name cannot hide behind a non-ASCII letter.
func svgIdentByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c >= 0x80
}
