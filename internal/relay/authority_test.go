package relay

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestAuthorityRoundTrip(t *testing.T) {
	s := newMemStore(t)
	ctx := context.Background()
	a, _, err := ReadAuthority(ctx, s)
	if err != nil || a != nil {
		t.Fatalf("absent = %v %v, want nil,nil", a, err)
	}
	body, _ := json.Marshal(Authority{Apps: []AuthorityApp{{Account: "abc", App: "meet", Incarnation: "0123456789abcdef", Regions: []string{"eu-west-1"}}}, WrittenAt: time.Unix(1_800_000_000, 0).UTC()})
	if _, err := s.Put(ctx, AuthorityKey, body, ""); err != nil {
		t.Fatal(err)
	}
	a, etag, err := ReadAuthority(ctx, s)
	if err != nil || etag == "" {
		t.Fatal(err)
	}
	if got, ok := a.Lookup("abc", "meet"); !ok || got.Incarnation != "0123456789abcdef" {
		t.Fatalf("lookup = %+v %v", got, ok)
	}
	if _, ok := a.Lookup("abc", "other"); ok {
		t.Fatal("unknown app found")
	}
}

func TestWriteHeartbeatTwice(t *testing.T) {
	s := newMemStore(t)
	ctx := context.Background()
	t0 := time.Unix(1_800_000_000, 0).UTC()
	if err := WriteHeartbeat(ctx, s, Heartbeat{Box: "box1", Region: "eu-west-1", ReadAt: t0}); err != nil {
		t.Fatalf("first write: %v", err)
	}
	t1 := t0.Add(30 * time.Second)
	if err := WriteHeartbeat(ctx, s, Heartbeat{Box: "box1", Region: "eu-west-1", ReadAt: t1}); err != nil {
		t.Fatalf("second write: %v", err)
	}
	body, _, err := s.Get(ctx, HeartbeatKey("box1"))
	if err != nil {
		t.Fatal(err)
	}
	var got Heartbeat
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !got.ReadAt.Equal(t1) {
		t.Fatalf("read_at = %v, want %v", got.ReadAt, t1)
	}
}

func TestLease(t *testing.T) {
	var l Lease
	t0 := time.Unix(1_800_000_000, 0)
	if l.Live(t0) {
		t.Fatal("never renewed should not be live")
	}
	l.Renew(t0)
	if !l.Live(t0.Add(14 * time.Minute)) {
		t.Fatal("14m should be live")
	}
	if l.Live(t0.Add(16 * time.Minute)) {
		t.Fatal("16m should not be live")
	}
}

// An owned environment's entry (team-scoped credentials §3a): the app's own
// entry answers Lookup, the environment's answers LookupIncarnation for its
// incarnation alone, and a record from before the field round-trips.
func TestAuthorityEnvironmentEntries(t *testing.T) {
	a := &Authority{Apps: []AuthorityApp{
		{Account: "abc", App: "meet", Incarnation: "0123456789abcdef", Regions: []string{"eu-west-1"}},
		{Account: "abc", App: "meet", Incarnation: "fedcba9876543210", Regions: []string{"eu-west-1"}, Environment: "team"},
	}}
	if got, ok := a.Lookup("abc", "meet"); !ok || got.Incarnation != "0123456789abcdef" || got.Environment != "" {
		t.Fatalf("Lookup = %+v, %v; want the app's own entry", got, ok)
	}
	if got, ok := a.LookupIncarnation("abc", "meet", "fedcba9876543210"); !ok || got.Environment != "team" {
		t.Fatalf("LookupIncarnation(team) = %+v, %v", got, ok)
	}
	if got, ok := a.LookupIncarnation("abc", "meet", "0123456789abcdef"); !ok || got.Environment != "" {
		t.Fatalf("LookupIncarnation(app) = %+v, %v", got, ok)
	}
	if _, ok := a.LookupIncarnation("abc", "meet", "0000000000000000"); ok {
		t.Fatal("an incarnation the record does not carry was found")
	}
	body, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	var back Authority
	if err := json.Unmarshal(body, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Apps) != 2 || back.Apps[1].Environment != "team" {
		t.Fatalf("round trip = %+v", back.Apps)
	}
	// Two identities, two keys, two suffixes.
	m := make([]byte, 32)
	for i := range m {
		m[i] = byte(i)
	}
	masters := []RegionMaster{{Region: "eu-west-1", Kid: "k1", Master: m}}
	urls := func(string) []string { return nil }
	appVal, appSuf, err := BuildConfigFor("abc", "meet", "0123456789abcdef", []string{"eu-west-1"}, masters, urls)
	if err != nil {
		t.Fatal(err)
	}
	envVal, envSuf, err := BuildConfigFor("abc", "meet", "fedcba9876543210", []string{"eu-west-1"}, masters, urls)
	if err != nil {
		t.Fatal(err)
	}
	ae, _ := ParseConfig(appVal)
	ee, _ := ParseConfig(envVal)
	if ae[0].Key == ee[0].Key || appSuf["eu-west-1"] == envSuf["eu-west-1"] {
		t.Fatal("the environment's identity shares the app's key or suffix")
	}
}
