package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/registrar"
)

// listTestServer answers the account overview, one app's claims and the
// memberships listing (apps, nil: a console without it). It counts the
// two list doors and the memberships listing.
func listTestServer(t *testing.T, apps []string, overview, perApp *int) *httptest.Server {
	t.Helper()
	ts, _ := listTestServerCounting(t, apps, overview, perApp)
	return ts
}

func listTestServerCounting(t *testing.T, apps []string, overview, perApp *int) (*httptest.Server, *int) {
	t.Helper()
	memberships := 0
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+buyTestPath, func(w http.ResponseWriter, r *http.Request) {
		*overview++
		fmt.Fprint(w, `{"domains":[
 {"domain":"new.com","bought":false,"purchase":{"id":"p1","state":"awaiting_payment"},"addresses":[]},
 {"domain":"shop.com","bought":true,"expires":"2027-11-19T10:00:00Z","addresses":[]},
 {"domain":"shop.example","bought":false,"addresses":[
  {"host":"shop.example","app":"kass","in_trash":false,"state":"live"},
  {"host":"www.shop.example","app":"kass","in_trash":false,"state":"pending-dns"},
  {"host":"docs.shop.example","app":"old","in_trash":true,"state":"live"}]}]}`)
	})
	mux.HandleFunc("GET /api/cli/apps/bab/kass/domains", func(w http.ResponseWriter, r *http.Request) {
		*perApp++
		fmt.Fprint(w, `{"domains":[{"host":"shop.example","route":"kass.example","status":"live","state":"live"}]}`)
	})
	if apps != nil {
		mux.HandleFunc("GET /api/cli/apps", func(w http.ResponseWriter, r *http.Request) {
			memberships++
			json.NewEncoder(w).Encode(map[string]any{"accounts": []map[string]any{{"name": "bab", "sqid": "bab", "role": "owner", "apps": apps}}})
		})
	}
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts, &memberships
}

