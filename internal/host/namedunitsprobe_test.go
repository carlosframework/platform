package host

import (
	"strings"
	"testing"
)

func TestNamedUnitsStatusDecodeNilOnOversizeOrMalformed(t *testing.T) {
	if got := decodeNamedUnitsStatus([]byte(`{"outcome":"ok"}`)); got == nil || got.Outcome != "ok" {
		t.Fatalf("good record = %+v", got)
	}
	big := `{"reason":"` + strings.Repeat("x", namedUnitsStatusMax) + `"}`
	if decodeNamedUnitsStatus([]byte(big)) != nil {
		t.Error("oversize record must decode nil")
	}
	if decodeNamedUnitsStatus([]byte(`{bad`)) != nil {
		t.Error("malformed record must decode nil")
	}
	if readNamedUnitsStatus(t.TempDir()+"/absent") != nil {
		t.Error("absent store must read nil")
	}
}
