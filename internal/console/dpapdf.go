package console

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/url"
	"strconv"
	"strings"
)

// The executed data processing agreement as HTML on the operator's
// letterhead (DPA and retention spec §3.8), for the PDF engine's
// forms/chromium/convert/html: index.html is the document, header.html and
// footer.html are the page header and footer Chromium repeats on every page.
// All three are self-contained: no script, no stylesheet or font to fetch, and
// the logo, if any, is a data: URI image.

// dpaPDFInput is what the PDF shows: the acceptance and the document and
// letterhead it names, and the console's name.
type dpaPDFInput struct {
	Acceptance  DPAAcceptance
	Doc         LegalDocument
	Letterhead  Letterhead
	ConsoleName string
}

// dpaPDFTemplates are standalone documents, not the console's chrome. The
// console's own set parses them too (templates/*.html), harmlessly.
var dpaPDFTemplates = template.Must(template.New("dpa_pdf.html").ParseFS(tmplFS,
	"templates/dpa_pdf.html", "templates/dpa_pdf_header.html", "templates/dpa_pdf_footer.html"))

// dpaPDFLogoTypes are the logo types embedded; any other gives the wordmark.
var dpaPDFLogoTypes = map[string]bool{"image/png": true, "image/svg+xml": true}

// dpaPDFDateLayout and dpaPDFTimeLayout are pdf.exec.customer_line's {date}
// and {time}, in UTC.
const (
	dpaPDFDateLayout = "2 January 2006"
	dpaPDFTimeLayout = "15:04"
)

// dpaPDFView is what the three templates read.
type dpaPDFView struct {
	Base      string // the document site's root, for the body's relative links
	Version   string
	Processor string // dpa.record.processor (+ processor_vat)

	LegalName    string
	AddressLines []string
	Country      string
	Body         template.HTML // canonicalAgreement passed on these bytes

	Console, AcceptedBy, Date, Time string
	SignerName, SignerRole          string
	Signatory                       string
	URL, SHA256                     string
	RecordID                        string

	// The page header.
	LogoURL        template.URL // a data: URI, or empty for the wordmark
	Entity         string
	PrivacyAddress string

	// The page footer.
	Office, CompanyNumber, Footer string
}

// renderDPAPDF builds the PDF's index.html, header.html and footer.html. The
// agreement body goes in as markup only if canonicalAgreement passes on the
// exact stored bytes; otherwise it is an error and no HTML.
func renderDPAPDF(in dpaPDFInput) (index, header, footer []byte, err error) {
	if err := canonicalAgreement([]byte(in.Doc.Body)); err != nil {
		return nil, nil, nil, fmt.Errorf("dpa pdf: document %d is not canonical: %w", in.Doc.ID, err)
	}
	a, lh := in.Acceptance, in.Letterhead
	country := a.Country
	if n, ok := countryNames[country]; ok {
		country = n
	}
	v := dpaPDFView{
		Base:           dpaPDFBase(in.Doc.URL),
		Version:        in.Doc.Version,
		Processor:      dpaRecordProcessorText(&lh),
		LegalName:      a.LegalName,
		AddressLines:   dpaPDFAddressLines(a.Address),
		Country:        country,
		Body:           template.HTML(in.Doc.Body), // canonicalAgreement just passed
		Console:        in.ConsoleName,
		AcceptedBy:     a.AcceptedBy,
		Date:           a.AcceptedAt.UTC().Format(dpaPDFDateLayout),
		Time:           a.AcceptedAt.UTC().Format(dpaPDFTimeLayout),
		SignerName:     a.SignerName,
		SignerRole:     a.SignerRole,
		Signatory:      strings.TrimSuffix(lh.Signatory, "."), // the line adds its own full stop
		URL:            in.Doc.URL,
		SHA256:         in.Doc.SHA256,
		RecordID:       strconv.FormatInt(a.ID, 10),
		Entity:         lh.Entity,
		PrivacyAddress: lh.PrivacyAddress,
		Office:         lh.RegisteredOffice,
		CompanyNumber:  lh.CompanyNumber,
		Footer:         lh.Footer,
	}
	if len(lh.Logo) > 0 && dpaPDFLogoTypes[lh.LogoType] {
		// The type is from the allow-list and base64 has no character that
		// needs escaping, so the URI is exactly these bytes.
		v.LogoURL = template.URL("data:" + lh.LogoType + ";base64," + base64.StdEncoding.EncodeToString(lh.Logo))
	}
	out := make([][]byte, 3)
	for i, name := range []string{"dpa_pdf.html", "dpa_pdf_header.html", "dpa_pdf_footer.html"} {
		var b bytes.Buffer
		if err := dpaPDFTemplates.ExecuteTemplate(&b, name, v); err != nil {
			return nil, nil, nil, fmt.Errorf("dpa pdf: %s: %w", name, err)
		}
		out[i] = b.Bytes()
	}
	return out[0], out[1], out[2], nil
}

// dpaPDFBase is the root of the site the document was published on
// ("https://host/"), so a relative link in the body ("/terms/") resolves
// there rather than against the engine's file:// page. Empty, and no base
// element, unless the URL is https with a host.
func dpaPDFBase(docURL string) string {
	u, err := url.Parse(docURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return ""
	}
	return "https://" + u.Host + "/"
}

// dpaPDFAddressLines is the address's lines without the blank ones, so no
// empty line prints at either end or between.
func dpaPDFAddressLines(address string) []string {
	var lines []string
	for _, l := range strings.Split(strings.ReplaceAll(address, "\r\n", "\n"), "\n") {
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	return lines
}
