package awsmanaged_test

// The 2b-2 composition through the real constructors and the wire-level
// stand-in: rendered cloud-init user data across a lost launch reply and a
// restarted console, a pre-dispatch failure, one storage preparation, one
// delivered key, and a keep key deleted outside the console.

import (
	"context"
	"encoding/base64"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/managedboot"
)

// itRenderedSpec is itSpec carrying the real frozen cloud-init script.
func itRenderedSpec(t *testing.T) compute.LaunchSpec {
	t.Helper()
	id := itIdentity()
	in := managedboot.LaunchInput{
		Frozen: managedboot.Frozen{Format: managedboot.FormatV1, ConsoleOrigin: "https://console.example.com", TunnelHost: "tunnel.example.com",
			ReleasePubkey: base64.StdEncoding.EncodeToString(make([]byte, 32)), SeedVersion: "v0.34.0",
			SeedKey: "bootstrap/router/v0.34.0/carlos-" + managedboot.SeedArtifactPlatform, SeedSHA256: strings.Repeat("a", 64)},
		Fleet: id.Fleet, Label: id.Label, Op: id.Operation, Token: strings.Repeat("e", 64),
		Expires: time.Date(2026, 11, 9, 13, 0, 0, 0, time.UTC),
	}
	data, err := managedboot.RenderUserData(in)
	if err != nil {
		t.Fatal(err)
	}
	spec := itSpec()
	spec.UserData = data
	return spec
}

