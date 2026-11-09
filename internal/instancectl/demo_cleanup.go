package instancectl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/provision"
)

type DemoPurgeRequest struct {
	Demo demo.Descriptor `json:"demo"`
	Jobs []string        `json:"jobs"`
}

func (c *Client) PurgeDemo(ctx context.Context, in DemoPurgeRequest) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", "http://control/demo-purge", bytes.NewReader(b))
	if err != nil {
		return err
	}
	res, err := c.httpClient().Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 204 {
		return demo.ErrPolicy
	}
	return nil
}
func (s *Server) lockDemo(host string) func() {
	v, _ := s.demoLocks.LoadOrStore(host, &sync.Mutex{})
	m := v.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}
func (s *Server) handleDemoPurge(w http.ResponseWriter, r *http.Request) {
	defer r.Body.Close()
	dec := json.NewDecoder(io.LimitReader(r.Body, 16385))
	dec.DisallowUnknownFields()
	var in DemoPurgeRequest
	if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF || len(in.Jobs) > 61 {
		http.Error(w, "DEMO-EXPIRED", 400)
		return
	}
	effect := func() error { return s.purgeDemoWithJobs(r.Context(), in.Demo, in.Jobs) }
	var err error
	if s.DemoPurgeGuard == nil {
		err = demo.ErrPolicy
	} else {
		err = s.DemoPurgeGuard(r.Context(), effect)
	}
	if err != nil {
		http.Error(w, "DEMO-EXPIRED", 409)
		return
	}
	w.WriteHeader(204)
}

