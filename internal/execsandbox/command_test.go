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
		want := []string{RunscPath(pin), "--root=/run/carlos-runsc", "--ignore-cgroups", "--network=none", "--host-uds=create", "--overlay2=none", "--platform=systrap", "--directfs=true", "run", "--bundle", "/run/carlos-control/oci/" + id, id}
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
