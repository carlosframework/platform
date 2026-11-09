package execsandbox

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestBundleMountLayout(t *testing.T) {
	binds := []BindMount{{Destination: "/opt/carlos/carlos", Source: "/opt/carlos/carlos", File: true, ReadOnly: true}, {Destination: "/opt/carlos/app", Source: "/opt/carlos/versions/v1/app", File: true, ReadOnly: true}, {Destination: "/opt/carlos/live", Source: "/run/carlos-control/exe/demo/live", ReadOnly: true}, {Destination: "/data/instances/demo", Source: "/data/instances/demo"}}
	p, err := NewMountLayout(binds)
	if err != nil {
		t.Fatal(err)
	}
	wantBase := []Mount{
		{"/proc", "proc", "proc", []string{"nosuid", "noexec", "nodev"}},
		{"/dev", "tmpfs", "tmpfs", []string{"nosuid", "strictatime", "mode=755", "size=65536k"}},
		{"/dev/pts", "devpts", "devpts", []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
		{"/dev/shm", "tmpfs", "shm", []string{"nosuid", "noexec", "nodev", "mode=1777", "size=65536k"}},
		{"/tmp", "tmpfs", "tmpfs", []string{"nosuid", "nodev", "mode=1777"}},
	}
	if !reflect.DeepEqual(p.Mounts[:5], wantBase) {
		t.Fatalf("guest mounts: %+v", p.Mounts[:5])
	}
	wantSkeleton := []SkeletonEntry{{".", false}, {"data", false}, {"data/instances", false}, {"data/instances/demo", false}, {"dev", false}, {"dev/pts", false}, {"dev/shm", false}, {"opt", false}, {"opt/carlos", false}, {"opt/carlos/app", true}, {"opt/carlos/carlos", true}, {"opt/carlos/live", false}, {"proc", false}, {"tmp", false}}
	if !reflect.DeepEqual(p.Skeleton, wantSkeleton) {
		t.Fatalf("skeleton: %+v", p.Skeleton)
	}
	want := []string{"/proc", "/dev", "/dev/pts", "/dev/shm", "/tmp", "/opt/carlos/carlos", "/opt/carlos/app", "/opt/carlos/live", "/data/instances/demo"}
	var got []string
	for _, m := range p.Mounts {
		got = append(got, m.Destination)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("mounts %v", got)
	}
	if !reflect.DeepEqual(p.Mounts[6].Options, []string{"bind", "ro"}) {
		t.Fatal(p.Mounts[6])
	}
	if !reflect.DeepEqual(p.Mounts[8].Options, []string{"bind", "rw", "nosuid", "nodev"}) {
		t.Fatal(p.Mounts[8])
	}
	var files []string
	for _, e := range p.Skeleton {
		if e.File {
			files = append(files, e.Path)
		}
	}
	if !reflect.DeepEqual(files, []string{"opt/carlos/app", "opt/carlos/carlos"}) {
		t.Fatal(files)
	}
	for _, bad := range []BindMount{{Destination: "/../escape", Source: "/safe"}, {Destination: "/proc", Source: "/safe"}, {Destination: "/a", Source: "relative"}} {
		if _, err := NewMountLayout([]BindMount{bad}); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if _, err := NewMountLayout([]BindMount{{Destination: "/a", Source: "/safe", File: true}, {Destination: "/a/b", Source: "/safe"}}); err == nil {
		t.Fatal("file ancestor accepted")
	}
	if RootfsDir("run-demo.example") != "/var/lib/carlos/oci-rootfs/run-demo.example" || RootfsDir("../bad") != "" {
		t.Fatal("rootfs path")
	}
}

func TestBundleComparison(t *testing.T) {
	raw := []byte(`{"ociVersion":"1.0.2"}`)
	if err := CompareBundle(raw, raw); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{nil, append(bytes.Clone(raw), ' '), bytes.Repeat([]byte("a"), BundleLimit+1)} {
		if CompareBundle(bad, raw) == nil {
			t.Fatal("mismatch accepted")
		}
	}
	b, err := json.Marshal(Spec{Version: "1.0.2", Process: Process{Capabilities: EmptyCapabilities()}, Linux: Linux{Namespaces: PrivateNamespaces()}})
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"hooks"`, `"devices"`} {
		if bytes.Contains(b, []byte(forbidden)) {
			t.Fatalf("unexpected authority %s: %s", forbidden, b)
		}
	}
}
