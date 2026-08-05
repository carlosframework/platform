package edge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestSplitDomains(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"", nil},
		{"go.tito.io", []string{"go.tito.io"}},
		{" Go.Tito.IO , dev.oncarlos.com ,", []string{"go.tito.io", "dev.oncarlos.com"}},
	}
	for _, c := range cases {
		if got := splitDomains(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("splitDomains(%q) = %v, want %v", c.in, got, c.want)
		}
	}
}

func TestDNSProviderSelection(t *testing.T) {
	t.Setenv("CARLOS_DNS_PROVIDER", "")
	t.Setenv("CARLOS_DNSIMPLE_TOKEN", "")
	if p, reason := dnsProviderFromEnv(); p != nil || reason == "" {
		t.Fatalf("unset env: want (nil, reason), got (%v, %q)", p, reason)
	}
	t.Setenv("CARLOS_DNSIMPLE_TOKEN", "tok")
	if p, reason := dnsProviderFromEnv(); p == nil {
		t.Fatalf("token set: want dnsimple provider, got nil (%s)", reason)
	} else if _, ok := p.(*dnsimpleDNS); !ok {
		t.Fatalf("token set: want *dnsimpleDNS, got %T", p)
	}
	t.Setenv("CARLOS_DNS_PROVIDER", "bogus")
	if p, reason := dnsProviderFromEnv(); p != nil || reason == "" {
		t.Fatalf("bogus provider: want (nil, reason), got (%v, %q)", p, reason)
	}
	// route53 selection is exercised in route53dns_test.go — constructing it
	// here would hit the AWS credential chain.
}

// fakeDNSimple is a minimal DNSimple v2 API: whoami, per-zone existence,
// record create/delete. It records mutations for assertions.
type fakeDNSimple struct {
	zones   map[string]bool // zone name → exists
	created []string        // "zone|name|content"
	deleted []int64
	nextID  int64
}

func (f *fakeDNSimple) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v2/whoami", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			t.Errorf("whoami auth header = %q", r.Header.Get("Authorization"))
		}
		fmt.Fprint(w, `{"data":{"account":{"id":42}}}`)
	})
	mux.HandleFunc("GET /v2/42/zones/{zone}", func(w http.ResponseWriter, r *http.Request) {
		if !f.zones[r.PathValue("zone")] {
			http.Error(w, `{"message":"not found"}`, 404)
			return
		}
		fmt.Fprintf(w, `{"data":{"name":%q}}`, r.PathValue("zone"))
	})
	mux.HandleFunc("POST /v2/42/zones/{zone}/records", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name, Type, Content string
			TTL                 int
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("create record body: %v", err)
		}
		f.nextID++
		f.created = append(f.created, fmt.Sprintf("%s|%s|%s", r.PathValue("zone"), body.Name, body.Content))
		w.WriteHeader(201)
		fmt.Fprintf(w, `{"data":{"id":%d}}`, f.nextID)
	})
	mux.HandleFunc("DELETE /v2/42/zones/{zone}/records/{id}", func(w http.ResponseWriter, r *http.Request) {
		var id int64
		fmt.Sscan(r.PathValue("id"), &id)
		f.deleted = append(f.deleted, id)
		w.WriteHeader(204)
	})
	return mux
}

// The per-account adaptation: the zone is discovered by suffix-walking fqdn
// against the API, so a challenge under abs.oncarlos.com lands in the
// oncarlos.com zone with the account label in the record NAME.
func TestDNSimplePresentDiscoversZone(t *testing.T) {
	fake := &fakeDNSimple{zones: map[string]bool{"oncarlos.com": true}}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	t.Setenv("CARLOS_DNSIMPLE_BASE", srv.URL)

	d := newDNSimpleDNS("tok")
	cleanup, err := d.present(context.Background(), "_acme-challenge.abs.oncarlos.com", "txtvalue")
	if err != nil {
		t.Fatalf("present: %v", err)
	}
	want := []string{"oncarlos.com|_acme-challenge.abs|txtvalue"}
	if !reflect.DeepEqual(fake.created, want) {
		t.Fatalf("created = %v, want %v", fake.created, want)
	}
	if err := cleanup(context.Background()); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if !reflect.DeepEqual(fake.deleted, []int64{1}) {
		t.Fatalf("deleted = %v, want [1]", fake.deleted)
	}
}

func TestDNSimplePresentNoZone(t *testing.T) {
	fake := &fakeDNSimple{zones: map[string]bool{}}
	srv := httptest.NewServer(fake.handler(t))
	defer srv.Close()
	t.Setenv("CARLOS_DNSIMPLE_BASE", srv.URL)

	d := newDNSimpleDNS("tok")
	if _, err := d.present(context.Background(), "_acme-challenge.abs.nowhere.example", "v"); err == nil {
		t.Fatal("present with no owning zone: want error, got nil")
	}
}
