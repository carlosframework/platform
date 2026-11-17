package activator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// TestEscrowAlertsAreRecognisedJoinedOrWrapped: each of the three escrow
// alerts keeps its "ALERT: " text, and is recognised by type whether it is
// bare, wrapped with %w, or second in an errors.Join, as stageEscrowReads
// puts it behind a SealedOpenError. A prefix test on the message missed the
// joined and wrapped forms; an error that merely says "ALERT: " is not one.
func TestEscrowAlertsAreRecognisedJoinedOrWrapped(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	if err := writeEscrowMarker(b.DataDir, rt.Host, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	alerts := map[string]error{
		"conflict marker": b.escrowConflict(rt.Host),
		"divergence":      b.escrowConflictFound(rt, b.pathsFor(rt), []string{"instance.key"}),
		"second writer":   errEscrowWriter(rt.Host),
	}
	other := errors.New("hostfiles: sealed item env: the envelope does not open")
	for name, alert := range alerts {
		if alert == nil || !strings.HasPrefix(alert.Error(), "ALERT: "+rt.Host+": escrow: ") {
			t.Fatalf("%s: %v, want the ALERT text unchanged", name, alert)
		}
		for form, err := range map[string]error{
			"bare":    alert,
			"wrapped": fmt.Errorf("secrets for %s: %w", rt.Host, alert),
			"joined":  errors.Join(other, alert),
		} {
			if !isEscrowAlert(err) {
				t.Errorf("%s, %s: %q not recognised as an alert", name, form, err)
			}
		}
	}
	for _, err := range []error{nil, other, errors.New("ALERT: not an escrow alert"), errEscrowUnreadable} {
		if isEscrowAlert(err) {
			t.Errorf("%v recognised as an escrow alert", err)
		}
	}
}

// TestSweepLogsAJoinedAlertAsAnAlert: after a key change the sealed env no
// longer opens, so stageEscrowReads joins that read failure with the
// conflict alert, the read failure first. The sweep must still treat it as
// an alert: logged as it stands, every time, not as an hourly "retried every
// sweep" failure. The old prefix test saw only the read failure's text.
func TestSweepLogsAJoinedAlertAsAnAlert(t *testing.T) {
	// A host of its own: logPerFile's once-an-hour memory is per process.
	const host = "alertjoin.example.com"
	ctx := context.Background()
	b, rt := escrowBackend(t, host)
	b.EscrowKey = testEscrowKey(t)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)

	nb := restartEscrow(t, b)
	nb.EscrowKey = testEscrowKey(t)
	holdLease(t, nb, rt)

	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	rep := nb.EscrowSweep(ctx, []registry.Route{rt})
	log.SetOutput(prev)

	if len(rep.Failing) != 1 || rep.Failing[0] != host {
		t.Fatalf("sweep = %+v, want %s failing", rep, host)
	}
	if _, err := os.Lstat(escrowConflictPath(nb.DataDir, host)); err != nil {
		t.Fatalf("no conflict marker, so the joined alert was not raised: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "ALERT: "+host+": escrow: ") {
		t.Fatalf("log = %q, want the alert", out)
	}
	if strings.Contains(out, "(retried every sweep)") {
		t.Fatalf("the joined alert was logged as a routine sweep failure:\n%s", out)
	}
}
