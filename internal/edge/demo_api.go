package edge

import (
	"bufio"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"path"
	"strings"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
)

// These origins are operator settings, fixed for the lifetime of an edge.
type demoAPIAliasConfig struct{ Origin, ConsoleOrigin string }

func parseDemoAPIAliasConfig(getenv func(string) string) (demoAPIAliasConfig, error) {
	c := demoAPIAliasConfig{getenv("CARLOS_DEMO_API_ORIGIN"), getenv("CARLOS_DEMO_API_CONSOLE_ORIGIN")}
	if c.Origin == "" && c.ConsoleOrigin == "" {
		return c, nil
	}
	for _, raw := range []string{c.Origin, c.ConsoleOrigin} {
		if !demo.ValidAPIOrigin(raw) {
			return demoAPIAliasConfig{}, errors.New("CARLOS_DEMO_API_ORIGIN and CARLOS_DEMO_API_CONSOLE_ORIGIN must both be canonical HTTPS DNS origins without ports, credentials, paths, queries or fragments")
		}
	}
	if c.Origin == c.ConsoleOrigin {
		return demoAPIAliasConfig{}, errors.New("CARLOS_DEMO_API_ORIGIN and CARLOS_DEMO_API_CONSOLE_ORIGIN must differ")
	}
	return c, nil
}

// Reserve both spellings before checking canonical form: traversal must not
// escape to static dispatch, or be redirected into an allowed operation.
func demoAPIPath(r *http.Request) (reserved, allowed bool) {
	p := r.URL.Path
	inNamespace := func(p string) bool { return p == "/api/demo" || strings.HasPrefix(p, "/api/demo/") }
	reserved = inNamespace(p) || inNamespace(path.Clean(p))
	if !reserved || r.RequestURI != p || r.URL.RawPath != "" || r.URL.EscapedPath() != p || path.Clean(p) != p || r.URL.RawQuery != "" || r.URL.ForceQuery || isUpgradeRequest(r) || len(r.Header.Values("Upgrade")) != 0 {
		return reserved, false
	}
	if r.Method == http.MethodPost && (p == "/api/demo/apps" || p == "/api/demo/claims" || p == "/api/demo/claims/verify" || p == "/api/demo/claims/select") {
		return true, true
	}
	if r.Method != http.MethodGet {
		return true, false
	}
	if p == "/api/demo/claims/status" {
		return true, true
	}
	id, ok := strings.CutPrefix(p, "/api/demo/jobs/")
	if !ok || id == "" {
		return true, false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return true, false
		}
	}
	return true, true
}

func demoAPIConsoleEligible(host string, up upstream) bool {
	rt := up.route
	if host != rt.Host || up.alias || up.regional != 0 || up.viaTunnel || rt.Status != "ready" || rt.Account != "" || rt.App != "console" || rt.Unit != "console.service" || rt.Tunnel != "" || rt.IsForward() || rt.ActivatorOwned() || rt.IsDemo() {
		return false
	}
	if _, fleet := registry.FleetPlacement(rt.Region); fleet {
		return false
	}
	if rt.Socket != "" {
		return true
	}
	addrs := rt.AddrList()
	if len(addrs) == 0 {
		return false
	}
	for _, addr := range addrs {
		if !isLocalUpstream(addr) {
			return false
		}
	}
	return true
}

// Copy before the ordinary proxy receives its response wrappers. The copy
// shares the selected transport and prober, but never purge/cookie hooks.
func newDemoAPIProxy(p *httputil.ReverseProxy, version string) http.Handler {
	cp := *p
	cp.ModifyResponse = func(resp *http.Response) error {
		demoAPIScrubResponse(resp)
		// That filter keeps the answer and box tag, because a home box's own
		// refusal passes through it on its way back (serveDemoAPIAlias).
		// Here the response is the app's, so neither is the platform's.
		stripPlatformAnswers(resp)
		if version != "" {
			resp.Header.Set("X-Carlos-Version", version)
		}
		return nil
	}
	cp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if version != "" {
			w.Header().Set("X-Carlos-Version", version)
		}
		demoAPIProxyError(w, r, err)
	}
	// An app's 1xx passes ModifyResponse by.
	return assetScrubbedProxy{&cp}
}

