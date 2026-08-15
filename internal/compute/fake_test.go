package compute

import (
	"context"
	"errors"
	"testing"
)

func TestMemProvisionerEnsureBoxIdempotent(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner()
	req := BoxRequest{Fleet: "f1", Label: "web-1", Region: "eu-west-1"}

	id1, err := p.EnsureBox(ctx, req)
	if err != nil || id1 == "" {
		t.Fatalf("EnsureBox #1: %q %v", id1, err)
	}
	id2, err := p.EnsureBox(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if id2 != id1 {
		t.Fatalf("second EnsureBox minted a new id: %q vs %q", id2, id1)
	}
	if got := len(p.Boxes); got != 1 { // one (fleet,label) -> one instance
		t.Fatalf("want 1 recorded box, got %d", got)
	}
}

func TestMemProvisionerTerminateBoxTwiceSucceeds(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner()
	id, err := p.EnsureBox(ctx, BoxRequest{Fleet: "f1", Label: "web-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.TerminateBox(ctx, "f1", "eu-west-1", id); err != nil {
		t.Fatal(err)
	}
	if err := p.TerminateBox(ctx, "f1", "eu-west-1", id); err != nil { // already-terminated == success
		t.Fatal(err)
	}
	if err := p.TerminateBox(ctx, "f1", "eu-west-1", "i-fake-does-not-exist"); err != nil { // absent == success
		t.Fatal(err)
	}
}

func TestMemProvisionerDescribeBoxUnknownIsAbsent(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner()
	state, err := p.DescribeBox(ctx, "eu-west-1", "i-fake-999")
	if err != nil {
		t.Fatal(err)
	}
	if state != "absent" {
		t.Fatalf("want absent, got %q", state)
	}
}

func TestMemProvisionerDescribeBoxLifecycle(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner()
	id, err := p.EnsureBox(ctx, BoxRequest{Fleet: "f1", Label: "web-1"})
	if err != nil {
		t.Fatal(err)
	}
	if state, err := p.DescribeBox(ctx, "eu-west-1", id); err != nil || state != "running" {
		t.Fatalf("after EnsureBox: %q %v", state, err)
	}
	if err := p.TerminateBox(ctx, "f1", "eu-west-1", id); err != nil {
		t.Fatal(err)
	}
	if state, err := p.DescribeBox(ctx, "eu-west-1", id); err != nil || state != "terminated" {
		t.Fatalf("after TerminateBox: %q %v", state, err)
	}
}

// TestMemProvisionerEnsureBoxRelaunchesAfterTerminate pins the relaunch
// contract: a terminated instance does not count as carrying the
// (fleet, label) tags, so EnsureBox after TerminateBox launches a fresh
// instance with a new id, while the old id keeps answering "terminated"
// (matching EC2, where dead ids remain describable for a while).
func TestMemProvisionerEnsureBoxRelaunchesAfterTerminate(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner()
	req := BoxRequest{Fleet: "f1", Label: "web-1", UserData: "first"}

	id1, err := p.EnsureBox(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.TerminateBox(ctx, "f1", "eu-west-1", id1); err != nil {
		t.Fatal(err)
	}

	req2 := BoxRequest{Fleet: "f1", Label: "web-1", UserData: "second"}
	id2, err := p.EnsureBox(ctx, req2)
	if err != nil {
		t.Fatal(err)
	}
	if id2 == id1 {
		t.Fatalf("EnsureBox after TerminateBox reused the dead id %q", id1)
	}
	if state, err := p.DescribeBox(ctx, "eu-west-1", id2); err != nil || state != "running" {
		t.Fatalf("new box: %q %v", state, err)
	}
	if state, err := p.DescribeBox(ctx, "eu-west-1", id1); err != nil || state != "terminated" {
		t.Fatalf("old id should still describe as terminated: %q %v", state, err)
	}
	if box := p.Boxes["f1/web-1"]; box.CloudID != id2 || box.UserData != "second" {
		t.Fatalf("Boxes entry not repointed at the replacement: %+v", box)
	}
}

// TestMemProvisionerUserDataRecorded pins the fake's recorded state for
// Task 10's walk test: it must be able to assert on the cloud-init body a
// walk handed to EnsureBox, keyed by the same (fleet, label) identity.
func TestMemProvisionerUserDataRecorded(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner()
	req := BoxRequest{Fleet: "f1", Label: "web-1", UserData: "#cloud-config\nruncmd: [echo hi]"}
	if _, err := p.EnsureBox(ctx, req); err != nil {
		t.Fatal(err)
	}
	box, ok := p.Boxes["f1/web-1"]
	if !ok {
		t.Fatal("box not recorded under fleet/label key")
	}
	if box.UserData != req.UserData {
		t.Fatalf("UserData not recorded: got %q", box.UserData)
	}
}

// TestMemProvisionerTerminateBoxChecksFleet pins the fake to the interface's
// identity contract: an id this fake knows, but which belongs to another
// fleet, is a refusal — never a termination, and never a quiet success.
func TestMemProvisionerTerminateBoxChecksFleet(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner()
	id, err := p.EnsureBox(ctx, BoxRequest{Fleet: "f1", Label: "web-1", Region: "eu-west-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.TerminateBox(ctx, "f2", "eu-west-1", id); err == nil {
		t.Fatal("terminating another fleet's box was accepted")
	}
	if state, err := p.DescribeBox(ctx, "eu-west-1", id); err != nil || state != "running" {
		t.Fatalf("refused terminate must leave the box alone: %q %v", state, err)
	}
	if box := p.Boxes["f1/web-1"]; box.Region != "eu-west-1" || box.Fleet != "f1" {
		t.Fatalf("identity not recorded on the box: %+v", box)
	}
}

func TestMemProvisionerEnsureProfileIdempotent(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner()
	name1, err := p.EnsureProfile(ctx, "f1", "arn:aws:s3:::b1")
	if err != nil || name1 == "" {
		t.Fatalf("EnsureProfile #1: %q %v", name1, err)
	}
	name2, err := p.EnsureProfile(ctx, "f1", "arn:aws:s3:::b1")
	if err != nil || name2 != name1 {
		t.Fatalf("EnsureProfile #2: %q vs %q, %v", name2, name1, err)
	}
}

func TestMemProvisionerDeleteProfileIdempotent(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner()
	if _, err := p.EnsureProfile(ctx, "f1", "arn:aws:s3:::b1"); err != nil {
		t.Fatal(err)
	}
	if err := p.DeleteProfile(ctx, "f1"); err != nil {
		t.Fatal(err)
	}
	if err := p.DeleteProfile(ctx, "f1"); err != nil { // already gone == success
		t.Fatal(err)
	}
	if err := p.DeleteProfile(ctx, "never-existed"); err != nil { // absent == success
		t.Fatal(err)
	}
}

func TestMemProvisionerFailNext(t *testing.T) {
	ctx := context.Background()
	p := NewMemProvisioner()
	boom := errors.New("boom")
	p.FailNext["EnsureBox"] = boom
	if _, err := p.EnsureBox(ctx, BoxRequest{Fleet: "f1", Label: "web-1"}); !errors.Is(err, boom) {
		t.Fatalf("want injected failure, got %v", err)
	}
	if _, err := p.EnsureBox(ctx, BoxRequest{Fleet: "f1", Label: "web-1"}); err != nil { // one-shot
		t.Fatalf("retry should succeed: %v", err)
	}
}