// TestDomainsListAppOnlyWhenNamedOrConfigured (#2011): without --app, list
// shows that app's claims only when an app is configured for this console.
// Otherwise it is the account overview, whatever the account holds: it
// never guesses the only app, never asks which in a terminal and never
// refuses over several apps, so it never needs the memberships listing.
func TestDomainsListAppOnlyWhenNamedOrConfigured(t *testing.T) {
	for _, tc := range []struct {
		name       string
		apps       []string
		configured bool
		tty        bool
		wantPerApp bool
	}{
		{name: "configured", apps: []string{"kass", "other"}, configured: true, wantPerApp: true},
		{name: "only app", apps: []string{"kass"}},
		{name: "no apps", apps: []string{}},
		{name: "console cannot answer"},
		{name: "several apps in a script", apps: []string{"kass", "other"}},
		{name: "several apps in a terminal", apps: []string{"kass", "other"}, tty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useIsolatedConfig(t)
			forceTerminal(t, tc.tty)
			oldIn := chooserIn
			chooserIn = strings.NewReader("1\nn\n")
			t.Cleanup(func() { chooserIn = oldIn })
			overview, perApp := 0, 0
			ts, memberships := listTestServerCounting(t, tc.apps, &overview, &perApp)
			if tc.configured {
				if err := os.WriteFile(os.Getenv("CARLOS_CONFIG"), []byte(`{"console":"`+ts.URL+`","app":"kass"}`), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			out := captureStdout(t)
			if err := domainsList(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "", false); err != nil {
				t.Fatalf("err=%v output:\n%s", err, out)
			}
			if tc.wantPerApp != (perApp == 1) || tc.wantPerApp == (overview == 1) {
				t.Fatalf("overview=%d perApp=%d output:\n%s", overview, perApp, out)
			}
			if *memberships != 0 {
				t.Fatalf("asked the memberships listing %d times: list guessed an app", *memberships)
			}
			if strings.Contains(out.String(), "several apps") {
				t.Fatalf("offered or refused over several apps:\n%s", out)
			}
			if tc.wantPerApp && !strings.Contains(out.String(), "HOST") {
				t.Fatalf("no claims table:\n%s", out)
			}
			if !tc.wantPerApp && !strings.Contains(out.String(), "new.com") {
				t.Fatalf("no overview:\n%s", out)
			}
		})
	}
}

// TestDomainsListServiceCredentialKeepsBoundApp: a service credential
// cannot read the account's list (a person's door), so with no --app and
// no configured app it keeps the old resolution. An app-scoped token in a
// multi-app account sees only its bound app in the memberships listing,
// and list prints that app's claims.
func TestDomainsListServiceCredentialKeepsBoundApp(t *testing.T) {
	useIsolatedConfig(t)
	forceTerminal(t, false)
	overview, perApp := 0, 0
	// The memberships listing as an app-scoped token sees it: one app.
	ts, memberships := listTestServerCounting(t, []string{"kass"}, &overview, &perApp)
	sess := &apiSession{c: newConsoleClient(ts.URL, "svc-secret"), console: ts.URL, address: serviceSessionLabel}
	out := captureStdout(t)
	if err := domainsList(context.Background(), sess, apiAcct{Seg: "bab"}, "", false); err != nil {
		t.Fatalf("err=%v output:\n%s", err, out)
	}
	if perApp != 1 || overview != 0 || *memberships != 1 || !strings.Contains(out.String(), "HOST") {
		t.Fatalf("overview=%d perApp=%d memberships=%d output:\n%s", overview, perApp, *memberships, out)
	}
}

// TestDomainsListExplicitAppBeatsConfigured: --app wins over the app set
// in .carlos/config.
func TestDomainsListExplicitAppBeatsConfigured(t *testing.T) {
	useIsolatedConfig(t)
	overview, perApp := 0, 0
	ts, _ := listTestServerCounting(t, []string{"kass", "other"}, &overview, &perApp)
	if err := os.WriteFile(os.Getenv("CARLOS_CONFIG"), []byte(`{"console":"`+ts.URL+`","app":"other"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t)
	// The fake answers only kass's claims: a request for other's is a 404
	// and fails the list.
	if err := domainsList(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "kass", false); err != nil {
		t.Fatalf("err=%v output:\n%s", err, out)
	}
	if perApp != 1 || overview != 0 || strings.Contains(out.String(), "other") {
		t.Fatalf("overview=%d perApp=%d output:\n%s", overview, perApp, out)
	}
}

// TestRunDomainsListAccountWithSeveralApps (#2011): the reported command,
// `carlos domains list --account bab`, through the verb itself, on an
// account with several apps: the account's domains, including one bought
// with --not-yet that no app owns. With --app it is that app's claims.
func TestRunDomainsListAccountWithSeveralApps(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CARLOS_CONSOLE", "")
	t.Setenv("CARLOS_CONFIG", "")
	t.Setenv("CARLOS_DESTINATION", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Chdir(t.TempDir())
	forceTerminal(t, false)
	creds := filepath.Join(home, "carlos-credentials")
	t.Setenv("CARLOS_CREDENTIALS", creds)
	overview, perApp := 0, 0
	ts := listTestServer(t, []string{"kass", "other"}, &overview, &perApp)
	writeTestCredential(t, creds, ts.URL)

	buf := captureStdout(t)
	runDomains([]string{"list", "--account", "bab"})
	out := buf.String()
	if overview != 1 || perApp != 0 {
		t.Fatalf("overview=%d perApp=%d output:\n%s", overview, perApp, out)
	}
	for _, want := range []string{"new.com", "being bought: awaiting_payment", "shop.com", "bought here, expires 2027-11-19",
		"not pointed at an app. point it with: carlos domains point shop.com --app <app>", "shop.example", "registered elsewhere"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q:\n%s", want, out)
		}
	}

	buf.Reset()
	runDomains([]string{"list", "--account", "bab", "--app", "kass"})
	if overview != 1 || perApp != 1 || !strings.Contains(buf.String(), "HOST") {
		t.Fatalf("--app: overview=%d perApp=%d output:\n%s", overview, perApp, buf)
	}
}

// TestDomainsListAllShowsOverview: --all shows the account overview even
// where an app resolves, one block per domain with its addresses indented;
// --all with --app is a usage error.
func TestDomainsListAllShowsOverview(t *testing.T) {
	useIsolatedConfig(t)
	overview, perApp := 0, 0
	ts := listTestServer(t, []string{"kass"}, &overview, &perApp)
	if err := os.WriteFile(os.Getenv("CARLOS_CONFIG"), []byte(`{"console":"`+ts.URL+`","app":"kass"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t)
	if err := domainsList(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "kass", true); err == nil {
		t.Fatal("--all with --app accepted")
	}
	if err := domainsList(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "", true); err != nil {
		t.Fatal(err)
	}
	if overview != 1 || perApp != 0 {
		t.Fatalf("overview=%d perApp=%d", overview, perApp)
	}
	got := out.String()
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	var blocks, indented []string
	for _, l := range lines {
		if strings.HasPrefix(l, "  ") {
			indented = append(indented, strings.Join(strings.Fields(l), " "))
		} else {
			blocks = append(blocks, l)
		}
	}
	if len(blocks) != 3 || !strings.HasPrefix(blocks[0], "new.com") || !strings.HasPrefix(blocks[1], "shop.com") || !strings.HasPrefix(blocks[2], "shop.example") {
		t.Fatalf("one block per domain, in order:\n%s", got)
	}
	for _, want := range []string{"awaiting_payment", "2027-11-19", "registered elsewhere"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
	for _, want := range []string{"shop.example kass live", "www.shop.example kass pending-dns", "docs.shop.example old (in Trash) live", "not pointed at an app"} {
		found := false
		for _, l := range indented {
			found = found || strings.Contains(l, want)
		}
		if !found {
			t.Fatalf("no indented line with %q:\n%s", want, got)
		}
	}
}

func TestDomainsListAccountOverviewEmpty(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"domains":[]}`)
	}))
	defer ts.Close()
	var out bytes.Buffer
	if err := domainsAccountList(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no domains") {
		t.Fatalf("output %q", &out)
	}
}

func TestDomainsPointPrintsState(t *testing.T) {
	for _, pending := range []bool{false, true} {
		t.Run(fmt.Sprint(pending), func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("POST /api/cli/apps/bab/kass/domains/point", func(w http.ResponseWriter, r *http.Request) {
				var in struct{ Domain string }
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Domain != "shop.com" {
					t.Errorf("point body %+v %v", in, err)
				}
				json.NewEncoder(w).Encode(map[string]any{"domain": "shop.com", "app": "kass", "pending": pending})
			})
			mux.HandleFunc("GET /api/cli/apps/bab/kass/domains", func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"domains":[
 {"host":"shop.com","route":"kass.example","status":"live","state":"live"},
 {"host":"www.shop.com","route":"kass.example","status":"","state":"pending-dns","detail":"point it at the edge",
  "records":[{"type":"CNAME","name":"www.shop.com","value":"edge.example","set":"a"}]}]}`)
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()
			out := captureStdout(t)
			if err := domainsPoint(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "kass", "SHOP.com."); err != nil {
				t.Fatal(err)
			}
			got := out.String()
			for _, want := range []string{"shop.com: live", "www.shop.com: pending-dns", "point it at the edge", "edge.example"} {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q:\n%s", want, got)
				}
			}
			if pending != strings.Contains(got, "not live yet") || pending == strings.Contains(got, "now points at kass") {
				t.Fatalf("pending=%v output:\n%s", pending, got)
			}
		})
	}
}

