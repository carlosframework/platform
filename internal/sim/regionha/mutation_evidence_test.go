package regionha

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMutationEvidenceLabels(t *testing.T) {
	rules := []string{"delete-before-import", "ack-before-import", "ack-with-dead-releaser", "proof-wrong-lifetime", "finalizer-counts-as-visitor", "delete-denied-is-complete", "reuse-staged-rows-without-manifest-digest", "null-is-home", "started-waits-for-inventory", "duty-ignores-owner"}
	dir := t.TempDir()
	bin := filepath.Join(dir, "fixture")
	body := `#!/bin/bash
if [ -n "${RHASIM_LIST:-}" ]; then printf '%s\n' ` + strings.Join(rules, " ") + `; exit; fi
if [[ "$*" == *TestWitnesses* ]]; then echo '    witness_test.go:1: witness fixture: violated'; exit; fi
if [ -z "${RHASIM_MUTATE:-}" ]; then echo "    sim_test.go:1: $RHASIM_SEEDS seeds, 0 failed; mutated=\"\""; exit; fi
echo "1 of $RHASIM_SEEDS seeds violated an invariant; first seed 1"
exit 1
`
	if err := os.WriteFile(bin, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "mutate.sh", bin, "1")
	cmd.Env = append(os.Environ(), "RHASIM_LIST=", "RHASIM_PAR=1", "RHASIM_SCRATCH="+filepath.Join(dir, "scratch"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, r := range rules[:9] {
		if !strings.Contains(string(out), "MODEL-ONLY  "+r+":") {
			t.Errorf("missing model-only label for %s: %s", r, out)
		}
	}
	if !strings.Contains(string(out), "sweep: 1 CAUGHT, 9 MODEL-ONLY, 0 expected") {
		t.Errorf("inflated summary: %s", out)
	}
}
