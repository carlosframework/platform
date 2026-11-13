package host

import (
	"context"
	"github.com/carlosframework/platform/internal/groupadmission"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHairpinAdmissionSynchronization(t *testing.T) {
	a := readyGroupAdmission(t)
	a.observe(groupadmission.Facts{TerminationStarted: true})
	entered, release := make(chan struct{}), make(chan struct{})
	var disables atomic.Int32
	a.hairpin = func(on bool) error {
		if on {
			close(entered)
			<-release
		} else {
			disables.Add(1)
		}
		return nil
	}
	done := make(chan struct{})
	go func() { defer close(done); a.tick(context.Background()) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("no activation")
	}
	if a.startAllowed() || a.TenantAdmitted() {
		close(release)
		<-done
		a.Close()
		t.Fatal("tenant gate opened before root enabled hairpin")
	}
	closed := make(chan struct{})
	go func() { a.Close(); close(closed) }()
	// Closure must publish its gate before it waits for an in-flight root call.
	deadline := time.After(time.Second)
	for a.state.Admitted() {
		select {
		case <-deadline:
			close(release)
			<-done
			<-closed
			t.Fatal("closure waits behind root enable before closing the gate")
		default:
			time.Sleep(time.Millisecond)
		}
	}
	close(release)
	<-done
	<-closed
	if a.startAllowed() || disables.Load() != 1 {
		t.Fatalf("reopened: disables=%d", disables.Load())
	}
}

func TestHairpinCloseCancelsWorkBeforeRoot(t *testing.T) {
	a := readyGroupAdmission(t)
	a.observe(groupadmission.Facts{TerminationStarted: true})
	entered, release := make(chan struct{}), make(chan struct{})
	a.hairpin = func(on bool) error {
		if !on {
			close(entered)
			<-release
		}
		return nil
	}
	a.tick(context.Background())
	work, finish, ok := a.beginDepartureWork(context.Background())
	if !ok {
		t.Fatal("not admitted")
	}
	closed := make(chan struct{})
	go func() { a.Close(); close(closed) }()
	<-entered
	cancelled := false
	select {
	case <-work.Done():
		cancelled = true
	case <-time.After(time.Second):
	}
	close(release)
	finish()
	<-closed
	if !cancelled {
		t.Fatal("departure work remained live while root removal blocked")
	}
}

const hairpinControlDropIn = "[Service]\nRestrictAddressFamilies=AF_UNIX AF_NETLINK\nReadWritePaths=-/run/carlos-hairpin\n"

func TestHairpinControlGroupDropIn(t *testing.T) {
	raw, err := os.ReadFile("../../infra/modules/region-host/group-init.sh.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	want := "'/etc/systemd/system/carlos-instance-control.service.d/60-hairpin.conf': '" + strings.ReplaceAll(hairpinControlDropIn, "\n", `\n`) + "'"
	if !strings.Contains(string(raw), want) {
		t.Fatal("group control drop-in must allow netlink and an optional runtime directory")
	}
	base, err := unitsFS.ReadFile("units/carlos-instance-control.service")
	if err != nil {
		t.Fatal(err)
	}
	// AF_NETLINK is in the fixed unit too since #990 (the edge fence runs
	// nft on every non-group box); the hairpin's runtime directory is not.
	if strings.Contains(string(base), "carlos-hairpin") {
		t.Fatal("group hairpin hardening escaped into fixed unit")
	}
	if !strings.Contains(string(base), "\nRestrictAddressFamilies=AF_UNIX AF_NETLINK\n") {
		t.Fatal("the fixed control unit must allow netlink for the edge fence (#990)")
	}
}
