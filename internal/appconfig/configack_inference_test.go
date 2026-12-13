package appconfig

import (
	"context"
	"crypto/ecdh"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The fixture key's secret: 43 base64url characters, the cik1 shape. No
// ack, error or identity may ever contain it.
const (
	inferenceTestSecret   = "S3cr3tS3cr3tS3cr3tS3cr3tS3cr3tS3cr3tS3cr3tX"
	inferenceTestKey      = "cik1.abc.meet.0123456789abcdef." + inferenceTestSecret
	inferenceTestIdentity = "abc:meet:inc00001:0123456789abcdef"
)

// inferenceValue is CARLOS_INFERENCE's rendered value (spec §2.1): standard
// base64 of {"url","key","identity"}.
func inferenceValue(t *testing.T, identity string) string {
	t.Helper()
	raw, err := json.Marshal(map[string]string{
		"url":      "https://inference.example.com/v1",
		"key":      inferenceTestKey,
		"identity": identity,
	})
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

// sealedInferenceManifest is a manifest whose CARLOS_INFERENCE is a sealed
// secret entry bound to abc/meet, the way appconfig.Apply stores it.
func sealedInferenceManifest(t *testing.T, pub *ecdh.PublicKey, value string) *Manifest {
	t.Helper()
	envelope, err := Seal(pub, Binding{Account: "abc", App: "meet"}, []byte(value))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	return &Manifest{Vars: map[string]Var{carlosInferenceVar: {Kind: "secret", Envelope: envelope}}}
}

func TestInferenceIdentityFromVar(t *testing.T) {
	priv, pub := syncRelayTestKeys(t)
	b := Binding{Account: "abc", App: "meet"}

	t.Run("sealed value gives its identity", func(t *testing.T) {
		got, err := inferenceIdentityFromVar(sealedInferenceManifest(t, pub, inferenceValue(t, inferenceTestIdentity)), testKeys(t, priv, nil), b)
		if err != nil {
			t.Fatalf("inferenceIdentityFromVar: %v", err)
		}
		if got != inferenceTestIdentity {
			t.Fatalf("identity = %q, want %q", got, inferenceTestIdentity)
		}
	})

	t.Run("env value gives its identity", func(t *testing.T) {
		m := &Manifest{Vars: map[string]Var{carlosInferenceVar: {Kind: "env", Value: inferenceValue(t, inferenceTestIdentity)}}}
		got, err := inferenceIdentityFromVar(m, testKeys(t, priv, nil), b)
		if err != nil || got != inferenceTestIdentity {
			t.Fatalf("inferenceIdentityFromVar = %q, %v; want %q, nil", got, err, inferenceTestIdentity)
		}
	})

	t.Run("no var gives empty and nil", func(t *testing.T) {
		m := &Manifest{Vars: map[string]Var{"LOG_LEVEL": {Kind: "env", Value: "debug"}}}
		got, err := inferenceIdentityFromVar(m, testKeys(t, priv, nil), b)
		if got != "" || err != nil {
			t.Fatalf("inferenceIdentityFromVar = %q, %v; want \"\", nil", got, err)
		}
	})

	bad := map[string]string{
		"bad base64":       "not*base64*at*all",
		"bad JSON":         base64.StdEncoding.EncodeToString([]byte(`{"url":"x","key":"` + inferenceTestKey + `",`)),
		"three parts":      inferenceValue(t, "abc:meet:inc00001"),
		"five parts":       inferenceValue(t, inferenceTestIdentity+":extra"),
		"empty part":       inferenceValue(t, "abc:meet::0123456789abcdef"),
		"no identity":      base64.StdEncoding.EncodeToString([]byte(`{"url":"x","key":"` + inferenceTestKey + `"}`)),
		"another app":      inferenceValue(t, "abc:shop:inc00001:0123456789abcdef"),
		"another account":  inferenceValue(t, "xyz:meet:inc00001:0123456789abcdef"),
		"identity not str": base64.StdEncoding.EncodeToString([]byte(`{"url":"x","key":"` + inferenceTestKey + `","identity":7}`)),
	}
	for name, value := range bad {
		t.Run(name, func(t *testing.T) {
			got, err := inferenceIdentityFromVar(sealedInferenceManifest(t, pub, value), testKeys(t, priv, nil), b)
			if err == nil {
				t.Fatalf("inferenceIdentityFromVar = %q, nil; want an error", got)
			}
			if got != "" {
				t.Fatalf("identity = %q alongside an error, want \"\"", got)
			}
			if strings.Contains(err.Error(), inferenceTestSecret) || strings.Contains(err.Error(), "cik1.") {
				t.Fatalf("error %q carries the key", err)
			}
		})
	}

	t.Run("secret entry without a private key", func(t *testing.T) {
		if _, err := inferenceIdentityFromVar(sealedInferenceManifest(t, pub, inferenceValue(t, inferenceTestIdentity)), Keys{}, b); err == nil {
			t.Fatal("want an error: a sealed entry cannot be read without the key")
		}
	})

	t.Run("sealed to another app", func(t *testing.T) {
		got, err := inferenceIdentityFromVar(sealedInferenceManifest(t, pub, inferenceValue(t, inferenceTestIdentity)), testKeys(t, priv, nil), Binding{Account: "abc", App: "shop"})
		if err == nil {
			t.Fatalf("inferenceIdentityFromVar = %q, nil; want the envelope's binding to refuse", got)
		}
	})

	t.Run("unknown kind", func(t *testing.T) {
		m := &Manifest{Vars: map[string]Var{carlosInferenceVar: {Kind: "file", Value: inferenceValue(t, inferenceTestIdentity)}}}
		if _, err := inferenceIdentityFromVar(m, testKeys(t, priv, nil), b); err == nil {
			t.Fatal("want an error for an unknown var kind")
		}
	})

	t.Run("result never contains the key", func(t *testing.T) {
		got, _ := inferenceIdentityFromVar(sealedInferenceManifest(t, pub, inferenceValue(t, inferenceTestIdentity)), testKeys(t, priv, nil), b)
		if strings.Contains(got, inferenceTestSecret) || strings.Contains(got, "cik1.") {
			t.Fatalf("identity %q carries the key", got)
		}
	})
}

// sealInferenceConfig seals CARLOS_INFERENCE into abc/meet's bundle, as the
// console's appconfig.Apply does.
func sealInferenceConfig(t *testing.T, ctx context.Context, s release.Store, pub *ecdh.PublicKey, value string) {
	t.Helper()
	sealInferenceConfigFor(t, ctx, s, pub, "abc", "meet", value)
}

func sealInferenceConfigFor(t *testing.T, ctx context.Context, s release.Store, pub *ecdh.PublicKey, acct, app, value string) {
	t.Helper()
	envelope, err := Seal(pub, Binding{Account: acct, App: app}, []byte(value))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if err := SetSecret(ctx, s, acct, app, map[string]Var{carlosInferenceVar: {Kind: "secret", Envelope: envelope}}); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
}

// assertAckKeyFree marshals a as it is stored and fails on any trace of the
// app key.
func assertAckKeyFree(t *testing.T, a ConfigAck) string {
	t.Helper()
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(raw), "cik1.") || strings.Contains(string(raw), inferenceTestSecret) {
		t.Fatalf("ack carries the app key: %s", raw)
	}
	return string(raw)
}

func TestAckCarriesInferenceIdentity(t *testing.T) {
	route := registry.Route{
		Host: "meet.example.com", Kind: "instance", App: "meet", Account: "abc", Status: "ready",
		Backing: registry.BackingUnit,
	}

	t.Run("unit", func(t *testing.T) {
		ctx := context.Background()
		s := release.NewDirStore(t.TempDir())
		reg := testRegistry(t)
		priv, pub := syncRelayTestKeys(t)
		sealInferenceConfig(t, ctx, s, pub, inferenceValue(t, inferenceTestIdentity))
		if err := reg.Upsert(route); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
		var acks []ConfigAck
		if err := Sync(ctx, reg, s, testKeys(t, priv, nil), t.TempDir(), func(string) error { return nil },
			func(a ConfigAck) { acks = append(acks, a) }); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if len(acks) != 1 {
			t.Fatalf("acks = %+v, want exactly one", acks)
		}
		if acks[0].InferenceIdentity != inferenceTestIdentity {
			t.Fatalf("InferenceIdentity = %q, want %q", acks[0].InferenceIdentity, inferenceTestIdentity)
		}
		raw := assertAckKeyFree(t, acks[0])
		if !strings.Contains(raw, `"inference_identity":"`+inferenceTestIdentity+`"`) {
			t.Fatalf("stored ack %s has no inference_identity", raw)
		}
	})

	t.Run("exec", func(t *testing.T) {
		ctx, s, reg, dd, privB64, pubB64 := execKit(t)
		priv, err := ParsePrivateKey(privB64, "test")
		if err != nil {
			t.Fatalf("ParsePrivateKey: %v", err)
		}
		pub, err := ParsePublicKey(pubB64, "test")
		if err != nil {
			t.Fatalf("ParsePublicKey: %v", err)
		}
		sealInferenceConfig(t, ctx, s, pub, inferenceValue(t, inferenceTestIdentity))
		if err := reg.Upsert(registry.Route{
			Host: "meet.example.com", Kind: "instance", App: "meet", Account: "abc",
			Status: "ready", Socket: "/run/carlos/meet.sock",
		}); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
		var acks []ConfigAck
		if err := SyncExec(ctx, reg, s, testKeys(t, priv, nil), dd, func(string) error { return nil }, "",
			func(a ConfigAck) { acks = append(acks, a) }); err != nil {
			t.Fatalf("SyncExec: %v", err)
		}
		if len(acks) != 1 || acks[0].InferenceIdentity != inferenceTestIdentity {
			t.Fatalf("acks = %+v, want one naming %q", acks, inferenceTestIdentity)
		}
		assertAckKeyFree(t, acks[0])
	})

	t.Run("held render", func(t *testing.T) {
		ctx, s, _, dd, privB64, pubB64 := execKit(t)
		priv, err := ParsePrivateKey(privB64, "test")
		if err != nil {
			t.Fatalf("ParsePrivateKey: %v", err)
		}
		pub, err := ParsePublicKey(pubB64, "test")
		if err != nil {
			t.Fatalf("ParsePublicKey: %v", err)
		}
		heldFixture(t, ctx, s)
		const identity = "bab:eleven:inc00001:0123456789abcdef"
		sealInferenceConfigFor(t, ctx, s, pub, "bab", "eleven", inferenceValue(t, identity))
		if _, err := RenderHeld(ctx, s, testKeys(t, priv, nil), dd, landingRow(), heldOp, heldBox); err != nil {
			t.Fatalf("RenderHeld: %v", err)
		}
		a := readAck(t, ctx, s)
		if a.InferenceIdentity != identity {
			t.Fatalf("held ack InferenceIdentity = %q, want %q", a.InferenceIdentity, identity)
		}
		assertAckKeyFree(t, a)
	})

	t.Run("a var that does not decode still acks", func(t *testing.T) {
		ctx := context.Background()
		s := release.NewDirStore(t.TempDir())
		reg := testRegistry(t)
		priv, pub := syncRelayTestKeys(t)
		sealInferenceConfig(t, ctx, s, pub, inferenceValue(t, "abc:shop:inc00001:0123456789abcdef"))
		if err := reg.Upsert(route); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
		var acks []ConfigAck
		if err := Sync(ctx, reg, s, testKeys(t, priv, nil), t.TempDir(), func(string) error { return nil },
			func(a ConfigAck) { acks = append(acks, a) }); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if len(acks) != 1 {
			t.Fatalf("acks = %+v, want the ack written anyway", acks)
		}
		if acks[0].InferenceIdentity != "" {
			t.Fatalf("InferenceIdentity = %q, want empty for a foreign identity", acks[0].InferenceIdentity)
		}
		assertAckKeyFree(t, acks[0])
	})

	t.Run("no var leaves the field out", func(t *testing.T) {
		ctx := context.Background()
		s := release.NewDirStore(t.TempDir())
		reg := testRegistry(t)
		priv, _ := syncRelayTestKeys(t)
		if err := SetEnv(ctx, s, "abc", "meet", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
			t.Fatalf("SetEnv: %v", err)
		}
		if err := reg.Upsert(route); err != nil {
			t.Fatalf("Upsert: %v", err)
		}
		var acks []ConfigAck
		if err := Sync(ctx, reg, s, testKeys(t, priv, nil), t.TempDir(), func(string) error { return nil },
			func(a ConfigAck) { acks = append(acks, a) }); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if len(acks) != 1 {
			t.Fatalf("acks = %+v, want exactly one", acks)
		}
		if raw := assertAckKeyFree(t, acks[0]); strings.Contains(raw, "inference_identity") {
			t.Fatalf("stored ack %s names an inference identity with no CARLOS_INFERENCE", raw)
		}
	})
}

// TestAckSchemaBumped pins the bump and what it must not disturb: a schema-1
// ack is "too old to say" about inference, and still a good answer about
// the instance overlay.
func TestAckSchemaBumped(t *testing.T) {
	if ConfigAckSchema != 2 {
		t.Fatalf("ConfigAckSchema = %d, want 2", ConfigAckSchema)
	}
	if inferenceIdentitySchema != ConfigAckSchema {
		t.Fatalf("inferenceIdentitySchema = %d, want %d (the first schema carrying the field)", inferenceIdentitySchema, ConfigAckSchema)
	}
	if instanceConfigETagSchema != 1 {
		t.Fatalf("instanceConfigETagSchema = %d, want 1: the bump must not move it", instanceConfigETagSchema)
	}
	old := &ConfigAck{Schema: 1, InstanceConfigETag: "e1"}
	if old.StatesInferenceIdentity() {
		t.Fatal("a schema-1 ack states an inference identity; it is too old to say")
	}
	if got := InstanceConfigDelivery(old, "e1"); got != InstanceConfigDelivered {
		t.Fatalf("InstanceConfigDelivery(schema 1) = %q, want %q", got, InstanceConfigDelivered)
	}
	if cur := (&ConfigAck{Schema: ConfigAckSchema}); !cur.StatesInferenceIdentity() {
		t.Fatal("a current ack with no identity must read as stating \"none\", not \"too old\"")
	}
	var missing *ConfigAck
	if missing.StatesInferenceIdentity() {
		t.Fatal("a nil ack states nothing")
	}
}
