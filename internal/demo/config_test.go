package demo

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
)

func TestDemoConfigOff(t *testing.T) {
	cfg, err := LoadConfig(func(string) string { return "" })
	if err != nil || cfg.Enabled || cfg.BuildWorker {
		t.Fatalf("off: %+v %v", cfg, err)
	}
	env := map[string]string{"CARLOS_DEMO_APPS": "1"}
	get := func(k string) string { return env[k] }
	if _, err := LoadConfig(get); err == nil {
		t.Fatal("partial enabled config accepted")
	}
	env["CARLOS_DEMO_ACCOUNT"] = "shop"
	env["CARLOS_DEMO_FLEET"] = "demo"
	env["CARLOS_DEMO_DOMAIN"] = "demo.example.com"
	cfg, err = LoadConfig(get)
	if err != nil || !cfg.Enabled || cfg.CreatePerIPDay != 30 || cfg.CreateGlobalDay != 100 || cfg.MaxLive != 20 || cfg.BuildConcurrency != 1 {
		t.Fatalf("defaults: %+v %v", cfg, err)
	}
	for key, value := range map[string]string{"CARLOS_DEMO_APPS": "true", "CARLOS_DEMO_CREATE_PER_IP_DAY": "0", "CARLOS_DEMO_CREATE_GLOBAL_DAY": "-1", "CARLOS_DEMO_MAX_LIVE": "bad", "CARLOS_DEMO_BUILD_CONCURRENCY": "5", "CARLOS_DEMO_DOMAIN": "https://example.com"} {
		old := env[key]
		env[key] = value
		if _, err := LoadConfig(get); err == nil {
			t.Errorf("accepted %s=%s", key, value)
		}
		env[key] = old
	}
	env["CARLOS_DEMO_BUILD_WORKER"] = "1"
	if _, err := LoadConfig(get); err == nil {
		t.Fatal("worker without bundle accepted")
	}
	env["CARLOS_DEMO_TOOLCHAIN_DIR"] = "relative"
	if _, err := LoadConfig(get); err == nil {
		t.Fatal("relative bundle accepted")
	}
	env["CARLOS_DEMO_TOOLCHAIN_DIR"] = "/opt/demo-toolchain"
	if _, err := LoadConfig(get); err != nil {
		t.Fatal(err)
	}
}

func TestDemoIdentity(t *testing.T) {
	if len(adjectives) != 128 || len(nouns) != 128 {
		t.Fatalf("word counts %d %d", len(adjectives), len(nouns))
	}
	for _, words := range [][]string{adjectives[:], nouns[:]} {
		seen := map[string]bool{}
		for _, word := range words {
			if len(word) > 8 || len(word) == 0 || seen[word] || strings.Trim(word, "abcdefghijklmnopqrstuvwxyz") != "" {
				t.Errorf("word %q", word)
			}
			seen[word] = true
		}
	}
	ids := map[string]bool{}
	for range 100 {
		id, err := NewIdentity(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := base64.RawURLEncoding.Strict().DecodeString(id.Token)
		if err != nil || len(raw) != 32 || id.TokenHash != sha256.Sum256(raw) {
			t.Fatal("token encoding/hash")
		}
		rawID, err := base64.RawURLEncoding.DecodeString(id.ID)
		if err != nil || len(rawID) != 16 || ids[id.ID] {
			t.Fatal("demo ID")
		}
		ids[id.ID] = true
		if id.App != "tmp-demo-"+id.Name || !ValidPublicName(id.Name) || len(id.App) > 32 {
			t.Fatalf("name %+v", id)
		}
	}
	if _, err := NewIdentity(bytes.NewReader(nil)); err == nil {
		t.Fatal("entropy failure ignored")
	}
}

func TestDemoConfigErrorNamesSetting(t *testing.T) {
	for key, value := range map[string]string{
		"CARLOS_DEMO_APPS": "true", "CARLOS_DEMO_BUILD_WORKER": "true",
		"CARLOS_DEMO_ACCOUNT": "", "CARLOS_DEMO_FLEET": "", "CARLOS_DEMO_DOMAIN": "https://example.com",
		"CARLOS_DEMO_CREATE_PER_IP_DAY": "0", "CARLOS_DEMO_CREATE_GLOBAL_DAY": "bad",
		"CARLOS_DEMO_MAX_LIVE": "-1", "CARLOS_DEMO_BUILD_CONCURRENCY": "5", "CARLOS_DEMO_TOOLCHAIN_DIR": "relative",
	} {
		t.Run(key, func(t *testing.T) {
			env := map[string]string{"CARLOS_DEMO_APPS": "1", "CARLOS_DEMO_BUILD_WORKER": "1", "CARLOS_DEMO_ACCOUNT": "shop", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "demo.example.com", "CARLOS_DEMO_TOOLCHAIN_DIR": "/opt/demo-toolchain"}
			env[key] = value
			_, err := LoadConfig(func(k string) string { return env[k] })
			if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), key) {
				t.Fatalf("missing setting %s: %v", key, err)
			}
		})
	}
}

