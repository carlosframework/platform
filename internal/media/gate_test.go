package media

import (
	"errors"
	"reflect"
	"testing"
)

const (
	tdImage      = "123456789012.dkr.ecr.eu-west-1.amazonaws.com/carlos-media@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	tdOtherImage = "123456789012.dkr.ecr.eu-west-1.amazonaws.com/carlos-media@sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	tdARN        = "arn:aws:ecs:eu-west-1:123456789012:task-definition/media-video-720p-short:7"
)

// intendedTaskDefinition is the media-engine module's task definition
// (spec §5.5, plan 3's Global Constraints): built fresh on every call so
// a mutation never leaks into the next case.
func intendedTaskDefinition() TaskDefinition {
	thirty := func() *int { v := 30; return &v }
	return TaskDefinition{
		ARN:             tdARN,
		CPUArchitecture: "ARM64",
		Containers: []ContainerDef{
			{
				Name: ContainerDeadline, Image: tdImage, User: "65534:65534",
				Essential: true, ReadOnlyRoot: true, DropsAll: true,
				StopTimeout: thirty(),
				EntryPoint:  []string{"/usr/local/bin/carlos-media"},
				Command:     []string{"deadline"},
			},
			{
				Name: ContainerCodec, Image: tdImage, User: "65534:65534",
				Essential: true, ReadOnlyRoot: true, DropsAll: true,
				StopTimeout: thirty(),
				DependsOn:   []Dependency{{Container: ContainerDeadline, Condition: "START"}},
				Volumes:     []string{"scratch"},
				EntryPoint:  []string{"/usr/local/bin/carlos-media"},
				Command:     []string{"codec"},
			},
		},
	}
}

// container answers the named container of td for a mutation to edit.
func container(t *testing.T, td *TaskDefinition, name string) *ContainerDef {
	t.Helper()
	for i := range td.Containers {
		if td.Containers[i].Name == name {
			return &td.Containers[i]
		}
	}
	t.Fatalf("the intended definition has no %s container", name)
	return nil
}

func intPtr(v int) *int { return &v }

