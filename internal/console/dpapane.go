package console

import (
	"context"
	"errors"
	"html/template"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/carlosframework/platform/internal/telemetry"
)

// The Data processing agreement section of account settings (DPA and
// retention spec §3.2, §3.3), and the owner-only POST that accepts it.
//
// The pane renders only when a letterhead is set and a dpa document is
// published. An owner of an account with no acceptance in force sees the
// newest published version (even one not yet effective): the processor from
// the letterhead the form binds, a link to the version's page and its
// summary, its stored text, and a form for the customer's details. The form is bound to what was
// shown: it carries the document's id and digest and the letterhead's id,
// and the POST, and the step-up replay of it, records nothing unless all
// three are still current. A member sees the in-force line or a line saying
// none is in force, never the form.

// The pane's messages (DPA copy deck, dpa.*).
const (
	dpaErrRequired = "Fill this in."
	dpaErrCountry  = "Choose a country from the list."
	dpaChangedText = "We published a new version while you were reading. Review it and accept again."
	dpaAlreadyText = "An agreement is already in force for this account."
	dpaAcceptedOK  = "You accepted the data processing agreement."
	// dpaRateLimitText (dpa.ratelimit) refuses a write over allowWrite's
	// limit: the accept POST here and both /fleet/legal POSTs (oplegal.go).
	dpaRateLimitText = "Too many requests. Wait a minute and try again."
)

// dpaDateLayout and dpaTimeLayout are how the pane and the email write a
// date and a time.
const (
	dpaDateLayout = "2 January 2006"
	dpaTimeLayout = "15:04"
)

// Field limits, in characters (global constraints).
const (
	dpaLegalNameMax  = 200
	dpaAddressMax    = 500
	dpaSignerNameMax = 100
	dpaSignerRoleMax = 100
	// dpaFormMax is the most of the accept form read.
	dpaFormMax = 64 << 10
	// dpaMailTimeout bounds the confirmation email; dpaMailKeymailShare is
	// Keymail's part of it.
	dpaMailTimeout      = 15 * time.Second
	dpaMailKeymailShare = 12 * time.Second
)

// dpaAgreementHeading is dpa.pane.agreement_heading.
func dpaAgreementHeading(version string) string {
	return "Data processing agreement, version " + version
}

// dpaTooLongText is dpa.form.err.too_long.
func dpaTooLongText(n int) string {
	return "That's longer than " + strconv.Itoa(n) + " characters."
}

// dpaInForceText is dpa.pane.inforce.
func dpaInForceText(version, legalName string, since time.Time, signerName, signerRole string) string {
	return "Version " + version + " is in force for " + legalName + " since " + since.UTC().Format(dpaDateLayout) +
		", accepted by " + signerName + " (" + signerRole + ")."
}

// dpaPendingText is dpa.pane.pending.
func dpaPendingText(version string, from time.Time, summary string) string {
	return "Version " + version + " applies from " + from.UTC().Format(dpaDateLayout) + ": " + summary
}

// dpaPendingLinkText is dpa.pane.pending_link.
func dpaPendingLinkText(version string) string { return "Read version " + version }

// dpaObjectText is dpa.pane.pending_object.
func dpaObjectText(privacyAddress string) string {
	return "If you object, write to " + privacyAddress + " before then."
}