func (e *Edge) serveDemoAPIAlias(w http.ResponseWriter, r *http.Request, host string, hopped, hopPresent bool) bool {
	c := e.demoAPIAlias
	if c.Origin == "" {
		return false
	}
	site := strings.TrimPrefix(c.Origin, "https://")
	console := strings.TrimPrefix(c.ConsoleOrigin, "https://")
	if host != site && host != console {
		return false
	}
	reserved, allowed := demoAPIPath(r)
	if host == site && !reserved || host == console && !allowed {
		return false
	}
	dw := &demoAPIResponseWriter{ResponseWriter: w, header: make(http.Header)}
	defer func() { finishEarlyAnswer(w, dw.body) }()
	defer dw.finish()
	if !allowed {
		dw.WriteHeader(http.StatusNotFound)
		return true
	}
	// A console may refuse before consuming an upload. On the HTTP/1.1
	// backhaul leg, net/http otherwise drains that upload before writing the
	// refusal, so a client waiting for the response can stall both edges.
	// HTTP/2 already permits concurrent reads and writes.
	_ = http.NewResponseController(w).EnableFullDuplex()
	// Full duplex lets the proxy's transport still be reading the body when
	// the handler returns. If net/http then reads the next request from this
	// connection it panics, and an unfinished chunked body is misread as a
	// request (#1248). So an HTTP/1 answer that beats the body closes the
	// connection (demoAPIResponseWriter.WriteHeader, finishEarlyAnswer).
	if r.ProtoMajor == 1 {
		r, dw.body = watchBody(r)
	}
	_, door := doorCallerFrom(r.Context())
	if door || hopDoorFrom(r.Context()) || fromTunnel(r.Context()) || hopPresent && !hopped {
		demoAPIUnavailable(dw)
		return true
	}
	r = e.withForwardKey(r)
	key, _ := r.Context().Value(forwardKeyCtx{}).([]byte)
	if len(key) == 0 {
		demoAPIUnavailable(dw)
		return true
	}
	r = r.Clone(r.Context())
	r.Host = console
	r.URL.Scheme = "https"
	r.URL.Host = console
	// Load exactly once: endpoint, identity, version and admission settings
	// must all describe the same reload snapshot. Never use a wildcard/path.
	up, local := e.table().hosts[console]
	// The sign-in rule (signin.go) before either proxy below.
	if e.signinDemoGuard(dw, r, up, local) {
		return true
	}
	if local {
		if !demoAPIConsoleEligible(console, up) || up.demoAPIProxy == nil {
			demoAPIUnavailable(dw)
			return true
		}
		release, admitted := e.rateAdmit(dw, r, up)
		if !admitted {
			return true
		}
		var out http.ResponseWriter = dw
		if release != nil {
			defer release()
			out = &slotWriter{ResponseWriter: dw, release: release}
		}
		demoAPIFilterRequest(r, hopped)
		up.demoAPIProxy.ServeHTTP(out, r)
		return true
	}
	if hopped {
		demoAPIUnavailable(dw)
		return true
	}
	dial, box, ok := e.homes.Load().ExactHome(console)
	if !ok || dial == "" || box == "" {
		demoAPIUnavailable(dw)
		return true
	}
	demoAPIFilterRequest(r, false)
	// hopTo owns admission refusals too; false is not permission to write.
	e.hopTo(dw, r, console, dial, box, key, "demo-api", e.backhaulTransport(dial), demoAPIProxyError, demoAPIScrubResponse)
	return true
}

func demoAPIFilterRequest(r *http.Request, hopped bool) {
	h := make(http.Header)
	for _, name := range []string{"Authorization", "X-Carlos-Client", "Content-Type", "Content-Encoding", "Accept", "User-Agent", "Origin", "Sec-Fetch-Site"} {
		if values, ok := r.Header[name]; ok {
			h[name] = append([]string(nil), values...)
		}
	}
	if hopped {
		h["X-Forwarded-For"] = append([]string(nil), r.Header.Values("X-Forwarded-For")...)
	}
	h.Set("Accept-Encoding", "identity")
	r.Header = h
	r.Trailer = nil
	r.GetBody = nil
}

