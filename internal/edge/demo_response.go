package edge

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/http/httpguts"
)

func demoCSP() string {
	return "default-src 'none'; form-action 'self'; connect-src 'self'; img-src 'self'; script-src 'self'; script-src-attr 'none'; style-src 'self' 'unsafe-inline'; font-src 'self'; media-src 'self'; object-src 'none'; base-uri 'none'; worker-src 'none'; manifest-src 'none'; frame-ancestors 'none'"
}

// rewriteDemoCookies keeps each field separate, including Expires commas.
// Validate before forwarding raw attributes: net/http's parser alone accepts
// malformed attributes in Unparsed and permits comma-coalesced cookie values.
func rewriteDemoCookies(h http.Header) error {
	var cookies []string
	for key, values := range h {
		if strings.EqualFold(key, "Set-Cookie") {
			cookies = append(cookies, values...)
			delete(h, key)
		}
	}
	for _, raw := range cookies {
		if !demoCookieASCII(raw) {
			continue
		}
		parts := strings.Split(raw, ";")
		kept := parts[:1]
		valid := true
		for _, part := range parts[1:] {
			name, _, _ := strings.Cut(strings.TrimSpace(part), "=")
			name = strings.TrimSpace(name)
			if strings.EqualFold(name, "Domain") {
				continue
			}
			if strings.TrimSpace(part) != "" && !httpguts.ValidHeaderFieldName(name) {
				valid = false
				break
			}
			kept = append(kept, part)
		}
		if !valid {
			continue
		}
		line := strings.Join(kept, ";")
		cookie, err := http.ParseSetCookie(line)
		if err != nil || cookie.Valid() != nil || strings.ContainsAny(cookie.Value, ", ") {
			continue
		}
		for _, attr := range cookie.Unparsed {
			name, _, _ := strings.Cut(attr, "=")
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "expires", "max-age", "path", "secure", "httponly", "samesite", "partitioned":
				valid = false
			}
		}
		if valid {
			h.Add("Set-Cookie", line)
		}
	}
	return nil
}

func demoCookieASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] >= 0x7f {
			return false
		}
	}
	return true
}

// demoReferrerPolicy sends no referrer to any other origin, but keeps the
// app's own. It must not be no-referrer: under that policy browsers send
// "Origin: null" on a same-origin form POST (Fetch, "append a request
// Origin header"), and an app's same-origin check, the /start starter's
// included, then refuses every form. TestDemoReferrerPolicyKeepsFormOrigin
// holds this.
const demoReferrerPolicy = "same-origin"

// sanitizeDemoHeaders also handles noncanonical map keys. Neither a policy
// override nor a second Location can hide behind a different spelling.
func sanitizeDemoHeaders(h http.Header, host string) error {
	var locations []string
	for key, values := range h {
		lower := strings.ToLower(key)
		if lower == "location" {
			locations = append(locations, values...)
			delete(h, key)
			continue
		}
		if strings.HasPrefix(lower, "access-control-") || strings.HasPrefix(lower, "trailer:") {
			delete(h, key)
			continue
		}
		switch lower {
		case "content-security-policy", "content-security-policy-report-only",
			"x-frame-options", "x-content-type-options", "referrer-policy", "cache-control",
			"x-dns-prefetch-control", "permissions-policy", "refresh", "link",
			"reporting-endpoints", "report-to", "nel", "clear-site-data", "service-worker-allowed",
			"trailer", "connection", "upgrade", "proxy-connection", "keep-alive", "transfer-encoding", "te",
			"set-cookie2":
			delete(h, key)
		}
	}
	h.Set("Content-Security-Policy", demoCSP())
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", demoReferrerPolicy)
	h.Set("Cache-Control", "no-store")
	h.Set("X-DNS-Prefetch-Control", "off")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), fullscreen=(), document-domain=()")
	if err := rewriteDemoCookies(h); err != nil {
		return err
	}
	if len(locations) != 0 {
		if len(locations) != 1 || !demoLocationOK(locations[0], host) {
			return errors.New("DEMO-RESPONSE")
		}
		h.Set("Location", locations[0])
	}
	return nil
}

func demoLocationOK(location, host string) bool {
	// Browsers treat backslashes as slashes in special URLs, unlike net/url.
	// Reject whitespace, controls and encoded controls too, before resolving.
	if location == "" || strings.HasPrefix(location, "///") || strings.Contains(location, "\\") {
		return false
	}
	for i := range len(location) {
		if location[i] <= 0x20 || location[i] == 0x7f {
			return false
		}
	}
	decoded, err := url.PathUnescape(location)
	if err != nil {
		return false
	}
	for i := range len(decoded) {
		if decoded[i] < 0x20 || decoded[i] == 0x7f || decoded[i] == '\\' {
			return false
		}
	}
	ref, err := url.Parse(location)
	if err != nil || ref.Opaque != "" || ref.User != nil || ((ref.Scheme != "" || strings.HasPrefix(location, "//")) && ref.Host == "") {
		return false
	}
	base := &url.URL{Scheme: "https", Host: host, Path: "/"}
	target := base.ResolveReference(ref)
	if target.Scheme != "https" || target.User != nil {
		return false
	}
	// HTTPS's default port is the only spelling difference allowed besides
	// DNS case. A trailing dot is a different browser origin.
	origin := func(authority string) string {
		return strings.TrimSuffix(strings.ToLower(authority), ":443")
	}
	return origin(target.Host) == origin(host)
}

