package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
)

// The record page for an account's data processing agreement (DPA and
// retention spec §3.3): GET /a/{sqid}/settings/dpa. Any member may read
// it. It shows the acceptance in force with the document and letterhead
// the acceptance itself names, never the current ones.

// dpaRecordView is what templates/dpa_record.html shows. With Live false
// it is the owner's "none yet" page and the rest is empty.
type dpaRecordView struct {
	Live         bool // false: the owner's "none yet" page
	LegalName    string
	AddressLines []string
	Country      string
	AcceptedBy   string
	When         string
	Version      string
	VersionURL   string
	VersionShow  string
	InForce      string
	Digest       string
	DigestShort  string
	Processor    string
	SettingsURL  string
	PDFURL       string // the download, when an engine is configured
	PDFFailed    bool   // the download just failed: print is the main button
}

// dpaRecordWhenLayout is dpa.record.row.when's value format.
const dpaRecordWhenLayout = "2 January 2006 at 15:04 UTC"

// dpaRecordProcessorText is dpa.record.processor, then dpa.record.processor_vat
// when the letterhead has a VAT number.
func dpaRecordProcessorText(lh *Letterhead) string {
	t := lh.Entity + ", " + lh.RegisteredOffice + ". Company number " + lh.CompanyNumber + "."
	if lh.VATNumber != "" {
		t += " VAT number " + lh.VATNumber + "."
	}
	return t
}

// dpaShortDigest is a digest as first 4, an ellipsis and last 4.
func dpaShortDigest(d string) string {
	r := []rune(d)
	if len(r) <= 9 {
		return d
	}
	return string(r[:4]) + "…" + string(r[len(r)-4:])
}

// dpaURLNoScheme is a page URL as shown: without its scheme.
func dpaURLNoScheme(u string) string {
	for _, p := range []string{"https://", "http://"} {
		if strings.HasPrefix(u, p) {
			return u[len(p):]
		}
	}
	return u
}

func (s *Server) handleDPARecord(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	s.renderDPARecord(w, r, addr, raw, acct, role, http.StatusOK, "")
}

// dpaLiveRecord is the account's acceptance in force and the document and
// letterhead it names; all nil when none is in force. A gone document or
// letterhead is an error.
func (s *Server) dpaLiveRecord(ctx context.Context, accountID int64) (*DPAAcceptance, *LegalDocument, *Letterhead, error) {
	live, err := s.store.LiveDPA(ctx, accountID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("live acceptance: %w", err)
	}
	if live == nil {
		return nil, nil, nil, nil
	}
	doc, err := s.store.LegalDocument(ctx, live.DocumentID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("document: %w", err)
	}
	lh, err := s.store.LetterheadByID(ctx, live.LetterheadID)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("letterhead: %w", err)
	}
	if doc == nil || lh == nil {
		return nil, nil, nil, fmt.Errorf("acceptance references: %w", errDPARecordMissing)
	}
	return live, doc, lh, nil
}

// renderDPARecord renders the record page for a viewer the caller has
// admitted as a member, with status. failed, when set, is a banner: the
// PDF download (dpapdfroute.go) answers its failure with this page.
func (s *Server) renderDPARecord(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, role string, status int, failed string) {
	fail := func(err error) {
		log.Printf("console: dpa record %s: %v", acct.Sqid, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
	live, doc, lh, err := s.dpaLiveRecord(r.Context(), acct.ID)
	if err != nil {
		fail(err)
		return
	}
	v := &dpaRecordView{SettingsURL: accountSettingsURL(acct.Sqid)}
	if live == nil {
		if role != RoleOwner {
			http.NotFound(w, r)
			return
		}
	} else {
		docs, err := s.store.LegalDocuments(r.Context(), "dpa")
		if err != nil {
			fail(fmt.Errorf("documents: %w", err))
			return
		}
		inForce := dpaInForce(*live, docs, nil, s.now())
		if inForce.Version == "" {
			inForce.Version = doc.Version
		}
		country := live.Country
		if n, ok := countryNames[country]; ok {
			country = n
		}
		v.Live = true
		v.LegalName = live.LegalName
		v.AddressLines = strings.Split(strings.ReplaceAll(live.Address, "\r\n", "\n"), "\n")
		v.Country = country
		v.AcceptedBy = live.SignerName + ", " + live.SignerRole + " (" + live.AcceptedBy + ")"
		v.When = live.AcceptedAt.UTC().Format(dpaRecordWhenLayout)
		v.Version, v.VersionURL, v.VersionShow = doc.Version, doc.URL, dpaURLNoScheme(doc.URL)
		v.InForce = inForce.Version
		v.Digest, v.DigestShort = doc.SHA256, dpaShortDigest(doc.SHA256)
		v.Processor = dpaRecordProcessorText(lh)
		if s.cfg.PDFEngine != "" {
			v.PDFURL = dpaPDFURL(acct.Sqid)
		}
	}
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = "Data processing agreement"
	p.ActiveNav = "settings"
	p.DPARecord = v
	if failed != "" {
		p.FlashErr = failed
		v.PDFFailed = true
	}
	s.render(w, status, "dpa_record", p)
}

// errDPARecordMissing: an acceptance names a document or letterhead that is gone.
var errDPARecordMissing = errors.New("the acceptance names a document or letterhead that does not exist")
