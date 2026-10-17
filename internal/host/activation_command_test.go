package host

import (
	"bytes"
	"testing"
)

func TestActivationCommandsRefuseMissingScope(t *testing.T) {
	for _, args := range [][]string{nil, {"unknown"}, {"run"}, {"evidence-key"}, {"fence-credentials"}, {"install-control", "unexpected"}} {
		if err := runSystemClaims(args, &bytes.Buffer{}); err == nil {
			t.Fatal("accepted", args)
		}
	}
}
