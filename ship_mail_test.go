package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// TestShipMailFlagEcho: `carlos ship --mail submit` sends the declaration
// to the console and refuses a console that does not echo it (an old one,
// which stored the release without it), as --stateless and --swap do. A
// ship without the flag sends no mail key and needs no echo.
func TestShipMailFlagEcho(t *testing.T) {
	t.Run("validate", func(t *testing.T) {
		for _, ok := range []string{"", "submit"} {
			if err := validShipMail(ok); err != nil {
				t.Errorf("validShipMail(%q) = %v", ok, err)
			}
		}
		for _, bad := range []string{"smtp", "Submit", "submit "} {
			if err := validShipMail(bad); err == nil || err.Error() != fmt.Sprintf(shipBadMail, bad) {
				t.Errorf("validShipMail(%q) = %v", bad, err)
			}
		}
	})

	t.Run("echo", func(t *testing.T) {
		if err := checkMailEcho("", []byte(`{}`)); err != nil {
			t.Errorf("nothing sent: %v", err)
		}
		if err := checkMailEcho("submit", []byte(`{"mail":"submit"}`)); err != nil {
			t.Errorf("echoed: %v", err)
		}
		for _, body := range []string{`{"result":"shipped"}`, `{"mail":"smtp"}`, `not json`} {
			if err := checkMailEcho("submit", []byte(body)); err == nil || err.Error() != shipMailNoEcho {
				t.Errorf("answer %s passed: %v", body, err)
			}
		}
	})

	t.Run("console", func(t *testing.T) {
		var meta string
		echo := `,"mail":"submit"`
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mr, err := r.MultipartReader()
			if err != nil {
				t.Error(err)
				return
			}
			p, err := mr.NextPart()
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := io.ReadAll(p)
			meta = string(b)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, `{"result":"shipped","version":"1.2.3"`+echo+`}`)
		}))
		defer ts.Close()
		file := filepath.Join(t.TempDir(), "bin")
		if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		ship := func(s *apiSession) error {
			_, err := s.ship(context.Background(), apiAcct{Seg: "acct"}, "app", "1.2.3", "binary", "", "",
				map[string]string{"linux-arm64": file}, nil, false)
			return err
		}
		s := newTestSession(ts.URL)
		s.shipMail = release.MailSubmit
		if err := ship(s); err != nil {
			t.Fatalf("ship: %v", err)
		}
		if !strings.Contains(meta, `"mail":"submit"`) {
			t.Fatalf("meta = %s, want the declaration", meta)
		}
		echo = ""
		if err := ship(s); err == nil || err.Error() != shipMailNoEcho {
			t.Fatalf("an answer without the echo: %v", err)
		}
		s.shipMail = ""
		if err := ship(s); err != nil {
			t.Fatalf("a ship with no declaration needs no echo: %v", err)
		}
		if strings.Contains(meta, "mail") {
			t.Fatalf("a ship with no declaration sent one: %s", meta)
		}
	})

	t.Run("binary", func(t *testing.T) {
		if testing.Short() {
			t.Skip("runs the carlos binary")
		}
		run, bucket := versioningCLI(t)
		// One line, before anything is stored.
		out, err := run("ship", "-app", "kass", "-version", "v1", "-mail", "smtp", versioningArtifact(t, "one"))
		if err == nil || !strings.Contains(out, fmt.Sprintf(shipBadMail, "smtp")) {
			t.Fatalf("ship --mail smtp: %v\n%s", err, out)
		}
		st := release.NewDirStore(bucket)
		if _, err := release.GetManifest(context.Background(), st, release.OpsAccount, "kass", "v1"); err == nil {
			t.Fatal("a refused ship stored a manifest")
		}
		// The direct-bucket path stamps the manifest.
		if out, err := run("ship", "-app", "kass", "-version", "v2", "-mail", "submit", versioningArtifact(t, "two")); err != nil {
			t.Fatalf("ship --mail submit: %v\n%s", err, out)
		}
		m, err := release.GetManifest(context.Background(), st, release.OpsAccount, "kass", "v2")
		if err != nil || m.Mail != release.MailSubmit {
			t.Fatalf("manifest v2 = %+v, %v, want mail submit", m, err)
		}
		if out, err := run("ship", "-app", "kass", "-version", "v3", versioningArtifact(t, "three")); err != nil {
			t.Fatalf("ship: %v\n%s", err, out)
		}
		if m, err := release.GetManifest(context.Background(), st, release.OpsAccount, "kass", "v3"); err != nil || m.Mail != "" {
			t.Fatalf("manifest v3 = %+v, %v, want no mail", m, err)
		}
	})
}