// demoResponseWriter never embeds or unwraps its destination. Headers are
// sanitized at entry and copied at the final status; later app mutations
// cannot become trailers.
// Flush is supported for streams, but neither Hijack nor full-duplex access is.
type demoResponseWriter struct {
	dst     http.ResponseWriter
	header  http.Header
	request *http.Request
	status  int
	refused bool
}

func (e *Edge) beginDemoResponse(w http.ResponseWriter, r *http.Request) http.ResponseWriter {
	if _, ok := w.(*demoResponseWriter); ok {
		return w
	}
	header := w.Header().Clone()
	// net/http commits an implicit 200 if the handler never writes. Install
	// policy now, while keeping the original headers for final validation.
	_ = sanitizeDemoHeaders(w.Header(), r.Host)
	return &demoResponseWriter{dst: w, header: header, request: r}
}

func (w *demoResponseWriter) Header() http.Header { return w.header }

func (w *demoResponseWriter) WriteHeader(status int) {
	if w.status != 0 || status >= 100 && status < 200 && status != http.StatusSwitchingProtocols {
		return
	}
	h := w.header.Clone()
	if output, ok := w.request.Context().Value(demoOutputKey{}).(*demoTrafficWriter); ok && output.overhead {
		h.Del("X-Carlos-Version")
	}
	err := sanitizeDemoHeaders(h, w.request.Host)
	missingLocation := (status == 301 || status == 302 || status == 303 || status == 307 || status == 308) && h.Get("Location") == ""
	worker := false
	for _, value := range w.request.Header.Values("Sec-Fetch-Dest") {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "worker", "serviceworker", "sharedworker":
			worker = true
		}
	}
	worker = worker && status < 400
	if status == http.StatusSwitchingProtocols || err != nil || missingLocation || worker {
		demoPlatformResponse(w.request)
		w.refused = true
		status = http.StatusBadGateway
		if worker {
			status = http.StatusBadRequest
		}
		h = make(http.Header)
		demoPlainHeaders(h, "DEMO-RESPONSE")
		_ = sanitizeDemoHeaders(h, w.request.Host)
	}
	w.status = status
	dst := w.dst.Header()
	clear(dst)
	for key, values := range h {
		dst[key] = append([]string(nil), values...)
	}
	_ = w.SetWriteDeadline(time.Now().Add(demoWriteTimeout))
	w.dst.WriteHeader(status)
	if w.refused && w.request.Method != http.MethodHead {
		_, _ = io.WriteString(w.dst, demoCopy["DEMO-RESPONSE"]+"\n")
	}
}

func (w *demoResponseWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.refused || w.request.Method == http.MethodHead || w.status == http.StatusNoContent || w.status == http.StatusResetContent || w.status == http.StatusNotModified {
		return len(p), nil
	}
	_ = w.SetWriteDeadline(time.Now().Add(demoWriteTimeout))
	return w.dst.Write(p)
}

func (w *demoResponseWriter) FlushError() error {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	_ = w.SetWriteDeadline(time.Now().Add(demoWriteTimeout))
	return http.NewResponseController(w.dst).Flush()
}

func (w *demoResponseWriter) SetWriteDeadline(t time.Time) error {
	return http.NewResponseController(w.dst).SetWriteDeadline(t)
}

func (w *demoResponseWriter) Flush() { _ = w.FlushError() }

func demoPlainHeaders(h http.Header, copyID string) {
	clear(h)
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(demoCopy[copyID])+1))
}

func serveDemoPlain(w http.ResponseWriter, r *http.Request, status int, copyID string) {
	demoPlatformResponse(r)
	if _, ok := demoCopy[copyID]; !ok {
		copyID = "DEMO-UNAVAILABLE"
		status = http.StatusServiceUnavailable
	}
	w = new(Edge).beginDemoResponse(w, r)
	demoPlainHeaders(w.Header(), copyID)
	if status == http.StatusServiceUnavailable {
		UnavailableHeader(w, "demo-unavailable", 2)
	} else {
		w.WriteHeader(status)
	}
	if r.Method != http.MethodHead {
		_, _ = io.WriteString(w, demoCopy[copyID]+"\n")
	}
}
