package publicrelease

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/execsandbox"
)

type runscTransport func(*http.Request) (*http.Response, error)

func (f runscTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestOptionalRunscAsset(t *testing.T) {
	for _, tc := range []string{"present", "absent", "missing", "tampered", "signature", "transport", "oversize", "signed-prefix"} {
		t.Run(tc, func(t *testing.T) {
			name := RunscAssetName("linux-arm64")
			assets := map[string][]byte{name: []byte("runtime")}
			if tc == "absent" {
				delete(assets, name)
			}
			f, _ := testFeed(t, tc != "signature", assets)
			requests := 0
			f.Client = &http.Client{Transport: runscTransport(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/"+name) {
					requests++
					if tc == "transport" {
						return nil, fmt.Errorf("offline")
					}
					res, err := http.DefaultTransport.RoundTrip(r)
					if err != nil {
						return res, err
					}
					if tc == "missing" {
						res.StatusCode = 404
					}
					if tc == "tampered" || tc == "signed-prefix" {
						res.Body.Close()
						body := "changed"
						if tc == "signed-prefix" {
							body = "runtime-extra"
						}
						res.Body = io.NopCloser(strings.NewReader(body))
					}
					return res, nil
				}
				return http.DefaultTransport.RoundTrip(r)
			})}
			limit := int64(100)
			if tc == "oversize" {
				limit = 1
			}
			if tc == "signed-prefix" {
				limit = 7
			}
			b, sha, present, err := f.OptionalAsset(context.Background(), "v0.18.0", name, limit)
			switch tc {
			case "present":
				if err != nil || !present || string(b) != "runtime" || sha != fmt.Sprintf("%x", sha256.Sum256(b)) {
					t.Fatalf("%q %q %v %v", b, sha, present, err)
				}
			case "absent":
				if err != nil || present || requests != 0 {
					t.Fatalf("absent: %v %v requests=%d", present, err, requests)
				}
			default:
				if err == nil {
					t.Fatal("accepted invalid release")
				}
			}
		})
	}
}

func TestOptionalRunscAssetSetManifest(t *testing.T) {
	for _, platform := range []string{"linux-arm64", "linux-amd64"} {
		t.Run(platform, func(t *testing.T) {
			members := []struct{ path, asset string }{
				{"gvisor-bin/gvisor-proc-umounter", "gvisor-proc-umounter"},
				{"gvisor-bin/gvisor-sentry-prewarmer", "gvisor-sentry-prewarmer"},
				{"gvisor-bin/gvisor_sentry", "gvisor-sentry"},
				{"gvisor-bin/runsc-fd-parking", "runsc-fd-parking"},
				{"runsc", "runsc"},
			}
			sums := map[string]string{}
			var manifest strings.Builder
			for _, m := range members {
				name := m.asset + "-" + platform
				if RunscMemberAssetName(platform, m.path) != name || execsandbox.RunscMemberAssetName(platform, m.path) != name {
					t.Fatalf("asset name for %s", m.path)
				}
				sha := fmt.Sprintf("%x", sha256.Sum256([]byte(name)))
				sums[name] = sha
				fmt.Fprintf(&manifest, "%s  %s\n", sha, m.path)
			}
			pin, present, err := RunscReleasePin(platform, sums)
			want := fmt.Sprintf("%x", sha256.Sum256([]byte(manifest.String())))
			if err != nil || !present || pin.SetID() != want {
				t.Fatalf("set ID %q want %q: %v", pin.SetID(), want, err)
			}
			for _, f := range pin.Files {
				name := RunscMemberAssetName(platform, f.Path)
				if key := execsandbox.RunscObjectKey(platform, pin, f.Path); key != "bootstrap/router/runsc-"+pin.SetID()+"/"+name {
					t.Fatalf("object name differs from release asset: %s", key)
				}
			}
			delete(sums, RunscAssetName(platform))
			if _, _, err := RunscReleasePin(platform, sums); err == nil {
				t.Fatal("accepted partial set")
			}
			if _, present, err := RunscReleasePin(platform, map[string]string{}); err != nil || present {
				t.Fatalf("historical: %v %v", present, err)
			}
		})
	}
}

func TestOptionalRunscAssetMalformedSignedSums(t *testing.T) {
	for _, contents := range []string{
		"invalid runsc-linux-arm64\n",
		strings.Repeat("0", 64) + "  runsc-linux-arm64 extra\n",
		strings.Repeat("0", 64) + "  runsc-linux-arm64\n" + strings.Repeat("1", 64) + "  runsc-linux-arm64\n",
	} {
		pub, priv, _ := ed25519.GenerateKey(nil)
		sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(contents)))
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, ".sig") {
				fmt.Fprint(w, sig)
			} else {
				fmt.Fprint(w, contents)
			}
		}))
		f := Feed{DownloadBase: ts.URL, PubKey: base64.StdEncoding.EncodeToString(pub)}
		_, _, _, err := f.OptionalAsset(context.Background(), "v0.18.0", RunscAssetName("linux-arm64"), 100)
		ts.Close()
		if err == nil {
			t.Fatalf("accepted signed malformed list %q", contents)
		}
	}
}

func TestRunscMemberAssetNameRefusals(t *testing.T) {
	for _, tc := range [][2]string{{"darwin-arm64", "runsc"}, {"linux-arm64", "unknown"}, {"linux-amd64", "../runsc"}} {
		if got := RunscMemberAssetName(tc[0], tc[1]); got != "" {
			t.Fatalf("accepted %v: %s", tc, got)
		}
		if got := execsandbox.RunscMemberAssetName(tc[0], tc[1]); got != "" {
			t.Fatalf("execsandbox accepted %v: %s", tc, got)
		}
	}
}
