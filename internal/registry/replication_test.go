package registry

import (
	"strings"
	"testing"
)

// TestUpsertPreservesReplication is the fence that makes the new door worth
// anything. The provisioning reconciler mints routes from instance records,
// records carry no replication class, and it re-Upserts every owned row on
// every pass. With a plain excluded.replication an operator's `daily` route
// would be back on the every-second default within seconds of the next serial
// bump — silently, and at roughly 100x the S3 traffic the setting was chosen
// to avoid (discussion #10). Same shape, same reason, as `environment`.
func TestUpsertPreservesReplication(t *testing.T) {
	r := openTestRegistry(t)
	host := "seapointish.example.com"
	if err := r.Upsert(Route{Host: host, Kind: "instance", App: "seapointish", Hibernate: true}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := r.SetReplication(host, ReplicationDaily); err != nil {
		t.Fatalf("SetReplication: %v", err)
	}

	// The reconciler's mint: a full-row Upsert built from an instance record,
	// which knows nothing about this column.
	if err := r.Upsert(Route{Host: host, Kind: "instance", App: "seapointish", Hibernate: true, Channel: "edge"}); err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	rt, err := r.Get(host)
	if err != nil || rt == nil {
		t.Fatalf("get: %+v %v", rt, err)
	}
	if rt.Replication != ReplicationDaily {
		t.Fatalf("replication = %q after a re-mint, want %q — a reconcile pass silently returned the route to the most expensive rung", rt.Replication, ReplicationDaily)
	}
	if rt.Channel != "edge" {
		t.Fatalf("channel = %q, want the re-mint's own value: preserving replication must not freeze the columns the reconciler DOES own", rt.Channel)
	}
}

// TestUpsertHonoursAnExplicitReplication: preservation is for the zero value
// only. A caller that carries a class still wins, exactly as with environment.
func TestUpsertHonoursAnExplicitReplication(t *testing.T) {
	r := openTestRegistry(t)
	host := "a.example.com"
	if err := r.Upsert(Route{Host: host, Replication: ReplicationDaily}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := r.Upsert(Route{Host: host, Replication: ReplicationBatched}); err != nil {
		t.Fatalf("re-upsert: %v", err)
	}
	rt, _ := r.Get(host)
	if rt.Replication != ReplicationBatched {
		t.Fatalf("replication = %q, want %q", rt.Replication, ReplicationBatched)
	}
}

// TestSetReplicationValidates: the value reaches internal/activator's
// replicationSyncInterval, which answers anything it does not recognise with
// litestream's default — so an unvalidated write is a route that quietly
// never leaves the most expensive rung. SetUnit validates for the same
// reason; SetBacking does not need to, because its two legal values are
// compared at every door.
func TestSetReplicationValidates(t *testing.T) {
	r := openTestRegistry(t)
	host := "a.example.com"
	if err := r.Upsert(Route{Host: host}); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	err := r.SetReplication(host, "dayly")
	if err == nil {
		t.Fatal("SetReplication accepted an unknown class")
	}
	for _, want := range ReplicationClasses() {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not list %q", err, want)
		}
	}
	rt, _ := r.Get(host)
	if rt.Replication != "" {
		t.Fatalf("a refused write still landed: %q", rt.Replication)
	}

	// "" is legal: it is the column's default and the state a cleared route
	// returns to.
	if err := r.SetReplication(host, ReplicationBatched); err != nil {
		t.Fatalf("SetReplication batched: %v", err)
	}
	if err := r.SetReplication(host, ReplicationDefault); err != nil {
		t.Fatalf("SetReplication to the default: %v", err)
	}
	rt, _ = r.Get(host)
	if rt.Replication != "" {
		t.Fatalf("clear left %q", rt.Replication)
	}
}

// TestSetReplicationUnknownHost: like SetChannel and SetUnit, this is a
// setter a human types a hostname into, so an unknown host is an error rather
// than a silent no-op.
func TestSetReplicationUnknownHost(t *testing.T) {
	r := openTestRegistry(t)
	err := r.SetReplication("nope.example.com", ReplicationDaily)
	if err == nil || !strings.Contains(err.Error(), "nope.example.com") {
		t.Fatalf("SetReplication(unknown host) = %v, want an error naming the host", err)
	}
}

// TestValidReplicationVocabulary pins the set itself. It lives here now
// rather than unexported in internal/activator, because a setter and a reader
// with two independent spellings of the same three strings is how they drift
// into disagreeing about what `daily` means.
func TestValidReplicationVocabulary(t *testing.T) {
	for _, ok := range []string{"", "stream", "batched", "daily"} {
		if !ValidReplication(ok) {
			t.Errorf("ValidReplication(%q) = false", ok)
		}
	}
	for _, bad := range []string{"dayly", "STREAM", "hourly", "none", "5m"} {
		if ValidReplication(bad) {
			t.Errorf("ValidReplication(%q) = true", bad)
		}
	}
	// The default is deliberately absent from the offered list: it is what a
	// route has before anyone chooses, and the way back to it is the CLI's
	// clear sentinel, not a name to type.
	for _, c := range ReplicationClasses() {
		if c == ReplicationDefault {
			t.Errorf("ReplicationClasses() offers the default as a rung to type")
		}
	}
	if len(ReplicationClasses()) != 3 {
		t.Errorf("ReplicationClasses() = %v, want the three rungs", ReplicationClasses())
	}
}
