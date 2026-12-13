package appconfig

import (
	"context"
	"crypto/ecdh"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/relay"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/secretseal"
)

// The render chain opens every envelope version with the key that version
// needs (OpenKeys): CSB2 with CARLOS_SECRETS_KEY, CSB3 with
// CARLOS_SECRETS_KEM_KEY. Nothing in production writes CSB3 yet, so these
// tests seal it themselves with secretseal, the way a CSB3 sealer will.

// csb3Keys mints one P-256 key and one KEM key.
func csb3Keys(t *testing.T) (*ecdh.PrivateKey, *secretseal.PrivateKey) {
	t.Helper()
	p, err := ecdh.P256().GenerateKey(randReader)
	if err != nil {
		t.Fatal(err)
	}
	k, err := secretseal.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	return p, k
}

// csb3Var seals plain for b to kem, naming kem as the recipient the way a
// stored secret always names its key (Var.SealedTo).
func csb3Var(t *testing.T, kem *secretseal.PrivateKey, b Binding, plain string) Var {
	t.Helper()
	env, err := secretseal.Seal(kem.PublicKey(), secretseal.Binding{Account: b.Account, App: b.App}, []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	if v := EnvelopeVersionOf(env); v != EnvelopeCSB3 {
		t.Fatalf("secretseal.Seal wrote %v, want CSB3", v)
	}
	return Var{Kind: "secret", Envelope: env, SealedTo: kem.PublicKey().Fingerprint()}
}

// csb2Var seals plain for b to p256 as today's sealer does.
func csb2Var(t *testing.T, p256 *ecdh.PrivateKey, b Binding, plain string) Var {
	t.Helper()
	env, err := SealBound(p256.PublicKey(), b, []byte(plain))
	if err != nil {
		t.Fatal(err)
	}
	return Var{Kind: "secret", Envelope: env, SealedTo: KeyFingerprint(p256.PublicKey())}
}

func TestRenderEnvOpensMixedVersions(t *testing.T) {
	p, k := csb3Keys(t)
	b := Binding{Account: "bab", App: "shop"}
	m := &Manifest{Vars: map[string]Var{
		"A_PLAIN": {Kind: "env", Value: "one"},
		"B_CSB2":  csb2Var(t, p, b, "two"),
		"C_CSB3":  csb3Var(t, k, b, "three"),
	}}
	got, err := RenderEnv(m, testKeys(t, p, k), b)
	if err != nil {
		t.Fatalf("RenderEnv: %v", err)
	}
	if want := "A_PLAIN=one\nB_CSB2=two\nC_CSB3=three\n"; string(got) != want {
		t.Fatalf("rendered %q, want %q", got, want)
	}
}

func TestRenderEnvSingleKeyConfigurations(t *testing.T) {
	p, k := csb3Keys(t)
	b := Binding{Account: "bab", App: "shop"}

	t.Run("P-256 only, a CSB3 var", func(t *testing.T) {
		m := &Manifest{Vars: map[string]Var{
			"DB_PASSWORD": csb2Var(t, p, b, "two"),
			"API_TOKEN":   csb3Var(t, k, b, "three"),
		}}
		got, err := RenderEnv(m, testKeys(t, p, nil), b)
		if !errors.Is(err, ErrNoKEMKey) {
			t.Fatalf("err = %v, want ErrNoKEMKey", err)
		}
		if !strings.Contains(err.Error(), "API_TOKEN") {
			t.Errorf("err = %q, want it to name API_TOKEN", err)
		}
		if got != nil {
			t.Errorf("rendered %q, want nothing", got)
		}
	})
	t.Run("KEM only, a CSB2 var", func(t *testing.T) {
		m := &Manifest{Vars: map[string]Var{
			"DB_PASSWORD": csb2Var(t, p, b, "two"),
			"API_TOKEN":   csb3Var(t, k, b, "three"),
		}}
		got, err := RenderEnv(m, testKeys(t, nil, k), b)
		if !errors.Is(err, ErrNoSecretsKey) {
			t.Fatalf("err = %v, want ErrNoSecretsKey", err)
		}
		if !strings.Contains(err.Error(), "DB_PASSWORD") {
			t.Errorf("err = %q, want it to name DB_PASSWORD", err)
		}
		if got != nil {
			t.Errorf("rendered %q, want nothing", got)
		}
	})
	t.Run("KEM only, CSB3 vars only", func(t *testing.T) {
		m := &Manifest{Vars: map[string]Var{
			"API_TOKEN": csb3Var(t, k, b, "three"),
			"MODE":      {Kind: "env", Value: "live"},
		}}
		got, err := RenderEnv(m, testKeys(t, nil, k), b)
		if err != nil {
			t.Fatalf("RenderEnv: %v", err)
		}
		if want := "API_TOKEN=three\nMODE=live\n"; string(got) != want {
			t.Fatalf("rendered %q, want %q", got, want)
		}
	})
}

func TestRenderEnvCSB3ClaimMismatch(t *testing.T) {
	p, k := csb3Keys(t)
	_, other := csb3Keys(t)
	b := Binding{Account: "bab", App: "shop"}
	v := csb3Var(t, k, b, "three")
	v.SealedTo = other.PublicKey().Fingerprint()
	m := &Manifest{Vars: map[string]Var{"API_TOKEN": v, "MODE": {Kind: "env", Value: "live"}}}

	got, err := RenderEnv(m, testKeys(t, p, k), b)
	var mismatch *RecipientMismatchError
	if !errors.As(err, &mismatch) {
		t.Fatalf("err = %v, want a *RecipientMismatchError", err)
	}
	if mismatch.Claimed != other.PublicKey().Fingerprint() || mismatch.Held != k.PublicKey().Fingerprint() {
		t.Errorf("mismatch = %+v, want claimed %s held %s", mismatch, other.PublicKey().Fingerprint(), k.PublicKey().Fingerprint())
	}
	if got != nil {
		t.Errorf("rendered %q, want nothing", got)
	}
}

func TestCanProvideConfigCSB3WithoutKEM(t *testing.T) {
	e := newCanProvideEnv(t)
	ctx := context.Background()
	_, k := csb3Keys(t)
	e.put(Key("bab", "shop"), Manifest{App: "shop", Vars: map[string]Var{
		"DB":        e.secret("pw"),
		"API_TOKEN": csb3Var(t, k, Binding{Account: "bab", App: "shop"}, "three"),
	}})

	err := CanProvideConfig(ctx, e.s, testKeys(t, e.priv, nil), KeyOK, "bab", "shop", "", "a.example.com")
	if got := reasonOf(t, err); got != ReasonCannotOpen {
		t.Errorf("reason = %q, want %q", got, ReasonCannotOpen)
	}
	if !errors.Is(err, ErrNoKEMKey) {
		t.Errorf("err = %v, want it to wrap ErrNoKEMKey", err)
	}
	// With the KEM key as well the same config is providable.
	if err := CanProvideConfig(ctx, e.s, testKeys(t, e.priv, k), KeyOK, "bab", "shop", "", "a.example.com"); err != nil {
		t.Errorf("both keys: %v", err)
	}
}

func TestSyncExecDeliversCSB3(t *testing.T) {
	ctx, s, reg, dd, _, _ := execKit(t)
	p, k := csb3Keys(t)
	if err := SetSecret(ctx, s, "bab", "eleven", map[string]Var{
		"API_TOKEN": csb3Var(t, k, Binding{Account: "bab", App: "eleven"}, "three"),
	}); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	rt := registry.Route{Host: "inst.example.com", Kind: "instance", App: "eleven", Account: "bab",
		Status: "ready", Socket: "/run/carlos/inst.sock"}
	if err := reg.Upsert(rt); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := SyncExec(ctx, reg, s, testKeys(t, p, k), dd, func(string) error { return nil }, "", nil); err != nil {
		t.Fatalf("SyncExec: %v", err)
	}
	got, err := os.ReadFile(ConfigEnvPath(dd, rt))
	if err != nil {
		t.Fatalf("read config file: %v", err)
	}
	if !strings.Contains(string(got), "API_TOKEN=three\n") {
		t.Fatalf("%s = %q, want it to carry API_TOKEN=three", ConfigEnvPath(dd, rt), got)
	}
}

func TestSyncUnitsDeliversCSB3(t *testing.T) {
	ctx, s, reg, envDir, priv := unitKit(t)
	_, k := csb3Keys(t)
	if err := SetSecret(ctx, s, "bab", "relay", map[string]Var{
		"API_TOKEN": csb3Var(t, k, Binding{Account: "bab", App: "relay"}, "three"),
	}); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	f := newFakeUnits(t)
	f.states["relay.service"] = UnitState{ID: "relay.service", LoadState: "loaded"}
	stampDeclared(t, f, reg, "relay.example.com", "relay.service", nil)

	if err := SyncUnits(ctx, reg, s, testKeys(t, priv, k), envDir, noHostRestart(t), nil, f.ops()); err != nil {
		t.Fatalf("SyncUnits: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(envDir, "relay.example.com.env"))
	if want := "API_TOKEN=three\nLOG_LEVEL=debug\nCARLOS_PURGE=header\n"; err != nil || string(got) != want {
		t.Fatalf("env file = %q, %v; want %q", got, err, want)
	}
}

// sealRelayConfigCSB3 is sealRelayConfig (configack_test.go) with the
// CARLOS_RELAY value sealed CSB3 to kem.
func sealRelayConfigCSB3(t *testing.T, ctx context.Context, s release.Store, kem *secretseal.PrivateKey, acct, app string, rec *relay.Record, masters []relay.RegionMaster) map[string]string {
	t.Helper()
	value, suffixes, err := relay.BuildConfig(acct, app, rec, masters, func(region string) []string {
		return []string{"turn:" + region + ".relay.example.com:3478"}
	})
	if err != nil {
		t.Fatalf("relay.BuildConfig: %v", err)
	}
	if err := SetSecret(ctx, s, acct, app, map[string]Var{"CARLOS_RELAY": csb3Var(t, kem, Binding{Account: acct, App: app}, value)}); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	return suffixes
}

// checkRelayAck is the relay assertion TestSyncWritesConfigAckNamingRelaySuffixes
// and TestSyncExecWritesConfigAckForSocketExecRoute make.
func checkRelayAck(t *testing.T, acks []ConfigAck, wantSuffixes map[string]string, identity string) {
	t.Helper()
	if len(acks) != 1 {
		t.Fatalf("acks = %d, want 1: %+v", len(acks), acks)
	}
	got := acks[0].RelaySuffixes["eu-west-1"]
	if got == "" || got != wantSuffixes["eu-west-1"] {
		t.Fatalf("ack.RelaySuffixes[eu-west-1] = %q, want %q", got, wantSuffixes["eu-west-1"])
	}
	if !strings.Contains(got, identity) {
		t.Fatalf("ack.RelaySuffixes[eu-west-1] = %q, want it to name %s", got, identity)
	}
}

func TestSyncAckRelaySuffixesFromCSB3(t *testing.T) {
	setup := func(t *testing.T) (context.Context, *registry.Registry, release.Store, string, *ecdh.PrivateKey, *secretseal.PrivateKey, map[string]string) {
		s := release.NewDirStore(t.TempDir())
		ctx := context.Background()
		reg := testRegistry(t)
		p, k := csb3Keys(t)
		rec := &relay.Record{Enabled: true, Incarnation: "inc00001", Regions: []string{"eu-west-1"}}
		masters := []relay.RegionMaster{{Region: "eu-west-1", Kid: "k1", Master: []byte("0123456789abcdef0123456789abcdef")}}
		want := sealRelayConfigCSB3(t, ctx, s, k, "abc", "meet", rec, masters)
		if err := reg.Upsert(registry.Route{
			Host: "meet.example.com", Kind: "instance", App: "meet", Account: "abc", Status: "ready",
			Backing: registry.BackingUnit,
		}); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
		return ctx, reg, s, t.TempDir(), p, k, want
	}

	t.Run("both keys", func(t *testing.T) {
		ctx, reg, s, envDir, p, k, want := setup(t)
		var acks []ConfigAck
		if err := Sync(ctx, reg, s, testKeys(t, p, k), envDir, func(string) error { return nil }, func(a ConfigAck) { acks = append(acks, a) }); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		checkRelayAck(t, acks, want, "abc:meet:inc00001:k1")
	})
	t.Run("P-256 only", func(t *testing.T) {
		ctx, reg, s, envDir, p, _, _ := setup(t)
		var acks []ConfigAck
		var err error
		out := captureStdout(t, func() {
			err = Sync(ctx, reg, s, testKeys(t, p, nil), envDir, func(string) error { return nil }, func(a ConfigAck) { acks = append(acks, a) })
		})
		if err != nil {
			t.Fatalf("Sync: %v (the legacy pass logs a route's render failure and goes on)", err)
		}
		if !strings.Contains(out, "decrypt CARLOS_RELAY: "+ErrNoKEMKey.Error()) {
			t.Errorf("logged %q, want the CARLOS_RELAY render failure naming ErrNoKEMKey", out)
		}
		if len(acks) != 0 {
			t.Errorf("acks = %+v, want none: a route that did not render is not acked", acks)
		}
		if _, err := os.Stat(filepath.Join(envDir, "meet.example.com.env")); !os.IsNotExist(err) {
			t.Errorf("env file stat = %v, want it never written", err)
		}
	})
}

func TestSyncExecAckRelaySuffixesFromCSB3(t *testing.T) {
	setup := func(t *testing.T) (context.Context, *registry.Registry, release.Store, string, registry.Route, *ecdh.PrivateKey, *secretseal.PrivateKey, map[string]string) {
		ctx, s, reg, dd, _, _ := execKit(t)
		p, k := csb3Keys(t)
		rec := &relay.Record{Enabled: true, Incarnation: "inc00003", Regions: []string{"eu-west-1"}}
		masters := []relay.RegionMaster{{Region: "eu-west-1", Kid: "k1", Master: []byte("0123456789abcdef0123456789abcdef")}}
		want := sealRelayConfigCSB3(t, ctx, s, k, "bab", "eleven", rec, masters)
		rt := registry.Route{Host: "inst.example.com", Kind: "instance", App: "eleven", Account: "bab",
			Status: "ready", Socket: "/run/carlos/inst.sock"}
		if err := reg.Upsert(rt); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
		return ctx, reg, s, dd, rt, p, k, want
	}

	t.Run("both keys", func(t *testing.T) {
		ctx, reg, s, dd, _, p, k, want := setup(t)
		var acks []ConfigAck
		if err := SyncExec(ctx, reg, s, testKeys(t, p, k), dd, func(string) error { return nil }, "", func(a ConfigAck) { acks = append(acks, a) }); err != nil {
			t.Fatalf("SyncExec: %v", err)
		}
		checkRelayAck(t, acks, want, "bab:eleven:inc00003:k1")
		if acks[0].Shape != "socket-exec" || !acks[0].Restarted {
			t.Errorf("ack shape %q restarted %v, want socket-exec, true", acks[0].Shape, acks[0].Restarted)
		}
	})
	t.Run("P-256 only", func(t *testing.T) {
		ctx, reg, s, dd, rt, p, _, _ := setup(t)
		var acks []ConfigAck
		var err error
		out := captureStdout(t, func() {
			err = SyncExec(ctx, reg, s, testKeys(t, p, nil), dd, func(string) error { return nil }, "", func(a ConfigAck) { acks = append(acks, a) })
		})
		if err != nil {
			t.Fatalf("SyncExec: %v (the legacy pass logs a route's render failure and goes on)", err)
		}
		if !strings.Contains(out, "decrypt CARLOS_RELAY: "+ErrNoKEMKey.Error()) {
			t.Errorf("logged %q, want the CARLOS_RELAY render failure naming ErrNoKEMKey", out)
		}
		if len(acks) != 0 {
			t.Errorf("acks = %+v, want none: a route that did not render is not acked", acks)
		}
		if _, err := os.Stat(ConfigEnvPath(dd, rt)); !os.IsNotExist(err) {
			t.Errorf("config file stat = %v, want it never written", err)
		}
	})
}
