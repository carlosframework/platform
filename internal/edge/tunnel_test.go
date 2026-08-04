package edge

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTunnelRegisterRejectsBadToken(t *testing.T) {
	hub := NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"})
	for name, hdr := range map[string]http.Header{
		"no auth":      {},
		"wrong token":  {"Authorization": {"Bearer nope"}, "Carlos-Tunnel-Name": {"pi-box"}},
		"unknown name": {"Authorization": {"Bearer sekrit"}, "Carlos-Tunnel-Name": {"other"}},
		// A valid token may only claim ITS OWN channel name.
		"cross-name": {"Authorization": {"Bearer sekrit"}, "Carlos-Tunnel-Name": {""}},
	} {
		req := httptest.NewRequest("GET", "/register", nil)
		req.Header = hdr
		rec := httptest.NewRecorder()
		hub.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: got %d, want 401", name, rec.Code)
		}
	}
}

func TestTunnelRegisterRejectsUnknownPath(t *testing.T) {
	hub := NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"})
	req := httptest.NewRequest("GET", "/anything-else", nil)
	rec := httptest.NewRecorder()
	hub.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
}

func TestParseTunnelClients(t *testing.T) {
	got, err := parseTunnelClients("pi-box=sekrit,hq=other")
	if err != nil || got["pi-box"] != "sekrit" || got["hq"] != "other" {
		t.Fatalf("parse: %v %v", got, err)
	}
	if _, err := parseTunnelClients("malformed"); err == nil {
		t.Fatal("want error on entry without '='")
	}
}
