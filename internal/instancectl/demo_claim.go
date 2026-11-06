package instancectl

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/provision"
)

type DemoFreezeRequest struct {
	Demo        demo.Descriptor `json:"demo"`
	OperationID string          `json:"operationId"`
}

func (c *Client) FreezeDemo(ctx context.Context, d demo.Descriptor, operationID string) error {
	ctx, cancel := context.WithTimeout(ctx, DeadlineControl)
	defer cancel()
	raw, err := json.Marshal(DemoFreezeRequest{Demo: d, OperationID: operationID})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://control/demo-freeze", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return demo.ErrPolicy
	}
	return nil
}

func (s *Server) handleDemoFreeze(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 16385))
	var in DemoFreezeRequest
	if err != nil || len(raw) > 16384 || demobuild.DecodeMessage(raw, &in) != nil || !demobuild.ValidJobID(in.OperationID) {
		http.Error(w, "DEMO-POLICY", http.StatusBadRequest)
		return
	}
	// The existing guard serializes root mutations with the host coordinator.
	if s.DemoPurgeGuard == nil {
		http.Error(w, "DEMO-POLICY", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	err = s.DemoPurgeGuard(ctx, func() error { return s.freezeDemoLocal(ctx, in.Demo, in.OperationID) })
	if err != nil {
		http.Error(w, "DEMO-POLICY", http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// freezeDemoLocal receives identity only. It proves stop again on every
// replay and never reads or removes database files. The caller must already
// have durably installed this operation's hold before invoking the root door.
func (s *Server) freezeDemoLocal(ctx context.Context, d demo.Descriptor, operationID string) error {
	if !s.DemoBox || !demobuild.ValidJobID(operationID) || !provision.ValidHostShape(d.Host) || s.HostDemo == nil || s.CgroupRoot == "" || s.Systemctl == nil || !s.DemoConfig.BoxMode() {
		return demo.ErrPolicy
	}
	name, _, ok := strings.Cut(d.Host, ".")
	if !ok || s.DemoConfig.ValidateBinding(d, s.DemoConfig.Account, demo.AppPrefix+name, d.Host, d.Lifetime, s.DemoConfig.Fleet) != nil {
		return demo.ErrPolicy
	}
	defer s.lockDemo(d.Host)()
	rt, err := s.HostDemo(d.Host)
	if err != nil {
		return err
	}
	if rt == nil || !rt.IsDemo() || rt.Host != d.Host || rt.DemoID != d.ID || rt.DemoHost != d.Host || rt.DemoLifetime != d.Lifetime || rt.DemoExpiresAt != d.ExpiresAt || rt.Account != s.DemoConfig.Account || rt.App != demo.AppPrefix+name || rt.Status != "moving" || rt.HoldOp != "demo-claim/"+operationID {
		return demo.ErrPolicy
	}
	// A vanished unit cgroup can prove emptiness, but a missing cgroup
	// hierarchy cannot. Keep the parent check around the stop proof.
	parent := filepath.Join(s.CgroupRoot, parentSlices)
	before, err := os.Stat(parent)
	if err != nil || !before.IsDir() {
		return demo.ErrPolicy
	}
	_, err = s.stopDemoUnits(ctx, d.Host)
	if err != nil {
		return err
	}
	after, err := os.Stat(parent)
	if err != nil || !after.IsDir() || !os.SameFile(before, after) {
		return demo.ErrPolicy
	}
	return nil
}
