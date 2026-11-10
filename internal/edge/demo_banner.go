package edge

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"errors"
	stdhtml "html"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"
)

const demoBannerPrefixLimit = 64 << 10
const demoAssetPrefix = "/.carlos/demo/"

//go:embed demo_assets/banner.css
var demoBannerCSS string

// reportOrigin comes from edge configuration, never the request or app.
func demoBannerMarkup(host, reportOrigin, termsURL string, expiresAt int64) (string, error) {
	origin, err := url.Parse(reportOrigin)
	if err != nil || origin.Scheme != "https" || origin.Hostname() == "" || origin.User != nil || origin.Opaque != "" || origin.RawQuery != "" || origin.ForceQuery || origin.Fragment != "" || (origin.Path != "" && origin.Path != "/") || strings.ContainsAny(reportOrigin, "\\\r\n\t ") {
		return "", errors.New("DEMO-RESPONSE")
	}
	origin.Path = "/demo/report"
	origin.RawPath = ""
	origin.RawQuery = url.Values{"host": {host}}.Encode()
	summary := strings.TrimSuffix(demoUXCopy["BANNER-UX-01"], " {time}")
	details := demoUXCopy["BANNER-UX-05"]
	remaining := ""
	if expiresAt > 0 {
		seconds := int64(time.Until(time.Unix(expiresAt, 0)) / time.Second)
		remaining = ` <span class="carlos-demo-left">` + stdhtml.EscapeString(demoBannerCountdown(seconds)) + `</span>`
		details = strings.ReplaceAll(demoUXCopy["BANNER-UX-02"], "{date}", demoNoticeDate(expiresAt))
	}
	termsLink := ""
	if validDemoTermsURL(termsURL) {
		termsLink = ` <a class="carlos-demo-terms" href="` + stdhtml.EscapeString(termsURL) + `" target="_blank" rel="noopener noreferrer">` + stdhtml.EscapeString(demoUXCopy["BANNER-UX-07"]) + `</a>`
	}
	return `<link rel="stylesheet" href="/.carlos/demo/banner.css"><details id="carlos-demo-warning"><summary><svg viewBox="0 0 24 24" aria-hidden="true" focusable="false"><path d="M12 4 2.8 19.5h18.4z M12 10v4 M12 17v.01"/></svg><span class="carlos-demo-line">` + stdhtml.EscapeString(summary) + `</span>` + remaining + `<span class="carlos-demo-chevron" aria-hidden="true"></span></summary><div class="carlos-demo-more"><p>` + stdhtml.EscapeString(details) + `</p><p>` + stdhtml.EscapeString(demoUXCopy["BANNER-UX-03"]) + ` <a href="` + stdhtml.EscapeString(origin.String()) + `" target="_blank" rel="noopener noreferrer">` + stdhtml.EscapeString(demoUXCopy["BANNER-UX-04"]) + `</a>` + termsLink + `</p></div></details>`, nil
}

// demoBannerReader buffers only the prefix. Tokenization finds real body tags
// without reserializing app markup or mistaking script/comment text for tags.
func demoBannerReader(src io.Reader, host, reportOrigin, termsURL string, expiresAt int64) (io.Reader, error) {
	markup, err := demoBannerMarkup(host, reportOrigin, termsURL, expiresAt)
	if err != nil {
		return nil, err
	}
	var prefix bytes.Buffer
	z := html.NewTokenizer(io.TeeReader(io.LimitReader(src, demoBannerPrefixLimit), &prefix))
	offset, insert, doctype := 0, -1, 0
	leading := true
	for {
		kind := z.Next()
		raw := z.Raw()
		offset += len(raw)
		if kind == html.ErrorToken {
			if err := z.Err(); err != io.EOF {
				return nil, err
			}
			break
		}
		if kind == html.DoctypeToken && leading {
			doctype = offset
		}
		if kind != html.CommentToken && (kind != html.TextToken || len(bytes.TrimSpace(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))) != 0) {
			leading = false
		}
		if kind == html.StartTagToken || kind == html.SelfClosingTagToken {
			name, _ := z.TagName()
			if bytes.EqualFold(name, []byte("body")) {
				insert = offset
				break
			}
		}
	}
	if insert < 0 {
		insert = doctype
	}
	b := prefix.Bytes()
	return io.MultiReader(bytes.NewReader(b[:insert]), strings.NewReader(markup), bytes.NewReader(b[insert:]), src), nil
}

func injectDemoBanner(dst io.Writer, src io.Reader, host, reportOrigin, termsURL string, expiresAt int64) error {
	r, err := demoBannerReader(src, host, reportOrigin, termsURL, expiresAt)
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, r)
	return err
}

