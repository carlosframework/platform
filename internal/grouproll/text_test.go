package grouproll

import (
	"regexp"
	"strings"
	"testing"
)

var placeholderPattern = regexp.MustCompile(`\{([a-z_]+)\}`)

// TestTextRendersEveryKey renders each approved string with a dummy value
// for every placeholder it names. A key whose text names a placeholder
// Text cannot fill, or leaves a brace behind, fails here.
func TestTextRendersEveryKey(t *testing.T) {
	// 139 approved, plus floor_fixed_missing, floor_fixed_boxes,
	// floor_fixed_both, drain_peers_many, floor_legacy and floor_population
	// (held floor capability, 2026-11-10), and bucket_region (a bucket in
	// another region than the group, 2026-11-10), and remote_said (the
	// member's own refusal, 2026-11-11); bucket_region, remote_said and the
	// fixed remove_minimum approved in copy review 2026-11-11 (Paul,
	// unchanged), lost_edges_published (#1192, 2026-11-17; approved by
	// delegation: Luna pass, docs/superpowers/reviews/LUNA-COPY-*-ha-1192.md),
	// and floor_generations with its four findings (the enforced
	// generations floor, 2026-11-17; copy approved by delegated Luna pass,
	// 2026-11-19).
	if len(text) != 153 {
		t.Fatalf("text has %d keys, want the 139 approved plus 14", len(text))
	}
	for key, raw := range text {
		var args []string
		seen := map[string]bool{}
		for _, m := range placeholderPattern.FindAllStringSubmatch(raw, -1) {
			if !seen[m[1]] {
				seen[m[1]] = true
				args = append(args, m[1], "<"+m[1]+">")
			}
		}
		got := Text(key, args...)
		if strings.ContainsAny(got, "{}") {
			t.Errorf("%s: unrendered brace in %q", key, got)
		}
		for name := range seen {
			if !strings.Contains(got, "<"+name+">") {
				t.Errorf("%s: %s not substituted: %q", key, name, got)
			}
		}
	}
}

func TestTextRefusesProgrammingErrors(t *testing.T) {
	for name, call := range map[string]func(){
		"unknown key":         func() { Text("no_such_key") },
		"missing placeholder": func() { Text("journal") },
		//lint:ignore SA5012 an odd argument count is the programming error under test
		"odd args":   func() { Text("journal", "path") },
		"unused arg": func() { Text("journal", "path", "/p", "extra", "x") },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("no panic")
				}
			}()
			call()
		})
	}
	if got := Text("journal", "path", "/p"); got != "Journal: /p" {
		t.Fatalf("Text = %q", got)
	}
	if got := Text("drain_moving", "config", "c.json", "iid", "i-1", "transaction", "t"); strings.Contains(got, "{") {
		t.Fatalf("repeated placeholder: %q", got)
	}
	r := Refusal{Key: "state_dir", Args: map[string]string{"path": "/s"}}
	if r.Error() != Text("state_dir", "path", "/s") {
		t.Fatalf("Refusal.Error = %q", r.Error())
	}
}
