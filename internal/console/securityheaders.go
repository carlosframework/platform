package console

import (
	"bytes"
	"net/http"
)

// defaultReferrerPolicy is every page's policy; doorReferrerPolicy is the
// doorway's (doorReferrer).
const (
	defaultReferrerPolicy = "strict-origin-when-cross-origin"
	doorReferrerPolicy    = "strict-origin"
)

func (s *Server) browserSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", "frame-ancestors 'none'; object-src 'none'; base-uri 'self'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", defaultReferrerPolicy)
	if s.secure {
		h.Set("Strict-Transport-Security", "max-age=86400")
	}
}

// doorBody opens every doorway page (templates/door.html).
var doorBody = []byte(`<body class="door">`)

// doorReferrer keeps a doorway page's own URL out of the requests the page
// makes. That URL can hold a live sign-in token or an approval code, and a
// themed doorway loads its face and mark from this origin, where the default
// policy would send the whole URL as Referer. The origin is still sent, which
// the forms' origin checks need. A handler that set a stricter policy keeps
// it.
func doorReferrer(h http.Header, body []byte) {
	if h.Get("Referrer-Policy") == defaultReferrerPolicy && bytes.Contains(body, doorBody) {
		h.Set("Referrer-Policy", doorReferrerPolicy)
	}
}
