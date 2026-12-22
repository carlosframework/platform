package mediaaws

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/carlosframework/platform/internal/media"
)

// These tests hold infra/modules/media-engine to the code that consumes it.
// testdata/media-engine-rendered.json is what the module renders under its
// test suite's mock provider: the four task definitions and the console's
// configuration output, and nothing about the network or IAM. The gate and the
// config parser read that file in every run, CI included.

const (
	moduleDir      = "../../infra/modules/media-engine"
	renderedModule = "testdata/media-engine-rendered.json"
	// updateRender rewrites renderedModule from a fresh render.
	updateRender = "MEDIA_ENGINE_UPDATE_RENDER"
)

type renderedTaskDefinition struct {
	ARN                  string `json:"arn"`
	Family               string `json:"family"`
	TaskRoleARN          string `json:"task_role_arn"`
	PIDMode              string `json:"pid_mode"`
	CPUArchitecture      string `json:"cpu_architecture"`
	ContainerDefinitions string `json:"container_definitions"`
}

type moduleRender struct {
	Engine          string                            `json:"carlos_media_engine"`
	TaskDefinitions map[string]renderedTaskDefinition `json:"task_definitions"`
}

func readModuleRender(t *testing.T) moduleRender {
	t.Helper()
	b, err := os.ReadFile(renderedModule)
	if err != nil {
		t.Fatal(err)
	}
	var r moduleRender
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// ecsTaskDefinition reads a rendered definition the way DescribeTaskDefinition
// would answer it. A key ECS would not recognise is an error, because ECS
// would drop it and the gate would never see the setting.
func ecsTaskDefinition(t *testing.T, r renderedTaskDefinition) *ecstypes.TaskDefinition {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(r.ContainerDefinitions))
	dec.DisallowUnknownFields()
	var containers []ecstypes.ContainerDefinition
	if err := dec.Decode(&containers); err != nil {
		t.Fatalf("%s: container definitions: %v", r.Family, err)
	}
	td := &ecstypes.TaskDefinition{
		TaskDefinitionArn:    aws.String(r.ARN),
		PidMode:              ecstypes.PidMode(r.PIDMode),
		RuntimePlatform:      &ecstypes.RuntimePlatform{CpuArchitecture: ecstypes.CPUArchitecture(r.CPUArchitecture)},
		ContainerDefinitions: containers,
	}
	if r.TaskRoleARN != "" {
		td.TaskRoleArn = aws.String(r.TaskRoleARN)
	}
	return td
}

func TestModuleTaskDefinitionsPassTheGate(t *testing.T) {
	r := readModuleRender(t)
	var classes []string
	for class, rendered := range r.TaskDefinitions {
		classes = append(classes, class)
		if err := media.CheckTaskDefinition(taskDefinition(ecsTaskDefinition(t, rendered))); err != nil {
			t.Errorf("%s: the gate refuses the module's definition: %v", class, err)
		}
	}
	slices.Sort(classes)
	if !slices.Equal(classes, configClasses()) {
		t.Fatalf("rendered classes = %v, want %v", classes, configClasses())
	}
}

// The gate must be able to refuse what the render holds, or the test above
// proves nothing about it.
func TestModuleGateWitnessRefusesABrokenDefinition(t *testing.T) {
	rendered := readModuleRender(t).TaskDefinitions["video-720p/short"]
	for name, breakIt := range map[string]func(*ecstypes.TaskDefinition){
		"task role":       func(td *ecstypes.TaskDefinition) { td.TaskRoleArn = aws.String("arn:aws:iam::123456789012:role/x") },
		"x86":             func(td *ecstypes.TaskDefinition) { td.RuntimePlatform.CpuArchitecture = ecstypes.CPUArchitectureX8664 },
		"root user":       func(td *ecstypes.TaskDefinition) { td.ContainerDefinitions[1].User = aws.String("0:0") },
		"no stop timeout": func(td *ecstypes.TaskDefinition) { td.ContainerDefinitions[0].StopTimeout = nil },
	} {
		td := ecsTaskDefinition(t, rendered)
		breakIt(td)
		var refused *media.Misconfigured
		if err := media.CheckTaskDefinition(taskDefinition(td)); !errors.As(err, &refused) {
			t.Errorf("%s: gate answered %v, want a refusal", name, err)
		}
	}
}

