package console

import (
	"errors"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/edgeproof"
)

func validateDemoAPIOrigin(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if !demo.ValidAPIOrigin(raw) {
		// Never echo the value: a mistaken URL may contain credentials.
		return "", errors.New("CONSOLE_DEMO_API_ORIGIN must be a canonical HTTPS DNS origin without a port, credentials, path, query or fragment")
	}
	return raw, nil
}

func (s *Server) demoAPIOrigin() string {
	if s.cfg.DemoAPIOrigin != "" {
		return s.cfg.DemoAPIOrigin
	}
	return s.cfg.Origin
}

// Configured demo traffic cannot use login's unsigned rollout window or
// fall back to a shared proxy IP during key rotation. Refuse before budgets.
func (s *Server) requireDemoAPIProof(w http.ResponseWriter, r *http.Request) bool {
	if s.cfg.DemoAPIOrigin == "" {
		return true
	}
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		peer = r.RemoteAddr
	}
	if !s.trustsProxy(peer) {
		return true // clientIP ignores forwarded headers from this peer.
	}
	xff, proofs := r.Header.Values("X-Forwarded-For"), r.Header.Values(edgeproof.Header)
	// A local caller can choose Host and replay a proof it received at its
	// own app. Require the console host before trusting that proof here.
	origin, err := url.Parse(s.cfg.Origin)
	if err == nil && origin.Host != "" && normalizeHost(r.Host) == normalizeHost(origin.Host) && len(xff) == 1 && len(proofs) == 1 {
		if ip, err := demo.CanonicalIP(xff[0]); err == nil && ip == xff[0] {
			current, next := s.edgeProofKeys(r.Context())
			if edgeproof.Verify(current, next, r.Host, xff[0], proofs[0], s.edgeProofNow()) {
				return true
			}
		}
	}
	w.Header().Set("Connection", "close")
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(time.Second))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "2")
	w.WriteHeader(http.StatusServiceUnavailable)
	return false
}
