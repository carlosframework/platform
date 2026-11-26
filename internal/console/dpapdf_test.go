package console

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

// dpaPDFTestBody is a canonical agreement fragment, as publishing stores it.
const dpaPDFTestBody = `<section>
<h2>Who this is between</h2>
<p>It is between Team Tito Limited and the customer named when the agreement was accepted. It is part of our <a href="https://carloku.com/terms/">terms</a>.</p>
</section>`

func dpaPDFTestInput() dpaPDFInput {
	return dpaPDFInput{
		Acceptance: DPAAcceptance{
			ID: 42, AccountID: 7, DocumentID: 3, LetterheadID: 5,
			LegalName: "Shop Limited", Address: "1 Example Street\nDublin", Country: "IE",
			SignerName: "Ada Lovelace", SignerRole: "Director",
			AcceptedBy: "you@example.com", AcceptedIP: "192.0.2.1",
			AcceptedAt: time.Date(2026, 11, 26, 10, 14, 59, 0, time.UTC),
		},
		Doc: LegalDocument{
			ID: 3, Kind: "dpa", Version: "1", URL: "https://carloku.com/dpa/1/",
			BodyURL: "https://carloku.com/dpa/1/agreement.html", Body: dpaPDFTestBody,
			SHA256: "3f2a9c1e5b7d4a8f0e6c2b9d1a7f3e5c8b4d0a6e2f9c7b1d5a3e8f0c6b2d9a4e",
		},
		Letterhead: Letterhead{
			ID: 5, Entity: "Team Tito Limited",
			RegisteredOffice: "27 Frederick Street South, Dublin D02 T254, Ireland",
			CompanyNumber:    "566334", VATNumber: "IE3384527RH",
			Signatory:      "For and on behalf of Team Tito Limited",
			PrivacyAddress: "privacy@carloku.com",
			Footer:         "Carloku is run by Team Tito Limited.",
		},
		ConsoleName: "Carloku",
	}
}

func renderDPAPDFAll(t *testing.T, in dpaPDFInput) (index, header, footer string) {
	t.Helper()
	i, h, f, err := renderDPAPDF(in)
	if err != nil {
		t.Fatal(err)
	}
	return string(i), string(h), string(f)
}

func TestDPAPDFHTMLHasEveryPart(t *testing.T) {
	in := dpaPDFTestInput()
	index, header, footer := renderDPAPDFAll(t, in)
	all := index + header + footer
	for _, want := range []string{
		"Team Tito Limited",
		"27 Frederick Street South, Dublin D02 T254, Ireland",
		"566334",
		"IE3384527RH",
		"Carloku is run by Team Tito Limited.",
		"Version 1",
		"Shop Limited",
		"1 Example Street",
		"Dublin",
		"Ireland",
		"Ada Lovelace",
		"Director",
		"you@example.com",
		"26 November 2026",
		"10:14",
		"https://carloku.com/dpa/1/",
		in.Doc.SHA256,
		"Record 42",
		"It is between Team Tito Limited and the customer named when the agreement was accepted.",
		"For and on behalf of Team Tito Limited",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("the PDF's HTML is missing %q", want)
		}
	}
	// The letterhead sits in the page header and the office in the page
	// footer, which Chromium repeats on every page.
	if !strings.Contains(header, "Team Tito Limited") {
		t.Errorf("header has no entity:\n%s", header)
	}
	for _, want := range []string{"27 Frederick Street South", "Company number 566334", "Carloku is run by Team Tito Limited.", "Version 1"} {
		if !strings.Contains(footer, want) {
			t.Errorf("footer is missing %q:\n%s", want, footer)
		}
	}
	// The VAT number is in the Processor party line, not the footer.
	if strings.Contains(footer, "VAT") {
		t.Errorf("footer carries the VAT number:\n%s", footer)
	}
	if parties := dpaPDFParties(t, index); !strings.Contains(parties, "VAT number IE3384527RH.") {
		t.Errorf("the parties block has no VAT number:\n%s", parties)
	}
	// The agreement is placed as markup, links and all.
	if !strings.Contains(index, `<a href="https://carloku.com/terms/">terms</a>`) {
		t.Errorf("the agreement body is not placed as markup:\n%s", index)
	}

	// No VAT number: none in the footer or the parties.
	in.Letterhead.VATNumber = ""
	index, _, footer = renderDPAPDFAll(t, in)
	if strings.Contains(index+footer, "VAT") {
		t.Error("a letterhead with no VAT number still prints one")
	}
}

