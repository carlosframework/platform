package console

import (
	"errors"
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
	fail := func(what string, err error) {
		log.Printf("console: dpa record %s: %s: %v", acct.Sqid, what, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
	}
	live, err := s.store.LiveDPA(r.Context(), acct.ID)
	if err != nil {
		fail("live acceptance", err)
		return
	}
	v := &dpaRecordView{SettingsURL: accountSettingsURL(acct.Sqid)}
	if live == nil {
		if role != RoleOwner {
			http.NotFound(w, r)
			return
		}
	} else {
		doc, err := s.store.LegalDocument(r.Context(), live.DocumentID)
		if err != nil {
			fail("document", err)
			return
		}
		lh, err := s.store.LetterheadByID(r.Context(), live.LetterheadID)
		if err != nil {
			fail("letterhead", err)
			return
		}
		docs, err := s.store.LegalDocuments(r.Context(), "dpa")
		if err != nil {
			fail("documents", err)
			return
		}
		if doc == nil || lh == nil {
			fail("acceptance references", errDPARecordMissing)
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
	}
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = "Data processing agreement"
	p.ActiveNav = "settings"
	p.DPARecord = v
	s.render(w, http.StatusOK, "dpa_record", p)
}

// errDPARecordMissing: an acceptance names a document or letterhead that is gone.
var errDPARecordMissing = errors.New("the acceptance names a document or letterhead that does not exist")