func TestCheckTaskDefinition(t *testing.T) {
	if err := CheckTaskDefinition(intendedTaskDefinition()); err != nil {
		t.Fatalf("the module's intended definition is refused: %v", err)
	}
	// The intended definition also passes with the containers listed the
	// other way round, and with deadline mounting a volume of its own.
	swapped := intendedTaskDefinition()
	swapped.Containers[0], swapped.Containers[1] = swapped.Containers[1], swapped.Containers[0]
	if err := CheckTaskDefinition(swapped); err != nil {
		t.Fatalf("the intended definition in the other order is refused: %v", err)
	}
	bounds := intendedTaskDefinition()
	container(t, &bounds, ContainerDeadline).User = "1:1"
	container(t, &bounds, ContainerCodec).User = "2147483647:2147483647"
	if err := CheckTaskDefinition(bounds); err != nil {
		t.Fatalf("users at the ends of 1..2^31-1 are refused: %v", err)
	}

	type mutation struct {
		name   string
		mutate func(t *testing.T, td *TaskDefinition)
		check  string
	}
	cases := []mutation{
		// containers (pre-flight F21)
		{"a third container", func(t *testing.T, td *TaskDefinition) {
			td.Containers = append(td.Containers, ContainerDef{Name: "sidecar", Image: tdImage, User: "65534:65534", Essential: true, ReadOnlyRoot: true, DropsAll: true, StopTimeout: intPtr(30)})
		}, "containers"},
		{"codec renamed", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).Name = "codex"
		}, "containers"},
		{"deadline renamed", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Name = "timer"
		}, "containers"},
		{"codec only", func(t *testing.T, td *TaskDefinition) {
			td.Containers = []ContainerDef{*container(t, td, ContainerCodec)}
		}, "containers"},
		{"two codecs", func(t *testing.T, td *TaskDefinition) {
			c := *container(t, td, ContainerCodec)
			td.Containers = []ContainerDef{c, c}
		}, "containers"},
		{"a second deadline beside the pair", func(t *testing.T, td *TaskDefinition) {
			td.Containers = append(td.Containers, *container(t, td, ContainerDeadline))
		}, "containers"},
		{"a second codec beside the pair", func(t *testing.T, td *TaskDefinition) {
			td.Containers = append(td.Containers, *container(t, td, ContainerCodec))
		}, "containers"},
		{"no containers", func(t *testing.T, td *TaskDefinition) {
			td.Containers = nil
		}, "containers"},

		// essential (pre-flight F21)
		{"deadline not essential", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Essential = false
		}, "essential"},
		{"codec not essential", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).Essential = false
		}, "essential"},

		// depends_on
		{"no dependsOn", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).DependsOn = nil
		}, "depends_on"},
		{"condition COMPLETE", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).DependsOn[0].Condition = "COMPLETE"
		}, "depends_on"},
		{"condition start in lower case", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).DependsOn[0].Condition = "start"
		}, "depends_on"},
		{"codec depends on itself", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).DependsOn[0].Container = ContainerCodec
		}, "depends_on"},
		{"codec depends on deadline twice", func(t *testing.T, td *TaskDefinition) {
			c := container(t, td, ContainerCodec)
			c.DependsOn = append(c.DependsOn, Dependency{Container: ContainerDeadline, Condition: "SUCCESS"})
		}, "depends_on"},
		{"deadline also depending on codec", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).DependsOn = []Dependency{{Container: ContainerCodec, Condition: "START"}}
		}, "depends_on"},

		// stop_timeout
		{"codec stop timeout 29", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).StopTimeout = intPtr(29)
		}, "stop_timeout"},
		{"codec stop timeout 120", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).StopTimeout = intPtr(120)
		}, "stop_timeout"},
		{"codec stop timeout nil", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).StopTimeout = nil
		}, "stop_timeout"},
		{"deadline stop timeout 29", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).StopTimeout = intPtr(29)
		}, "stop_timeout"},
		{"deadline stop timeout 120", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).StopTimeout = intPtr(120)
		}, "stop_timeout"},
		{"deadline stop timeout nil", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).StopTimeout = nil
		}, "stop_timeout"},

		// task_role
		{"a task role", func(t *testing.T, td *TaskDefinition) {
			td.TaskRoleARN = "arn:aws:iam::123456789012:role/media-task"
		}, "task_role"},

		// pid_mode
		{"pidMode task", func(t *testing.T, td *TaskDefinition) {
			td.PIDMode = "task"
		}, "pid_mode"},

		// shared_volume
		{"a volume in both", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Volumes = []string{"timer", "scratch"}
		}, "shared_volume"},
		{"a volume of deadline's own, which may share codec's storage", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Volumes = []string{"timer"}
		}, "shared_volume"},

		// image
		{":latest instead of a digest", func(t *testing.T, td *TaskDefinition) {
			const latest = "123456789012.dkr.ecr.eu-west-1.amazonaws.com/carlos-media:latest"
			container(t, td, ContainerDeadline).Image = latest
			container(t, td, ContainerCodec).Image = latest
		}, "image"},
		{"two different digests", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).Image = tdOtherImage
		}, "image"},
		{"a truncated digest", func(t *testing.T, td *TaskDefinition) {
			const short = "123456789012.dkr.ecr.eu-west-1.amazonaws.com/carlos-media@sha256:0123"
			container(t, td, ContainerDeadline).Image = short
			container(t, td, ContainerCodec).Image = short
		}, "image"},
		{"an empty digest", func(t *testing.T, td *TaskDefinition) {
			const empty = "123456789012.dkr.ecr.eu-west-1.amazonaws.com/carlos-media@sha256:"
			container(t, td, ContainerDeadline).Image = empty
			container(t, td, ContainerCodec).Image = empty
		}, "image"},
		{"a digest with characters that are not hex", func(t *testing.T, td *TaskDefinition) {
			const bad = "123456789012.dkr.ecr.eu-west-1.amazonaws.com/carlos-media@sha256:0123456789ABCDEF0123456789abcdef0123456789abcdef0123456789abcdef"
			container(t, td, ContainerDeadline).Image = bad
			container(t, td, ContainerCodec).Image = bad
		}, "image"},
		{"a digest with no repository", func(t *testing.T, td *TaskDefinition) {
			const bare = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
			container(t, td, ContainerDeadline).Image = bare
			container(t, td, ContainerCodec).Image = bare
		}, "image"},
		{"no image", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Image = ""
			container(t, td, ContainerCodec).Image = ""
		}, "image"},

		// user
		{"codec user 0", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "0"
		}, "user"},
		{"deadline user 0", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).User = "0"
		}, "user"},
		{"codec user root", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "root"
		}, "user"},
		{"codec user 0:65534", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "0:65534"
		}, "user"},
		{"codec user root:root", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "root:root"
		}, "user"},
		{"codec user 00", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "00:65534"
		}, "user"},
		{"codec user +0", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "+0:65534"
		}, "user"},
		{"codec user 2^32, which a 32-bit truncation makes 0", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "4294967296:65534"
		}, "user"},
		{"codec user beyond int64", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "99999999999999999999:65534"
		}, "user"},
		{"codec group 0", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "65534:0"
		}, "user"},
		{"deadline group 0", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).User = "65534:0"
		}, "user"},
		{"codec group root", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "65534:root"
		}, "user"},
		{"codec group 00", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "65534:00"
		}, "user"},
		{"codec group empty", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "65534:"
		}, "user"},
		{"codec group with a second colon", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "65534:65534:0"
		}, "user"},
		{"codec group omitted", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "65534"
		}, "user"},
		{"deadline group omitted", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).User = "60000"
		}, "user"},
		{"codec named user", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "nobody:65534"
		}, "user"},
		{"deadline named user", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).User = "nobody:65534"
		}, "user"},
		{"codec named group", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "65534:nogroup"
		}, "user"},
		{"deadline named group", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).User = "65534:nogroup"
		}, "user"},
		{"codec uid 2^31", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "2147483648:65534"
		}, "user"},
		{"deadline uid 2^31", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).User = "2147483648:65534"
		}, "user"},
		{"codec gid 2^31", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "65534:2147483648"
		}, "user"},
		{"deadline gid 2^31", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).User = "65534:2147483648"
		}, "user"},
		{"codec uid with a sign", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = "+65534:65534"
		}, "user"},
		{"codec user unset", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = ""
		}, "user"},
		{"codec user :65534", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).User = ":65534"
		}, "user"},

		// read_only
		{"codec writable root", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).ReadOnlyRoot = false
		}, "read_only"},
		{"deadline writable root", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).ReadOnlyRoot = false
		}, "read_only"},

		// capabilities
		{"codec capabilities not dropped", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).DropsAll = false
		}, "capabilities"},
		{"deadline capabilities not dropped", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).DropsAll = false
		}, "capabilities"},

		// arm64
		{"X86_64", func(t *testing.T, td *TaskDefinition) {
			td.CPUArchitecture = "X86_64"
		}, "arm64"},
		{"no architecture", func(t *testing.T, td *TaskDefinition) {
			td.CPUArchitecture = ""
		}, "arm64"},

		// command
		{"deadline runs the codec", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Command = []string{"codec"}
		}, "command"},
		{"deadline runs a drill that never exits", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Command = []string{"drill", "hostile-timer"}
		}, "command"},
		{"deadline with an extra argument", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Command = []string{"deadline", "3000"}
		}, "command"},
		{"deadline with no command", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Command = nil
		}, "command"},
		{"deadline with another entry point", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).EntryPoint = []string{"/bin/sh", "-c"}
		}, "command"},
		{"deadline with the image's default entry point", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).EntryPoint = nil
		}, "command"},
		{"deadline with the entry point carrying the role", func(t *testing.T, td *TaskDefinition) {
			d := container(t, td, ContainerDeadline)
			d.EntryPoint, d.Command = []string{"/usr/local/bin/carlos-media", "deadline"}, nil
		}, "command"},
		{"deadline with an extra entry point argument", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).EntryPoint = []string{"/usr/local/bin/carlos-media", "codec"}
		}, "command"},
		{"codec with an extra entry point argument", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).EntryPoint = []string{"/usr/local/bin/carlos-media", "selftest"}
		}, "command"},
		{"codec runs selftest", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).Command = []string{"selftest"}
		}, "command"},
		{"codec with an extra argument", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).Command = []string{"codec", "--debug"}
		}, "command"},
		{"codec with another entry point", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).EntryPoint = []string{"/usr/bin/ffmpeg"}
		}, "command"},
		{"codec with the image's default entry point", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).EntryPoint = nil
		}, "command"},

		// restart_policy
		{"deadline restarts in place", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).RestartPolicy = true
		}, "restart_policy"},
		{"codec restarts in place", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerCodec).RestartPolicy = true
		}, "restart_policy"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			td := intendedTaskDefinition()
			c.mutate(t, &td)
			err := CheckTaskDefinition(td)
			var mis *Misconfigured
			if !errors.As(err, &mis) {
				t.Fatalf("CheckTaskDefinition = %v, want *Misconfigured{Check: %q}", err, c.check)
			}
			if mis.Check != c.check || mis.Revision != tdARN {
				t.Fatalf("CheckTaskDefinition = %+v, want Revision %q, Check %q", *mis, tdARN, c.check)
			}
		})
	}
}

