package host

import (
	"testing"

	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lbhealth"
)

// Region HA spec 2 §5, §6: a claim agent that is running is enrolled, so
// it is hosting; an agent with claim mode off never says so. Plan 2b's
// joining mode is what leaves this false.
func TestClaimWiringStartMarksTheBoxHosting(t *testing.T) {
	lbhealth.Default.SetHosting(false)
	t.Cleanup(func() { lbhealth.Default.SetHosting(false) })
	off := &ClaimWiring{}
	if err := off.startRegional(t.Context(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if lbhealth.Default.Hosting() {
		t.Fatal("claim mode off marked the box hosting")
	}
	loop := testRegionalLoop{started: make(chan struct{})}
	w := &ClaimWiring{Writes: hostwrite.Config{Enabled: true}, Providers: ClaimProviders{Regional: loop}}
	if err := w.startRegional(t.Context(), nil, nil); err != nil {
		t.Fatal(err)
	}
	<-loop.started
	if !lbhealth.Default.Hosting() {
		t.Fatal("a running claim agent is not hosting")
	}
	if err := w.close(t.Context()); err != nil {
		t.Fatal(err)
	}
}
