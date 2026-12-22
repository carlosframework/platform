package edge

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/gate"
)

// Approved private-page copy (#486 A, DBX-C107/C108).
const devboxPrivateTitle = "This link is private"
const devboxPrivateSentence = "Only the people it was shared with can open it, from their own devices on the tailnet."

const devboxIdentityTimeout = 2 * time.Second

type devboxFrontKey struct{}

type devboxSocketOwner struct {
	path string
	uid  uint32
}

type devboxFrontRequest struct {
	visitor     *Visitor
	socketOwner *devboxSocketOwner
}

func devboxFront(next http.Handler, cfg DevboxConfig, selfIP netip.Addr) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stripVisitorHeaders(r.Header)
		stripVisitorHeaders(r.Trailer)
		if r.Body != nil && r.Body != http.NoBody {
			r.Body = &devboxTrailerBody{ReadCloser: r.Body, request: r}
		}
		var visitor Visitor
		var known bool
		remote, err := netip.ParseAddrPort(r.RemoteAddr)
		if err == nil {
			remote = netip.AddrPortFrom(remote.Addr().Unmap(), remote.Port())
			if cfg.Identity != nil {
				lookupCtx, cancel := context.WithTimeout(r.Context(), devboxIdentityTimeout)
				visitor, known, err = cfg.Identity.Who(lookupCtx, remote)
				known = known && err == nil && lookupCtx.Err() == nil
				cancel()
			}
			if anonymousSource(remote.Addr(), selfIP, visitor, cfg.SharedNodes) {
				known = false
			}
		}
		var allow []string
		if cfg.AllowFor != nil {
			allow = cfg.AllowFor(r.Host)
		}
		if len(allow) > 0 {
			allowed := false
			if known {
				for _, login := range allow {
					if strings.EqualFold(visitor.Login, login) {
						allowed = true
						break
					}
				}
			}
			if !allowed {
				devboxPrivate(w)
				return
			}
		}
		front := devboxFrontRequest{}
		if known {
			setVisitorHeaders(r.Header, visitor)
			front.visitor = &visitor
		}
		if cfg.SocketOwnerFor != nil {
			if path, uid, ok := cfg.SocketOwnerFor(r.Host); ok {
				front.socketOwner = &devboxSocketOwner{path: path, uid: uid}
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), devboxFrontKey{}, front)))
	})
}

// HTTP request trailers are populated at EOF. Strip again before a handler
// can read them; stripping only the initial declarations leaves late values.
type devboxTrailerBody struct {
	io.ReadCloser
	request *http.Request
}

func (b *devboxTrailerBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err == io.EOF {
		stripVisitorHeaders(b.request.Trailer)
	}
	return n, err
}

func stripVisitorHeaders(h http.Header) {
	for key := range h {
		// CGI, Rack and WSGI fold underscores and hyphens to the same key.
		name := strings.ReplaceAll(key, "_", "-")
		if strings.EqualFold(name, "Carlos-Visitor-Login") || strings.EqualFold(name, "Carlos-Visitor-Name") || strings.EqualFold(name, "Carlos-Visitor-Node") {
			delete(h, key)
		}
	}
}

func setVisitorHeaders(h http.Header, v Visitor) {
	for _, field := range []struct{ name, value string }{
		{"Carlos-Visitor-Login", v.Login}, {"Carlos-Visitor-Name", v.Name}, {"Carlos-Visitor-Node", v.Node},
	} {
		printable := true
		for i := 0; i < len(field.value); i++ {
			if field.value[i] < 0x20 || field.value[i] > 0x7e {
				printable = false
				break
			}
		}
		if printable {
			h.Set(field.name, field.value)
		}
	}
}

// devboxPrivatePage is rendered once: its only inputs are constants.
var devboxPrivatePage = func() []byte {
	var buf bytes.Buffer
	if err := answerTemplate.Execute(&buf, map[string]any{
		"CSS": gate.CardCSS(), "Mark": gate.MarkPrivate,
		"Title": devboxPrivateTitle, "Heading": devboxPrivateTitle, "Body": devboxPrivateSentence,
	}); err != nil {
		panic(err) // fixed at build time; caught by the package's tests
	}
	return buf.Bytes()
}()

func devboxPrivate(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusForbidden)
	w.Write(devboxPrivatePage)
}

// Only newDevboxEdge installs these hooks. Rewrite runs after hop-header
// removal, so a client cannot suppress identity with Connection header tokens.
func configureDevboxProxy(p *httputil.ReverseProxy, socketPath string) {
	rewrite := p.Rewrite
	p.Rewrite = func(pr *httputil.ProxyRequest) {
		rewrite(pr)
		stripVisitorHeaders(pr.Out.Trailer)
		if front, ok := pr.In.Context().Value(devboxFrontKey{}).(devboxFrontRequest); ok {
			stripVisitorHeaders(pr.Out.Header)
			if front.visitor != nil {
				setVisitorHeaders(pr.Out.Header, *front.visitor)
			}
		}
	}
	p.Transport = devboxProxyTransport{base: p.Transport, socketPath: socketPath}
}

var errDevboxSocketOwner = errors.New("edge: devbox socket owner mismatch")

type devboxProxyTransport struct {
	base       http.RoundTripper
	socketPath string
}

func (t devboxProxyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	front, _ := r.Context().Value(devboxFrontKey{}).(devboxFrontRequest)
	expected := front.socketOwner
	if expected == nil {
		if t.socketPath != "" {
			return nil, errDevboxSocketOwner
		}
		return t.base.RoundTrip(r)
	}
	if t.socketPath == "" || t.socketPath != expected.path {
		return nil, errDevboxSocketOwner
	}
	base, ok := t.base.(*http.Transport)
	if !ok {
		return nil, errDevboxSocketOwner
	}
	// An owner can change between requests without an edge reload. Each
	// socket request needs its own checked connection, never an idle pool's.
	tr := base.Clone()
	tr.DisableKeepAlives = true
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := dialUnixWithRetry(ctx, &net.Dialer{}, t.socketPath)
		if err != nil {
			return nil, err
		}
		uid, err := devboxPeerUID(conn)
		if err != nil || uid != expected.uid {
			conn.Close()
			return nil, errDevboxSocketOwner
		}
		return conn, nil
	}
	return tr.RoundTrip(r)
}