// dpaAcceptEmail is the confirmation sent to the accepting owner
// (dpa.email.subject and dpa.email.body). A multi-line address is written
// on one line, its lines joined by commas. pdfURL, when set (a PDF engine
// is configured), adds email.pdf_line after the record link.
func dpaAcceptEmail(doc *LegalDocument, lh *Letterhead, a DPAAcceptance, recordURL, pdfURL string) (subject, body string) {
	at := a.AcceptedAt.UTC()
	address := strings.Join(strings.Split(a.Address, "\n"), ", ")
	subject = "Data processing agreement accepted for " + a.LegalName
	body = "You accepted version " + doc.Version + " of the data processing agreement with " + lh.Entity +
		" for " + a.LegalName + ", on " + at.Format(dpaDateLayout) + " at " + at.Format(dpaTimeLayout) + " UTC.\n\n" +
		"Customer: " + a.LegalName + ", " + address + ", " + countryName(a.Country) + "\n" +
		"Accepted by: " + a.SignerName + ", " + a.SignerRole + " (" + a.AcceptedBy + ")\n" +
		"Agreement: " + doc.URL + "\n" +
		"Fingerprint of the text: " + doc.SHA256 + "\n\n" +
		"The record is in your account settings: " + recordURL + "\n" + dpaEmailPDFLine(pdfURL) + "\n" +
		"Questions: " + lh.PrivacyAddress
	return subject, body
}

// dpaEmailPDFLine is email.pdf_line and its line break, or nothing when
// there is no PDF to download.
func dpaEmailPDFLine(pdfURL string) string {
	if pdfURL == "" {
		return ""
	}
	return "Download it as a PDF: " + pdfURL + "\n"
}

// dpaForm is the acceptance form as typed.
type dpaForm struct {
	LegalName, Address, Country, SignerName, SignerRole string
}

// dpaCountry is one option of the country list.
type dpaCountry struct{ Code, Name string }

// dpaCountries is countryNames as options, sorted by name. A name's
// leading accented letter sorts with its base letter (Åland Islands with
// the As).
var dpaCountries = func() []dpaCountry {
	out := make([]dpaCountry, 0, len(countryNames))
	for code, name := range countryNames {
		out = append(out, dpaCountry{Code: code, Name: name})
	}
	fold := strings.NewReplacer("Å", "A")
	sort.Slice(out, func(i, j int) bool {
		a, b := fold.Replace(out[i].Name), fold.Replace(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].Code < out[j].Code
	})
	return out
}()

// dpaPane is page.DPA. State is "none" (a member, nothing in force),
// "form" (an owner, nothing in force), "inforce", or "changed" (the form
// again, after a refused acceptance of an older version or letterhead).
type dpaPane struct {
	State      string
	Doc        *LegalDocument
	Letterhead *Letterhead
	Live       *DPAAcceptance
	InForce    *LegalDocument
	Pending    *LegalDocument
	IsOwner    bool
	Errors     map[string]string
	Form       dpaForm

	// Body is Doc's stored agreement, re-checked canonical at render time.
	Body template.HTML
	// The rendered lines and links. Processor (dpa.record.processor) is
	// from Letterhead, the one the form binds; DocLink
	// (dpa.pane.pending_link) links Doc's page.
	AgreementHeading, ChangedText         string
	Processor, DocLink                    string
	InForceLine, PendingLine, PendingLink string
	ObjectLine, RecordURL                 string
	Countries                             []dpaCountry
}

