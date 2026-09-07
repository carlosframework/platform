package appconfig

import (
	"context"
	"crypto/ecdh"
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/relay"
	"github.com/carlosframework/platform/internal/release"
)

// syncRelayTestKeys generates and parses a config-crypto keypair, the same
// shape TestSyncWritesFileAndRestartsOnChange (sync_test.go) uses.
func syncRelayTestKeys(t *testing.T) (*ecdh.PrivateKey, *ecdh.PublicKey) {
	t.Helper()
	privB64, pubB64, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	priv, err := ParsePrivateKey(privB64, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	pub, err := ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}
	return priv, pub
}

// sealRelayConfig builds CARLOS_RELAY's value with relay.BuildConfig (the
// same helper relayConfigValue, internal/console/relayops.go, calls) and
// seals it into acct/app's config bundle, returning the suffixes
// BuildConfig issued so tests can compare against what a sync pass's ack
// names back.
func sealRelayConfig(t *testing.T, ctx context.Context, s release.Store, pub *ecdh.PublicKey, acct, app string, rec *relay.Record, masters []relay.RegionMaster) map[string]string {
	t.Helper()
	value, suffixes, err := relay.BuildConfig(acct, app, rec, masters, func(region string) []string {
		return []string{"turn:" + region + ".relay.example.com:3478"}
	})
	if err != nil {
		t.Fatalf("relay.BuildConfig: %v", err)
	}
	envelope, err := Seal(pub, []byte(value))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if err := SetSecret(ctx, s, acct, app, map[string]string{"CARLOS_RELAY": envelope}); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	return suffixes
}