func TestDPAPDFCopy(t *testing.T) {
	index, _, footer := renderDPAPDFAll(t, dpaPDFTestInput())
	for _, want := range []string{
		// PDF-C02
		"Version 1",
		// PDF-C07
		"Accepted electronically in the Carloku console by you@example.com, on 26 November 2026 at 10:14 UTC.",
		// PDF-C08
		"For the customer: Ada Lovelace, Director, Shop Limited.",
		// PDF-C09
		"For the processor: For and on behalf of Team Tito Limited. The agreement was formed when the customer accepted it.",
		// PDF-C10
		"Agreement text: https://carloku.com/dpa/1/",
		// PDF-C11
		"Fingerprint of the text (SHA-256): <code>3f2a9c1e5b7d4a8f0e6c2b9d1a7f3e5c8b4d0a6e2f9c7b1d5a3e8f0c6b2d9a4e</code>",
		// PDF-C13
		"Record 42 in the Carloku console.",
		// DPA-C36 and DPA-C37, the processor in the parties block.
		"Team Tito Limited, 27 Frederick Street South, Dublin D02 T254, Ireland. Company number 566334. VAT number IE3384527RH.",
	} {
		if !strings.Contains(index, want) {
			t.Errorf("index.html is missing %q", want)
		}
	}
	// PDF-C14, with Chromium's page counters as the values.
	if want := `Page <span class="pageNumber"></span> of <span class="totalPages"></span>`; !strings.Contains(footer, want) {
		t.Errorf("footer.html is missing %q:\n%s", want, footer)
	}
	// PDF-C15, the download's filename. A version is free text, so anything
	// but a letter, digit, dot, hyphen or underscore becomes a hyphen: the
	// name always fits a quoted header value.
	for version, filled := range map[string]string{
		"1":           "1",
		"2026-11.b_2": "2026-11.b_2",
		`2 "beta"/x`:  "2--beta--x",
		"é\r\n":       "---",
	} {
		if got, want := dpaPDFFilename(version), dpaPDFDeck(t, "PDF-C15", "version", filled); got != want {
			t.Errorf("dpaPDFFilename(%q) = %q, want %q", version, got, want)
		}
	}
}

func TestDPAPDFHTMLEscapes(t *testing.T) {
	in := dpaPDFTestInput()
	in.Acceptance.LegalName = "Shop <b>Limited</b>"
	in.Acceptance.Address = "1 Example Street\r\nDublin <i>2</i>"
	index, _, _ := renderDPAPDFAll(t, in)
	if strings.Contains(index, "<b>Limited</b>") || !strings.Contains(index, "Shop &lt;b&gt;Limited&lt;/b&gt;") {
		t.Errorf("the legal name is not escaped:\n%s", index)
	}
	if !strings.Contains(index, "1 Example Street<br>Dublin &lt;i&gt;2&lt;/i&gt;") {
		t.Errorf("a two-line address is not two escaped lines:\n%s", index)
	}
}

