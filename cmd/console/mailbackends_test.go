package main

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/dnsrec"
	"github.com/carlosframework/platform/internal/mail"
)

// failIfCalled builds a newProvisioner/newWriter seam that fails the test if
// it is ever invoked — used to prove mailBackends does not make a
// construction call (and therefore no network I/O) when the coordinate that
// would justify it is unset.

func failProvisionerIfCalled(t *testing.T) func(context.Context, string) (mail.Provisioner, error) {
	t.Helper()
	return func(ctx context.Context, region string) (mail.Provisioner, error) {
		t.Fatalf("newProvisioner called with region %q — mailBackends must not construct a Provisioner when Region is unset", region)
		return nil, nil
	}
}

func failWriterIfCalled(t *testing.T) func(context.Context) (dnsrec.Writer, error) {
	t.Helper()
	return func(ctx context.Context) (dnsrec.Writer, error) {
		t.Fatal("newWriter called — mailBackends must not construct a DNSWriter when PlatformSuffix is unset")
		return nil, nil
	}
}

// TestMailBackendsNoEnvNilBoth is property 1 from the wiring brief: with no
// mail coordinates configured (the shape of every deployment before this
// change, and every deployment today that has not set CARLOS_MAIL_REGION /
// CARLOS_MAIL_PLATFORM_SUFFIX), both fields come back nil and NEITHER
// constructor is invoked — no AWS call happens at boot.
func TestMailBackendsNoEnvNilBoth(t *testing.T) {
	provisioner, writer := mailBackends(mail.Deployment{}, failProvisionerIfCalled(t), failWriterIfCalled(t))
	if provisioner != nil {
		t.Errorf("provisioner = %v, want nil", provisioner)
	}
	if writer != nil {
		t.Errorf("writer = %v, want nil", writer)
	}
}

// TestMailBackendsProvisionerFailureDoesNotCrash is property 2: a region IS
// configured, but construction fails (bad region, no AWS credentials, an
// outage). Boot must not crash — mailBackends must return normally with a
// nil provisioner rather than calling log.Fatal (which would os.Exit this
// very test process).
func TestMailBackendsProvisionerFailureDoesNotCrash(t *testing.T) {
	dep := mail.Deployment{Region: "eu-west-1"}
	failer := func(ctx context.Context, region string) (mail.Provisioner, error) {
		return nil, errors.New("boom: no AWS credentials on this box")
	}
	provisioner, writer := mailBackends(dep, failer, failWriterIfCalled(t))
	if provisioner != nil {
		t.Errorf("provisioner = %v, want nil after a construction failure", provisioner)
	}
	if writer != nil {
		t.Errorf("writer = %v, want nil — PlatformSuffix was unset regardless of the provisioner outcome", writer)
	}
	// Reaching this line at all is part of what is under test: log.Fatal
	// inside mailBackends would have os.Exit'd the test binary before this
	// assertion ever ran.
}

// TestMailBackendsWriterFailureDoesNotCrash is the DNS-writer half of
// property 2: a platform suffix is configured, but Route53 writer
// construction fails. Boot must not crash — nil writer, no exit.
func TestMailBackendsWriterFailureDoesNotCrash(t *testing.T) {
	dep := mail.Deployment{PlatformSuffix: "oncarlos.com"}
	failer := func(ctx context.Context) (dnsrec.Writer, error) {
		return nil, errors.New("boom: route53 unreachable")
	}
	provisioner, writer := mailBackends(dep, failProvisionerIfCalled(t), failer)
	if provisioner != nil {
		t.Errorf("provisioner = %v, want nil — Region was unset regardless of the writer outcome", provisioner)
	}
	if writer != nil {
		t.Errorf("writer = %v, want nil after a construction failure", writer)
	}
}

// TestMailBackendsWriterNilWithoutSuffix is property 3: a region IS
// configured (so the provisioner constructs), but PlatformSuffix is not —
// the writer must stay nil, and newWriter must not even be called, whether
// or not the provisioner side succeeds.
func TestMailBackendsWriterNilWithoutSuffix(t *testing.T) {
	dep := mail.Deployment{Region: "eu-west-1"}
	newProvisioner := func(ctx context.Context, region string) (mail.Provisioner, error) {
		return mail.NewMemProvisioner("123456789012"), nil
	}
	provisioner, writer := mailBackends(dep, newProvisioner, failWriterIfCalled(t))
	if provisioner == nil {
		t.Error("provisioner = nil, want the constructed MemProvisioner — Region was set")
	}
	if writer != nil {
		t.Errorf("writer = %v, want nil — PlatformSuffix was unset", writer)
	}
}

// TestMailBackendsBothConfiguredBothConstructed is the positive path: both
// coordinates set, both constructors succeed, both fields come back
// populated with exactly what the constructor returned.
func TestMailBackendsBothConfiguredBothConstructed(t *testing.T) {
	dep := mail.Deployment{Region: "eu-west-1", PlatformSuffix: "oncarlos.com"}
	wantP := mail.NewMemProvisioner("123456789012")
	wantW := dnsrec.NewMemWriter()
	newProvisioner := func(ctx context.Context, region string) (mail.Provisioner, error) {
		if region != "eu-west-1" {
			t.Errorf("newProvisioner region = %q, want eu-west-1", region)
		}
		return wantP, nil
	}
	newWriter := func(ctx context.Context) (dnsrec.Writer, error) {
		return wantW, nil
	}
	provisioner, writer := mailBackends(dep, newProvisioner, newWriter)
	if provisioner != mail.Provisioner(wantP) {
		t.Errorf("provisioner = %v, want the constructed MemProvisioner", provisioner)
	}
	if writer != dnsrec.Writer(wantW) {
		t.Errorf("writer = %v, want the constructed MemWriter", writer)
	}
}
