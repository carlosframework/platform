package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The file contents are markers, not PEM: the CLI sends what it read and
// the console judges it. What matters here is that they reach the console
// unchanged and never reach the terminal.
const (
	certFileMarker = "certificate text, cert-marker-1429\n"
	keyFileMarker  = "key text, key-marker-1429\n"
)

func writeCertFiles(t *testing.T) (certPath, keyPath string) {
	t.Helper()
	dir := t.TempDir()
	certPath, keyPath = filepath.Join(dir, "fullchain.pem"), filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, []byte(certFileMarker), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte(keyFileMarker), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestDomainsCertImportSendsFilesAndPrintsSummary(t *testing.T) {
	for _, wildcard := range []bool{false, true} {
		t.Run(fmt.Sprint(wildcard), func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("PUT /api/cli/apps/bab/kass/domains/tickets.example.com/cert", func(w http.ResponseWriter, r *http.Request) {
				var in struct {
					Cert          string `json:"cert"`
					Key           string `json:"key"`
					AllowWildcard bool   `json:"allow_wildcard"`
				}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Errorf("body: %v", err)
				}
				if in.Cert != certFileMarker || in.Key != keyFileMarker || in.AllowWildcard != wildcard {
					t.Errorf("console saw cert %q key %q allow_wildcard %v", in.Cert, in.Key, in.AllowWildcard)
				}
				json.NewEncoder(w).Encode(map[string]any{
					"host": "tickets.example.com", "sha256": "ab12", "issuer": "R11", "sans": 2,
					"not_after": "2027-02-01T12:00:00Z", "wildcard": wildcard,
				})
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()
			certPath, keyPath := writeCertFiles(t)
			out := captureStdout(t)
			if err := domainsCertImport(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "kass",
				"tickets.example.com", certPath, keyPath, wildcard); err != nil {
				t.Fatal(err)
			}
			got := out.String()
			for _, want := range []string{
				"imported a certificate for tickets.example.com: issued by R11, expires 2027-02-01, SHA-256 ab12",
				"curl -v --resolve tickets.example.com:443:<edge address> https://tickets.example.com/",
			} {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q:\n%s", want, got)
				}
			}
			if wildcard != strings.Contains(got, "through a wildcard") {
				t.Fatalf("wildcard=%v output:\n%s", wildcard, got)
			}
			if strings.Contains(got, "marker-1429") {
				t.Fatalf("output carries file contents:\n%s", got)
			}
		})
	}
}

func TestDomainsCertImportRefusalIsTheError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"the key does not match the certificate"}`)
	}))
	defer ts.Close()
	certPath, keyPath := writeCertFiles(t)
	out := captureStdout(t)
	err := domainsCertImport(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "kass",
		"tickets.example.com", certPath, keyPath, false)
	if err == nil || !strings.Contains(err.Error(), "the key does not match the certificate") {
		t.Fatalf("err = %v, want the console's sentence", err)
	}
	if strings.Contains(out.String()+err.Error(), "marker-1429") {
		t.Fatal("file contents printed")
	}
}

func TestDomainsCertImportLocalRefusals(t *testing.T) {
	// Missing file flags are refused before any session is needed.
	for _, args := range [][]string{
		{"--app", "kass", "tickets.example.com"},
		{"--app", "kass", "--cert", "c.pem", "tickets.example.com"},
		{"--app", "kass", "--key", "k.pem", "tickets.example.com"},
	} {
		if err := runDomainsCertImport(args); err == nil || err.Error() != certFilesRequired {
			t.Errorf("%v: err = %v, want %q", args, err, certFilesRequired)
		}
	}
	if err := runDomainsCertImport([]string{"--app", "kass", "--cert", "c", "--key", "k"}); err == nil || err.Error() != domainsCertImportUsage {
		t.Errorf("no hostname: err = %v, want the usage", err)
	}

	// A file over 64 KiB, or one that is missing, never reaches the console.
	called := false
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer ts.Close()
	certPath, keyPath := writeCertFiles(t)
	big := filepath.Join(t.TempDir(), "big.pem")
	if err := os.WriteFile(big, []byte(strings.Repeat("A", 65<<10)), 0o600); err != nil {
		t.Fatal(err)
	}
	sess := newTestSession(ts.URL)
	if err := domainsCertImport(context.Background(), sess, apiAcct{Seg: "bab"}, "kass", "tickets.example.com", big, keyPath, false); err == nil ||
		!strings.Contains(err.Error(), "larger than 64 KiB") {
		t.Errorf("oversized cert: err = %v", err)
	}
	if err := domainsCertImport(context.Background(), sess, apiAcct{Seg: "bab"}, "kass", "tickets.example.com", certPath,
		filepath.Join(t.TempDir(), "absent.pem"), false); err == nil || !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing key file: err = %v, want not-exist", err)
	}
	if called {
		t.Fatal("the console was called for a local refusal")
	}
}

func TestDomainsCertRemovePrintsOutcome(t *testing.T) {
	for _, removed := range []bool{true, false} {
		t.Run(fmt.Sprint(removed), func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("DELETE /api/cli/apps/bab/kass/domains/tickets.example.com/cert", func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"host": "tickets.example.com", "removed": removed})
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()
			out := captureStdout(t)
			if err := domainsCertRemove(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "kass", "tickets.example.com"); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf(certNotPresent, "tickets.example.com")
			if removed {
				want = fmt.Sprintf(certRemoved, "tickets.example.com")
			}
			if !strings.Contains(out.String(), want) {
				t.Fatalf("output %q, want %q", out.String(), want)
			}
		})
	}
}