// serveDemoAsset is called only after demo identity and serving admission.
// Task 3 places it before app dispatch on the resident box. These fixed bytes
// are platform overhead and never advertise an app version.
func (e *Edge) serveDemoAsset(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != strings.TrimSuffix(demoAssetPrefix, "/") && !strings.HasPrefix(r.URL.Path, demoAssetPrefix) {
		return false
	}
	w = e.beginDemoResponse(w, r)
	clear(w.Header())
	css := demoBannerCSS
	if r.URL.Path == demoAssetPrefix+"moved.css" {
		css = demoMovedCSS
	} else if r.URL.Path != demoAssetPrefix+"banner.css" {
		serveDemoPlain(w, r, 404, "DEMO-GONE")
		return true
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		serveDemoPlain(w, r, 405, "DEMO-RESPONSE")
		return true
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(css)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, css)
	}
	return true
}

// Platform pages use the markup directly, outside the app transport. They
// must not pass through the app injector a second time.
func serveDemoHTML(w http.ResponseWriter, r *http.Request, status int, copyID, host, reportOrigin, termsURL string) {
	markup, err := demoBannerMarkup(host, reportOrigin, termsURL, 0)
	message, ok := demoCopy[copyID]
	if err != nil || !ok {
		serveDemoPlain(w, r, 503, "DEMO-UNAVAILABLE")
		return
	}
	w = new(Edge).beginDemoResponse(w, r)
	clear(w.Header())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if status == http.StatusServiceUnavailable {
		UnavailableHeader(w, "demo-unavailable-page", 2)
	} else {
		w.WriteHeader(status)
	}
	if r.Method != http.MethodHead && status != 204 && status != 205 && status != 304 {
		_, _ = io.WriteString(w, `<!doctype html><html><head><meta name="viewport" content="width=device-width, initial-scale=1"></head><body>`+markup+`<main><p>`+stdhtml.EscapeString(message)+`</p></main></body></html>`)
	}
}

// demoBannerTransport belongs on the resident app proxy, before response
// policy, final compression and byte accounting. It produces identity HTML;
// the final compressor negotiates the browser's encoding. It grants no
// serving authority and is not installed until Tasks 3/4 supply admission.
type demoBannerTransport struct {
	base                         http.RoundTripper
	host, reportOrigin, termsURL string
	expiresAt                    int64
}

func (t demoBannerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	req := r.Clone(r.Context())
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if r.Method == http.MethodHead || resp.StatusCode == 204 || resp.StatusCode == 205 {
		return resp, nil
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	// A 304 commonly omits Content-Type. Fetch its full representation so an
	// earlier, unprotected HTML document cannot satisfy this navigation.
	partial := (mt == "text/html" && (resp.StatusCode == 206 || resp.Header.Get("Content-Range") != "" || resp.StatusCode == 304)) || (mt == "" && (resp.StatusCode == 304 || resp.StatusCode == 206 || resp.Header.Get("Content-Range") != ""))
	if partial {
		if r.Method != http.MethodGet {
			return demoBannerRefusal(resp), nil
		}
		_ = resp.Body.Close()
		req = req.Clone(req.Context())
		if r.Body != nil && r.Body != http.NoBody {
			if r.GetBody == nil {
				return demoBannerRefusal(resp), nil
			}
			req.Body, err = r.GetBody()
			if err != nil {
				return demoBannerRefusal(resp), nil
			}
		}
		for key := range req.Header {
			switch strings.ToLower(key) {
			case "range", "if-range", "if-match", "if-none-match", "if-modified-since", "if-unmodified-since":
				delete(req.Header, key)
			}
		}
		resp, err = t.base.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode == 206 || resp.StatusCode == 304 || resp.Header.Get("Content-Range") != "" || strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "multipart/byteranges") {
			return demoBannerRefusal(resp), nil
		}
	}
	if err := transformDemoHTMLResponse(resp, t.host, t.reportOrigin, t.termsURL, t.expiresAt); err != nil {
		return demoBannerRefusal(resp), nil
	}
	return resp, nil
}