// TestCheckTaskDefinitionOrder: a definition failing several checks is
// refused for the first of them in the brief's order. Each step applies
// one more check's mutation on top of the later ones'.
func TestCheckTaskDefinitionOrder(t *testing.T) {
	steps := []struct {
		check  string
		mutate func(t *testing.T, td *TaskDefinition)
	}{
		{"containers", func(t *testing.T, td *TaskDefinition) {
			td.Containers = append(td.Containers, ContainerDef{Name: "sidecar"})
		}},
		{"essential", func(t *testing.T, td *TaskDefinition) { container(t, td, ContainerDeadline).Essential = false }},
		{"depends_on", func(t *testing.T, td *TaskDefinition) { container(t, td, ContainerCodec).DependsOn = nil }},
		{"stop_timeout", func(t *testing.T, td *TaskDefinition) { container(t, td, ContainerCodec).StopTimeout = nil }},
		{"task_role", func(t *testing.T, td *TaskDefinition) { td.TaskRoleARN = "arn:aws:iam::123456789012:role/x" }},
		{"pid_mode", func(t *testing.T, td *TaskDefinition) { td.PIDMode = "task" }},
		{"shared_volume", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Volumes = []string{"scratch"}
		}},
		{"image", func(t *testing.T, td *TaskDefinition) { container(t, td, ContainerCodec).Image = tdOtherImage }},
		{"user", func(t *testing.T, td *TaskDefinition) { container(t, td, ContainerCodec).User = "0" }},
		{"read_only", func(t *testing.T, td *TaskDefinition) { container(t, td, ContainerCodec).ReadOnlyRoot = false }},
		{"capabilities", func(t *testing.T, td *TaskDefinition) { container(t, td, ContainerCodec).DropsAll = false }},
		{"arm64", func(t *testing.T, td *TaskDefinition) { td.CPUArchitecture = "X86_64" }},
		{"command", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).Command = []string{"codec"}
		}},
		{"restart_policy", func(t *testing.T, td *TaskDefinition) {
			container(t, td, ContainerDeadline).RestartPolicy = true
		}},
	}
	td := intendedTaskDefinition()
	for i := len(steps) - 1; i >= 0; i-- {
		steps[i].mutate(t, &td)
		var mis *Misconfigured
		if err := CheckTaskDefinition(td); !errors.As(err, &mis) || mis.Check != steps[i].check {
			t.Fatalf("with checks %s onward failing, CheckTaskDefinition = %v, want %q", steps[i].check, err, steps[i].check)
		}
	}
}

