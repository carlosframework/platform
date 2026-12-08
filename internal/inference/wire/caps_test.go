package wire

import "testing"

// TestCapsValidate: Validate refuses exactly the caps Upstream refuses, so
// plan 3's key file can stop the gateway at start rather than fail every
// request (plan 3 preflight F4).
func TestCapsValidate(t *testing.T) {
	r := mustParse(t, body(``))
	for _, tc := range []struct {
		name string
		caps Caps
		ok   bool
	}{
		{"zero", Caps{}, true},
		{"every field", openAICaps, true},
		{"max_tokens", Caps{MaxTokensField: "max_tokens"}, true},
		{"max_completion_tokens", Caps{MaxTokensField: "max_completion_tokens"}, true},
		{"each reasoning field", Caps{ReasoningEcho: []string{"reasoning_content", "reasoning", "reasoning_text"}}, true},
		{"empty echo list", Caps{ReasoningEcho: []string{}}, true},
		{"bad max_tokens_field", Caps{MaxTokensField: "max_output_tokens"}, false},
		{"max_tokens_field case", Caps{MaxTokensField: "Max_Tokens"}, false},
		{"unknown reasoning_echo entry", Caps{ReasoningEcho: []string{"reasoning", "thinking"}}, false},
		{"empty reasoning_echo entry", Caps{ReasoningEcho: []string{""}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.caps.Validate()
			if (err == nil) != tc.ok {
				t.Fatalf("Validate = %v, want ok %v", err, tc.ok)
			}
			_, upErr := r.Upstream("vendor-model-x", 1000, "", tc.caps)
			if (upErr == nil) != (err == nil) {
				t.Fatalf("Validate = %v but Upstream = %v", err, upErr)
			}
			if err != nil && err.Error() != upErr.Error() {
				t.Fatalf("Validate says %q, Upstream %q", err, upErr)
			}
		})
	}
}
