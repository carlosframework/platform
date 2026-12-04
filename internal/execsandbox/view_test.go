package execsandbox

import (
	"strings"
	"testing"
)

// F4 round 1, one contract since round 2: a runsc unit sees its pinned
// runsc set, its own state, bundle and skeleton, the source of every bind
// its bundle hands the guest, and the executables its hooks run; nothing
// else of the trees the template empties. The drop-in writes exactly that
// and the readback refuses any other bind.
func TestGVisorView(t *testing.T) {
	pin, err := RunscFor("linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	set := RunscDir(pin)
	layout, err := NewMountLayout([]BindMount{
		{Destination: "/opt/carlos/carlos", Source: "/opt/carlos/carlos", File: true, ReadOnly: true},
		{Destination: "/opt/carlos/app", Source: "/opt/carlos/versions/a/app", File: true, ReadOnly: true},
		{Destination: "/opt/carlos/live", Source: "/run/carlos-control/exe/a.example/live", ReadOnly: true},
		{Destination: "/data/instances/a.example", Source: "/data/instances/a.example"},
		{Destination: "/run/carlos/instances/a.example", Source: "/run/carlos/instances/a.example"},
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewGVisorView("run-a.example", pin, layout, []string{"/opt/carlos/carlos"})
	if err != nil {
		t.Fatal(err)
	}
	drop := "BindPaths=/run/carlos-runsc/run-a.example /data/instances/a.example /run/carlos/instances/a.example\n" +
		"BindReadOnlyPaths=" + set + " /run/carlos-control/oci/run-a.example /var/lib/carlos/oci-rootfs/run-a.example /opt/carlos/carlos /opt/carlos/versions/a/app /run/carlos-control/exe/a.example/live\n" +
		"ReadWritePaths=/run/carlos-runsc/run-a.example /data/instances/a.example /run/carlos/instances/a.example\n"
	if got := v.DropIn(); got != drop {
		t.Fatalf("drop-in %q, want %q", got, drop)
	}
	shown := map[string]string{
		// systemd 257 reads binds back as source:destination:rbind.
		"BindPaths":         "/run/carlos-runsc/run-a.example:/run/carlos-runsc/run-a.example:rbind /data/instances/a.example:/data/instances/a.example:rbind /run/carlos/instances/a.example:/run/carlos/instances/a.example:rbind",
		"BindReadOnlyPaths": "/run/carlos-control/oci/run-a.example /var/lib/carlos/oci-rootfs/run-a.example:/var/lib/carlos/oci-rootfs/run-a.example:rbind " + set + " /opt/carlos/carlos /opt/carlos/versions/a/app /run/carlos-control/exe/a.example/live",
		"ReadWritePaths":    "/data/instances/a.example /run/carlos/instances/a.example /run/carlos-runsc/run-a.example",
	}
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if err := v.Shown(get(shown)); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ key, value string }{
		{"BindPaths", shown["BindPaths"] + " /data/instances/b.example"},
		{"BindPaths", strings.Replace(shown["BindPaths"], "/run/carlos-runsc/run-a.example:/run/carlos-runsc/run-a.example:rbind", "/run/carlos-runsc", 1)},
		{"BindPaths", strings.Replace(shown["BindPaths"], "/data/instances/a.example:/data/instances/a.example", "/data/instances:/data/instances/a.example", 1)},
		{"BindPaths", strings.Replace(shown["BindPaths"], "/data/instances/a.example:/data/instances/a.example:rbind", "-/data/instances/a.example", 1)},
		{"BindPaths", ""},
		{"BindReadOnlyPaths", strings.Replace(shown["BindReadOnlyPaths"], " "+set, "", 1)},
		{"BindReadOnlyPaths", strings.Replace(shown["BindReadOnlyPaths"], set, "/opt/carlos/runsc", 1)},
		{"BindReadOnlyPaths", strings.Replace(shown["BindReadOnlyPaths"], "/opt/carlos/versions/a/app", "/opt/carlos", 1)},
		{"BindReadOnlyPaths", shown["BindReadOnlyPaths"] + " /opt/carlos/versions/b/app"},
		{"BindReadOnlyPaths", shown["BindReadOnlyPaths"] + " /run/carlos-control"},
		{"BindReadOnlyPaths", shown["BindReadOnlyPaths"] + " /run/systemd"},
		{"BindReadOnlyPaths", shown["BindReadOnlyPaths"] + " /run/carlos-control/exe/a.example/live"},
		{"ReadWritePaths", "/data/instances/a.example /run/carlos/instances/a.example"},
		{"ReadWritePaths", shown["ReadWritePaths"] + " /run/carlos-runsc"},
	} {
		changed := map[string]string{}
		for k, v := range shown {
			changed[k] = v
		}
		changed[tc.key] = tc.value
		if v.Shown(get(changed)) == nil {
			t.Errorf("accepted %s=%q", tc.key, tc.value)
		}
	}
	bind := func(src string, ro bool) MountLayout {
		l, err := NewMountLayout([]BindMount{{Destination: "/x", Source: src, ReadOnly: ro}})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	both, err := NewMountLayout([]BindMount{{Destination: "/x", Source: "/data/instances/a"}, {Destination: "/y", Source: "/data/instances/a", ReadOnly: true}})
	if err != nil {
		t.Fatal(err)
	}
	neither := MountLayout{Mounts: []Mount{{Destination: "/x", Type: "bind", Source: "/data/instances/a", Options: []string{"bind"}}}}
	for _, tc := range []struct {
		name   string
		id     string
		pin    RunscPin
		layout MountLayout
		hooks  []string
	}{
		{"invalid id", "../run", pin, MountLayout{}, nil},
		{"no runsc set", "run-a", RunscPin{}, MountLayout{}, nil},
		{"space", "run-a", pin, bind("/data/instances/a b", false), nil},
		{"colon", "run-a", pin, bind("/data/instances/a:b", false), nil},
		{"specifier", "run-a", pin, bind("/data/instances/%I", false), nil},
		{"one path both ways", "run-a", pin, both, nil},
		{"bind neither ro nor rw", "run-a", pin, neither, nil},
		{"own bundle writable", "run-a", pin, bind("/run/carlos-control/oci/run-a", false), nil},
		{"hook relative", "run-a", pin, MountLayout{}, []string{"carlos"}},
		{"hook root", "run-a", pin, MountLayout{}, []string{"/"}},
	} {
		if _, err := NewGVisorView(tc.id, tc.pin, tc.layout, tc.hooks); err == nil {
			t.Errorf("accepted %s", tc.name)
		}
	}
}

func TestSliceChain(t *testing.T) {
	for slice, want := range map[string]string{
		"carlos-instances.slice":                    "-.slice carlos.slice carlos-instances.slice",
		`carlos-instances-a\x2db.example.com.slice`: `-.slice carlos.slice carlos-instances.slice carlos-instances-a\x2db.example.com.slice`,
		"carlos-demo-builds.slice":                  "-.slice carlos.slice carlos-demo.slice carlos-demo-builds.slice",
	} {
		got, err := SliceChain(slice)
		if err != nil || strings.Join(got, " ") != want {
			t.Errorf("%s: %v %v", slice, got, err)
		}
	}
	for _, bad := range []string{"", ".slice", "-x.slice", "x-.slice", "a--b.slice", "carlos.service"} {
		if _, err := SliceChain(bad); err == nil {
			t.Errorf("accepted slice %q", bad)
		}
	}
}
