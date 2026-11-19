package host

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/rootstate"
)

func TestNamedUnitsStatusProbeNilOnMissingOrOversize(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nu")
	if readNamedUnitsStatus(dir) != nil {
		t.Fatal("missing store must read nil")
	}
	s, err := rootstate.Open(dir, true, true)
	if err != nil {
		t.Skipf("rootstate unavailable here: %v", err)
	}
	defer s.Close()
	if readNamedUnitsStatus(dir) != nil {
		t.Fatal("missing record must read nil")
	}
	if err := s.Write("status.json", []byte(`{"outcome":"ok"}`)); err != nil {
		t.Fatal(err)
	}
	if got := readNamedUnitsStatus(dir); got == nil || got.Outcome != "ok" {
		t.Fatalf("good record = %+v", got)
	}
	big := `{"reason":"` + strings.Repeat("x", namedUnitsStatusMax) + `"}`
	if err := s.Write("status.json", []byte(big)); err != nil {
		t.Fatal(err)
	}
	if readNamedUnitsStatus(dir) != nil {
		t.Fatal("oversize record must read nil")
	}
	if err := s.Write("status.json", []byte(`{bad`)); err != nil {
		t.Fatal(err)
	}
	if readNamedUnitsStatus(dir) != nil {
		t.Fatal("malformed record must read nil")
	}
}
