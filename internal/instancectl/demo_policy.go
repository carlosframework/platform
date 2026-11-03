package instancectl

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// demoHandler refuses unsupported launch and mutation doors before dispatch.
// DemoBox comes only from this root service's environment, never a request.
func (s *Server) demoHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.DemoBox && (strings.HasPrefix(r.URL.Path, "/claim/") || r.Method == "POST" && (r.URL.Path == "/cmd" || r.URL.Path == "/tty" || r.URL.Path == "/seed")) {
			http.Error(w, demo.ErrPolicy.Error(), http.StatusForbidden)
			return
		}
		if r.Method == "POST" && r.URL.Path == "/start" && provision.ValidHostShape(r.URL.Query().Get("host")) {
			host := r.URL.Query().Get("host")
			if s.DemoBox {
				defer s.lockDemo(host)()
			}
			if s.HostDemo != nil {
				rt, err := s.HostDemo(host)
				if err != nil || (s.DemoBox && (rt == nil || !rt.IsDemo() || registry.IsHold(rt.Status))) || (!s.DemoBox && rt != nil && rt.IsDemo()) {
					http.Error(w, "DEMO-POLICY", 409)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// assertDemoUnit proves the unit properties before each start, including a
// generation whose own drop-in was just reloaded. Missing properties fail.
func (s *Server) assertDemoUnit(ctx context.Context, host, unit string) error {
	if !s.DemoBox {
		return nil
	}
	out, err := s.Systemctl(ctx, "show", unit, "-p", "PrivateNetwork,NetworkNamespacePath,JoinsNamespaceOf,TemporaryFileSystem,RestrictAddressFamilies,IPAddressDeny,IPAddressAllow,MemoryMax,CPUWeight,CPUQuotaPerSecUSec,IOWeight,Slice")
	if err != nil {
		return fmt.Errorf("%w: unit readback: %v", demo.ErrPolicy, err)
	}
	m := parseShow(out)
	deny := strings.Fields(m["IPAddressDeny"])
	all := len(deny) == 1 && deny[0] == "any" || len(deny) == 2 && (deny[0] == "0.0.0.0/0" && deny[1] == "::/0" || deny[1] == "0.0.0.0/0" && deny[0] == "::/0")
	if m["PrivateNetwork"] != "yes" || strings.TrimSpace(m["RestrictAddressFamilies"]) != "AF_UNIX" || !all || m["IPAddressAllow"] != "" {
		return fmt.Errorf("%w: network readback", demo.ErrPolicy)
	}
	if _, present := m["IPAddressAllow"]; !present {
		return demo.ErrPolicy
	}
	for _, key := range []string{"NetworkNamespacePath", "JoinsNamespaceOf"} {
		if value, present := m[key]; !present || value != "" {
			return fmt.Errorf("%w: %s readback", demo.ErrPolicy, key)
		}
	}
	for _, path := range []string{"/run", "/var"} {
		found := false
		for _, mount := range strings.Fields(m["TemporaryFileSystem"]) {
			target, options, _ := strings.Cut(mount, ":")
			if target == path {
				found = false
				for _, option := range strings.Split(options, ",") {
					if option == "ro" {
						found = true
					}
					if option == "rw" {
						return demo.ErrPolicy
					}
				}
			}
		}
		if !found {
			return fmt.Errorf("%w: %s mount readback", demo.ErrPolicy, path)
		}
	}
	if m["Slice"] != SliceName(host) {
		return fmt.Errorf("%w: unit slice", demo.ErrPolicy)
	}
	if err := demoSizeShown(out); err != nil {
		return err
	}
	out, err = s.Systemctl(ctx, "show", SliceName(host), "-p", "MemoryMax,CPUWeight,CPUQuotaPerSecUSec,IOWeight")
	if err != nil {
		return fmt.Errorf("%w: slice readback: %v", demo.ErrPolicy, err)
	}
	return demoSizeShown(out)
}

func demoSizeShown(out string) error {
	small, _ := cgroup.SizeByName("small")
	rb := parseSizeShow(out)
	if rb.SliceMemoryMax != small.Limit.MemoryMax || rb.CPUWeight != small.Shares.CPUWeight || rb.CPUQuotaPercent != small.Shares.CPUQuotaPercent || rb.IOWeight != small.Shares.IOWeight {
		return fmt.Errorf("%w: size readback", demo.ErrPolicy)
	}
	return nil
}

// demoCgroup checks kernel values after launch, before reporting success.
// Paths are derived from validated platform unit names, never systemd output.
func (s *Server) demoCgroup(host, unit string) error {
	if !s.DemoBox {
		return nil
	}
	if s.CgroupRoot == "" {
		return demo.ErrPolicy
	}
	small, _ := cgroup.SizeByName("small")
	for _, dir := range []string{filepath.Join(s.CgroupRoot, parentSlices, SliceName(host)), filepath.Join(s.CgroupRoot, parentSlices, SliceName(host), unit)} {
		read := func(name string) (string, error) {
			b, e := os.ReadFile(filepath.Join(dir, name))
			return strings.TrimSpace(string(b)), e
		}
		for name, want := range map[string]string{"memory.max": strconv.FormatInt(small.Limit.MemoryMax, 10), "cpu.weight": strconv.Itoa(small.Shares.CPUWeight), "io.weight": "default " + strconv.Itoa(small.Shares.IOWeight)} {
			got, err := read(name)
			if err != nil || got != want {
				return fmt.Errorf("%w: %s kernel readback", demo.ErrPolicy, name)
			}
		}
		raw, err := read("cpu.max")
		fields := strings.Fields(raw)
		if err != nil || len(fields) != 2 {
			return fmt.Errorf("%w: cpu.max readback", demo.ErrPolicy)
		}
		quota, e1 := strconv.ParseInt(fields[0], 10, 64)
		period, e2 := strconv.ParseInt(fields[1], 10, 64)
		if e1 != nil || e2 != nil || quota <= 0 || period <= 0 || period > 1_000_000 || quota > 1_000_000 || quota*100 != period*int64(small.Shares.CPUQuotaPercent) {
			return fmt.Errorf("%w: cpu.max readback", demo.ErrPolicy)
		}
	}
	return nil
}