func TestDomainsPointRefusalIsTheError(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"error":"this domain is still being bought. point it once the purchase has finished"}`)
	}))
	defer ts.Close()
	captureStdout(t)
	err := domainsPoint(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "kass", "shop.com")
	if err == nil || !strings.Contains(err.Error(), "still being bought") {
		t.Fatalf("err=%v", err)
	}
}

// fakeContactsDoors is the saved-contact doors over a map.
type fakeContactsDoors struct {
	mu   sync.Mutex
	next int
	ids  []string
	by   map[string]registrar.Contact
}

func (f *fakeContactsDoors) handler(t *testing.T) http.Handler {
	f.by = map[string]registrar.Contact{}
	mux := http.NewServeMux()
	path := buyTestPath + "/contacts"
	type entry struct {
		ID      string            `json:"id"`
		Contact registrar.Contact `json:"contact"`
	}
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := []entry{}
		for _, id := range f.ids {
			out = append(out, entry{id, f.by[id]})
		}
		json.NewEncoder(w).Encode(map[string]any{"contacts": out})
	})
	mux.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var c registrar.Contact
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			t.Error(err)
		}
		f.next++
		id := fmt.Sprintf("dc_%d", f.next)
		f.ids, f.by[id] = append([]string{id}, f.ids...), c
		json.NewEncoder(w).Encode(entry{id, c})
	})
	mux.HandleFunc("PUT "+path+"/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		if _, ok := f.by[id]; !ok {
			http.NotFound(w, r)
			return
		}
		var c registrar.Contact
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			t.Error(err)
		}
		f.by[id] = c
		json.NewEncoder(w).Encode(entry{id, c})
	})
	mux.HandleFunc("DELETE "+path+"/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		if _, ok := f.by[id]; !ok {
			http.NotFound(w, r)
			return
		}
		delete(f.by, id)
		for i, x := range f.ids {
			if x == id {
				f.ids = append(f.ids[:i], f.ids[i+1:]...)
				break
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"id": id, "removed": true})
	})
	return mux
}

func TestDomainsContactsRoundTrip(t *testing.T) {
	doors := &fakeContactsDoors{}
	ts := httptest.NewServer(doors.handler(t))
	defer ts.Close()
	s, acct, ctx := newTestSession(ts.URL), apiAcct{Seg: "bab"}, context.Background()
	file := filepath.Join(t.TempDir(), "contact.json")
	write := func(city string) {
		t.Helper()
		data := fmt.Sprintf(`{"first_name":"Jane","last_name":"Buyer","email":"buyer@example.test","phone_country_code":"353","phone":"871234567","street":"Main Street","city":%q,"postal_code":"D01 A123","country":"IE"}`, city)
		if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := domainsContactsList(ctx, s, acct, &out); err != nil || !strings.Contains(out.String(), "no saved contacts") {
		t.Fatalf("empty list: %v %q", err, &out)
	}
	write("Dublin")
	out.Reset()
	if err := domainsContactsAdd(ctx, s, acct, file, &out); err != nil || !strings.Contains(out.String(), "dc_1") {
		t.Fatalf("add: %v %q", err, &out)
	}
	out.Reset()
	if err := domainsContactsList(ctx, s, acct, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ID", "dc_1", "Jane Buyer", "buyer@example.test", "IE"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("list missing %q:\n%s", want, &out)
		}
	}
	write("Cork")
	out.Reset()
	if err := domainsContactsEdit(ctx, s, acct, "dc_1", file, &out); err != nil || !strings.Contains(out.String(), "dc_1") {
		t.Fatalf("edit: %v %q", err, &out)
	}
	if doors.by["dc_1"].City != "Cork" {
		t.Fatalf("edit did not land: %+v", doors.by["dc_1"])
	}
	if err := domainsContactsEdit(ctx, s, acct, "dc_9", file, &out); err == nil {
		t.Fatal("edit of an unknown contact succeeded")
	}
	out.Reset()
	if err := domainsContactsRemove(ctx, s, acct, "dc_1", &out); err != nil || !strings.Contains(out.String(), "dc_1") {
		t.Fatalf("remove: %v %q", err, &out)
	}
	if err := domainsContactsRemove(ctx, s, acct, "dc_1", &out); err == nil {
		t.Fatal("second remove succeeded")
	}
	out.Reset()
	if err := domainsContactsList(ctx, s, acct, &out); err != nil || !strings.Contains(out.String(), "no saved contacts") {
		t.Fatalf("list after remove: %v %q", err, &out)
	}
	if err := domainsContactsAdd(ctx, s, acct, filepath.Join(t.TempDir(), "missing.json"), &out); err == nil || !strings.Contains(err.Error(), "--file") {
		t.Fatalf("missing file: %v", err)
	}
}

// TestDomainsListZonelessAndTransfers: a domain moved here with its DNS
// hosted elsewhere is never offered domains point: the line says to attach
// its addresses; a transfer under way reads as a move, not a purchase.
// Ordinary bought and buying entries read as before.
func TestDomainsListZonelessAndTransfers(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"domains":[
 {"domain":"moved.com","bought":true,"dns_elsewhere":true,"expires":"2027-11-19T10:00:00Z","addresses":[]},
 {"domain":"moving.com","bought":false,"purchase":{"id":"t1","state":"transfer_pending","kind":"transfer"},"addresses":[]},
 {"domain":"new.com","bought":false,"purchase":{"id":"p1","state":"awaiting_payment","kind":"buy"},"addresses":[]},
 {"domain":"shop.com","bought":true,"expires":"2027-11-19T10:00:00Z","addresses":[]}]}`)
	}))
	defer ts.Close()
	var out bytes.Buffer
	if err := domainsAccountList(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, &out); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		"moved.com  " + fmt.Sprintf(domainsAccountCopy["bought"], "2027-11-19") + "\n  " + fmt.Sprintf(domainsAccountCopy["dnsElsewhere"], "moved.com") + "\n",
		"moving.com  " + fmt.Sprintf(domainsAccountCopy["moving"], "transfer_pending") + "\n",
		"new.com  " + fmt.Sprintf(domainsAccountCopy["buying"], "awaiting_payment") + "\n",
		"shop.com  " + fmt.Sprintf(domainsAccountCopy["bought"], "2027-11-19") + "\n  " + fmt.Sprintf(domainsAccountCopy["unpointed"], "shop.com") + "\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "domains point") != 1 {
		t.Fatalf("domains point offered beyond the zoned domain:\n%s", got)
	}
}
