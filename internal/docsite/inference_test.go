package docsite

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestInferencePageModelsBlockParses holds the inference guide's published
// Pi models.json block to the inference spec's §2.2 list (rev 8.1, R20):
// the block parses as JSON, and it carries api "openai-completions",
// supportsDeveloperRole false, supportsStore true, maxTokensField
// "max_completion_tokens", thinkingFormat "openai", and on every model
// input ["text"], a positive maxTokens and its own supportsReasoningEffort
// (true exactly when the model is a reasoning one). Nothing in it sets
// samplingParams, which Pi merges last over every field above.
func TestInferencePageModelsBlockParses(t *testing.T) {
	site, err := Load(root)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	page := site.BySlug["inference"]
	if page == nil {
		t.Fatal("no inference page in nav.json")
	}
	var blocks []Fence
	for _, f := range page.Fences {
		if f.Lang == "json" && strings.Contains(f.Body, "openai-completions") {
			blocks = append(blocks, f)
		}
	}
	if len(blocks) != 1 {
		t.Fatalf("inference.md: want one json fence holding openai-completions, got %d", len(blocks))
	}
	block := blocks[0]

	var doc struct {
		Providers map[string]struct {
			BaseURL string          `json:"baseUrl"`
			API     string          `json:"api"`
			APIKey  string          `json:"apiKey"`
			Compat  map[string]any  `json:"compat"`
			Models  []piModelConfig `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal([]byte(block.Body), &doc); err != nil {
		t.Fatalf("inference.md:%d: the Pi block is not JSON: %v", block.Line, err)
	}
	if len(doc.Providers) != 1 {
		t.Fatalf("inference.md:%d: want one provider, got %d", block.Line, len(doc.Providers))
	}
	for name, p := range doc.Providers {
		if p.API != "openai-completions" {
			t.Errorf("provider %s: api = %q, want openai-completions", name, p.API)
		}
		if p.BaseURL == "" || p.APIKey == "" {
			t.Errorf("provider %s: baseUrl %q and apiKey %q must both be set", name, p.BaseURL, p.APIKey)
		}
		for key, want := range map[string]any{
			"supportsDeveloperRole": false,
			"supportsStore":         true,
			"maxTokensField":        "max_completion_tokens",
			"thinkingFormat":        "openai",
		} {
			if got, ok := p.Compat[key]; !ok || got != want {
				t.Errorf("provider %s: compat.%s = %v (set: %t), want %v", name, key, got, ok, want)
			}
		}
		if len(p.Models) < 2 {
			t.Fatalf("provider %s: want a plain and a reasoning model, got %d models", name, len(p.Models))
		}
		sawPlain, sawReasoning := false, false
		for _, m := range p.Models {
			if len(m.Input) != 1 || m.Input[0] != "text" {
				t.Errorf("model %s: input = %q, want [\"text\"]", m.ID, m.Input)
			}
			if m.MaxTokens == nil || *m.MaxTokens <= 0 {
				t.Errorf("model %s: maxTokens must be set and positive (Pi otherwise asks for 16384)", m.ID)
			}
			sre, ok := m.Compat["supportsReasoningEffort"].(bool)
			if !ok {
				t.Errorf("model %s: compat.supportsReasoningEffort must be set per model", m.ID)
				continue
			}
			if sre != m.Reasoning {
				t.Errorf("model %s: supportsReasoningEffort = %t, reasoning = %t; want them equal", m.ID, sre, m.Reasoning)
			}
			if m.Reasoning {
				sawReasoning = true
			} else {
				sawPlain = true
			}
		}
		if !sawPlain || !sawReasoning {
			t.Errorf("provider %s: want both a plain and a reasoning model (plain %t, reasoning %t)", name, sawPlain, sawReasoning)
		}
	}

	var raw any
	if err := json.Unmarshal([]byte(block.Body), &raw); err != nil {
		t.Fatal(err)
	}
	if path, ok := findJSONKey(raw, "samplingParams", "$"); ok {
		t.Errorf("inference.md:%d: %s sets samplingParams, which Pi applies over every field", block.Line, path)
	}
}

type piModelConfig struct {
	ID        string         `json:"id"`
	Reasoning bool           `json:"reasoning"`
	Input     []string       `json:"input"`
	MaxTokens *int           `json:"maxTokens"`
	Compat    map[string]any `json:"compat"`
}

// findJSONKey reports the path of the first object key named key, at any depth.
func findJSONKey(v any, key, at string) (string, bool) {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if k == key {
				return at + "." + k, true
			}
			if p, ok := findJSONKey(child, key, at+"."+k); ok {
				return p, true
			}
		}
	case []any:
		for _, child := range x {
			if p, ok := findJSONKey(child, key, at+"[]"); ok {
				return p, true
			}
		}
	}
	return "", false
}
