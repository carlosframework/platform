package console

import "net/http"

func (s *Server) browserSecurityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", "frame-ancestors 'none'; object-src 'none'; base-uri 'self'")
	h.Set("X-Frame-Options", "DENY")
	h.Set("X-Content-Type-Options", "nosniff")
	// The origin and never the path: a page's own URL can hold a live
	// sign-in token or an approval code, and pages load their face and mark
	// from this origin. The forms' origin checks need the origin; nothing
	// here reads more.
	h.Set("Referrer-Policy", "strict-origin")
	if s.secure {
		h.Set("Strict-Transport-Security", "max-age=86400")
	}
}
