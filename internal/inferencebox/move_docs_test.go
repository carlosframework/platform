package inferencebox

import (
	"os"
	"strings"
	"testing"
)

// TestMoveProcedureInstallsTheRoute (Astra final P2-2): the documented
// move ends with public access restored. Nothing in serve or bootstrap
// writes the gateway's registry route row (spec §5.1 "Fronting"), so the
// procedure must have the operator add it on the new box, with the
// listener and the unit the row names, before the A record moves there.
func TestMoveProcedureInstallsTheRoute(t *testing.T) {
	raw, err := os.ReadFile("../../docs/site/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	start := strings.Index(doc, "**Moving the gateway to another box.**")
	if start < 0 {
		t.Fatal("docs/site/cli.md has no move procedure for the gateway")
	}
	move := doc[start:]
	if end := strings.Index(move, "Open grants move with the database."); end >= 0 {
		move = move[:end]
	}
	move = strings.Join(strings.Fields(move), " ") // line wrapping is not content
	route := strings.Index(move, "registry route row")
	if route < 0 {
		t.Fatalf("the move procedure never adds the gateway's registry route row on the new box:\n%s", move)
	}
	for _, want := range []string{ListenAddr, "kind `service`", "unit `carlos-inference.service`", "hibernation off"} {
		if !strings.Contains(move[route:], want) {
			t.Errorf("the route step does not name %q:\n%s", want, move[route:])
		}
	}
	if a := strings.LastIndex(move, "move the `A` record"); a < route {
		t.Errorf("the route row is added after the A record moves (route at %d, A record at %d)", route, a)
	}
}