func TestAWSManaged2B2Recovery(t *testing.T) {
	t.Run("compute", func(t *testing.T) {
		itEnv(t)
		w := newAWSWorld(t)
		ctx := context.Background()
		spec := itRenderedSpec(t)

		// 2b-1 carry C1: a failed image read precedes the launch request,
		// so it is a definite not-sent outcome with nothing dispatched.
		for _, f := range []itFault{{503, "Unavailable"}, {500, "InternalError"}, {403, "UnauthorizedOperation"}} {
			w.fail["DescribeImages"] = f
			before, calls := w.snapshot()
			_, err := newITCompute(t, w).Launch(ctx, spec)
			if !errors.Is(err, compute.ErrLaunchNotSent) || errors.Is(err, compute.ErrLaunchRejected) || errors.Is(err, compute.ErrLaunchConflict) {
				t.Fatalf("image read %d %s: %v", f.status, f.code, err)
			}
			if after, now := w.snapshot(); after != before || now["RunInstances"] != calls["RunInstances"] || len(w.instances) != 0 {
				t.Fatalf("image read %d: dispatched (%d mutations, %d launches)", f.status, after-before, now["RunInstances"])
			}
		}
		delete(w.fail, "DescribeImages")

		// The reply to the first dispatch is lost after EC2 acted on it.
		w.lose["RunInstances"] = true
		_, err := newITCompute(t, w).Launch(ctx, spec)
		itAmbiguous(t, err)
		if errors.Is(err, compute.ErrLaunchNotSent) {
			t.Fatal("a dispatched launch classed as not sent")
		}
		w.lose["RunInstances"] = false
		if len(w.instances) != 1 {
			t.Fatalf("fixture: %d instances", len(w.instances))
		}
		original := w.instances[0].id

		// A restarted console finds it by identity, then re-sends the frozen
		// request: the same bytes, user data included, and the same instance.
		found, err := newITCompute(t, w).Find(ctx, itRegion, itIdentity())
		if err != nil || len(found) != 1 || found[0].CloudID != original {
			t.Fatalf("discovery: %+v %v", found, err)
		}
		again, err := newITCompute(t, w).Launch(ctx, spec)
		if err != nil || again.CloudID != original || len(w.instances) != 1 {
			t.Fatalf("frozen relaunch: %+v %v", again, err)
		}
		if len(w.runForms) != 2 || w.runForms[0] != w.runForms[1] {
			t.Fatal("the frozen request changed across reconstruction")
		}
		form, err := url.ParseQuery(w.runForms[0])
		if err != nil {
			t.Fatal(err)
		}
		wire, err := base64.StdEncoding.DecodeString(form.Get("UserData"))
		if err != nil || string(wire) != spec.UserData {
			t.Fatalf("user data on the wire differs from the rendered script (%v)", err)
		}
	})

	t.Run("storage", func(t *testing.T) {
		itEnv(t)
		w := newAWSWorld(t)
		ctx := context.Background()
		got, err := newITStorage(t, w).EnsureFleetStorage(ctx, itFleet, itRegion)
		if err != nil {
			t.Fatal(err)
		}
		before, _ := w.snapshot()
		if again, err := newITStorage(t, w).EnsureFleetStorage(ctx, itFleet, itRegion); err != nil || again != got {
			t.Fatalf("second preparation: %+v %v", again, err)
		}
		if after, calls := w.snapshot(); after != before || calls["PUT "] != 1 {
			t.Fatalf("storage prepared again: %d mutations, %d creates", after-before, calls["PUT "])
		}

		// One delivery: the first box's key is minted once.
		k1, err := newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, "", nil)
		if err != nil || k1.ID == "" {
			t.Fatal(err)
		}
		if _, calls := w.snapshot(); calls["CreateAccessKey"] != 1 {
			t.Fatalf("mints: %d", calls["CreateAccessKey"])
		}
		named, err := newITStorage(t, w).FleetCredentials(ctx, itFleet)
		if err != nil || named.ID != k1.ID || len(named.Secret) != 0 {
			t.Fatalf("FleetCredentials: %q %v", named.ID, err)
		}

		// 2b-1 carry C2: k2 becomes the key boxes use while the earlier
		// delivered k1 stays live; then k2 is deleted outside the console.
		// A complete listing proves k2 absent and that is the surfaced
		// reason, not "delete k1" (fix round 1, Astra P1-1): nothing reaped
		// or minted, and no key or secret in the error.
		k2, err := newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, k1.ID, []string{k1.ID})
		if err != nil {
			t.Fatal(err)
		}
		w.deleteKey(k2.ID)
		before, _ = w.snapshot()
		_, err = newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, k2.ID, []string{k1.ID, k2.ID})
		if !errors.Is(err, fleetstore.ErrKeepKeyMissing) || errors.Is(err, fleetstore.ErrDeliveredKeyStillLive) {
			t.Fatalf("missing keep: %v", err)
		}
		if after, _ := w.snapshot(); after != before || strings.Contains(err.Error(), k1.ID) || strings.Contains(err.Error(), k2.ID) {
			t.Fatalf("missing keep changed IAM or named a key: %d %v", after-before, err)
		}
		// k1 deactivated and kept: its own refusal, still before k-live.
		w.mu.Lock()
		for _, u := range w.users {
			for i := range u.keys {
				if u.keys[i].id == k1.ID {
					u.keys[i].status = "Inactive"
				}
			}
		}
		w.mu.Unlock()
		before, _ = w.snapshot()
		if _, err = newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, k1.ID, []string{k1.ID, k2.ID}); !errors.Is(err, fleetstore.ErrKeepKeyInactive) {
			t.Fatalf("inactive keep: %v", err)
		}
		if after, _ := w.snapshot(); after != before {
			t.Fatal("inactive keep changed IAM")
		}
		w.deleteKey(k1.ID)
		// A listing that fails proves nothing.
		w.fail["ListAccessKeys"] = itFault{500, "ServiceFailure"}
		if _, err = newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, k2.ID, []string{k1.ID, k2.ID}); err == nil || errors.Is(err, fleetstore.ErrKeepKeyMissing) {
			t.Fatalf("failed listing: %v", err)
		}
		delete(w.fail, "ListAccessKeys")
		if live := w.liveKeys(t); len(live) != 0 || slices.Contains(live, k2.ID) {
			t.Fatalf("live keys: %v", live)
		}
	})
}