func TestSyncWritesConfigAckNamingRelaySuffixes(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()

	priv, pub := syncRelayTestKeys(t)

	rec := &relay.Record{Enabled: true, Incarnation: "inc00001", Regions: []string{"eu-west-1"}}
	masters := []relay.RegionMaster{{Region: "eu-west-1", Kid: "k1", Master: []byte("0123456789abcdef0123456789abcdef")}}
	wantSuffixes := sealRelayConfig(t, ctx, s, pub, "abc", "meet", rec, masters)
	if wantSuffixes["eu-west-1"] == "" {
		t.Fatalf("sealRelayConfig issued no suffix for eu-west-1: %v", wantSuffixes)
	}

	if err := reg.Upsert(registry.Route{
		Host: "meet.example.com", Kind: "instance", App: "meet", Account: "abc", Status: "ready",
		Backing: registry.BackingUnit,
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	var acks []ConfigAck
	ack := func(a ConfigAck) { acks = append(acks, a) }
	restart := func(host string) error { return nil }
	if err := Sync(ctx, reg, s, priv, envDir, restart, ack); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	if len(acks) != 1 {
		t.Fatalf("acks = %d, want 1: %+v", len(acks), acks)
	}
	got := acks[0]
	if got.Host != "meet.example.com" {
		t.Fatalf("ack.Host = %q, want meet.example.com", got.Host)
	}
	if got.Shape != "unit" {
		t.Fatalf("ack.Shape = %q, want unit", got.Shape)
	}
	if !got.Restarted {
		t.Fatalf("ack.Restarted = false, want true")
	}
	if got.RestartError != "" {
		t.Fatalf("ack.RestartError = %q, want empty", got.RestartError)
	}
	if got.RelaySuffixes["eu-west-1"] != wantSuffixes["eu-west-1"] {
		t.Fatalf("ack.RelaySuffixes[eu-west-1] = %q, want %q", got.RelaySuffixes["eu-west-1"], wantSuffixes["eu-west-1"])
	}
	// The identity is account:app:incarnation:kid (spec §5) — a kid alone
	// would not distinguish a re-enable, so the whole thing must be there.
	if !strings.Contains(got.RelaySuffixes["eu-west-1"], "abc:meet:inc00001:k1") {
		t.Fatalf("ack.RelaySuffixes[eu-west-1] = %q, want it to name abc:meet:inc00001:k1", got.RelaySuffixes["eu-west-1"])
	}
}

func TestSyncAckReportsRestartFailure(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()

	priv, pub := syncRelayTestKeys(t)
	rec := &relay.Record{Enabled: true, Incarnation: "inc00002", Regions: []string{"eu-west-1"}}
	masters := []relay.RegionMaster{{Region: "eu-west-1", Kid: "k1", Master: []byte("0123456789abcdef0123456789abcdef")}}
	sealRelayConfig(t, ctx, s, pub, "abc", "meet", rec, masters)

	if err := reg.Upsert(registry.Route{
		Host: "meet.example.com", Kind: "instance", App: "meet", Account: "abc", Status: "ready",
		Backing: registry.BackingUnit,
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	var acks []ConfigAck
	ack := func(a ConfigAck) { acks = append(acks, a) }
	restartErr := errors.New("systemctl try-restart carlos-app@meet.example.com: exit status 1")
	restart := func(host string) error { return restartErr }
	if err := Sync(ctx, reg, s, priv, envDir, restart, ack); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	if len(acks) != 1 {
		t.Fatalf("acks = %d, want 1: %+v", len(acks), acks)
	}
	got := acks[0]
	if got.Restarted {
		t.Fatalf("ack.Restarted = true, want false on a failed restart")
	}
	if got.RestartError != restartErr.Error() {
		t.Fatalf("ack.RestartError = %q, want %q", got.RestartError, restartErr.Error())
	}
}

func TestSyncAckWithoutRelayHasNilSuffixes(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()

	priv, _ := syncRelayTestKeys(t)
	if err := SetEnv(ctx, s, "abc", "meet", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "meet.example.com", Kind: "instance", App: "meet", Account: "abc", Status: "ready",
		Backing: registry.BackingUnit,
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	var acks []ConfigAck
	ack := func(a ConfigAck) { acks = append(acks, a) }
	restart := func(host string) error { return nil }
	if err := Sync(ctx, reg, s, priv, envDir, restart, ack); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	if len(acks) != 1 {
		t.Fatalf("acks = %d, want 1: %+v", len(acks), acks)
	}
	if acks[0].RelaySuffixes != nil {
		t.Fatalf("ack.RelaySuffixes = %+v, want nil (no CARLOS_RELAY entry)", acks[0].RelaySuffixes)
	}
}

// TestSyncAckHibernatingRouteReportsNoRestart is spec §5's "hibernating,
// delivered on wake" case: try-restart on an inactive unit exits 0 having
// restarted nothing (sync.go's own long-standing comment on the restart
// call), so a hibernating route's ack must not read as an ordinary
// Restarted:true adoption — it has to say the config landed but nothing
// woke to run it.
func TestSyncAckHibernatingRouteReportsNoRestart(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := testRegistry(t)
	envDir := t.TempDir()

	priv, pub := syncRelayTestKeys(t)
	rec := &relay.Record{Enabled: true, Incarnation: "inc00005", Regions: []string{"eu-west-1"}}
	masters := []relay.RegionMaster{{Region: "eu-west-1", Kid: "k1", Master: []byte("0123456789abcdef0123456789abcdef")}}
	sealRelayConfig(t, ctx, s, pub, "abc", "meet", rec, masters)

	if err := reg.Upsert(registry.Route{
		Host: "meet.example.com", Kind: "instance", App: "meet", Account: "abc", Status: "ready",
		Backing: registry.BackingUnit, Hibernate: true,
	}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	var acks []ConfigAck
	ack := func(a ConfigAck) { acks = append(acks, a) }
	// try-restart on a hibernating (inactive) unit exits 0 having done
	// nothing — the no-op restart callers everywhere in this package rely
	// on returning nil for.
	restart := func(host string) error { return nil }
	if err := Sync(ctx, reg, s, priv, envDir, restart, ack); err != nil {
		t.Fatalf("Sync: %v", err)
	}

	if len(acks) != 1 {
		t.Fatalf("acks = %d, want 1: %+v", len(acks), acks)
	}
	got := acks[0]
	if !got.Hibernating {
		t.Fatalf("ack.Hibernating = false, want true")
	}
	if got.Restarted {
		t.Fatalf("ack.Restarted = true, want false — the route was asleep, nothing actually restarted")
	}
	if got.RestartError != "" {
		t.Fatalf("ack.RestartError = %q, want empty", got.RestartError)
	}
}
