package edge

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestBackhaulSuspectBounds(t *testing.T) {
	m := &homeMap{}
	now := time.Now()
	m.markBackhaulSuspect("first", now)
	if !m.backhaulSuspect("first", now.Add(60*time.Second-time.Nanosecond)) {
		t.Fatal("suspect expired before 60 seconds")
	}
	if m.backhaulSuspect("first", now.Add(60*time.Second)) {
		t.Fatal("suspect survived exact 60-second boundary")
	}
	for i := 0; i < 50_000; i++ {
		m.markBackhaulSuspect(fmt.Sprint(i), now.Add(time.Duration(i)))
	}
	m.markBackhaulSuspect("0", now.Add(time.Second))
	m.markBackhaulSuspect("extra", now.Add(2*time.Second))
	if len(m.backhaulSuspects) != 50_000 || m.backhaulSuspect("1", now) || !m.backhaulSuspect("0", now) {
		t.Fatal("suspect cap or refresh eviction order changed")
	}
}

func TestBackhaulSuspectConcurrent(t *testing.T) {
	m := &homeMap{}
	now := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				ref := fmt.Sprint(j)
				m.markBackhaulSuspect(ref, now)
				m.backhaulSuspect(ref, now)
				m.backhaulSuspect(ref, now.Add(time.Minute))
			}
		}()
	}
	wg.Wait()
	if len(m.backhaulSuspects) > 200 {
		t.Fatal("suspect map grew beyond distinct references")
	}
}

func TestBackhaulFallbackWildcardAuthority(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	for _, ref := range []string{"annie", "betty", "closed"} {
		admitted, app, stamp := true, "shop", 0
		if ref == "closed" {
			admitted, app, stamp = false, "other", 100
		}
		putJSON(t, store, "control/edges/"+ref+".json", fmt.Sprintf(`{"v":1,"box":%q,"eip":"127.0.0.1","region":"eu","placement":"p","data_bucket":"data","secrets_key_fp":"fp","box_role":"serve","admitted":%t,"drained":false,"generation":%q,"hosts":{"*.test":{"role":"home","account":"acct","app":%q,"stamp":%d}}}`, ref, admitted, time.Now().Format(time.RFC3339Nano), app, stamp))
	}
	m := newHomeMap(store, "sender")
	refreshHomeMap(t, m)
	if _, ref, ok := m.Home("app.test"); !ok || ref != "annie" {
		t.Fatalf("normal home=%s %t", ref, ok)
	}
	if _, ref, ok := m.backhaulAlternative("app.test", "annie", backhaulOwnerOf(m.resolveName("app.test", nil, false).Authority), time.Now()); !ok || ref != "betty" {
		t.Fatalf("alternate=%s %t, want betty under original wildcard owner", ref, ok)
	}
}
