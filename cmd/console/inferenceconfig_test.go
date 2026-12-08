package main

import (
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/console"
)

// TestApplyInferenceConfig: CONSOLE_INFERENCE_URL is kept only as an https
// origin, stored with no trailing slash (preflight F17); CONSOLE_INFERENCE_BOX
// only as a box label the signer accepts (preflight F6). Anything else is
// logged with the approved line and left empty.
func TestApplyInferenceConfig(t *testing.T) {
	apply := func(url, box string) (console.Config, string) {
		t.Helper()
		var cfg console.Config
		var logs strings.Builder
		prev, flags := log.Writer(), log.Flags()
		log.SetOutput(&logs)
		log.SetFlags(0)
		defer func() { log.SetOutput(prev); log.SetFlags(flags) }()
		applyInferenceConfig(&cfg, func(k string) string {
			switch k {
			case "CONSOLE_INFERENCE_URL":
				return url
			case "CONSOLE_INFERENCE_BOX":
				return box
			}
			t.Fatalf("read %q", k)
			return ""
		})
		return cfg, logs.String()
	}

	for _, c := range []struct{ raw, want string }{
		{"https://inference.example.com", "https://inference.example.com"},
		{"https://inference.example.com/", "https://inference.example.com"},
		{"https://inference.example.com:443", "https://inference.example.com:443"},
		{"HTTPS://inference.example.com", "https://inference.example.com"},
	} {
		cfg, logs := apply(c.raw, "")
		if cfg.InferenceURL != c.want || logs != "" {
			t.Errorf("CONSOLE_INFERENCE_URL=%q: InferenceURL %q, log %q; want %q and no log", c.raw, cfg.InferenceURL, logs, c.want)
		}
	}
	for _, raw := range []string{
		"http://inference.example.com",
		"https://inference.example.com/v1",
		"https://inference.example.com?x=1",
		"https://inference.example.com/?",
		"https://inference.example.com#top",
		"https://user:pw@inference.example.com",
		"https://inference.example.com:8443",
		"https://inference.example.com:",
		"https://",
		"inference.example.com",
		"https://inference.example.com //",
	} {
		cfg, logs := apply(raw, "")
		if want := fmt.Sprintf(console.InferenceBadURLLog, raw) + "\n"; cfg.InferenceURL != "" || logs != want {
			t.Errorf("CONSOLE_INFERENCE_URL=%q: InferenceURL %q, log %q; want it left empty and %q", raw, cfg.InferenceURL, logs, want)
		}
	}

	for _, box := range []string{"gw-1", "box.eu-west-1", "A1_b"} {
		if cfg, logs := apply("", box); cfg.InferenceBox != box || logs != "" {
			t.Errorf("CONSOLE_INFERENCE_BOX=%q: InferenceBox %q, log %q", box, cfg.InferenceBox, logs)
		}
	}
	for _, box := range []string{"gw/1", "a..b", strings.Repeat("a", 129), "-lead", ".lead", "has space"} {
		cfg, logs := apply("", box)
		if want := fmt.Sprintf(console.InferenceBadBoxLog, box) + "\n"; cfg.InferenceBox != "" || logs != want {
			t.Errorf("CONSOLE_INFERENCE_BOX=%q: InferenceBox %q, log %q; want it left empty and %q", box, cfg.InferenceBox, logs, want)
		}
	}
	if cfg, logs := apply("", ""); cfg.InferenceURL != "" || cfg.InferenceBox != "" || logs != "" {
		t.Errorf("unset: %+v, log %q; want nothing set and nothing logged", cfg, logs)
	}
}

// serve() applies the inference settings to the config it hands
// console.NewServer.
func TestServeAppliesInferenceConfig(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	apply := regexp.MustCompile(`(?m)^\tapplyInferenceConfig\(&cfg, os\.Getenv\)$`).FindIndex(src)
	server := regexp.MustCompile(`console\.NewServer\(cfg, `).FindIndex(src)
	if apply == nil || server == nil || apply[0] > server[0] {
		t.Fatal("serve() does not call applyInferenceConfig(&cfg, os.Getenv) before console.NewServer(cfg, ...)")
	}
}
