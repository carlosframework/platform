package clientip

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// raw builds a header map with keys exactly as given, the way a server's
// parse leaves a key it does not canonicalize (or a test sets by hand).
func raw(keys ...string) http.Header {
	h := http.Header{}
	for _, k := range keys {
		h[k] = []string{"203.0.113.9"}
	}
	return h
}

func keys(h http.Header) []string {
	out := make([]string, 0, len(h))
	for k := range h {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Every claim header goes, in every spelling a Rack, CGI or WSGI server
// reads as the same variable: any case, _ for -, mixed.
func TestStripRemovesEveryClaimInEverySpelling(t *testing.T) {
	for _, name := range Headers {
		for _, spelling := range []string{
			name,
			http.CanonicalHeaderKey(name),
			strings.ToLower(name),
			strings.ToUpper(name),
			strings.ReplaceAll(name, "-", "_"),
			strings.ToLower(strings.ReplaceAll(name, "-", "_")),
			strings.Replace(name, "-", "_", 1),
		} {
			for _, keep := range []bool{false, true} {
				h := raw(spelling, "Accept")
				Strip(h, keep)
				if _, ok := h[spelling]; ok && !(keep && isCDN(spelling)) {
					t.Errorf("Strip(keepCDN=%v) left %q", keep, spelling)
				}
				if h.Get("Accept") == "" {
					t.Errorf("Strip removed Accept alongside %q", spelling)
				}
			}
		}
	}
}

// isCDN is the test's own statement of the keep rule: a CDN header in its
// hyphen spelling (any case).
func isCDN(key string) bool {
	if strings.Contains(key, "_") {
		return false
	}
	return strings.EqualFold(key, "CF-Connecting-IP") || strings.EqualFold(key, "True-Client-IP")
}

// keepCDN keeps exactly CF-Connecting-IP and True-Client-IP in their
// hyphen spelling, and nothing else: their underscore spellings would be a
// second value for the same Rack variable.
func TestStripKeepCDN(t *testing.T) {
	h := raw("Cf-Connecting-Ip", "True-Client-Ip", "Cf_connecting_ip", "True_Client_IP", "X-Real-Ip", "Client-Ip", "Fastly-Client-Ip")
	Strip(h, true)
	if got, want := keys(h), []string{"Cf-Connecting-Ip", "True-Client-Ip"}; !slices.Equal(got, want) {
		t.Fatalf("Strip(keepCDN=true) left %v, want %v", got, want)
	}
	Strip(h, false)
	if len(h) != 0 {
		t.Fatalf("Strip(keepCDN=false) left %v", keys(h))
	}
}

// The platform's own forwarding headers, in the spelling the platform
// writes, are never touched: the hop chain and the hub chain (#1348) ride
// X-Forwarded-For, and setForwarded owns all four. Their underscore
// spellings are a client's, and go.
func TestStripLeavesPlatformForwardingAlone(t *testing.T) {
	own := []string{"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto"}
	h := raw(own...)
	for _, k := range own[1:] { // Forwarded has no hyphen to spell otherwise
		h[strings.ReplaceAll(k, "-", "_")] = []string{"198.51.100.1"}
		h[strings.ToLower(strings.ReplaceAll(k, "-", "_"))] = []string{"198.51.100.1"}
		h[strings.Replace(k, "-", "_", 1)] = []string{"198.51.100.1"}
		h[strings.Replace(k, "-", "_", 1)+"x"] = []string{"not a match"}
	}
	Strip(h, false)
	want := append(slices.Clone(own), "X_Forwarded-Forx", "X_Forwarded-Hostx", "X_Forwarded-Protox")
	slices.Sort(want)
	if got := keys(h); !slices.Equal(got, want) {
		t.Fatalf("Strip left %v, want %v", got, want)
	}
}

// The strip and the platform's hop vocabulary never meet: no name the
// strip removes, folded, is one the platform sends between its own legs.
func TestStripNamesNoPlatformHeader(t *testing.T) {
	platform := []string{
		"X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", "Forwarded",
		"X-Carlos-Hop", "X-Carlos-Hop-Auth", "X-Carlos-Hop-Door", "X-Carlos-Forwarded-Proof",
		"Carlos-Link-App",
	}
	for _, p := range platform {
		h := raw(p)
		Strip(h, false)
		if len(h) != 1 {
			t.Errorf("Strip removed the platform's %s", p)
		}
	}
	for _, name := range Headers {
		f := fold(name)
		if strings.HasPrefix(f, "x-carlos-") || strings.HasPrefix(f, "carlos-") {
			t.Errorf("%s is platform vocabulary", name)
		}
	}
}

func TestStripNilAndEmpty(t *testing.T) {
	Strip(nil, false)
	Strip(http.Header{}, true)
}