// ecsFilledLists are the lists ECS answers for every container, empty when
// the registered definition left them out. The media spike saw each of them
// in the plan after every apply (2026-11-20).
var ecsFilledLists = []string{"environment", "mountPoints", "portMappings", "systemControls", "volumesFrom"}

// ecsAnswer is a container definition as DescribeTaskDefinition would answer
// it: the same, with an empty list wherever ECS fills one in.
func ecsAnswer(container map[string]any) map[string]any {
	out := maps.Clone(container)
	for _, key := range ecsFilledLists {
		if _, ok := out[key]; !ok {
			out[key] = []any{}
		}
	}
	lp, _ := out["linuxParameters"].(map[string]any)
	caps, _ := lp["capabilities"].(map[string]any)
	if _, ok := caps["add"]; caps != nil && !ok {
		lp, caps = maps.Clone(lp), maps.Clone(caps)
		caps["add"] = []any{}
		lp["capabilities"] = caps
		out["linuxParameters"] = lp
	}
	return out
}

// TestModuleRendersWhatECSAnswers: the module's container definitions are
// what ECS hands back, so the plan after an apply changes nothing. The AWS
// provider compares an absent capabilities.add with ECS's empty one as a
// difference, and every plan replaced all four definitions and registered
// four new revisions (the media spike, 2026-11-20).
func TestModuleRendersWhatECSAnswers(t *testing.T) {
	for class, rendered := range readModuleRender(t).TaskDefinitions {
		var containers []map[string]any
		if err := json.Unmarshal([]byte(rendered.ContainerDefinitions), &containers); err != nil {
			t.Fatalf("%s: %v", class, err)
		}
		for _, c := range containers {
			if want := ecsAnswer(c); !reflect.DeepEqual(c, want) {
				got, _ := json.Marshal(c)
				answer, _ := json.Marshal(want)
				t.Errorf("%s %v: ECS would answer\n%s\nfor the module's\n%s", class, c["name"], answer, got)
			}
		}
	}
}

func TestModuleOutputParses(t *testing.T) {
	r := readModuleRender(t)
	c, err := ParseConfig(r.Engine)
	if err != nil {
		t.Fatalf("the console refuses the module's output: %v", err)
	}
	if c.Image.FFmpeg != "7:7.1.5-0+deb13u1" {
		t.Errorf("image ffmpeg = %q", c.Image.FFmpeg)
	}
	if len(c.TaskDefinitions) != 4 || len(c.Subnets) != 2 {
		t.Errorf("task definitions = %d, subnets = %d", len(c.TaskDefinitions), len(c.Subnets))
	}
}

// renderModule runs the test suite of the module at dir and keeps what its
// output_parses run applied. A failing suite fails the test.
func renderModule(t *testing.T, tofu, dir string) moduleRender {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, tofu, "test", "-json", "-verbose", "-no-color")
	cmd.Dir = dir
	// The suite uses a mock provider; no credential is ever needed.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "AWS_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("tofu test: %v\n%s", err, tail(output))
	}
	render, err := parseModuleRender(output)
	if err != nil {
		t.Fatal(err)
	}
	return render
}

func tail(b []byte) []byte {
	if len(b) > 4000 {
		return b[len(b)-4000:]
	}
	return b
}

// parseModuleRender finds the state of the output_parses run in tofu's JSON
// lines.
func parseModuleRender(output []byte) (moduleRender, error) {
	lines := bufio.NewScanner(bytes.NewReader(output))
	lines.Buffer(nil, 64<<20)
	for lines.Scan() {
		var line struct {
			Run   string          `json:"@testrun"`
			Type  string          `json:"type"`
			State json.RawMessage `json:"test_state"`
		}
		if json.Unmarshal(lines.Bytes(), &line) != nil || line.Type != "test_state" || line.Run != "output_parses" {
			continue
		}
		return renderFromState(line.State)
	}
	if err := lines.Err(); err != nil {
		return moduleRender{}, err
	}
	return moduleRender{}, errors.New("tofu test reported no state for the output_parses run")
}

