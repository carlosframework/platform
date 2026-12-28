package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func managedCall(s *Server, method, addr, body, etag string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/cli/system/managed-fleets", strings.NewReader(body))
	r.Header.Set("If-Match", etag)
	r = r.WithContext(context.WithValue(r.Context(), cliRouteKey{}, Principal{Kind: PrincipalUser, Address: addr}))
	w := httptest.NewRecorder()
	if method == "GET" {
		s.handleAPISystemManagedGet(w, r)
	} else {
		s.handleAPISystemManagedSet(w, r)
	}
	return w
}
func TestManagedConfigOperatorsOnly(t *testing.T) {
	s, _, _ := managedFixture(t)
	b, _ := json.Marshal(validManagedConfig())
	for _, addr := range []string{"member@example.com", "owner@example.com", "ops-owner@example.com"} {
		for _, method := range []string{"GET", "PUT"} {
			w := managedCall(s, method, addr, string(b), "")
			if w.Code != 404 || w.Body.String() != "404 page not found\n" {
				t.Fatalf("%s %s: %d %s", addr, method, w.Code, w.Body)
			}
		}
	}
	for _, method := range []string{"PUT", "GET"} {
		w := managedCall(s, method, "operator@example.com", string(b), "")
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", method, w.Code, w.Body)
		}
	}
}
func TestManagedConfigWriteVisibility(t *testing.T) {
	s, st, w := managedFixture(t)
	b, _ := json.Marshal(validManagedConfig())
	out := managedCall(s, "PUT", "operator@example.com", string(b), "")
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body)
	}
	old := out.Header().Get("ETag")
	snap, err := s.managedSnapshot(context.Background())
	if err != nil || !snap.Config.Enabled {
		t.Fatalf("local write not visible: %v", err)
	}
	c := validManagedConfig()
	c.Ceiling = 2
	b, _ = json.Marshal(c)
	out = managedCall(s, "PUT", "operator@example.com", string(b), old)
	if out.Code != 200 {
		t.Fatal(out.Code, out.Body)
	}
	out = managedCall(s, "PUT", "operator@example.com", `{"enabled":false}`, old)
	if out.Code != http.StatusConflict {
		t.Fatal("stale write", out.Code)
	}
	snap, err = s.managedSnapshot(context.Background())
	if err != nil || snap.Config.Ceiling != 2 {
		t.Fatalf("stale cache %+v %v", snap, err)
	}
	_, etag, _ := st.Get(context.Background(), managedConfigKey)
	for _, body := range []string{`{"enabled":true,"unknown":1}`, `{"ceiling":-1}`, `{} {}`} {
		out = managedCall(s, "PUT", "operator@example.com", body, etag)
		if out.Code != 400 {
			t.Fatalf("invalid write %d", out.Code)
		}
		_, after, _ := st.Get(context.Background(), managedConfigKey)
		if after != etag {
			t.Fatal("invalid write persisted")
		}
	}
	w.set(1, false)
	out = managedCall(s, "PUT", "operator@example.com", string(b), etag)
	if out.Code != 503 {
		t.Fatal("enabled without usable index", out.Code)
	}
}

// After a database restore the console starts with no managed fleet backend,
// and an operator turns managed fleets off before anything else
// (docs/managed-fleets-runbook.md). That write needs neither the backend nor
// the change index.
func TestManagedConfigTurnsOffWithoutABackend(t *testing.T) {
	s, _, watch := managedFixture(t)
	if s.cfg.ManagedCompute != nil || s.cfg.ManagedStorage != nil {
		t.Fatal("the fixture has a backend")
	}
	on, _ := json.Marshal(validManagedConfig())
	w := managedCall(s, "PUT", "operator@example.com", string(on), "")
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	watch.ok = false
	c := validManagedConfig()
	c.Enabled = false
	off, _ := json.Marshal(c)
	if w = managedCall(s, "PUT", "operator@example.com", string(off), w.Header().Get("ETag")); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	w = managedCall(s, "GET", "operator@example.com", "", "")
	var got managedConfig
	if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != 200 || err != nil || got.Enabled || len(got.Regions) != len(c.Regions) {
		t.Fatalf("%d %v %s", w.Code, err, w.Body)
	}
}