func TestDPAPDFLogoIsDataURIImage(t *testing.T) {
	for _, tc := range []struct {
		name, typ string
		logo      []byte
	}{
		// Bytes whose base64 has "+" and "/", which the attribute must keep.
		{"png", "image/png", []byte("\x89PNG\r\n\x1a\n\xfb\xef\xff\xfe")},
		{"svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink"><rect width="10" height="10"/></svg>`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := dpaPDFTestInput()
			in.Letterhead.Logo, in.Letterhead.LogoType = tc.logo, tc.typ
			index, header, footer := renderDPAPDFAll(t, in)
			want := "data:" + tc.typ + ";base64," + base64.StdEncoding.EncodeToString(tc.logo)
			if got := dpaPDFSrcs(t, header); len(got) != 1 || got[0] != "img "+want {
				t.Errorf("header's sources are %q, want only the %s data URI image", got, tc.typ)
			}
			if got := dpaPDFSrcs(t, index+footer); len(got) != 0 {
				t.Errorf("index and footer have sources %q, want none", got)
			}
			all := index + header + footer
			for _, bad := range []string{"<svg", "xlink"} {
				if strings.Contains(all, bad) {
					t.Errorf("the output carries %q", bad)
				}
			}
			// The entity name stays visible beside the logo.
			if !strings.Contains(header, `class="wordmark"`) {
				t.Errorf("a logo is shown without the entity name beside it:\n%s", header)
			}
		})
	}
	t.Run("no logo", func(t *testing.T) {
		_, header, _ := renderDPAPDFAll(t, dpaPDFTestInput())
		if strings.Contains(header, "<img") {
			t.Errorf("no logo, yet an image:\n%s", header)
		}
		if !strings.Contains(header, `class="wordmark"`) || !strings.Contains(header, ">Team Tito Limited</") {
			t.Errorf("no logo should give the entity as a wordmark:\n%s", header)
		}
	})
	t.Run("other type", func(t *testing.T) {
		in := dpaPDFTestInput()
		in.Letterhead.Logo, in.Letterhead.LogoType = []byte("GIF89a"), "image/gif"
		_, header, _ := renderDPAPDFAll(t, in)
		if strings.Contains(header, "<img") || !strings.Contains(header, `class="wordmark"`) {
			t.Errorf("a logo of another type should give the wordmark:\n%s", header)
		}
	})
}

func TestDPAPDFNoExternalResources(t *testing.T) {
	in := dpaPDFTestInput()
	in.Letterhead.Logo, in.Letterhead.LogoType = []byte("\x89PNG\r\n\x1a\n"), "image/png"
	index, header, footer := renderDPAPDFAll(t, in)
	for name, out := range map[string]string{"index.html": index, "header.html": header, "footer.html": footer} {
		lower := strings.ToLower(out)
		for _, bad := range []string{`src="http`, `src="//`, "<link", "<script", "@import", "url(", "@font-face"} {
			if strings.Contains(lower, bad) {
				t.Errorf("%s carries %q", name, bad)
			}
		}
		if !strings.HasPrefix(out, "<!doctype html>") {
			t.Errorf("%s is not a whole HTML document", name)
		}
	}
	// Chromium's header and footer templates need inline styles and an
	// explicit font size.
	for name, out := range map[string]string{"header.html": header, "footer.html": footer} {
		if strings.Contains(out, "<style") || !strings.Contains(out, "font-size:") {
			t.Errorf("%s should carry inline styles with a font size:\n%s", name, out)
		}
	}
}

func TestDPAPDFRefusesNonCanonicalBody(t *testing.T) {
	for _, body := range []string{
		`<p>Hello</p><script>alert(1)</script>`,
		`<p>Hello <img src="https://example.com/x.png"></p>`,
		`<p>Unclosed`,
		`<p onclick="x()">Hi</p>`,
	} {
		in := dpaPDFTestInput()
		in.Doc.Body = body
		index, header, footer, err := renderDPAPDF(in)
		if err == nil {
			t.Errorf("body %q: no error", body)
		}
		if index != nil || header != nil || footer != nil {
			t.Errorf("body %q: HTML returned with the error", body)
		}
	}
}

