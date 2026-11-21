package provision

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func groupGuardFile(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("../..", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func groupDevConfig(t *testing.T) map[string]string {
	t.Helper()
	var config map[string]string
	if err := json.Unmarshal(groupGuardFile(t, "scripts/testdata/region-group-plan/dev-boot-config.json"), &config); err != nil {
		t.Fatal(err)
	}
	return config
}

// This renderer implements the template's one sorted map loop, whitespace
// trimming and escaped interpolation. Refuse new template syntax instead of
// estimating it. The offline OpenTofu witness below compares every byte.
func renderGroupScript(t *testing.T, config map[string]string) []byte {
	t.Helper()
	template := string(groupGuardFile(t, "infra/modules/region-host/group-init.sh.tftpl"))
	loop := "%{ for key, value in config ~}\n${key}=${value}\nexport ${key}\n%{ endfor ~}\n"
	if strings.Count(template, loop) != 1 {
		t.Fatal("group template loop changed; update the renderer and OpenTofu witness")
	}
	var keys []string
	for key := range config {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	var assignments strings.Builder
	for _, key := range keys {
		assignments.WriteString(key + "='" + strings.ReplaceAll(config[key], "'", "'\"'\"'") + "'\nexport " + key + "\n")
	}
	rest := strings.Replace(template, loop, "", 1)
	rest = strings.ReplaceAll(strings.ReplaceAll(rest, "$${", ""), "%%{", "")
	if strings.Contains(rest, "${") || strings.Contains(rest, "%{") {
		t.Fatal("unhandled group template syntax")
	}
	rendered := strings.Replace(template, loop, assignments.String(), 1)
	return []byte(strings.ReplaceAll(strings.ReplaceAll(rendered, "$${", "${"), "%%{", "%{"))
}

// OpenTofu uses gzip.NewWriter, Write, Flush, Close, then standard base64.
// Compressor revisions can change the encoded bytes; both sizes are checked.
func encodeGroupScript(t *testing.T, script []byte) string {
	t.Helper()
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(script); err != nil {
		t.Fatal(err)
	}
	if err := writer.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(compressed.Bytes())
}

func TestRegionGroupUserDataSize(t *testing.T) {
	script := renderGroupScript(t, groupDevConfig(t))
	encoded := encodeGroupScript(t, script)
	t.Logf("dev user data: plain=%d old base64=%d gzip+base64=%d limit=13107", len(script), base64.StdEncoding.EncodedLen(len(script)), len(encoded))
	if len(encoded) > 13107 {
		t.Fatalf("group user data is %d bytes; limit 13107 (80%% of 16384)", len(encoded))
	}
	module := string(groupGuardFile(t, "infra/modules/region-host/group.tf"))
	config := groupDevConfig(t)
	_, configStart, ok := strings.Cut(module, "config = { for key, value in {")
	if !ok {
		t.Fatalf("group config opening marker changed; update the fixture key check")
	}
	configBlock, _, ok := strings.Cut(configStart, "} : key =>")
	if !ok {
		t.Fatalf("group config closing marker changed; update the fixture key check")
	}
	declared := regexp.MustCompile(`(?m)^\s*([A-Z_]+)\s*=`).FindAllStringSubmatch(configBlock, -1)
	if len(declared) != len(config) {
		t.Fatal("dev fixture config keys differ from the module")
	}
	for _, match := range declared {
		if _, ok := config[match[1]]; !ok {
			t.Fatalf("dev fixture missing %s", match[1])
		}
	}
	for _, pattern := range []string{
		`group_user_data\s*=\s*local.group_enabled \? base64gzip\(local.group_init_script\) : null`,
		`user_data\s*=\s*local.group_user_data`,
		`condition\s*=\s*length\(local.group_user_data\) <= floor\(16384 \* 0.8\)`,
	} {
		if !regexp.MustCompile(pattern).MatchString(module) {
			t.Fatalf("group encoding or plan guard changed: %s", pattern)
		}
	}
}

func groupGuardBinary(t *testing.T, name string) string {
	t.Helper()
	binary, err := exec.LookPath(name)
	if err == nil {
		return binary
	}
	if os.Getenv("CI") != "" || os.Getenv("AMADAN_CI") != "" {
		t.Fatalf("%s is required in CI: %v", name, err)
	}
	t.Skipf("%s is not installed: %v", name, err)
	return ""
}

// TestRegionGroupUserDataOpenTofu renders the group user data with tofu
// itself. CI's gate puts the pinned tofu on PATH (.amadan/opentofu.sh), so
// there a missing tofu fails; elsewhere it skips, and the pure-Go
// TestRegionGroupUserDataSize still holds the 13107 B cap.
func TestRegionGroupUserDataOpenTofu(t *testing.T) {
	tofu := groupGuardBinary(t, "tofu")
	config := groupDevConfig(t)
	for key, value := range config {
		config[key] = "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
	}
	values, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	template, err := filepath.Abs("../../infra/modules/region-host/group-init.sh.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	templateJSON, _ := json.Marshal(template)
	module := string(groupGuardFile(t, "infra/modules/region-host/group.tf"))
	expression := regexp.MustCompile(`(?m)^\s*group_user_data\s*=([^\n]+)`).FindStringSubmatch(module)
	if len(expression) != 2 {
		t.Fatal("missing module user-data expression")
	}
	root := "locals {\n group_enabled = true\n group_init_script = templatefile(" + string(templateJSON) + ", { config = " + string(values) + " })\n group_user_data = " + expression[1] + "\n}\n"
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(root), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(tofu, "console", "-no-color")
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader("jsonencode({plain=local.group_init_script,encoded=local.group_user_data})\n")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("offline OpenTofu witness: %v\n%s", err, output)
	}
	var unquoted string
	if err := json.Unmarshal(output, &unquoted); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	var result struct {
		Plain   string
		Encoded string
	}
	if err := json.Unmarshal([]byte(unquoted), &result); err != nil {
		t.Fatal(err)
	}
	compressed, err := base64.StdEncoding.DecodeString(result.Encoded)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	plain := renderGroupScript(t, groupDevConfig(t))
	if !bytes.Equal(decoded, []byte(result.Plain)) || !bytes.Equal(decoded, plain) {
		t.Fatal("OpenTofu gzip payload differs from the plain template render")
	}
	t.Logf("OpenTofu encoded size=%d; Go encoded size=%d", len(result.Encoded), len(encodeGroupScript(t, plain)))
	if len(result.Encoded) > 13107 {
		t.Fatalf("OpenTofu encoded user data exceeds 13107 bytes: %d", len(result.Encoded))
	}
}

func TestRegionGroupPythonGuards(t *testing.T) {
	python := groupGuardBinary(t, "python3")
	cmd := exec.Command(python, "-B", "-m", "unittest", "-v", "scripts.check_region_group_plan_test", "scripts.region_group_contract_test")
	cmd.Dir = "../.."
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("region group Python guards: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}

// TestRegionGroupHeldPythonGuards runs the planned-handover witnesses of
// the roll tool (region HA §25: drain, replace, remove, return refusal,
// cancel-drain) and the operator document's, a few minutes in all
// (branch review r2, Fable B2.2).
func TestRegionGroupHeldPythonGuards(t *testing.T) {
	python := groupGuardBinary(t, "python3")
	cmd := exec.Command(python, "-B", "-m", "unittest", "scripts.region_group_held_test", "scripts.region_group_document_test")
	cmd.Dir = "../.."
	// The witnesses keep their state under $TMPDIR (else ~/.cache, which a
	// CI runner may mount read-only): give them the test's own directory.
	cmd.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("region group held Python guards: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}

// TestRegionGroupDocumentGoBuilder runs the operator document's witnesses
// (scripts/region_group_document_test.py) against `carlos system group`'s
// command builder: a shim over grouproll.RemoteCommand
// (internal/grouproll/testdata/remotecommand) stands in for the script's
// remote_command, so every command the witnesses frame must match the
// document's pattern as the script's do (group roll verb spec §10.3).
func TestRegionGroupDocumentGoBuilder(t *testing.T) {
	python := groupGuardBinary(t, "python3")
	dir := t.TempDir()
	shim := filepath.Join(dir, "remotecommand")
	build := exec.Command("go", "build", "-o", shim, "./internal/grouproll/testdata/remotecommand")
	build.Dir = "../.."
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building the Go builder's shim: %v\n%s", err, output)
	}
	cmd := exec.Command(python, "-B", "-m", "unittest", "-v", "scripts.region_group_document_test")
	cmd.Dir = "../.."
	cmd.Env = append(os.Environ(), "TMPDIR="+dir, "GROUPROLL_GO_REMOTE_COMMAND="+shim)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the document witnesses against the Go builder: %v\n%s", err, output)
	}
	t.Logf("%s", output)
}