func demoAPIUnavailable(w http.ResponseWriter) {
	UnavailableHeader(w, "demo-api-unavailable", 2)
}
func demoAPIProxyError(w http.ResponseWriter, _ *http.Request, _ error) { demoAPIUnavailable(w) }

func demoAPIPrivateHeader(name string) bool {
	name = strings.ToLower(name)
	if strings.HasPrefix(name, "x-carlos-") {
		// The version, and the 503 helper's answer and box tag
		// (unavailable.go), are meant for the client.
		switch name {
		case "x-carlos-version", "x-carlos-answer", "x-carlos-box":
			return false
		}
		return true
	}
	if strings.HasPrefix(name, "carlos-") {
		return true
	}
	switch name {
	case "set-cookie", "set-cookie2", "etag", "last-modified", "age", "expires", "cache-control", "cdn-cache-control", "surrogate-control", "pragma",
		"connection", "proxy-connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade":
		return true
	}
	return false
}

func demoAPISafeHeaders(h http.Header, trailers bool) http.Header {
	out := make(http.Header)
	connection := make(map[string]bool)
	for _, v := range h.Values("Connection") {
		for _, n := range strings.Split(v, ",") {
			connection[strings.ToLower(strings.TrimSpace(n))] = true
		}
	}
	for name, values := range h {
		base := strings.TrimPrefix(name, http.TrailerPrefix)
		if demoAPIPrivateHeader(base) || connection[strings.ToLower(base)] {
			continue
		}
		out[name] = append([]string(nil), values...)
	}
	if !trailers {
		for _, v := range h.Values("Trailer") {
			for _, name := range strings.Split(v, ",") {
				name = http.CanonicalHeaderKey(strings.TrimSpace(name))
				if name != "" && !demoAPIPrivateHeader(name) && !connection[strings.ToLower(name)] {
					out.Add("Trailer", name)
				}
			}
		}
		out.Set("Cache-Control", "no-store, private")
		out.Set("CDN-Cache-Control", "no-store")
		out.Set("Surrogate-Control", "no-store")
	}
	return out
}

func demoAPIScrubResponse(resp *http.Response) {
	resp.Header = demoAPISafeHeaders(resp.Header, false)
	// Keep Trailer's map identity: the transport fills it after body EOF.
	for name := range resp.Trailer {
		if demoAPIPrivateHeader(name) {
			delete(resp.Trailer, name)
		}
	}
}

// ReverseProxy sends 1xx before ModifyResponse and trailers after copying
// the body. A private header map keeps both paths behind the same filter.
type demoAPIResponseWriter struct {
	http.ResponseWriter
	header    http.Header
	committed bool
	trailers  []string
	// body is the HTTP/1 request body still being relayed, nil otherwise.
	body *streamedBody
}

func (w *demoAPIResponseWriter) Header() http.Header         { return w.header }
func (w *demoAPIResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *demoAPIResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return nil, nil, http.ErrNotSupported
}
func (w *demoAPIResponseWriter) WriteHeader(code int) {
	if w.committed {
		return
	}
	h := demoAPISafeHeaders(w.header, false)
	dst := w.ResponseWriter.Header()
	clear(dst)
	for k, v := range h {
		dst[k] = v
	}
	if code >= 200 {
		w.committed = true
		if w.body != nil && !w.body.done.Load() {
			dst.Set("Connection", "close")
			w.body.closing.Store(true)
		}
		for _, v := range h.Values("Trailer") {
			for _, n := range strings.Split(v, ",") {
				w.trailers = append(w.trailers, http.CanonicalHeaderKey(strings.TrimSpace(n)))
			}
		}
	}
	w.ResponseWriter.WriteHeader(code)
	if code < 200 {
		clear(dst)
	}
}
func (w *demoAPIResponseWriter) Write(b []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}
func (w *demoAPIResponseWriter) Flush() {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *demoAPIResponseWriter) finish() {
	if !w.committed {
		return
	}
	h := demoAPISafeHeaders(w.header, true)
	dst := w.ResponseWriter.Header()
	for _, name := range w.trailers {
		if v, ok := h[name]; ok {
			dst[name] = v
		}
	}
	for name, v := range h {
		if strings.HasPrefix(name, http.TrailerPrefix) {
			dst[name] = v
		}
	}
}