// dpaPaneFor fills p.DPA for the account settings page. With no letterhead
// or no dpa document there is no pane. A failed read logs and leaves the
// pane out; it never fails the page.
func (s *Server) dpaPaneFor(ctx context.Context, p *page, acct *Account, role string) {
	lh, err := s.store.CurrentLetterhead(ctx)
	if err != nil {
		log.Printf("console: dpa pane %s: letterhead: %v", acct.Sqid, err)
		return
	}
	doc, err := s.store.NewestLegalDocument(ctx, "dpa")
	if err != nil {
		log.Printf("console: dpa pane %s: newest dpa: %v", acct.Sqid, err)
		return
	}
	if lh == nil || doc == nil {
		return
	}
	live, err := s.store.LiveDPA(ctx, acct.ID)
	if err != nil {
		log.Printf("console: dpa pane %s: live acceptance: %v", acct.Sqid, err)
		return
	}
	pane := &dpaPane{
		Doc: doc, Letterhead: lh, Live: live, IsOwner: role == RoleOwner,
		RecordURL: accountSettingsURL(acct.Sqid) + "/dpa",
	}
	switch {
	case live != nil:
		docs, err := s.store.LegalDocuments(ctx, "dpa")
		if err != nil {
			log.Printf("console: dpa pane %s: documents: %v", acct.Sqid, err)
			return
		}
		now := s.now()
		inForce := dpaInForce(*live, docs, nil, now)
		since := live.AcceptedAt
		if inForce.ID != live.DocumentID && inForce.EffectiveAt != nil && inForce.EffectiveAt.After(since) {
			since = *inForce.EffectiveAt
		}
		pane.State = "inforce"
		pane.InForce = &inForce
		pane.InForceLine = dpaInForceText(inForce.Version, live.LegalName, since, live.SignerName, live.SignerRole)
		if pending := dpaPending(*live, docs, nil, now); pending != nil && pending.EffectiveAt != nil {
			pane.Pending = pending
			pane.PendingLine = dpaPendingText(pending.Version, *pending.EffectiveAt, pending.Summary)
			pane.PendingLink = dpaPendingLinkText(pending.Version)
			pane.ObjectLine = dpaObjectText(lh.PrivacyAddress)
		}
	case role != RoleOwner:
		pane.State = "none"
	default:
		// The agreement is markup, shown as stored; it passed
		// canonicalAgreement when published and must pass it again here
		// before it is trusted as HTML. If it does not, the form is not
		// offered: an owner must not accept a text they cannot read.
		if err := canonicalAgreement([]byte(doc.Body)); err != nil {
			log.Printf("console: dpa pane %s: document %d is not canonical, not shown: %v", acct.Sqid, doc.ID, err)
			return
		}
		pane.State = "form"
		pane.Body = template.HTML(doc.Body) // canonicalAgreement just passed
		pane.AgreementHeading = dpaAgreementHeading(doc.Version)
		pane.Processor = dpaRecordProcessorText(lh)
		pane.DocLink = dpaPendingLinkText(doc.Version)
		pane.Countries = dpaCountries
	}
	p.DPA = pane
}

// dpaField is a form value trimmed and with control characters dropped (a
// line break kept only when lines is set), and its error message, if any. A
// single-line field also drops U+2028 and U+2029, where a renderer may break
// the line.
func dpaField(v string, max int, lines bool) (string, string) {
	v = strings.ToValidUTF8(strings.ReplaceAll(v, "\r\n", "\n"), "")
	v = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' && lines:
			return r
		case unicode.IsControl(r), dpaBidiControl(r), !lines && (r == '\u2028' || r == '\u2029'):
			return -1
		}
		return r
	}, v)
	if lines {
		// Trim each line, and drop the empty ones.
		var kept []string
		for _, l := range strings.Split(v, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				kept = append(kept, l)
			}
		}
		v = strings.Join(kept, "\n")
	}
	v = strings.TrimSpace(v)
	switch {
	case v == "":
		return v, dpaErrRequired
	case utf8.RuneCountInString(v) > max:
		return v, dpaTooLongText(max)
	}
	return v, ""
}

