// internal/appconfig/store_test.go
package appconfig

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestSetEnvThenGet(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	m, err := Get(ctx, s, "bab", "keymail")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if v := m.Vars["LOG_LEVEL"]; v.Kind != "env" || v.Value != "debug" {
		t.Fatalf("LOG_LEVEL = %+v, want kind env value debug", v)
	}
}

func TestGetOnMissingManifestReturnsEmpty(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	m, err := Get(context.Background(), s, "bab", "keymail")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(m.Vars) != 0 {
		t.Fatalf("Vars = %v, want empty for a never-configured app", m.Vars)
	}
}

func TestUnsetRemovesVar(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	if err := Unset(ctx, s, "bab", "keymail", []string{"LOG_LEVEL"}); err != nil {
		t.Fatalf("Unset: %v", err)
	}
	m, err := Get(ctx, s, "bab", "keymail")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if _, ok := m.Vars["LOG_LEVEL"]; ok {
		t.Fatalf("LOG_LEVEL still present after Unset")
	}
}

func TestSetSecretStoresEnvelopeOnly(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := SetSecret(ctx, s, "bab", "keymail", map[string]string{"SES_SECRET": "opaque-envelope-bytes"}); err != nil {
		t.Fatalf("SetSecret: %v", err)
	}
	m, err := Get(ctx, s, "bab", "keymail")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	v := m.Vars["SES_SECRET"]
	if v.Kind != "secret" || v.Envelope != "opaque-envelope-bytes" || v.Value != "" {
		t.Fatalf("SES_SECRET = %+v, want kind secret, envelope set, value empty", v)
	}
}

func TestSetRejectsInvalidVarName(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	err := SetEnv(context.Background(), s, "bab", "keymail", map[string]string{"has-hyphen": "x"})
	if err == nil {
		t.Fatal("SetEnv accepted an invalid var name, want an error")
	}
}

// TestConcurrentWriteSurfacesCASConflict proves a write against a stale
// read of the manifest is rejected rather than silently clobbering a
// write that landed in between — the same discipline release.Promote
// already uses for channel pointers.
func TestConcurrentWriteSurfacesCASConflict(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"A": "1"}); err != nil {
		t.Fatalf("SetEnv: %v", err)
	}
	m, etag, err := getForWrite(ctx, s, "bab", "keymail")
	if err != nil {
		t.Fatalf("getForWrite: %v", err)
	}
	// A second operator's write lands first, moving the object on.
	if err := SetEnv(ctx, s, "bab", "keymail", map[string]string{"B": "2"}); err != nil {
		t.Fatalf("SetEnv (racing writer): %v", err)
	}
	// This test's stale etag now loses the race.
	m.Vars["C"] = Var{Kind: "env", Value: "3"}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := s.Put(ctx, Key("bab", "keymail"), raw, etag); !errors.Is(err, release.ErrCASConflict) {
		t.Fatalf("Put with stale etag = %v, want ErrCASConflict", err)
	}
}
