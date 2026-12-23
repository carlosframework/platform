package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/appicon"
)

func TestAppsIconLimitIsTheConsoles(t *testing.T) {
	if appsIconMax != appicon.MaxInput {
		t.Errorf("%d, the console takes %d", appsIconMax, appicon.MaxInput)
	}
}

func TestAppsIconRequests(t *testing.T) {
	var method, path string
	var sent []byte
	status, answer := http.StatusOK, `{"source":"set"}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		var in struct {
			Image []byte `json:"image"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		sent = in.Image
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer)
	}))
	defer ts.Close()
	s, acct := newTestSession(ts.URL), apiAcct{Seg: "bah"}

	if _, err := s.appIcon(http.MethodPut, acct, "shop", map[string]any{"image": []byte("pic\x00")}); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPut || path != "/api/cli/apps/bah/shop/icon" || string(sent) != "pic\x00" {
		t.Errorf("%s %s sent %q", method, path, sent)
	}
	for _, tc := range []struct {
		status       int
		answer, want string
	}{
		{http.StatusNotFound, "404 page not found\n", fmt.Sprintf(appsIconNotFound, "shop")},
		{http.StatusUnprocessableEntity, `{"error":"We couldn't read that as a picture."}`, "apps icon: We couldn't read that as a picture."},
	} {
		status, answer = tc.status, tc.answer
		if _, err := s.appIcon(http.MethodDelete, acct, "shop", struct{}{}); err == nil || err.Error() != tc.want {
			t.Errorf("%d: %v, want %q", tc.status, err, tc.want)
		}
	}
}

// A line that is wrong, or a file that is too big or not there, is refused
// with nothing sent.
func TestAppsIconRefusesBeforeSending(t *testing.T) {
	for _, tc := range []struct {
		run  func([]string) error
		args []string
		want string
	}{
		{runAppsIconSet, nil, appsIconSetUsage},
		{runAppsIconSet, []string{"shop"}, appsIconSetUsage},
		{runAppsIconSet, []string{"shop", "a.png", "b.png"}, appsIconSetUsage},
		{runAppsIconRemove, []string{"shop", "a.png"}, appsIconRemoveUsage},
	} {
		if err := tc.run(tc.args); err == nil || err.Error() != tc.want {
			t.Errorf("%q: %v, want %q", tc.args, err, tc.want)
		}
	}
	big := filepath.Join(t.TempDir(), "big.png")
	if err := os.WriteFile(big, make([]byte, appicon.MaxInput+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readIconFile(big); err == nil || err.Error() != fmt.Sprintf(appsIconTooBig, big) {
		t.Errorf("too big: %v", err)
	}
	if _, err := readIconFile(filepath.Join(t.TempDir(), "none.png")); err == nil {
		t.Error("a missing file was read")
	}
}