// dpaBidiControl is a character that reorders the text around it: an
// embedding, override or isolate.
func dpaBidiControl(r rune) bool {
	return (r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069')
}

// dpaReadForm reads the acceptance form, and the per-field errors.
func dpaReadForm(r *http.Request) (dpaForm, map[string]string) {
	errs := map[string]string{}
	var f dpaForm
	var msg string
	if f.LegalName, msg = dpaField(r.PostFormValue("legal_name"), dpaLegalNameMax, false); msg != "" {
		errs["legal_name"] = msg
	}
	if f.Address, msg = dpaField(r.PostFormValue("address"), dpaAddressMax, true); msg != "" {
		errs["address"] = msg
	}
	f.Country = strings.TrimSpace(r.PostFormValue("country"))
	if _, ok := countryNames[f.Country]; !ok {
		errs["country"] = dpaErrCountry
	}
	if f.SignerName, msg = dpaField(r.PostFormValue("signer_name"), dpaSignerNameMax, false); msg != "" {
		errs["signer_name"] = msg
	}
	if f.SignerRole, msg = dpaField(r.PostFormValue("signer_role"), dpaSignerRoleMax, false); msg != "" {
		errs["signer_role"] = msg
	}
	if len(errs) == 0 {
		errs = nil
	}
	return f, errs
}

// handleDPAAccept records an owner's acceptance of the DPA (spec §3.3).
// Gates: session, CSRF, owner (the byte-identical 404 for anyone else), the
// write limit, then the step-up last. Then the binding: the form's
// document, digest and letterhead must still be the newest dpa document and
// the current letterhead, or nothing is recorded and the pane is shown
// again with the newer text. The step-up replays this same POST through the
// router, so a version published while the owner confirmed is caught here
// too.
func (s *Server) handleDPAAccept(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.session(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, dpaFormMax)
	if !s.storeFormCSRF(w, r, raw) {
		return
	}
	_, _, acct, ok := s.owner(w, r)
	if !ok {
		return
	}
	if !s.allowWrite(Principal{Address: addr}, time.Now()) {
		s.renderMessage(w, r, http.StatusTooManyRequests, "Refused", dpaRateLimitText)
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}

	ctx := r.Context()
	settings := accountSettingsURL(acct.Sqid)
	fail := func(what string, err error) {
		log.Printf("console: dpa accept %s: %s: %v", acct.Sqid, what, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
	doc, err := s.store.NewestLegalDocument(ctx, "dpa")
	if err != nil {
		fail("newest dpa", err)
		return
	}
	lh, err := s.store.CurrentLetterhead(ctx)
	if err != nil {
		fail("letterhead", err)
		return
	}
	if doc == nil || lh == nil || canonicalAgreement([]byte(doc.Body)) != nil {
		// Nothing to accept: the page offers no form either (dpaPaneFor).
		http.Redirect(w, r, settings, http.StatusSeeOther)
		return
	}
	live, err := s.store.LiveDPA(ctx, acct.ID)
	if err != nil {
		fail("live acceptance", err)
		return
	}
	if live != nil {
		s.setFlash(w, "ok", dpaAlreadyText)
		http.Redirect(w, r, settings, http.StatusSeeOther)
		return
	}

	form, errs := dpaReadForm(r)
	docID, _ := strconv.ParseInt(r.PostFormValue("document_id"), 10, 64)
	lhID, _ := strconv.ParseInt(r.PostFormValue("letterhead_id"), 10, 64)
	if docID != doc.ID || r.PostFormValue("sha256") != doc.SHA256 || lhID != lh.ID {
		s.renderDPAForm(w, r, addr, raw, acct, http.StatusConflict, "changed", form, nil)
		return
	}
	if errs != nil {
		s.renderDPAForm(w, r, addr, raw, acct, http.StatusBadRequest, "form", form, errs)
		return
	}

	a := DPAAcceptance{
		AccountID: acct.ID, DocumentID: doc.ID, LetterheadID: lh.ID,
		LegalName: form.LegalName, Address: form.Address, Country: form.Country,
		SignerName: form.SignerName, SignerRole: form.SignerRole,
		AcceptedBy: addr, AcceptedIP: s.clientIP(r), AcceptedAt: s.now().UTC(),
	}
	if s.dpaAcceptHook != nil {
		s.dpaAcceptHook()
	}
	if _, err := s.store.AcceptDPA(ctx, a); err != nil {
		switch {
		case errors.Is(err, ErrDPAAlreadyInForce):
			// Another owner's acceptance landed after the check above.
			s.setFlash(w, "ok", dpaAlreadyText)
			http.Redirect(w, r, settings, http.StatusSeeOther)
		case errors.Is(err, ErrDPAAccountGone), errors.Is(err, ErrDPANotOwner):
			// The account was deleted, or this owner removed, since the
			// owner gate: the gate's own answer.
			http.NotFound(w, r)
		default:
			fail("record", err)
		}
		return
	}
	// The detail names the version only: the customer's details are in the
	// acceptance row and nowhere else.
	s.audit(acct, "", addr, "dpa.accept", "version "+doc.Version)

	// Both links are the console's own origin, never the request's Host.
	pdfURL := ""
	if s.cfg.PDFEngine != "" {
		pdfURL = s.cfg.Origin + dpaPDFURL(acct.Sqid)
	}
	subject, body := dpaAcceptEmail(doc, lh, a, s.cfg.Origin+settings+"/dpa", pdfURL)
	mctx, cancel := context.WithTimeout(ctx, dpaMailTimeout)
	defer cancel()
	if _, err := s.deliver(mctx, addr, subject, body, dpaMailKeymailShare); err != nil {
		// The acceptance stands; the record page has everything the email
		// would have said.
		log.Printf("console: dpa accept %s: confirmation to %s not delivered: %v", acct.Sqid, addr, err)
	}
	s.setFlash(w, "ok", dpaAcceptedOK)
	http.Redirect(w, r, settings, http.StatusSeeOther)
}

// accountSettingsPage builds the account settings page for a viewer the
// caller has already admitted with role. On false it has answered. The DPA
// accept POST (dpapane.go) renders it too, with its pane's form refused.
func (s *Server) accountSettingsPage(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, role string) (page, bool) {
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = "Account settings"
	p.ActiveNav = "settings"
	n, err := s.store.AppCount(acct.ID)
	if err != nil {
		s.renderMessage(w, r, http.StatusInternalServerError, "Error", "Could not read your apps. Please try again.")
		return p, false
	}
	p.HasApps = n > 0
	p.AccountStore = s.accountStorePane(r.Context(), acct)
	// The service-credential pane (svcpage.go), owners only — see page's
	// Services field for why a member gets no section rather than an empty
	// one.
	if role == RoleOwner {
		s.servicePane(&p, acct)
	}
	// The account's own Errors log level: the account's telemetry object,
	// the key the two account forms write, folded over the defaults. No app
	// layer is read (an empty app name would name apps/<sqid>//telemetry.json,
	// which nothing writes). A failed read is said rather than defaulted (see
	// ErrLevelUnread), and never fails the page. A bucketless console folds
	// the defaults, as telemetry.Resolve does.
	if s.cfg.Releases == nil {
		p.ErrLevelSetting = telemetry.Fold(telemetry.Settings{}, telemetry.Settings{})
	} else if st, _, err := telemetry.Read(r.Context(), s.cfg.Releases, telemetry.AccountKey(acct.Sqid)); err != nil {
		log.Printf("console: account telemetry %s: %v", acct.Sqid, err)
		p.ErrLevelUnread = true
	} else {
		p.ErrLevelSetting = telemetry.Fold(st, telemetry.Settings{})
	}
	// The analytics switch is the OTHER half of that same resolved object —
	// one settings file, one read — under the name its own section uses.
	p.AnalyticsSetting, p.AnalyticsUnread = p.ErrLevelSetting, p.ErrLevelUnread
	s.accountSubdomainPane(r.Context(), &p, acct)
	s.dpaPaneFor(r.Context(), &p, acct, role)
	return p, true
}

// renderDPAForm writes the account settings page with status and the pane
// in state ("form" with errs, or "changed"), the typed values kept and the
// newest text and letterhead bound.
func (s *Server) renderDPAForm(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, status int, state string, form dpaForm, errs map[string]string) {
	p, ok := s.accountSettingsPage(w, r, addr, raw, acct, RoleOwner)
	if !ok {
		return
	}
	if p.DPA == nil || (p.DPA.State != "form") {
		// Not offerable any more (a body that failed its check): the page
		// as it stands.
		s.render(w, status, "account_settings", p)
		return
	}
	p.DPA.State = state
	p.DPA.Form = form
	p.DPA.Errors = errs
	if state == "changed" {
		p.DPA.ChangedText = dpaChangedText
	}
	s.render(w, status, "account_settings", p)
}
