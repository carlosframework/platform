package host

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTerminationProofCredentials(t *testing.T) {
	paths, err := filepath.Glob("units/carlos-instance*.service")
	if err != nil || len(paths) < 10 {
		t.Fatalf("unit inventory %v %v", paths, err)
	}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		if filepath.Base(path) == "carlos-instance-control.service" {
			if !strings.Contains(text, "RestrictAddressFamilies=AF_UNIX") {
				t.Fatal("control service network expanded")
			}
			continue
		}
		var deny string
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, "IPAddressDeny=") {
				deny += " " + line
			}
		}
		if !strings.Contains(deny, "169.254.169.254/32") || !strings.Contains(deny, "fd00:ec2::254/128") {
			t.Fatalf("tenant metadata path not isolated: %s", path)
		}
	}
}