func (s *Server) purgeDemoLocal(ctx context.Context, d demo.Descriptor) error {
	return s.purgeDemoWithJobs(ctx, d, nil)
}
func (s *Server) purgeDemoWithJobs(ctx context.Context, d demo.Descriptor, jobs []string) error {
	if !s.DemoBox || !provision.ValidHostShape(d.Host) || d.ID == "" || d.Lifetime == "" || s.HostDemo == nil || s.CgroupRoot == "" || s.DataRoot == "" || s.DemoRunRoot == "" {
		return demo.ErrPolicy
	}
	name, _, ok := strings.Cut(d.Host, ".")
	if !ok || !s.DemoConfig.BoxMode() || s.DemoConfig.ValidateBinding(d, s.DemoConfig.Account, demo.AppPrefix+name, d.Host, d.Lifetime, s.DemoConfig.Fleet) != nil {
		return demo.ErrPolicy
	}
	defer s.lockDemo(d.Host)()
	rt, err := s.HostDemo(d.Host)
	if err != nil {
		return err
	}
	if rt != nil && (!rt.IsDemo() || rt.DemoID != d.ID || rt.DemoHost != d.Host || rt.DemoLifetime != d.Lifetime || rt.Status != "releasing" || rt.HoldOp != "demo-retire/"+d.ID || rt.DemoExpiresAt != d.ExpiresAt || rt.Account != s.DemoConfig.Account || rt.App != demo.AppPrefix+name) {
		return demo.ErrPolicy
	}
	// Root-owned job markers bind scratch to this demo; a current foreign
	// route was refused above before any build or instance was stopped.
	if len(jobs) > 0 {
		cleaner, ok := s.DemoBuilder.(interface {
			PurgeDemo(context.Context, string, string, []string) error
		})
		if !ok {
			return demo.ErrPolicy
		}
		if err := cleaner.PurgeDemo(ctx, d.ID, d.Host, jobs); err != nil {
			return err
		}
	}
	id := provision.InstanceID(d.Host)
	if rt == nil {
		// Registry absence is only an acknowledgment of nothing present, never
		// authority to remove an unbound local directory.
		for _, root := range []string{s.DataRoot, s.DemoRunRoot, s.ExeRoot} {
			if root == "" {
				continue
			}
			if _, err := os.Lstat(filepath.Join(root, id)); !errors.Is(err, os.ErrNotExist) {
				return demo.ErrPolicy
			}
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.waitBudget())
	defer cancel()
	units, err := s.stopDemoUnits(ctx, d.Host)
	if err != nil {
		return err
	}
	// Every path is a derived direct child. RemoveAllBeneath holds directory
	// descriptors and never follows a leaf or intermediate symlink.
	remove := func(root, name string) error {
		if root == "" {
			return nil
		}
		err := instancefs.RemoveAllBeneath(root, name)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	// Delete the database before its local initialization proof.
	dir := filepath.Join(s.DataRoot, id)
	for _, suffix := range []string{".db-wal", ".db-shm", ".db"} {
		if err := instancefs.RemoveBeneath(dir, d.Host+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err = remove(s.DataRoot, id); err != nil {
		return err
	}
	if err = remove(s.DemoRunRoot, id); err != nil {
		return err
	}
	if err = remove(s.ExeRoot, id); err != nil {
		return err
	}
	for unit := range units {
		if err = remove(s.DropInDir, unit+".d"); err != nil {
			return err
		}
		if _, n, ok := ParseGenUnitName(unit); ok {
			if err = remove(s.ExeRoot, GenKey(d.Host, n)); err != nil {
				return err
			}
		}
	}
	return s.purgeDemoVersions(ctx, d)
}

// stopDemoUnits is shared by reversible claim freeze and permanent purge.
// Callers hold lockDemo and validate their own operation's persistent hold.
func (s *Server) stopDemoUnits(ctx context.Context, host string) (map[string]bool, error) {
	release, err := s.fenceLegacyStarts(ctx, host)
	defer release()
	if err != nil {
		return nil, err
	}
	if err = s.stopRunFamilies(ctx, host); err != nil {
		return nil, err
	}

	id := provision.InstanceID(host)
	ctx, cancel := context.WithTimeout(ctx, s.waitBudget())
	defer cancel()
	out, err := s.Systemctl(ctx, "list-units", "--all", "--plain", "--no-legend", "--no-pager")
	if err != nil {
		return nil, err
	}
	units := map[string]bool{UnitName(RoleRun, host): true, GVisorUnitName(host): true}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		_, esc, ok := ParseUnitName(f[0])
		if ok && esc == Escape(id) {
			units[f[0]] = true
		}
	}
	jobs, err := s.Systemctl(ctx, "list-jobs", "--no-legend", "--no-pager")
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(jobs, "\n") {
		f := strings.Fields(line)
		if len(f) >= 2 {
			if _, esc, ok := ParseUnitName(f[1]); ok && esc == Escape(id) {
				units[f[1]] = true
			}
		}
	}

	// A stopped unit may have been garbage-collected by systemd while its
	// generation files remain. Discover only canonical keys of this host.
	for _, root := range []string{s.ExeRoot, s.DropInDir} {
		if root == "" {
			continue
		}
		entries, err := os.ReadDir(root)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if root == s.ExeRoot {
				if iid, n, ok := ParseGenKey(e.Name()); ok && iid == id {
					units[GenUnitName(host, n)] = true
				}
			}
			if root == s.DropInDir {
				unit := strings.TrimSuffix(e.Name(), ".d")
				if esc, _, ok := ParseGenUnitName(unit); ok && esc == Escape(id) {
					units[unit] = true
				}
			}
		}
	}
	for unit := range units {
		if unit == UnitName(RoleRun, host) || unit == GVisorUnitName(host) {
			continue
		}
		if _, err = s.Systemctl(ctx, "stop", unit); err != nil {
			return nil, err
		}
	}
	if _, err = s.Systemctl(ctx, "stop", SliceName(host)); err != nil {
		return nil, err
	}
	for unit := range units {
		if unit == GVisorUnitName(host) && s.gvisorUnitNeverLoaded(ctx, host, unit) {
			continue
		}
		out, err = s.Systemctl(ctx, "show", unit, "-p", "ActiveState")
		if err != nil {
			return nil, err
		}
		state := parseShow(out)["ActiveState"]
		if state != "inactive" && state != "failed" {
			return nil, demo.ErrPolicy
		}
		if err = WaitCgroupEmpty(ctx, s.CgroupRoot, SliceName(host), unit, time.Millisecond); err != nil {
			return nil, err
		}
	}
	if err = WaitCgroupEmpty(ctx, s.CgroupRoot, SliceName(host), "", time.Millisecond); err != nil {
		return nil, err
	}
	return units, nil
}
