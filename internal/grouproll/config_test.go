package grouproll

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// goldenPub is scripts/testdata/router-pointer-golden.pub on
// held-floor-sha-map: the release key for seed bytes 1..32.
const goldenPub = "ebVWLo/mVPlAeLES6KmLp5AfhTrmlb7X4OORC60ElmQ="

// baseConfig is test_config("/state") in scripts/region_group_roll_test.py.
func baseConfig() map[string]any {
	scope := "eu-west-1:000000000000"
	return map[string]any{
		"deployment": "example", "account": "000000000000", "region": "eu-west-1",
		"group": "example-group", "hook": "example-launch",
		"group_arn": "arn:aws:autoscaling:" + scope + ":autoScalingGroup:example:autoScalingGroupName/example-group",
		"target_groups": []any{
			"arn:aws:elasticloadbalancing:" + scope + ":targetgroup/example-8/8888888888888888",
			"arn:aws:elasticloadbalancing:" + scope + ":targetgroup/example-4/4444444444444444",
		},
		"bucket": "example-deployment", "document": "AWS-StartNonInteractiveCommand",
		"state_dir": "/state", "profile": "example", "min_release": "v0.34.0",
	}
}

// heldConfig is held_config("/state") in scripts/region_group_held_test.py.
func heldConfig() map[string]any {
	c := baseConfig()
	c["ha_floor"] = "v0.35.0"
	c["data_prefix"] = "instances"
	c["data_bucket"] = "example-bucket"
	return c
}

func with(c map[string]any, kv ...any) map[string]any {
	out := map[string]any{}
	for k, v := range c {
		out[k] = v
	}
	for i := 0; i < len(kv); i += 2 {
		out[kv[i].(string)] = kv[i+1]
	}
	return out
}

func without(c map[string]any, key string) map[string]any {
	out := with(c)
	delete(out, key)
	return out
}

func refusalKey(err error) string {
	var r Refusal
	if errors.As(err, &r) {
		return r.Key
	}
	if err == nil {
		return ""
	}
	return "not a refusal: " + err.Error()
}