func TestDemoConfigValidateOrder(t *testing.T) {
	c := Config{Enabled: true, BuildWorker: true}
	for _, step := range []struct {
		key    string
		repair func()
	}{
		{"CARLOS_DEMO_CREATE_PER_IP_DAY", func() { c.CreatePerIPDay = 30 }},
		{"CARLOS_DEMO_CREATE_GLOBAL_DAY", func() { c.CreateGlobalDay = 100 }},
		{"CARLOS_DEMO_MAX_LIVE", func() { c.MaxLive = 20 }},
		{"CARLOS_DEMO_BUILD_CONCURRENCY", func() { c.BuildConcurrency = 1 }},
		{"CARLOS_DEMO_ACCOUNT", func() { c.Account = "shop" }},
		{"CARLOS_DEMO_FLEET", func() { c.Fleet = "demo" }},
		{"CARLOS_DEMO_DOMAIN", func() { c.Domain = "demo.example.com" }},
		{"CARLOS_DEMO_TOOLCHAIN_DIR", func() { c.ToolchainDir = "/opt/demo-toolchain" }},
	} {
		for range 100 {
			if err := c.Validate(); !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), step.key) {
				t.Fatalf("want first invalid setting %s, got %v", step.key, err)
			}
		}
		step.repair()
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestDemoTrafficConfig(t *testing.T) {
	cfg, err := LoadConfig(func(string) string { return "" })
	if err != nil || cfg.RequestCap != 2000 || cfg.BandwidthCapBytes != 200000000 || cfg.EdgeProtections {
		t.Fatalf("defaults %+v %v", cfg, err)
	}
	for key, max := range map[string]string{"CARLOS_DEMO_REQUEST_CAP": "1000000", "CARLOS_DEMO_BANDWIDTH_CAP_BYTES": "10000000000"} {
		for _, raw := range []string{"0", "-1", "9223372036854775808", "1.5", "10000000001"} {
			if _, err := LoadConfig(func(k string) string {
				if k == key {
					return raw
				}
				return ""
			}); err == nil {
				t.Fatalf("accepted %s=%s", key, raw)
			}
		}
		for _, raw := range []string{"1", max} {
			if _, err := LoadConfig(func(k string) string {
				if k == key {
					return raw
				}
				return ""
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, raw := range []string{"0", "true", "false", "2"} {
		if _, err := LoadConfig(func(k string) string {
			if k == "CARLOS_DEMO_EDGE_PROTECTIONS" {
				return raw
			}
			return ""
		}); err == nil {
			t.Fatalf("accepted switch %s", raw)
		}
	}
}

func TestDemoClaimConfig(t *testing.T) {
	for _, raw := range []string{"", "1", "0", "true", " 1", "1 "} {
		cfg, err := LoadConfig(func(k string) string {
			if k == "CARLOS_DEMO_CLAIM" {
				return raw
			}
			return ""
		})
		valid := raw == "" || raw == "1"
		if (err == nil) != valid {
			t.Fatalf("claim %q: %v", raw, err)
		}
		if valid && cfg.ClaimEnabled != (raw == "1") {
			t.Fatalf("claim %q: %+v", raw, cfg)
		}
	}
}
