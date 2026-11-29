package execsandbox

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

// GVisorView is one runsc unit's host filesystem allowlist: the one
// filesystem contract of the gVisor units (F4 rounds 1 and 2). The
// templates empty whole trees (the TemporaryFileSystem= pin in
// hardening.go: /data, /opt, /run and /var), so a unit sees no other
// tenant's data or build, no socket on the box and no other container's
// runsc state. The unit's drop-in binds back exactly what runsc is handed
// and what its hooks run: the pinned runsc set (runsc and its companion
// executables), the container's own runsc state, bundle and rootfs
// skeleton, the source of every bind in its bundle (the platform binary,
// the app's resolved executable and prepared live directory, the
// instance's directories; for a build its workspace and toolchain), and
// the executables of its stop hooks. Writable paths are bound read-write
// and listed in ReadWritePaths= (ProtectSystem=strict); the rest are bound
// read-only.
//
// InaccessiblePaths= cannot express this: systemd refuses a path beneath
// an inaccessible one. A tmpfs with binds beneath it is the native
// instance templates' pattern.
type GVisorView struct {
	writable, readOnly []string
}

var errView = errors.New("invalid sandbox unit view")

// NewGVisorView returns the view for container id: StateDir(id) and the
// bundle's read-write bind sources, then RunscDir(pin), BundleDir(id),
// RootfsDir(id), the bundle's read-only bind sources and hooks. A source
// two binds share is listed once; one bound both ways is refused. Every
// path is absolute, clean, not the root and carries nothing systemd would
// read as syntax.
func NewGVisorView(id string, pin RunscPin, layout MountLayout, hooks []string) (GVisorView, error) {
	set := RunscDir(pin)
	if !ValidID(id) || set == "" {
		return GVisorView{}, errView
	}
	v := GVisorView{writable: []string{StateDir(id)}, readOnly: []string{set, BundleDir(id), RootfsDir(id)}}
	mode := map[string]bool{}
	for _, p := range v.writable {
		mode[p] = true
	}
	for _, p := range v.readOnly {
		mode[p] = false
	}
	add := func(p string, writable bool) error {
		if p == "/" || !filepath.IsAbs(p) || filepath.Clean(p) != p || strings.ContainsAny(p, " \t\n\r:\\\"'%$;") {
			return errView
		}
		if was, seen := mode[p]; seen {
			if was != writable {
				return errView
			}
			return nil
		}
		mode[p] = writable
		if writable {
			v.writable = append(v.writable, p)
		} else {
			v.readOnly = append(v.readOnly, p)
		}
		return nil
	}
	for _, m := range layout.Mounts {
		if m.Type != "bind" {
			continue
		}
		ro, rw := slices.Contains(m.Options, "ro"), slices.Contains(m.Options, "rw")
		if ro == rw {
			return GVisorView{}, errView
		}
		if err := add(m.Source, rw); err != nil {
			return GVisorView{}, err
		}
	}
	for _, h := range hooks {
		if err := add(h, false); err != nil {
			return GVisorView{}, err
		}
	}
	return v, nil
}

// DropIn is the [Service] lines that bind the view.
func (v GVisorView) DropIn() string {
	w := strings.Join(v.writable, " ")
	return "BindPaths=" + w + "\nBindReadOnlyPaths=" + strings.Join(v.readOnly, " ") + "\nReadWritePaths=" + w + "\n"
}

// Shown checks systemctl show's reading of the view: each list holds
// exactly the view's paths, in any order. systemd 257 shows a bind as
// "source:destination[:rbind]"; a bind whose destination is not its own
// source, or that is optional ("-"), is never the view's.
func (v GVisorView) Shown(get func(string) string) error {
	binds := func(raw string) []string {
		var out []string
		for _, f := range strings.Fields(raw) {
			f = strings.TrimSuffix(strings.TrimSuffix(f, ":rbind"), ":norbind")
			if src, dst, ok := strings.Cut(f, ":"); ok && src == dst {
				f = src
			}
			out = append(out, f)
		}
		return out
	}
	for _, c := range []struct {
		key  string
		got  []string
		want []string
	}{
		{"BindPaths", binds(get("BindPaths")), v.writable},
		{"BindReadOnlyPaths", binds(get("BindReadOnlyPaths")), v.readOnly},
		{"ReadWritePaths", strings.Fields(get("ReadWritePaths")), v.writable},
	} {
		got, want := slices.Clone(c.got), slices.Clone(c.want)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			return errors.Join(errView, errors.New(c.key))
		}
	}
	return nil
}

// SliceChain is a slice and its ancestors, root first: systemd's parent of
// a-b-c.slice is a-b.slice, up to -.slice. IP allows on any of them reach
// every unit below (F4 round 1).
func SliceChain(slice string) ([]string, error) {
	name, ok := strings.CutSuffix(slice, ".slice")
	if !ok || name == "" || strings.HasPrefix(name, "-") || strings.HasSuffix(name, "-") || strings.Contains(name, "--") {
		return nil, errors.Join(errView, errors.New("slice "+slice))
	}
	chain := []string{"-.slice"}
	parts := strings.Split(name, "-")
	for i := range parts {
		chain = append(chain, strings.Join(parts[:i+1], "-")+".slice")
	}
	return chain, nil
}
