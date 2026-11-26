package console

// The guarded fetch of a published legal document and the check that its
// text is canonical. The operator publishes an agreement by URL; the console
// fetches a bare HTML fragment and refuses it unless every token is on the
// allow-list. Nothing is rewritten, so the stored bytes are exactly the
// fetched bytes and their SHA-256 identifies the text.
//
// Errors here are short and safe to show an operator. They never carry the
// URL or any of the body beyond a truncated token name.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

const (
	// legalFetchMax is the most of an agreement body read.
	legalFetchMax = 2 << 20
	// legalFetchTimeout is the whole exchange.
	legalFetchTimeout = 10 * time.Second
)

// newLegalHTTPClient is the client the console fetches legal documents with.
func newLegalHTTPClient() *http.Client {
	return newGuardedHTTPClient(refusedAddr, legalFetchTimeout)
}

// fetchLegalText GETs rawURL and returns its body. It refuses a non-https
// URL before dialling, a redirect or any status but 200, and a body over
// legalFetchMax. The client's own error names the URL, so it is reduced to a
// category here.
func fetchLegalText(ctx context.Context, c *http.Client, rawURL string) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" || u.Opaque != "" || u.Host == "" {
		return nil, errors.New("not https")
	}
	// Built from the parsed URL, so nothing is parsed twice and nothing past
	// the check above can fail. A nil ctx panics in WithContext: a caller's bug.
	req := (&http.Request{Method: http.MethodGet, URL: u, Header: http.Header{}}).WithContext(ctx)
	resp, err := c.Do(req)
	if err != nil {
		return nil, legalFetchErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, legalFetchMax+1))
	if err != nil {
		return nil, legalFetchErr(err)
	}
	if len(b) > legalFetchMax {
		return nil, errors.New("too large")
	}
	return b, nil
}

// legalFetchErr reduces a client or read error to a category.
func legalFetchErr(err error) error {
	var netErr net.Error
	switch {
	case errors.Is(err, errRefusedAddr):
		return errors.New("refused address")
	case errors.Is(err, context.Canceled):
		// The operator's request went away; nothing was wrong with the site.
		return errors.New("cancelled")
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return errors.New("timeout")
	}
	switch sendErrOf(err) {
	case "tls":
		return errors.New("tls failed")
	}
	return errors.New("connect failed")
}

// agreementElements are the elements an agreement fragment may use.
var agreementElements = map[string]bool{
	"section": true, "h2": true, "h3": true, "p": true, "ul": true, "ol": true,
	"li": true, "a": true, "strong": true, "em": true, "br": true,
}

// canonicalAgreement is nil when every token of b is on the allow-list:
// the elements above, text, and on a an href that starts with "/" (not "//")
// or "https://". A self-closing tag is allowed only for br. It returns an
// error naming the first token that is not, so nothing needs rewriting and
// the stored bytes are the fetched bytes.
func canonicalAgreement(b []byte) error {
	z := html.NewTokenizer(bytes.NewReader(b))
	var open []string
	seen := 0
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			if err := z.Err(); err != io.EOF {
				return errors.New("unreadable html")
			}
			// The tokenizer discards a tag the input ends inside; a browser
			// would complete it, so what rendered would not be what was checked.
			// A trailing "<" or "</" comes out as text, but the browser would
			// continue it into whatever markup follows the fragment.
			if seen < len(b) || bytes.HasSuffix(b, []byte("<")) || bytes.HasSuffix(b, []byte("</")) {
				return errors.New("unclosed tag")
			}
			if len(open) > 0 {
				return fmt.Errorf("unclosed <%s>", open[len(open)-1])
			}
			return nil
		}
		seen += len(z.Raw())
		switch tt {
		case html.TextToken:
		case html.CommentToken:
			return errors.New("comment")
		case html.DoctypeToken:
			return errors.New("doctype")
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			tok := z.Token()
			if !agreementElements[tok.Data] {
				return fmt.Errorf("element <%s>", shortToken(tok.Data))
			}
			if tok.Type == html.SelfClosingTagToken && tok.Data != "br" {
				return fmt.Errorf("self-closing <%s>", tok.Data)
			}
			for _, a := range tok.Attr {
				if tok.Data != "a" || a.Key != "href" {
					return fmt.Errorf("attribute %s on <%s>", shortToken(a.Key), tok.Data)
				}
				if !agreementHref(a.Val) {
					return fmt.Errorf("link %s", shortToken(a.Val))
				}
			}
			switch {
			case tok.Type == html.EndTagToken:
				// br is void: "</br>" is read as "<br>", so it is never balanced.
				if len(open) == 0 || open[len(open)-1] != tok.Data {
					return fmt.Errorf("unbalanced </%s>", tok.Data)
				}
				open = open[:len(open)-1]
			case tok.Type == html.StartTagToken && tok.Data != "br":
				open = append(open, tok.Data)
			}
		}
	}
}

// agreementHref is true for a path ("/x", not "//x") or an https URL. Any
// whitespace, control character, backslash or Unicode format character is refused: a browser strips
// or rewrites those, so "/\t/host" and "/\host" would read as "//host".
func agreementHref(v string) bool {
	for _, r := range v {
		if r <= ' ' || r == 0x7f || r == '\\' || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return (strings.HasPrefix(v, "/") && !strings.HasPrefix(v, "//")) || strings.HasPrefix(v, "https://")
}

// shortToken is s cut to a length safe to show, with anything unprintable
// replaced.
func shortToken(s string) string {
	const max = 24
	var sb strings.Builder
	n := 0
	for _, r := range s {
		if n == max {
			sb.WriteString("…")
			break
		}
		if r < ' ' || r == 0x7f || r == utf8.RuneError || unicode.Is(unicode.Cf, r) {
			r = '?'
		}
		sb.WriteRune(r)
		n++
	}
	return sb.String()
}
