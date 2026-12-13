package appconfig

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Rootfs plan 6 Task 4 (spec §5.10): an app that has never had config is
// off, and turning it off creates nothing, so no box sees a change.
func TestInteractiveDefaultsOffAndWritesNothing(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	on, err := GetInteractive(ctx, s, "bah", "shop")
	if err != nil || on {
		t.Fatalf("GetInteractive on no config.json = %v, %v; want false", on, err)
	}
	got, err := SetInteractive(ctx, s, "bah", "shop", false)
	if err != nil || got {
		t.Fatalf("SetInteractive(false) = %v, %v; want false", got, err)
	}
	if _, _, err := s.Get(ctx, Key("bah", "shop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("turning it off created config.json: %v", err)
	}
	if _, _, err := s.Get(ctx, GenKey("bah", "shop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("turning it off touched the config generation: %v", err)
	}
}

func TestInteractiveOnKeepsTheRestOfTheBundle(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if err := SetEnv(ctx, s, "bah", "shop", map[string]string{"A": "1"}); err != nil {
		t.Fatal(err)
	}
	if err := SetExecDelivery(ctx, s, "bah", "shop", ExecDeliveryFile); err != nil {
		t.Fatal(err)
	}
	if _, err := SetSwapPolicy(ctx, s, "bah", "shop", SwapHold, 3); err != nil {
		t.Fatal(err)
	}
	before, _, err := s.Get(ctx, Key("bah", "shop"))
	if err != nil {
		t.Fatal(err)
	}
	_, genBefore, _ := s.Get(ctx, GenKey("bah", "shop"))
	got, err := SetInteractive(ctx, s, "bah", "shop", true)
	if err != nil || !got {
		t.Fatalf("SetInteractive(true) = %v, %v; want true", got, err)
	}
	m, err := Get(ctx, s, "bah", "shop")
	if err != nil {
		t.Fatal(err)
	}
	if !m.Interactive || m.Vars["A"].Value != "1" || m.ExecDelivery != ExecDeliveryFile || m.Swap != SwapHold || m.SwapConcurrency != 3 {
		t.Fatalf("manifest after set = %+v", m)
	}
	raw, _, err := s.Get(ctx, Key("bah", "shop"))
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatal(err)
	}
	if string(keys["interactive"]) != "true" {
		t.Fatalf("config.json = %s, want \"interactive\": true", raw)
	}
	if _, genAfter, err := s.Get(ctx, GenKey("bah", "shop")); err != nil || genAfter == genBefore {
		t.Fatalf("a real change must touch the config generation: %q -> %q, %v", genBefore, genAfter, err)
	}
	if on, err := GetInteractive(ctx, s, "bah", "shop"); err != nil || !on {
		t.Fatalf("GetInteractive = %v, %v; want true", on, err)
	}

	// Setting it again writes nothing.
	_, etag, _ := s.Get(ctx, Key("bah", "shop"))
	if got, err := SetInteractive(ctx, s, "bah", "shop", true); err != nil || !got {
		t.Fatalf("SetInteractive(true) again = %v, %v", got, err)
	}
	if _, etag2, _ := s.Get(ctx, Key("bah", "shop")); etag2 != etag {
		t.Fatalf("an unchanged setting rewrote config.json: %q -> %q", etag, etag2)
	}

	// Off is the absent key: the bundle has the bytes it had before.
	if got, err := SetInteractive(ctx, s, "bah", "shop", false); err != nil || got {
		t.Fatalf("SetInteractive(false) = %v, %v", got, err)
	}
	after, _, err := s.Get(ctx, Key("bah", "shop"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("off is not the absent key:\nbefore %s\nafter  %s", before, after)
	}
}

func TestInteractiveRefusesBadNames(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	if _, err := SetInteractive(ctx, s, "BAH", "shop", true); err == nil {
		t.Error("a bad account was accepted")
	}
	if _, err := SetInteractive(ctx, s, "bah", "../shop", true); err == nil {
		t.Error("a bad app was accepted")
	}
}

// The setting is read by the console and the box, never rendered: config
// sync renders the same bytes for a route before and after it is turned on
// (renderExecConfig), so it writes nothing and restarts nothing.
func TestSettingInteractiveRestartsNothing(t *testing.T) {
	ctx, s, reg, dd, priv, _ := execKit(t)
	pk, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{
		Host: "shop.example.com", Kind: "instance", App: "shop", Account: "bah",
		Status: "ready", Socket: "/run/carlos/shop.sock",
	}); err != nil {
		t.Fatal(err)
	}
	var bounced []string
	pass := func() {
		t.Helper()
		bounced = nil
		if err := SyncExec(ctx, reg, s, testKeys(t, pk, nil), dd, func(h string) error { bounced = append(bounced, h); return nil }, "", nil); err != nil {
			t.Fatalf("SyncExec: %v", err)
		}
	}
	path := filepath.Join(dd, "shop.example.com.config.env")
	if err := SetEnv(ctx, s, "bah", "shop", map[string]string{"LOG_LEVEL": "debug"}); err != nil {
		t.Fatal(err)
	}
	pass()
	before, err := os.ReadFile(path)
	if err != nil || string(before) != "LOG_LEVEL=debug\n" || len(bounced) != 1 {
		t.Fatalf("the first var: file %q, %v, bounced %v", before, err, bounced)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := SetInteractive(ctx, s, "bah", "shop", true); err != nil {
		t.Fatal(err)
	}
	pass()
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("the render changed: %q -> %q, %v", before, after, err)
	}
	if info2, err := os.Stat(path); err != nil || !info2.ModTime().Equal(info.ModTime()) {
		t.Fatalf("config sync rewrote the file: %v", err)
	}
	if len(bounced) != 0 {
		t.Fatalf("turning interactive on restarted %v", bounced)
	}
}
