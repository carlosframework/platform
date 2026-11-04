package edge

import (
	"context"
	"net"
	"net/http/httptest"
	"testing"

	"github.com/carlosframework/platform/internal/hairpin"
)

func TestHairpinOriginalDestination(t *testing.T) {
	c := hairpin.Config{V: 1, Region: "ie", PublicIPs: []string{"8.8.8.8", "9.9.9.9"}, PublicIPv4: "1.1.1.1", PrivateCIDR: "172.31.0.0/16", PrimaryIPv4: "172.31.7.19", BootID: "12345678-1234-1234-1234-123456789abc", Account: "123456789012", InstanceID: "i-0123456789abcdef0"}
	h := hairpinIngress{config: c}
	for _, tc := range []struct {
		dst, peer       string
		marked, refused bool
	}{
		{"8.8.8.8:80", "172.31.7.19:40000", true, false},
		{"9.9.9.9:443", "127.0.0.1:40000", true, false},
		{"8.8.8.8:80", "127.0.0.2:40000", true, false},
		{"8.8.8.8:80", "8.8.8.8:40000", true, false},
		{"8.8.8.8:443", "9.9.9.9:40000", true, false},
		{"[::ffff:8.8.8.8]:443", "[::ffff:172.31.7.19]:40000", true, false},
		{"8.8.8.8:443", "172.31.7.20:40000", false, true},
		{"8.8.8.8:443", "1.1.1.1:40000", false, true},
		{"8.8.8.8:443", "8.8.4.4:40000", false, true},
		{"8.8.8.8:8080", "172.31.7.19:40000", false, true},
		{"172.31.7.19:443", "8.8.4.4:40000", false, false},
		{"172.31.7.19:443", "172.31.7.19:40000", false, false},
	} {
		mark, err := h.classify(mustTCP(t, tc.dst), mustTCP(t, tc.peer))
		if (err != nil) != tc.refused || (mark != "") != tc.marked {
			t.Errorf("%+v: %q %v", tc, mark, err)
		}
		if tc.marked && mark != c.PublicIPv4 {
			t.Fatal(mark)
		}
	}
	r := httptest.NewRequest("POST", "https://shop.example/path", nil)
	r.RemoteAddr = "8.8.4.4:40000"
	r.Header.Set("X-Carlos-Hairpin", "1")
	r.Header.Set("X-Forwarded-For", "127.0.0.1")
	normalizeHairpin(r)
	if r.RemoteAddr != "8.8.4.4:40000" {
		t.Fatal("header forged hairpin")
	}
	r = r.WithContext(context.WithValue(r.Context(), hairpinContextKey{}, c.PublicIPv4))
	normalizeHairpin(r)
	if r.RemoteAddr != c.PublicIPv4+":40000" || r.Header.Get("X-Forwarded-For") != "" || r.Host != "shop.example" || r.Method != "POST" {
		t.Fatalf("normalization: %+v", r)
	}
}
func mustTCP(t *testing.T, s string) *net.TCPAddr {
	t.Helper()
	a, err := net.ResolveTCPAddr("tcp", s)
	if err != nil {
		t.Fatal(err)
	}
	return a
}