// TestEngineCommandConstants pins the contract plan 3's image and module
// implement (cmd/carlos-media at /usr/local/bin/carlos-media, roles
// "deadline" and "codec"), so a change to them is a change to both.
func TestEngineCommandConstants(t *testing.T) {
	if EngineEntryPoint != "/usr/local/bin/carlos-media" || DeadlineCommand != "deadline" || CodecCommand != "codec" {
		t.Fatalf("engine command contract changed: %q %q %q", EngineEntryPoint, DeadlineCommand, CodecCommand)
	}
}

// TestRunRequestNamesNoCommand: RunTask's container overrides can
// replace a container's command (not its entry point), which the gate
// cannot see because it reads the revision, not the run. The console
// builds every override from RunRequest (plan 3's adapter Run, pinned by
// its TestRunTaskInput), so RunRequest carries no command: a new field
// here fails this test and has to be weighed against the gate. Progress
// is the value of one environment variable the codec reads (ProgressEnv).
func TestRunRequestNamesNoCommand(t *testing.T) {
	want := []string{"Execution", "Class", "Payload", "Progress", "DeadlineS", "GrantExpiry", "EphemeralGiB"}
	rt := reflect.TypeOf(RunRequest{})
	var got []string
	for i := 0; i < rt.NumField(); i++ {
		got = append(got, rt.Field(i).Name)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RunRequest fields = %v, want %v: an override field must not change what the containers run", got, want)
	}
}
