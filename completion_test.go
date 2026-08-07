package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestCompleteOffersVerbsForTheFirstWord(t *testing.T) {
	got := complete([]string{""})
	if len(got) < 10 {
		t.Fatalf("first-word completion offered %d candidates, want the whole verb list: %v", len(got), got)
	}
	for _, want := range []string{"ship", "promote", "route", "edge", "completion"} {
		if !slices.Contains(got, want) {
			t.Errorf("first-word completion is missing %q: %v", want, got)
		}
	}
}

// The machinery and the stub must not be offered even though both dispatch.
func TestCompleteHidesInternalVerbs(t *testing.T) {
	got := complete([]string{""})
	for _, unwanted := range []string{"__complete", "canary", "-h", "--help", "help"} {
		if slices.Contains(got, unwanted) {
			t.Errorf("hidden verb %q was offered: %v", unwanted, got)
		}
	}
}

func TestCompleteFiltersByPrefix(t *testing.T) {
	for _, tc := range []struct {
		words []string
		want  []string
	}{
		{[]string{"le"}, []string{"ledger"}},
		{[]string{"ro"}, []string{"rollback", "route"}},
		{[]string{"ledger", "p"}, []string{"publish"}},
		{[]string{"auth", ""}, []string{"login", "whoami", "logout", "default"}},
		{[]string{"completion", "z"}, []string{"zsh"}},
	} {
		if got := complete(tc.words); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("complete(%q) = %v, want %v", tc.words, got, tc.want)
		}
	}
}

// Nothing offered is a real answer: it leaves the shell to fall back to
// filenames, which is what `carlos ship <TAB>` wants.
func TestCompleteOffersNothingWhereItKnowsNothing(t *testing.T) {
	for _, words := range [][]string{
		{"ship", ""},              // no sub-verbs, so: filenames
		{"nonsuch", ""},           // unknown verb
		{"ledger", "append", ""},  // past the sub-verb, into flags
		{"ledger", "nonsuch", ""}, // unknown sub-verb
	} {
		if got := complete(words); len(got) != 0 {
			t.Errorf("complete(%q) = %v, want nothing", words, got)
		}
	}
}

// The alias entry carries no sub-verbs; completion must still find the ones
// on the entry that actually dispatches.
func TestCompleteFindsSubVerbsThroughTheDispatchingEntry(t *testing.T) {
	got := complete([]string{"instances", ""})
	want := []string{"enable", "create", "list", "delete"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("complete(instances) = %v, want %v", got, want)
	}
}

func TestCompletionScriptsAreOfferedForEveryShell(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		if !slices.Contains(lookup("completion").subs, shell) {
			t.Errorf("completion does not offer %q", shell)
		}
	}
}

// The bash script, end to end: `carlos completion bash` is sourced into a
// real bash, which is then driven the way the shell drives it on a keypress.
// The Go-level tests above prove the candidates; this proves the script that
// carries them, which is the half that cannot be checked by reading it.
func TestBashCompletionScriptDrivesTheBinary(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash on PATH; skipping shell integration test")
	}
	bin := buildCarlos(t)
	scratch := t.TempDir()

	script := filepath.Join(scratch, "carlos.bash")
	gen := exec.Command(bin, "completion", "bash")
	gen.Env = carlosTestEnv(t)
	gen.Dir = scratch
	out, err := gen.Output()
	if err != nil {
		t.Fatalf("carlos completion bash: %v", err)
	}
	if err := os.WriteFile(script, out, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name  string
		words []string // COMP_WORDS after the binary
		want  []string
	}{
		{"bare", []string{""}, []string{"auth", "ship", "edge"}},
		{"prefix", []string{"le"}, []string{"ledger"}},
		{"sub-verbs", []string{"ledger", ""}, []string{"append", "publish", "verify"}},
		{"sub-verb prefix", []string{"secrets", "gen"}, []string{"genkey"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// COMP_WORDS[0] is the binary as typed, which is what the script
			// re-invokes — so the completion under test is this build's, not
			// whatever `carlos` happens to be on PATH.
			words := append([]string{bin}, tc.words...)
			var quoted []string
			for _, w := range words {
				quoted = append(quoted, "'"+w+"'")
			}
			driver := "source " + script + "\n" +
				"COMP_WORDS=(" + strings.Join(quoted, " ") + ")\n" +
				"COMP_CWORD=" + strconv.Itoa(len(words)-1) + "\n" +
				"_carlos\n" +
				`printf '%s\n' "${COMPREPLY[@]}"` + "\n"

			cmd := exec.Command(bash, "--noprofile", "--norc", "-c", driver)
			cmd.Env = carlosTestEnv(t)
			cmd.Dir = scratch
			got, err := cmd.Output()
			if err != nil {
				t.Fatalf("bash driver: %v", err)
			}
			lines := strings.Fields(string(got))
			for _, want := range tc.want {
				if !slices.Contains(lines, want) {
					t.Errorf("COMPREPLY for %q = %v, missing %q", tc.words, lines, want)
				}
			}
			if tc.name == "prefix" && len(lines) != 1 {
				t.Errorf("COMPREPLY for %q = %v, want just ledger", tc.words, lines)
			}
		})
	}
}
