package edge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"golang.org/x/crypto/acme/autocert"
)

func TestG3ReplayWildcards(t *testing.T) {
	t.Setenv("CARLOS_WILDCARD_DOMAINS", "")
	t.Setenv("CARLOS_STEERING_ZONE_ID", "")
	t.Setenv("PLATFORM_APPS_DOMAIN", "oncarlos.test")
	t.Setenv("CARLOS_DNS_PROVIDER", "")
	t.Setenv("CARLOS_DNSIMPLE_TOKEN", "")
	t.Setenv("CARLOS_ACME_DELEGATION_ZONE", "acme.example.test")
	raw, err := os.ReadFile("../host/testdata/g3-replay.json")
	if err != nil {
		t.Fatal(err)
	}
	var shapes map[string]map[string]any
	if err = json.Unmarshal(raw, &shapes); err != nil {
		t.Fatal(err)
	}
	store := release.NewDirStore(t.TempDir())
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	hm := newHomeMap(store, "replay-observer")
	e.homes.Store(hm)
	put := func(f map[string]any) {
		t.Helper()
		body, e := json.Marshal(f)
		if e != nil {
			t.Fatal(e)
		}
		key := edgesfile.Key(f["box"].(string))
		_, tag, _ := store.Get(t.Context(), key)
		if _, e = store.Put(t.Context(), key, body, tag); e != nil {
			t.Fatal(e)
		}
	}
	for _, name := range []string{"fixed-ie", "fixed-us", "fixed-au", "fixed-uk"} {
		put(shapes[name])
	}
	if err = hm.poll(t.Context()); err != nil {
		t.Fatal(err)
	}
	cache := autocert.DirCache(t.TempDir())
	e.issuer = func() (context.Context, bool) { return nil, false }
	w := newWildcardFromEnv(e, cache)
	if w == nil {
		t.Fatal("wildcard constructor was inert")
	}
	w.issuer = func() (context.Context, bool) { return nil, false }
	w.refresh()
	parents := w.currentParents()
	if len(parents) != 49 {
		t.Fatalf("want 45 account and 4 delegated parents: %v", parents)
	}
	certs := map[string][]byte{}
	for _, p := range parents {
		cert, key := selfSignedWildcard(t, p, time.Now().Add(90*24*time.Hour))
		body, e := encodeWildcardPEM(cert, key)
		if e != nil {
			t.Fatal(e)
		}
		certs[p] = body
		if e = cache.Put(t.Context(), wildcardPEMKey(p), body); e != nil {
			t.Fatal(e)
		}
	}
	hm.setHostsWake(w.refresh)
	record := provision.Record{Schema: 1, Account: "bab", App: "replay", Host: "churn.tcw.oncarlos.test", Channel: "stable", CreatedAt: time.Now()}
	if err = provision.CreateRecord(t.Context(), store, record); err != nil {
		t.Fatal(err)
	}
	for cycle := 0; cycle <= 10; cycle++ {
		if cycle > 0 {
			record.Channel = fmt.Sprintf("churn-%d", cycle)
			_, tag, e := store.Get(t.Context(), provision.RecordKey(record.Account, record.App, record.Host))
			if e != nil {
				t.Fatal(e)
			}
			if e = provision.UpdateRecord(t.Context(), store, record, tag); e != nil {
				t.Fatal(e)
			}
		}
		if cycle == 1 {
			for i := 0; i < 3; i++ {
				body, _ := json.Marshal(shapes["member"])
				var f map[string]any
				if err = json.Unmarshal(body, &f); err != nil {
					t.Fatal(err)
				}
				f["box"] = fmt.Sprintf("g-%020x", i+1)
				f["box_id"] = f["box"]
				f["eip"] = fmt.Sprintf("203.0.113.%d", i+1)
				put(f)
			}
		}
		if cycle == 6 {
			if err = store.Delete(t.Context(), edgesfile.Key("g-00000000000000000003")); err != nil {
				t.Fatal(err)
			}
		}
		if err = hm.poll(t.Context()); err != nil {
			t.Fatal(err)
		}
		w.refresh()
		w.pass()
		if !reflect.DeepEqual(parents, w.currentParents()) {
			t.Fatalf("cycle %d wildcard parents changed", cycle)
		}
		for _, p := range parents {
			cert := w.certFor("probe." + p)
			if cert == nil || !coversParent(cert, p) {
				t.Fatalf("cycle %d missing wildcard %s", cycle, p)
			}
			got, e := cache.Get(t.Context(), wildcardPEMKey(p))
			if e != nil || !bytes.Equal(got, certs[p]) {
				t.Fatalf("cycle %d wildcard PEM changed: %s %v", cycle, p, e)
			}
		}
		for _, h := range hm.Hosts() {
			if strings.HasPrefix(h, "*.") {
				t.Fatalf("wildcard treated as platform host: %s", h)
			}
		}
	}
	t.Logf("11 cycles: %d account/delegated wildcard parents and cached certificates unchanged", len(parents))
}