// TestConfigMatchesScriptValidation ports every accept and refuse case of
// validate_config in scripts/region_group_roll_test.py and
// region_group_held_test.py (held-floor-sha-map).
func TestConfigMatchesScriptValidation(t *testing.T) {
	release := with(heldConfig(), "release_public_key", goldenPub)
	accept := map[string]map[string]any{
		"base":                     baseConfig(),
		"held":                     heldConfig(),
		"held empty prefix":        with(heldConfig(), "data_prefix", ""),
		"release key":              release,
		"one channel":              with(release, "release_channels", []any{"stable"}),
		"four channels":            with(release, "release_channels", []any{"stable", "canary", "a-1", "b"}),
		"platform":                 with(release, "release_platform", "linux-amd64"),
		"key with space":           with(release, "release_public_key", " "+goldenPub+"\n"),
		"partition":                with(baseConfig(), "group_arn", "arn:aws-cn:autoscaling:eu-west-1:000000000000:autoScalingGroup:example:autoScalingGroupName/example-group", "target_groups", []any{"arn:aws-cn:elasticloadbalancing:eu-west-1:000000000000:targetgroup/a/0123456789abcdef", "arn:aws-cn:elasticloadbalancing:eu-west-1:000000000000:targetgroup/b/0123456789abcdef"}),
		"v-less min_release":       with(baseConfig(), "min_release", "0.34.0"),
		"nested prefix":            with(heldConfig(), "data_prefix", "a/b.c/d_e-f"),
		"other document":           with(baseConfig(), "document", "Carlos-Group-Operator"),
		"state_dir other absolute": with(baseConfig(), "state_dir", "/var/lib/x/./y"),
		"fixed boxes":              with(heldConfig(), "fixed_boxes", []any{"adi", "tito-1", "g.x_y"}),
		// An empty list is a valid config; the floor refuses it.
		"fixed boxes empty": with(heldConfig(), "fixed_boxes", []any{}),
		// The floor judges the combinations; the config checks types.
		"no fixed boxes true":  with(heldConfig(), "no_fixed_boxes", true),
		"no fixed boxes false": with(heldConfig(), "no_fixed_boxes", false),
		"both":                 with(heldConfig(), "no_fixed_boxes", true, "fixed_boxes", []any{"adi"}),
	}
	for name, c := range accept {
		t.Run("accept "+name, func(t *testing.T) {
			got, err := ValidateConfig(c)
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !reflect.DeepEqual(got.Map(), normalizeForTest(t, c)) {
				t.Fatalf("Map() = %#v, want %#v", got.Map(), c)
			}
		})
	}
	refuse := map[string]map[string]any{
		// region_group_roll_test.py test_config_strict_and_no_real_defaults
		"account":           with(baseConfig(), "account", "wrong"),
		"group_arn":         with(baseConfig(), "group_arn", "arn:wrong"),
		"state_dir":         with(baseConfig(), "state_dir", "relative"),
		"run shell":         with(baseConfig(), "document", "SSM-SessionManagerRunShell"),
		"profile":           with(baseConfig(), "profile", "a;touch invalid"),
		"unknown":           with(baseConfig(), "unknown", true),
		"min_release dev":   with(baseConfig(), "min_release", "dev"),
		"min_release 0034":  with(baseConfig(), "min_release", "v0.034.0"),
		"min_release short": with(baseConfig(), "min_release", "v0.34"),
		"min_release pre":   with(baseConfig(), "min_release", "0.34.0-1"),
		"min_release big":   with(baseConfig(), "min_release", "v1000000000.0.0"),
		"no min_release":    without(baseConfig(), "min_release"),
		// region_group_held_test.py ConfigTests
		"ha_floor":           with(heldConfig(), "ha_floor", "next"),
		"prefix absolute":    with(heldConfig(), "data_prefix", "/x"),
		"prefix dotdot":      with(heldConfig(), "data_prefix", "a/../b"),
		"prefix trailing":    with(heldConfig(), "data_prefix", "a/"),
		"data_bucket":        with(heldConfig(), "data_bucket", "Bad_Bucket"),
		"held other":         with(heldConfig(), "other", "x"),
		"key empty":          with(release, "release_public_key", ""),
		"key not base64":     with(release, "release_public_key", "not base64!"),
		"key 31 bytes":       with(release, "release_public_key", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=="),
		"key no padding":     with(release, "release_public_key", "ebVWLo/mVPlAeLES6KmLp5AfhTrmlb7X4OORC60ElmQ"),
		"key number":         with(release, "release_public_key", int64(1)),
		"key inner newline":  with(release, "release_public_key", "ebVWLo/mVPlAeLES6KmLp5Af\nhTrmlb7X4OORC60ElmQ="),
		"channels empty":     with(release, "release_channels", []any{}),
		"channels string":    with(release, "release_channels", "stable"),
		"channels duplicate": with(release, "release_channels", []any{"stable", "stable"}),
		"channels five":      with(release, "release_channels", []any{"a", "b", "c", "d", "e"}),
		"channels case":      with(release, "release_channels", []any{"Stable"}),
		"channels slash":     with(release, "release_channels", []any{"canary/x"}),
		"channels star":      with(release, "release_channels", []any{"*"}),
		"channels blank":     with(release, "release_channels", []any{""}),
		"channels number":    with(release, "release_channels", []any{int64(1)}),
		"platform bare":      with(release, "release_platform", "linux"),
		"platform case":      with(release, "release_platform", "Linux-arm64"),
		"platform null":      with(release, "release_platform", nil),
		// validate_config's remaining rules
		"not an object":         nil,
		"deployment empty":      with(baseConfig(), "deployment", ""),
		"deployment long":       with(baseConfig(), "deployment", longName(129)),
		"region":                with(baseConfig(), "region", "eu-west"),
		"bucket":                with(baseConfig(), "bucket", "Example"),
		"state_dir dotdot":      with(baseConfig(), "state_dir", "/var/../etc"),
		"state_dir long":        with(baseConfig(), "state_dir", "/"+longName(1024)),
		"AWS- document":         with(baseConfig(), "document", "AWS-RunShellScript"),
		"group mismatch":        with(baseConfig(), "group", "other-group"),
		"group_arn account":     with(baseConfig(), "group_arn", "arn:aws:autoscaling:eu-west-1:111111111111:autoScalingGroup:example:autoScalingGroupName/example-group"),
		"one target group":      with(baseConfig(), "target_groups", []any{"arn:aws:elasticloadbalancing:eu-west-1:000000000000:targetgroup/example-8/8888888888888888"}),
		"same target groups":    with(baseConfig(), "target_groups", []any{"arn:aws:elasticloadbalancing:eu-west-1:000000000000:targetgroup/example-8/8888888888888888", "arn:aws:elasticloadbalancing:eu-west-1:000000000000:targetgroup/example-8/8888888888888888"}),
		"target partition":      with(baseConfig(), "target_groups", []any{"arn:aws-cn:elasticloadbalancing:eu-west-1:000000000000:targetgroup/a/0123456789abcdef", "arn:aws-cn:elasticloadbalancing:eu-west-1:000000000000:targetgroup/b/0123456789abcdef"}),
		"target short id":       with(baseConfig(), "target_groups", []any{"arn:aws:elasticloadbalancing:eu-west-1:000000000000:targetgroup/a/0123", "arn:aws:elasticloadbalancing:eu-west-1:000000000000:targetgroup/b/0123456789abcdef"}),
		"profile number":        with(baseConfig(), "profile", int64(7)),
		"trailing newline":      with(baseConfig(), "account", "000000000000\n"),
		"no state_dir":          without(baseConfig(), "state_dir"),
		"prefix long":           with(heldConfig(), "data_prefix", longName(1025)),
		"ha_floor not string":   with(heldConfig(), "ha_floor", int64(1)),
		"fixed boxes string":    with(heldConfig(), "fixed_boxes", "adi"),
		"fixed boxes number":    with(heldConfig(), "fixed_boxes", []any{int64(1)}),
		"fixed boxes duplicate": with(heldConfig(), "fixed_boxes", []any{"adi", "adi"}),
		"fixed boxes blank":     with(heldConfig(), "fixed_boxes", []any{""}),
		"fixed boxes slash":     with(heldConfig(), "fixed_boxes", []any{"a/b"}),
		"fixed boxes json":      with(heldConfig(), "fixed_boxes", []any{"adi.json"}),
		"fixed boxes null":      with(heldConfig(), "fixed_boxes", nil),
		"no fixed boxes string": with(heldConfig(), "no_fixed_boxes", "true"),
		"no fixed boxes number": with(heldConfig(), "no_fixed_boxes", int64(1)),
		"no fixed boxes null":   with(heldConfig(), "no_fixed_boxes", nil),
		"no fixed boxes list":   with(heldConfig(), "no_fixed_boxes", []any{}),
	}
	for name, c := range refuse {
		t.Run("refuse "+name, func(t *testing.T) {
			var raw any = c
			if c == nil {
				raw = []any{}
			}
			_, err := ValidateConfig(raw)
			if got := refusalKey(err); got != "config_invalid" {
				t.Fatalf("refusal = %q, want config_invalid", got)
			}
		})
	}
}

func longName(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = 'a'
	}
	return string(b)
}