func renderFromState(raw json.RawMessage) (moduleRender, error) {
	var state struct {
		Values struct {
			Outputs map[string]struct {
				Value string `json:"value"`
			} `json:"outputs"`
			Root struct {
				Resources []struct {
					Type   string          `json:"type"`
					Index  json.RawMessage `json:"index"`
					Values json.RawMessage `json:"values"`
				} `json:"resources"`
			} `json:"root_module"`
		} `json:"values"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return moduleRender{}, err
	}
	r := moduleRender{Engine: state.Values.Outputs["carlos_media_engine"].Value, TaskDefinitions: map[string]renderedTaskDefinition{}}
	for _, res := range state.Values.Root.Resources {
		if res.Type != "aws_ecs_task_definition" {
			continue
		}
		var class string
		if err := json.Unmarshal(res.Index, &class); err != nil {
			return moduleRender{}, err
		}
		var values struct {
			renderedTaskDefinition
			RuntimePlatform []struct {
				CPUArchitecture string `json:"cpu_architecture"`
			} `json:"runtime_platform"`
		}
		if err := json.Unmarshal(res.Values, &values); err != nil {
			return moduleRender{}, err
		}
		td := values.renderedTaskDefinition
		if len(values.RuntimePlatform) == 1 {
			td.CPUArchitecture = values.RuntimePlatform[0].CPUArchitecture
		}
		r.TaskDefinitions[class] = td
	}
	return r, nil
}

// TestModuleRenderIsCurrent runs the module's OpenTofu suite and compares its
// render with the checked-in file. CI's gate puts the pinned tofu on PATH and
// TF_CLI_CONFIG_FILE at the pinned provider mirror (.amadan/opentofu.sh), so
// there a missing tofu, or a copy of the module that will not initialise,
// fails; elsewhere either skips.
//
// The suite runs in a copy of the module, never in infra/: tofu init writes a
// lock file and .terraform beside the module, and reaper.tf's archive_file
// writes its zip under path.root, while internal/provision's census, running
// in the same `make test`, reads every file under infra/.
func TestModuleRenderIsCurrent(t *testing.T) {
	inCI := os.Getenv("CI") != "" || os.Getenv("AMADAN_CI") != ""
	tofu, err := exec.LookPath("tofu")
	if err != nil {
		if inCI {
			t.Fatalf("tofu is required in CI: %v", err)
		}
		t.Skipf("OpenTofu is not installed: %v", err)
	}
	if inCI && os.Getenv("TF_CLI_CONFIG_FILE") == "" {
		t.Fatal("TF_CLI_CONFIG_FILE is unset in CI: the gate points it at the pinned provider mirror, and without it tofu init would reach a public registry")
	}
	dir := copyModule(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	initCmd := exec.CommandContext(ctx, tofu, "init", "-backend=false", "-input=false", "-no-color")
	initCmd.Dir = dir
	if output, err := initCmd.CombinedOutput(); err != nil {
		if inCI {
			t.Fatalf("tofu init of a copy of the module: %v\n%s", err, tail(output))
		}
		t.Skipf("tofu init of a copy of the module failed (no network, or no provider mirror in TF_CLI_CONFIG_FILE; make tofu-test runs every module pinned): %v\n%s", err, tail(output))
	}
	// AWS is mocked, but the archive provider builds the real Lambda zip.
	// Delete each output so a stale archive cannot mask a mode change.
	render := func(mode fs.FileMode) (moduleRender, [sha256.Size]byte) {
		t.Helper()
		if err := os.Chmod(filepath.Join(dir, "reaper", "reaper.py"), mode); err != nil {
			t.Fatal(err)
		}
		got := renderModule(t, tofu, dir)
		zip := filepath.Join(dir, ".terraform", "media-engine", "carlos-test-media-reaper.zip")
		data, err := os.ReadFile(zip)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(zip); err != nil {
			t.Fatal(err)
		}
		return got, sha256.Sum256(data)
	}
	got, hash := render(0o644)
	if _, other := render(0o664); other != hash {
		t.Fatal("reaper zip hash changed with checkout permissions")
	}
	b, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if os.Getenv(updateRender) != "" {
		if err := os.WriteFile(renderedModule, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(renderedModule)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b, want) {
		t.Fatalf("%s is stale: rerun this test with %s=1\n%s", renderedModule, updateRender, b)
	}
}

// copyModule copies the module's regular files, less any .terraform directory
// or lock file a local init left there, to a temporary directory.
func copyModule(t *testing.T) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "media-engine")
	err := filepath.WalkDir(moduleDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(moduleDir, p)
		if err != nil {
			return err
		}
		switch {
		case d.IsDir() && d.Name() == ".terraform":
			return fs.SkipDir
		case d.IsDir():
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		case d.Name() == ".terraform.lock.hcl" || !d.Type().IsRegular():
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// TestReaperPythonGuards runs the reaper's unit tests, so CI runs them too. It
// skips locally without python3 and fails in CI without it.
func TestReaperPythonGuards(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		if os.Getenv("CI") != "" || os.Getenv("AMADAN_CI") != "" {
			t.Fatalf("python3 is required in CI: %v", err)
		}
		t.Skipf("python3 is not installed: %v", err)
	}
	cmd := exec.Command(python, "-I", "-B", "-m", "unittest", "discover", "-s", filepath.Join(moduleDir, "reaper"), "-p", "*_test.py")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("reaper tests: %v\n%s", err, output)
	}
}

// topLevelBlocks splits HCL into its top-level blocks, keyed by header line.
// Comments are dropped first, so a comment cannot hide or fake a reference.
func topLevelBlocks(src string) map[string]string {
	blocks := map[string]string{}
	var header string
	var body strings.Builder
	depth := 0
	for line := range strings.SplitSeq(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
			continue
		}
		if depth == 0 {
			header = trimmed
			body.Reset()
		}
		body.WriteString(line + "\n")
		depth += strings.Count(line, "{") - strings.Count(line, "}")
		if depth == 0 && header != "" {
			blocks[header] += body.String()
		}
	}
	return blocks
}

func moduleBlocks(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(moduleDir, "*.tf"))
	if err != nil || len(files) == 0 {
		t.Fatalf("module files: %v, %v", files, err)
	}
	all := map[string]string{}
	for _, file := range files {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for header, body := range topLevelBlocks(string(b)) {
			all[header] += body
		}
	}
	return all
}

// drillResources are the five resources the endpoint drill may change.
var drillResources = []string{
	`resource "aws_vpc_endpoint_policy" "s3" {`,
	`resource "aws_vpc_endpoint_policy" "ecr_api" {`,
	`resource "aws_vpc_endpoint_policy" "ecr_dkr" {`,
	`resource "aws_vpc_endpoint_policy" "logs" {`,
	`resource "aws_ecr_repository_policy" "engine" {`,
}

// Nothing but the drill's five resources may depend on the drill input.
func TestOnlyTheFivePoliciesReadTheDrillInput(t *testing.T) {
	blocks := moduleBlocks(t)
	for _, header := range drillResources {
		if !strings.Contains(blocks[header], "var.drill") {
			t.Errorf("%s does not read var.drill", header)
		}
	}
	for header, body := range blocks {
		if strings.Contains(body, "var.drill") && !slices.Contains(drillResources, header) && header != `variable "drill" {` {
			t.Errorf("%s reads var.drill", header)
		}
	}
}

// The endpoints set no inline policy, or two resources would own one policy.
func TestEndpointsSetNoInlinePolicy(t *testing.T) {
	inline := regexp.MustCompile(`(?m)^\s*policy\s*=`)
	found := 0
	for header, body := range moduleBlocks(t) {
		if strings.HasPrefix(header, `resource "aws_vpc_endpoint" `) {
			found++
			if inline.MatchString(body) {
				t.Errorf("%s sets an inline policy", header)
			}
		}
	}
	if found != 4 {
		t.Fatalf("found %d endpoints, want 4", found)
	}
}

// The drill script targets these addresses by name.
func TestDrillScriptTargetsTheFivePolicies(t *testing.T) {
	b, err := os.ReadFile("../../scripts/media-endpoint-drill.sh")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range regexp.MustCompile(`(?m)^\s*-target=module\.media_engine\.(\S+)$`).FindAllStringSubmatch(string(b), -1) {
		got = append(got, m[1])
	}
	want := []string{
		"aws_vpc_endpoint_policy.s3", "aws_vpc_endpoint_policy.ecr_api", "aws_vpc_endpoint_policy.ecr_dkr",
		"aws_vpc_endpoint_policy.logs", "aws_ecr_repository_policy.engine",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("script targets %v, want %v", got, want)
	}
}

var (
	drillAssignment = regexp.MustCompile(`(?m)^\s*media_engine_drill\s*=\s*(.*?)\s*$`)
	drillArgument   = regexp.MustCompile(`(?m)^\s*drill\s*=\s*(.*?)\s*$`)
	drillDefault    = regexp.MustCompile(`(?m)^\s*default\s*=\s*(.*?)\s*$`)
)

// isDevPath reports whether a path segment, or the file's name without its
// extensions, is exactly "dev".
func isDevPath(name string) bool {
	segments := strings.Split(path.Dir(name), "/")
	base, _, _ := strings.Cut(path.Base(name), ".")
	return slices.Contains(append(segments, base), "dev")
}

// drillViolations answers how one file turns the endpoint drill on.
func drillViolations(name, src string) []string {
	var out []string
	switch {
	case strings.HasSuffix(name, ".tfvars.json"):
		var values map[string]json.RawMessage
		if err := json.Unmarshal([]byte(src), &values); err != nil {
			return []string{name + ": not JSON"}
		}
		if v, ok := values["media_engine_drill"]; ok && string(bytes.TrimSpace(v)) != "null" {
			out = append(out, name+": sets media_engine_drill")
		}
	case strings.HasSuffix(name, ".tfvars"):
		for _, m := range drillAssignment.FindAllStringSubmatch(src, -1) {
			if m[1] != "null" {
				out = append(out, name+": sets media_engine_drill")
			}
		}
	case strings.HasSuffix(name, ".tf"):
		for header, body := range topLevelBlocks(src) {
			switch header {
			case `variable "media_engine_drill" {`:
				if m := drillDefault.FindStringSubmatch(body); m == nil || m[1] != "null" {
					out = append(out, name+": media_engine_drill does not default to null")
				}
			case `module "media_engine" {`:
				for _, m := range drillArgument.FindAllStringSubmatch(body, -1) {
					if m[1] != "var.media_engine_drill" && m[1] != "null" {
						out = append(out, name+": passes "+m[1]+" as drill")
					}
				}
			}
		}
	}
	return out
}

// drillSettingsOutsideDev walks a tree of deployment roots.
func drillSettingsOutsideDev(root fs.FS) ([]string, error) {
	var out []string
	err := fs.WalkDir(root, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".terraform", ".claude", ".superpowers", "node_modules":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".tf") && !strings.HasSuffix(name, ".tfvars") && !strings.HasSuffix(name, ".tfvars.json") {
			return nil
		}
		if isDevPath(name) {
			return nil
		}
		b, err := fs.ReadFile(root, name)
		if err != nil {
			return err
		}
		out = append(out, drillViolations(name, string(b))...)
		return nil
	})
	return out, err
}

func TestNoDeploymentRootSetsTheDrillOutsideDev(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	found, err := drillSettingsOutsideDev(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 0 {
		t.Fatalf("the endpoint drill is set outside dev:\n%s", strings.Join(found, "\n"))
	}
}

func TestDrillSettingsOutsideDevAreFound(t *testing.T) {
	const on = `{ endpoints_open = true, foreign_principal_arn = "x" }`
	for _, tc := range []struct {
		name, file, src string
		want            int
	}{
		{"flagship tfvars", "roots/flagship/terraform.tfvars", "media_engine_drill = " + on + "\n", 1},
		{"flagship tfvars json", "roots/flagship/drill.tfvars.json", `{"media_engine_drill":{"endpoints_open":true}}`, 1},
		{"flagship default", "roots/flagship/main.tf", "variable \"media_engine_drill\" {\n  default = " + on + "\n}\n", 1},
		{"flagship no default", "roots/flagship/main.tf", "variable \"media_engine_drill\" {\n  type = string\n}\n", 1},
		{"flagship literal argument", "roots/flagship/main.tf", "module \"media_engine\" {\n  drill = " + on + "\n}\n", 1},
		{"flagship off", "roots/flagship/terraform.tfvars", "media_engine_drill = null\n", 0},
		{"flagship off json", "roots/flagship/drill.tfvars.json", `{"media_engine_drill":null}`, 0},
		{"flagship wired off", "roots/flagship/main.tf", "variable \"media_engine_drill\" {\n  default = null\n}\nmodule \"media_engine\" {\n  drill = var.media_engine_drill\n}\n", 0},
		{"a commented setting", "roots/flagship/terraform.tfvars", "# media_engine_drill = " + on + "\n", 0},
		{"dev directory", "roots/dev/terraform.tfvars", "media_engine_drill = " + on + "\n", 0},
		{"dev file", "roots/shared/dev.tfvars", "media_engine_drill = " + on + "\n", 0},
		{"a name holding dev", "roots/devops/terraform.tfvars", "media_engine_drill = " + on + "\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := drillSettingsOutsideDev(fstest.MapFS{tc.file: {Data: []byte(tc.src)}})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tc.want {
				t.Fatalf("found %v, want %d", got, tc.want)
			}
		})
	}
}