// dpaPDFSrcs is every src attribute in doc as "element value", the value as
// a browser reads it (entities decoded).
func dpaPDFSrcs(t *testing.T, doc string) []string {
	t.Helper()
	var out []string
	z := html.NewTokenizer(strings.NewReader(doc))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return out
		case html.StartTagToken, html.SelfClosingTagToken:
			tok := z.Token()
			for _, a := range tok.Attr {
				if a.Key == "src" {
					out = append(out, tok.Data+" "+a.Val)
				}
			}
		}
	}
}

// dpaPDFParties is index.html's parties block.
func dpaPDFParties(t *testing.T, index string) string {
	t.Helper()
	_, rest, ok := strings.Cut(index, `<div class="parties">`)
	parties, _, ok2 := strings.Cut(rest, "</div>")
	if !ok || !ok2 {
		t.Fatalf("index.html has no parties block:\n%s", index)
	}
	return parties
}

// dpaPDFText is doc's visible text: its text nodes, not attribute values,
// each trimmed, joined by "|".
func dpaPDFText(doc string) string {
	var out []string
	z := html.NewTokenizer(strings.NewReader(doc))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return strings.Join(out, "|")
		case html.TextToken:
			if t := strings.TrimSpace(string(z.Text())); t != "" {
				out = append(out, t)
			}
		}
	}
}

// The header shows the entity name as text, with a logo or without one.
func TestDPAPDFHeaderShowsEntity(t *testing.T) {
	for _, tc := range []struct {
		name, typ string
		logo      []byte
	}{
		{"no logo", "", nil},
		{"png", "image/png", []byte("\x89PNG\r\n\x1a\n")},
		{"svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := dpaPDFTestInput()
			in.Letterhead.Logo, in.Letterhead.LogoType = tc.logo, tc.typ
			_, header, _, err := renderDPAPDF(in)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := dpaPDFText(string(header)), "Team Tito Limited|privacy@carloku.com"; got != want {
				t.Errorf("header text is %q, want %q", got, want)
			}
		})
	}
}

// Relative links in the agreement resolve to the site that published it,
// not to the engine's file:// page.
func TestDPAPDFBaseIsTheDocumentSite(t *testing.T) {
	for _, tc := range []struct{ url, want string }{
		{"https://example.com/dpa/1/", `<base href="https://example.com/">`},
		{"https://example.com:8443/dpa/1/?x=1#y", `<base href="https://example.com:8443/">`},
		{"http://example.com/dpa/1/", ""},
		{"https:///dpa/1/", ""},
		{"/dpa/1/", ""},
		{"::not a url", ""},
	} {
		in := dpaPDFTestInput()
		in.Doc.URL = tc.url
		in.Doc.Body = `<p>See our <a href="/terms/">terms</a>.</p>`
		index, _, _ := renderDPAPDFAll(t, in)
		if !strings.Contains(index, `<a href="/terms/">terms</a>`) {
			t.Errorf("%s: the relative link is not kept as written:\n%s", tc.url, index)
		}
		if tc.want == "" {
			if strings.Contains(index, "<base") {
				t.Errorf("%s: a base element, want none:\n%s", tc.url, index)
			}
			continue
		}
		if n := strings.Count(index, "<base"); n != 1 || !strings.Contains(index, tc.want) {
			t.Errorf("%s: want exactly %s:\n%s", tc.url, tc.want, index)
		}
	}
}

// Blank lines in the address, at either end or between, print nothing.
func TestDPAPDFAddressDropsBlankLines(t *testing.T) {
	in := dpaPDFTestInput()
	in.Acceptance.Address = "\n  \r\n1 Example Street\n\n \t \nDublin\r\n\n"
	index, _, _ := renderDPAPDFAll(t, in)
	if got, want := dpaPDFParties(t, index), "<span>Shop Limited<br>1 Example Street<br>Dublin<br>Ireland</span>"; !strings.Contains(got, want) {
		t.Errorf("customer is not %s:\n%s", want, got)
	}
}
