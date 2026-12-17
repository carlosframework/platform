package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
)

func TestSystemIncidentsTransportOutput(t *testing.T) {
	const (
		formatControl = "\u202e"
		unsafeWarning = "Plan " + formatControl + "warning"
		plainWarning  = "Your plan needs attention."
	)
	for _, tc := range []struct {
		name     string
		location string
	}{
		{name: "plan warnings"},
		{name: "unsafe redirect", location: "https://new" + formatControl + ".example/api/cli/system/incidents"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useTempCredentials(t)
			clearDeploymentEnv(t)
			out := captureStdout(t)
			forceTerminal(t, true)
			resetMovedOffer(t)
			oldIn := chooserIn
			chooserIn = strings.NewReader("n\n")
			t.Cleanup(func() { chooserIn = oldIn })

			warnings, err := os.CreateTemp(t.TempDir(), "warnings")
			if err != nil {
				t.Fatal(err)
			}
			oldStderr := os.Stderr
			os.Stderr = warnings
			t.Cleanup(func() {
				os.Stderr = oldStderr
				warnings.Close()
			})

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/cli/system/incidents" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if got := r.Header.Get("X-Carlos-Plan-Warnings"); got != "1" {
					t.Errorf("X-Carlos-Plan-Warnings = %q, want 1", got)
				}
				w.Header().Add("X-Carlos-Plan-Warning", plainWarning)
				w.Header().Add("X-Carlos-Plan-Warning", unsafeWarning)
				if tc.location != "" {
					w.Header().Set("Location", tc.location)
					w.WriteHeader(http.StatusPermanentRedirect)
					return
				}
				io.WriteString(w, `{"incidents":[],"checks":{"state":"ok"}}`)
			}))
			t.Cleanup(server.Close)

			creds, err := loadCredentials()
			if err != nil {
				t.Fatal(err)
			}
			creds.put(credential{Console: server.URL, Address: "operator@example.test", Token: "test-token"})
			if err := creds.save(); err != nil {
				t.Fatal(err)
			}

			err = runSystemIncidents([]string{"--console", server.URL, "--json"})
			if tc.location == "" {
				if err != nil {
					t.Fatalf("system incidents: %v", err)
				}
			} else {
				if err == nil || err.Error() != "unexpected response (status 308)" {
					t.Errorf("redirect error = %v, want the plain status refusal", err)
				}
				if out.Len() != 0 {
					t.Errorf("redirect produced terminal output: %q", out.String())
				}
			}

			raw, err := os.ReadFile(warnings.Name())
			if err != nil {
				t.Fatal(err)
			}
			want := "warning: " + plainWarning + "\nwarning: " + strconv.Quote(unsafeWarning) + "\n"
			if string(raw) != want || strings.Contains(string(raw), formatControl) {
				t.Errorf("warnings = %q, want %q", raw, want)
			}
		})
	}
}
