// Tests for the `carlos apps` verb: the pure mode-selection decision
// (appsMode), plus the wire shape of the two session methods (apimode.go)
// runAppsDelete/runAppsRestore build on. No shelling out to the carlos
// binary here — everything below drives Go functions directly, so there is
// no CARLOS_CREDENTIALS-isolation hazard to guard against (the Kass rule).
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestAppsMode is Step 1's failing-test-first table: signed-in wins
// outright; headless without -account-id errors mentioning -account-id;
// neither configured errors mentioning both carlos auth login and the store
// env vars.
func TestAppsMode(t *testing.T) {
	for _, tc := range []struct {
		name             string
		loggedIn         bool
		bucketConfigured bool
		accountID        string
		wantMode         string
		wantErrContains  []string
	}{
		{
			name:     "signed-in wins",
			loggedIn: true,
			wantMode: "signed-in",
		},
		{
			name:      "signed-in wins even with an account-id also given",
			loggedIn:  true,
			accountID: "bab",
			wantMode:  "signed-in",
		},
		{
			name:             "headless with account-id",
			bucketConfigured: true,
			accountID:        "bab",
			wantMode:         "headless",
		},
		{
			name:             "headless without account-id errors",
			bucketConfigured: true,
			wantErrContains:  []string{"-account-id"},
		},
		{
			name:             "headless with only whitespace account-id errors",
			bucketConfigured: true,
			accountID:        "   ",
			wantErrContains:  []string{"-account-id"},
		},
		{
			name:            "neither configured errors two ways",
			wantErrContains: []string{"carlos auth login", "CARLOS_DEPLOYMENT_BUCKET", "CARLOS_DEPLOYMENT_DIR"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode, err := appsMode(tc.loggedIn, tc.bucketConfigured, tc.accountID)
			if tc.wantErrContains == nil {
				if err != nil {
					t.Fatalf("appsMode(%v, %v, %q) = err %v, want nil", tc.loggedIn, tc.bucketConfigured, tc.accountID, err)
				}
				if mode != tc.wantMode {
					t.Fatalf("appsMode(%v, %v, %q) = mode %q, want %q", tc.loggedIn, tc.bucketConfigured, tc.accountID, mode, tc.wantMode)
				}
				return
			}
			if err == nil {
				t.Fatalf("appsMode(%v, %v, %q) = nil error, want one mentioning %v", tc.loggedIn, tc.bucketConfigured, tc.accountID, tc.wantErrContains)
			}
			if mode != "" {
				t.Fatalf("appsMode(%v, %v, %q) returned mode %q alongside an error, want \"\"", tc.loggedIn, tc.bucketConfigured, tc.accountID, mode)
			}
			for _, want := range tc.wantErrContains {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("appsMode error %q does not contain %q", err.Error(), want)
				}
			}
		})
	}
}

// ---- apiSession.trashApp / restoreApp --------------------------------------

// TestAPISessionTrashApp pins the success wire shape handleAPITrashApp sends:
// {"result": "trashed", "restorable_until": "..."}.
func TestAPISessionTrashApp(t *testing.T) {
	var gotPath, gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		json.NewEncoder(w).Encode(map[string]any{
			"result": "trashed", "restorable_until": "2026-09-03T16:00:00Z",
		})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	res, err := s.trashApp(context.Background(), apiAcct{Seg: "acct"}, "app")
	if err != nil {
		t.Fatalf("trashApp: %v", err)
	}
	if res.RestorableUntil != "2026-09-03T16:00:00Z" {
		t.Fatalf("RestorableUntil = %q, want the server's value", res.RestorableUntil)
	}
	if gotPath != "/api/cli/apps/acct/app/delete" {
		t.Fatalf("path = %q, want the delete door", gotPath)
	}
	if gotAuth != "Bearer cli-token" {
		t.Fatalf("Authorization = %q, want the bearer token", gotAuth)
	}
}

// TestAPISessionTrashAppProductionRefusal pins the 409 case (handleAPITrashApp:
// production on, or unreadable) surfacing the server's own text verbatim,
// exactly like promote's stable refusal surfaces the console's own message.
func TestAPISessionTrashAppProductionRefusal(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]string{
			"error":       "app is flagged production, so deleting is refused",
			"console_url": "http://x/a/b",
		})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.trashApp(context.Background(), apiAcct{Seg: "acct"}, "app")
	if err == nil || !strings.Contains(err.Error(), "flagged production") {
		t.Fatalf("trashApp against a 409 = %v, want the server's production-refusal text", err)
	}
}

// TestAPISessionTrashAppNotFound pins the byte-identical-404 case: an
// unknown account/app or one the caller doesn't belong to.
func TestAPISessionTrashAppNotFound(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.trashApp(context.Background(), apiAcct{Seg: "nope"}, "app")
	if err == nil || !strings.Contains(err.Error(), "not found") || !strings.Contains(err.Error(), "-account") {
		t.Fatalf("trashApp against the account/app gate 404 = %v, want the membership message", err)
	}
}

// TestAPISessionRestoreApp pins the success wire shape handleAPIRestoreApp
// sends: {"result": "restored", "note": "..."}, note surfaced verbatim.
func TestAPISessionRestoreApp(t *testing.T) {
	var gotPath string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		json.NewEncoder(w).Encode(map[string]any{
			"result": "restored", "note": "app is restored with NO routes: run `carlos add <host>`",
		})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	res, err := s.restoreApp(context.Background(), apiAcct{Seg: "acct"}, "app")
	if err != nil {
		t.Fatalf("restoreApp: %v", err)
	}
	if !strings.Contains(res.Note, "carlos add") {
		t.Fatalf("Note = %q, want the server's routing reminder", res.Note)
	}
	if gotPath != "/api/cli/apps/acct/app/restore" {
		t.Fatalf("path = %q, want the restore door", gotPath)
	}
}

// TestAPISessionRestoreAppNotFoundNamesHeadlessRetry pins the KNOWN WINDOW
// advice: a 404 (apiTrashedApp's gate — including a headlessly-trashed app
// this console has not yet materialized) must name the headless retry as a
// second way through, not just the bare membership message.
func TestAPISessionRestoreAppNotFoundNamesHeadlessRetry(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.restoreApp(context.Background(), apiAcct{Seg: "acct"}, "app")
	if err == nil {
		t.Fatal("restoreApp against a 404 must error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Fatalf("restoreApp 404 error = %q, want the membership message", err)
	}
	if !strings.Contains(err.Error(), "headless") {
		t.Fatalf("restoreApp 404 error = %q, want it to name the headless retry", err)
	}
}

func TestAPISessionRestoreAppServerError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]string{
			"error": "could not remove the trash marker — nothing was restored; try again",
		})
	}))
	defer ts.Close()

	s := newTestSession(ts.URL)
	_, err := s.restoreApp(context.Background(), apiAcct{Seg: "acct"}, "app")
	if err == nil || !strings.Contains(err.Error(), "nothing was restored") {
		t.Fatalf("restoreApp against a 502 = %v, want the server's own text", err)
	}
}