// normalizeForTest returns c as the strict decoder would hand it back.
func normalizeForTest(t *testing.T, c map[string]any) map[string]any {
	t.Helper()
	raw, err := encodeRow(c)
	if err != nil {
		t.Fatal(err)
	}
	v, err := decodeStrict(raw)
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	raw, err := encodeRow(heldConfig())
	if err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(write("good.json", string(raw)))
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if c.GroupARN != heldConfig()["group_arn"] || c.DataPrefix == nil || *c.DataPrefix != "instances" || c.StateDir != "/state" {
		t.Fatalf("config = %+v", c)
	}
	// decode() refuses duplicates and constants as record, before validation.
	for name, body := range map[string]string{
		"dup.json": `{"account":"a","account":"b"}`,
		"nan.json": `{"account":NaN}`,
		"bad.json": `{`,
	} {
		if _, err := LoadConfig(write(name, body)); refusalKey(err) != "record" {
			t.Errorf("%s: %v, want record", name, err)
		}
	}
	if _, err := LoadConfig(write("float.json", `{"account":1.5}`)); refusalKey(err) != "config_invalid" {
		t.Errorf("float: %v, want config_invalid", err)
	}
	if _, err := LoadConfig(filepath.Join(dir, "missing.json")); refusalKey(err) != "record" {
		t.Errorf("missing: %v, want record", err)
	}
}

// generations_floor is an optional release, decoded and validated as
// ha_floor is; Map carries it so the begin row records it. The floor
// judges it against ha_floor, data_bucket and data_prefix.
func TestConfigGenerationsFloor(t *testing.T) {
	for name, c := range map[string]map[string]any{
		"held":            with(heldConfig(), "generations_floor", "v0.39.0"),
		"v-less":          with(heldConfig(), "generations_floor", "0.39.0"),
		"without ha keys": with(baseConfig(), "generations_floor", "v0.39.0"),
	} {
		got, err := ValidateConfig(c)
		if err != nil {
			t.Fatalf("%s: refused: %v", name, err)
		}
		if got.GenerationsFloor == nil || *got.GenerationsFloor != c["generations_floor"] {
			t.Fatalf("%s: GenerationsFloor = %v", name, got.GenerationsFloor)
		}
		if !reflect.DeepEqual(got.Map(), normalizeForTest(t, c)) {
			t.Fatalf("%s: Map() = %#v, want %#v", name, got.Map(), c)
		}
	}
	if got, err := ValidateConfig(heldConfig()); err != nil || got.GenerationsFloor != nil {
		t.Fatalf("absent: %v, %v", got.GenerationsFloor, err)
	}
	for name, c := range map[string]map[string]any{
		"next":       with(heldConfig(), "generations_floor", "next"),
		"pre":        with(heldConfig(), "generations_floor", "v0.39.0-rc1"),
		"short":      with(heldConfig(), "generations_floor", "v0.39"),
		"empty":      with(heldConfig(), "generations_floor", ""),
		"not string": with(heldConfig(), "generations_floor", int64(1)),
		"null":       with(heldConfig(), "generations_floor", nil),
	} {
		if _, err := ValidateConfig(c); refusalKey(err) != "config_invalid" {
			t.Errorf("%s: %v, want config_invalid", name, err)
		}
	}
}
