package console

import (
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// The executed data processing agreement as a PDF (DPA and retention spec
// §3.8): GET /a/{sqid}/settings/dpa.pdf. Any member may download it. It
// carries the document and letterhead the acceptance itself names, never
// the current ones.

// dpaPDFFailedText is record.pdf_failed: the engine or the render failed.
const dpaPDFFailedText = "We couldn't make the PDF just now. Try again in a minute, or print this page instead."

// dpaPDFFilename is pdf.filename, the download's name. The version is free
// text an operator typed, so every character but a letter, digit, dot,
// hyphen or underscore becomes a hyphen: the name always fits a quoted
// Content-Disposition value.
func dpaPDFFilename(version string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			return r
		}
		return '-'
	}, version)
	return "data-processing-agreement-v" + safe + ".pdf"
}

// dpaPDFURL is the download's path for an account.
func dpaPDFURL(sqid string) string { return accountSettingsURL(sqid) + "/dpa.pdf" }

// newDPAPDFClient is the console's client for the PDF engine. The engine is
// internal, so no proxy, and a redirect is answered as it stands (a non-200,
// so an error in pdfFromHTML). pdfFromHTML sets the deadline.
func newDPAPDFClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	return &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// dpaPDFConsoleName is the console's name as the PDF's "in the {console}
// console" lines want it: the page chrome's name without a trailing
// " console", so the default "CARLOS console" does not read twice.
func (s *Server) dpaPDFConsoleName() string {
	return strings.TrimSuffix(s.brandName(), " console")
}

// handleDPAPDF answers the PDF. Gates, in order: membership (the
// byte-identical 404 for anyone else); an engine configured (else the
// plain 404, before any read); an acceptance in force (else the 404 the
// record page gives a member); the write limit, as a cost bound. A render or engine failure
// is the record page at 502 with record.pdf_failed, logged with the
// account and the error's category only.
func (s *Server) handleDPAPDF(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	// The feature is off: the plain 404 before any read, so a failing
	// read cannot answer 500 for a route that does not exist here.
	if s.cfg.PDFEngine == "" {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	live, doc, lh, err := s.dpaLiveRecord(ctx, acct.ID)
	if err != nil {
		log.Printf("console: dpa pdf %s: %v", acct.Sqid, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if live == nil {
		http.NotFound(w, r)
		return
	}
	if !s.allowWrite(Principal{Address: addr}, time.Now()) {
		s.renderMessage(w, r, http.StatusTooManyRequests, "Refused", dpaRateLimitText)
		return
	}
	failed := func(category string) {
		log.Printf("console: dpa pdf %s: %s", acct.Sqid, category)
		s.renderDPARecord(w, r, addr, raw, acct, role, http.StatusBadGateway, dpaPDFFailedText)
	}
	index, header, footer, err := renderDPAPDF(dpaPDFInput{
		Acceptance: *live, Doc: *doc, Letterhead: *lh, ConsoleName: s.dpaPDFConsoleName(),
	})
	if err != nil {
		// The error names the document and the check that failed; the
		// category is enough here.
		failed("render")
		return
	}
	pdf, err := pdfFromHTML(ctx, s.dpaPDFHTTP, s.cfg.PDFEngine, index, header, footer)
	if err != nil {
		// pdfFromHTML's errors are categories already.
		failed("pdf engine: " + err.Error())
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/pdf")
	h.Set("Content-Disposition", `attachment; filename="`+dpaPDFFilename(doc.Version)+`"`)
	h.Set("Content-Length", strconv.Itoa(len(pdf)))
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pdf)
}