func demoBannerRefusal(resp *http.Response) *http.Response {
	if resp.Request != nil {
		demoPlatformResponse(resp.Request)
	}
	_ = resp.Body.Close()
	resp.StatusCode = http.StatusBadGateway
	resp.Status = "502 Bad Gateway"
	resp.Header = make(http.Header)
	demoPlainHeaders(resp.Header, "DEMO-RESPONSE")
	host := ""
	if resp.Request != nil {
		host = resp.Request.Host
	}
	_ = sanitizeDemoHeaders(resp.Header, host)
	resp.Trailer = nil
	body := demoCopy["DEMO-RESPONSE"] + "\n"
	resp.Body = io.NopCloser(strings.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.TransferEncoding = nil
	return resp
}

func transformDemoHTMLResponse(resp *http.Response, host, reportOrigin, termsURL string, expiresAt int64) error {
	if resp.StatusCode == 204 || resp.StatusCode == 205 || resp.StatusCode == 304 {
		return nil
	}
	types := resp.Header.Values("Content-Type")
	if len(types) > 1 {
		return errors.New("DEMO-RESPONSE")
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		// With no media type browsers can sniff an HTML document. Pin the
		// detected type and transform it by the same rules as declared HTML.
		encoding := strings.TrimSpace(resp.Header.Get("Content-Encoding"))
		if encoding != "" && !strings.EqualFold(encoding, "identity") {
			return errors.New("DEMO-RESPONSE")
		}
		prefix, readErr := io.ReadAll(io.LimitReader(resp.Body, 512))
		if readErr != nil {
			return readErr
		}
		ct = http.DetectContentType(prefix)
		resp.Header.Set("Content-Type", ct)
		resp.Body = &demoHTMLBody{Reader: io.MultiReader(bytes.NewReader(prefix), resp.Body), Closer: resp.Body}
	}

	mt, params, err := mime.ParseMediaType(ct)
	if err != nil && ct != "" {
		return errors.New("DEMO-RESPONSE")
	}
	if mt != "text/html" {
		if demoPassiveMediaType(mt) {
			return nil
		}
		return errors.New("DEMO-RESPONSE")
	}
	if charset := params["charset"]; charset != "" && !strings.EqualFold(charset, "utf-8") {
		return errors.New("DEMO-RESPONSE")
	}
	var reader io.Reader = resp.Body
	encoding := strings.ToLower(strings.TrimSpace(strings.Join(resp.Header.Values("Content-Encoding"), ",")))
	switch encoding {
	case "", "identity":
	case "gzip":
		decoded, err := gzip.NewReader(resp.Body)
		if err != nil {
			return err
		}
		reader = decoded
	default:
		return errors.New("DEMO-RESPONSE")
	}
	reader, err = demoBannerReader(reader, host, reportOrigin, termsURL, expiresAt)
	if err != nil {
		return err
	}
	resp.Body = &demoHTMLBody{Reader: reader, Closer: resp.Body}
	for key := range resp.Header {
		switch strings.ToLower(key) {
		case "content-encoding", "content-length", "etag", "last-modified", "digest", "content-md5", "content-digest", "repr-digest", "accept-ranges", "content-range", "trailer":
			delete(resp.Header, key)
		default:
			if strings.HasPrefix(strings.ToLower(key), "trailer:") {
				delete(resp.Header, key)
			}
		}
	}
	resp.Header.Set("Content-Type", "text/html; charset=utf-8")
	resp.ContentLength = -1
	resp.Trailer = nil
	resp.TransferEncoding = nil
	return nil
}

type demoHTMLBody struct {
	io.Reader
	io.Closer
}

// Unknown types fail closed: only these non-document representations pass.
func demoPassiveMediaType(mt string) bool {
	if strings.HasSuffix(mt, "+xml") {
		return false
	}
	switch mt {
	case "text/plain", "text/css", "text/javascript", "application/javascript", "application/x-javascript", "text/event-stream", "application/json", "text/json", "application/octet-stream", "application/wasm", "multipart/byteranges", "application/font-woff", "application/vnd.ms-fontobject", "application/x-font-ttf", "application/x-font-opentype":
		return true
	}
	return strings.HasSuffix(mt, "+json") || strings.HasPrefix(mt, "image/") || strings.HasPrefix(mt, "font/") || strings.HasPrefix(mt, "audio/") || strings.HasPrefix(mt, "video/")
}

func demoNoticeDate(expiresAt int64) string {
	return time.Unix(expiresAt, 0).UTC().Format("Mon 2 Jan at 15:04 MST")
}

func validDemoTermsURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Opaque == "" && !strings.Contains(raw, "\\") && strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}

func demoTermsURLFromEnv(getenv func(string) string) string {
	raw := getenv("CARLOS_DEMO_TERMS_URL")
	if raw == "" || validDemoTermsURL(raw) {
		return raw
	}
	log.Print("edge: invalid CARLOS_DEMO_TERMS_URL; ignoring")
	return ""
}
