package appconfig

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/carlosframework/platform/internal/hostwrite"
)

// recordingWork is a claim selection stand-in: it records each identity it
// is asked to write under and runs the effect only while open.
type recordingWork struct {
	ids  []hostwrite.Identity
	shut bool
}

func (w *recordingWork) With(_ context.Context, id hostwrite.Identity, fn func() error) error {
	w.ids = append(w.ids, id)
	if w.shut {
		return hostwrite.ErrUnavailable
	}
	return fn()
}

// TestRenderHeldUnderWritesThroughTheClaimSelection (moves Plan 3 Task 5,
// H13): with CARLOS_HOST_CLAIM on, the held render writes the config file
// through the work its caller selects, after the merged versions are known
// (the work is chosen from them), and acks the move as RenderHeld does.
func TestRenderHeldUnderWritesThroughTheClaimSelection(t *testing.T) {
	ctx, s, _, dd, privB64, _ := execKit(t)
	priv, err := ParsePrivateKey(privB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	def, env, overlay := heldFixture(t, ctx, s)
	t.Setenv("CARLOS_HOST_CLAIM", "1")
	rt := landingRow()
	work := &recordingWork{}
	var seen HeldRender
	hr, err := RenderHeldUnder(ctx, s, priv, dd, rt, heldOp, heldBox, func(pre HeldRender) (hostwrite.Work, error) {
		seen = pre
		return work, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if seen.BundleETags["default"] != def || seen.BundleETags["environment"] != env || seen.OverlayETag != overlay {
		t.Fatalf("the work was chosen from %+v", seen)
	}
	if hr.BundleETags["default"] != def || hr.OverlayETag != overlay || hr.SHA256 == "" || hr.Path != ConfigEnvPath(dd, rt) {
		t.Fatalf("render: %+v", hr)
	}
	if len(work.ids) == 0 {
		t.Fatal("the file was not written through the selection")
	}
	if _, err := os.Stat(hr.Path); err != nil {
		t.Fatal(err)
	}
	if a := readAck(t, ctx, s); a.MoveOp != heldOp || a.FileSHA256 != hr.SHA256 || a.Box != heldBox {
		t.Fatalf("ack: %+v", a)
	}
}

// A refused selection writes nothing, and a missing work is refused before
// any write; the ownership checks are RenderHeld's.
func TestRenderHeldUnderRefusals(t *testing.T) {
	ctx, s, _, dd, privB64, _ := execKit(t)
	priv, err := ParsePrivateKey(privB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	heldFixture(t, ctx, s)
	t.Setenv("CARLOS_HOST_CLAIM", "1")
	rt := landingRow()
	shut := &recordingWork{shut: true}
	if _, err := RenderHeldUnder(ctx, s, priv, dd, rt, heldOp, heldBox, func(HeldRender) (hostwrite.Work, error) { return shut, nil }); !errors.Is(err, hostwrite.ErrUnavailable) {
		t.Fatalf("a refused selection: %v", err)
	}
	selectErr := errors.New("no selection")
	if _, err := RenderHeldUnder(ctx, s, priv, dd, rt, heldOp, heldBox, func(HeldRender) (hostwrite.Work, error) { return nil, selectErr }); !errors.Is(err, selectErr) {
		t.Fatalf("a failed selection: %v", err)
	}
	if _, err := RenderHeldUnder(ctx, s, priv, dd, rt, heldOp, heldBox, nil); !errors.Is(err, hostwrite.ErrUnavailable) {
		t.Fatalf("no selection: %v", err)
	}
	ready := rt
	ready.Status = "ready"
	if _, err := RenderHeldUnder(ctx, s, priv, dd, ready, heldOp, heldBox, func(HeldRender) (hostwrite.Work, error) { return &recordingWork{}, nil }); !errors.Is(err, ErrNotHeld) {
		t.Fatalf("a row SyncExec owns: %v", err)
	}
	if _, err := os.Stat(ConfigEnvPath(dd, rt)); !os.IsNotExist(err) {
		t.Fatalf("a file was written: %v", err)
	}
	if _, _, err := s.Get(ctx, ConfigAckKey(heldBox, heldHost)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("an ack was written: %v", err)
	}
}
