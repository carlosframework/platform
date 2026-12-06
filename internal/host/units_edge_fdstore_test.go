package host

import (
	"slices"
	"strings"
	"testing"
)

// S4 (hub HA spec §3.6, ruling R12): the edge unit keeps the agent's two
// public listeners in systemd's file-descriptor store, so a restart hands
// them to the new process and connections queue in the kernel instead of
// being refused. The store holds exactly the two (http and https), the
// agent's own process is the one allowed to fill it, and it is released on
// a stop (the default FileDescriptorStorePreserve=, never "yes"), so a
// stopped edge holds no port. No socket unit takes part: nothing can start
// the edge on a connection.
func TestEdgeUnitKeepsItsListenersInTheFDStore(t *testing.T) {
	body := readUnit(t, agentUnit)
	if got := unitValues(body, "[Service]FileDescriptorStoreMax"); !slices.Equal(got, []string{"2"}) {
		t.Fatalf("FileDescriptorStoreMax = %v, want [2]", got)
	}
	if got := unitValues(body, "[Service]NotifyAccess"); !slices.Equal(got, []string{"main"}) {
		t.Fatalf("NotifyAccess = %v, want [main]", got)
	}
	if got := unitValues(body, "[Service]FileDescriptorStorePreserve"); len(got) != 0 {
		t.Fatalf("FileDescriptorStorePreserve = %v: a stop must release the store", got)
	}
	if got := unitValues(body, "[Service]Type"); len(got) != 0 {
		t.Fatalf("Type = %v: the edge stays Type=simple", got)
	}
	names, err := unitNames()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if !strings.HasSuffix(name, ".socket") {
			continue
		}
		if svc := unitValues(readUnit(t, name), "[Socket]Service"); slices.Contains(svc, agentUnit) {
			t.Fatalf("%s activates the edge; the fd store replaces socket units", name)
		}
		if strings.HasPrefix(name, "carlos-edge") {
			t.Fatalf("%s: no socket unit for the edge", name)
		}
	}
}
