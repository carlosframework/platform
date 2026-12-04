package execsandbox

import (
	"reflect"
	"testing"
)

func TestRunscRunArgs(t *testing.T) {
	pin, err := RunscFor("linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"run-demo.example", "probe", "build-job-1"} {
		got, err := RunscRunArgs(pin, id)
		want := []string{RunscPath(pin), "--root=/run/carlos-runsc/" + id, "--ignore-cgroups", "--network=none", "--host-uds=create", "--overlay2=none", "--platform=systrap", "--directfs=true", "run", "--bundle", "/run/carlos-control/oci/" + id, id}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %q %v; want %q", id, got, err, want)
		}
	}
	for _, id := range []string{"", "../probe", "bad id", "%i"} {
		if _, err := RunscRunArgs(pin, id); err == nil {
			t.Fatalf("accepted ID %q", id)
		}
	}
	if _, err := RunscRunArgs(RunscPin{}, "probe"); err == nil {
		t.Fatal("accepted invalid pin")
	}
}

// F4 round 1: each container keeps its runsc state in its own directory,
// so a unit's view can hold its own state and no other container's.
func TestRunscRootPerContainer(t *testing.T) {
	for _, id := range []string{"run-demo.example", "probe", "build-job-1"} {
		if got := RunscRoot(id); got != "--root=/run/carlos-runsc/"+id {
			t.Errorf("%s: %q", id, got)
		}
		if got := StateDir(id); got != "/run/carlos-runsc/"+id {
			t.Errorf("%s: state %q", id, got)
		}
	}
	for _, id := range []string{"", "../probe", "bad id", "a/b"} {
		if RunscRoot(id) != "" || StateDir(id) != "" {
			t.Errorf("accepted ID %q", id)
		}
	}
}
