package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/plaincopy"
)

const plainEvidence = "rclone filter: - /plain/**"

// putProbe saves r in d's data bucket where plain-probe saves it, as S3
// received it at mod.
func putProbe(t *testing.T, d *plainS3, r ProbeResult, mod time.Time) string {
	t.Helper()
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	key := plainProbeKey(r.Box, r.At)
	d.put(plainTestData, key, body, mod)
	return key
}

// newVerifyS3 is a double with a passing probe an hour old.
func newVerifyS3(t *testing.T) *plainS3 {
	d := newPlainS3(t)
	at := plainTestNow.Add(-time.Hour)
	putProbe(t, d, plainPassing(plainTestData, at), at)
	return d
}

func runVerify(t *testing.T, d *plainS3, offsite string) (code int, out, errOut string) {
	t.Helper()
	var o, e bytes.Buffer
	r := plainVerifyRun{Cfg: d.config(t), Deployment: plainTestDep, Bucket: plainTestData, Offsite: offsite,
		Now: func() time.Time { return plainTestNow }, Out: &o, Err: &e}
	code = r.run(context.Background())
	return code, o.String(), e.String()
}

func TestPlainVerifyRefuses(t *testing.T) {
	rule := func(id, filter, rest string) string {
		return `<Rule><ID>` + id + `</ID><Status>Enabled</Status>` + filter + rest + `</Rule>`
	}
	prefix := func(p string) string { return `<Filter><Prefix>` + p + `</Prefix></Filter>` }
	archive := func(class string) string {
		return `<Transition><Days>0</Days><StorageClass>` + class + `</StorageClass></Transition>`
	}
	const days3 = `<Expiration><Days>3</Days></Expiration>`
	lifecycle := func(rules ...string) func(*testing.T, *plainS3) {
		return func(_ *testing.T, d *plainS3) { d.lifecycle = strings.Join(rules, "") }
	}
	swap := func(rule, old, new string) string {
		if !strings.Contains(rule, old) {
			t.Fatalf("%q is not in %s", old, rule)
		}
		return strings.Replace(rule, old, new, 1)
	}
	policy := func(bucket, statement, old, new string) func(*testing.T, *plainS3) {
		return func(_ *testing.T, d *plainS3) {
			d.policy[bucket] = strings.Replace(d.policy[bucket], statement, swap(statement, old, new), 1)
		}
	}
	probes := func(rs ...ProbeResult) func(*testing.T, *plainS3) {
		return func(t *testing.T, d *plainS3) {
			clear(d.objects)
			for _, r := range rs {
				putProbe(t, d, r, r.At)
			}
		}
	}
	failed := func(at time.Time) ProbeResult {
		r := plainPassing(plainTestData, at)
		r.OK, r.Steps["delete"] = false, "it went through"
		return r
	}
	ago := func(d time.Duration) time.Time { return plainTestNow.Add(-d) }

	const (
		noPlainRule  = "copies under plain/r7/ must expire after exactly 7 days, and the bucket says "
		wrongPolicy  = " rule is missing or isn't the one we ship"
		createOnly   = "the bucket policy's PlainCopiesAreCreateOnly" + wrongPolicy
		neverDeleted = "the bucket policy's PlainCopiesAreNeverDeleted" + wrongPolicy
		operators    = "the bucket policy's OnlyOperatorsWritePlainVerdicts" + wrongPolicy
		movesFloor   = "the bucket policy's OnlyOperatorsWriteMovesFloor" + wrongPolicy
		noProbe      = "no probe from the last 24 hours. Run carlos ops plain-probe on a box that uses this bucket"
	)
	type refusal struct {
		name string
		set  func(*testing.T, *plainS3)
		want string
	}
	cases := []refusal{
		// Lifecycle: current copies.
		{"no lifecycle rules", lifecycle(""), noPlainRule + "no rule"},
		{"no plain rule", lifecycle(plainRuleNoncurrent), noPlainRule + "no rule"},
		{"plain rule off", lifecycle(plainRuleNoncurrent, swap(plainRuleR7, "Enabled", "Disabled")), noPlainRule + "the rule is off"},
		{"plain rule at 6 days", lifecycle(plainRuleNoncurrent, swap(plainRuleR7, "<Days>7", "<Days>6")), noPlainRule + "6 days"},
		{"plain rule at 8 days", lifecycle(plainRuleNoncurrent, swap(plainRuleR7, "<Days>7", "<Days>8")), noPlainRule + "8 days"},
		{"plain rule by date", lifecycle(plainRuleNoncurrent, swap(plainRuleR7, "<Days>7</Days>", "<Date>2027-01-01T00:00:00Z</Date>")), noPlainRule + "a fixed date"},
		{"plain rule on big files only", lifecycle(plainRuleNoncurrent, swap(plainRuleR7, "<Prefix>plain/r7/</Prefix>",
			"<And><Prefix>plain/r7/</Prefix><ObjectSizeGreaterThan>1</ObjectSizeGreaterThan><ObjectSizeLessThan>9</ObjectSizeLessThan></And>")), noPlainRule + "no rule"},
		{"plain rule on another prefix", lifecycle(plainRuleNoncurrent, swap(plainRuleR7, "plain/r7/", "plain/r7/hosts/")), noPlainRule + "no rule"},
		// Lifecycle: another rule that gets there first.
		{"same prefix, 3 days", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("quick", prefix("plain/r7/"), days3)), "the rule quick also covers plain/r7/ and deletes after 3 days"},
		{"broader prefix, 3 days", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("quick", prefix("pla"), days3)), "the rule quick also covers plain/r7/ and deletes after 3 days"},
		{"narrower prefix, 3 days", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("quick", prefix("plain/r7/hosts/a"), days3)), "the rule quick also covers plain/r7/ and deletes after 3 days"},
		{"empty filter, 3 days", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("quick", "<Filter></Filter>", days3)), "the rule quick also covers plain/r7/ and deletes after 3 days"},
		{"old-style empty prefix, 3 days", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("quick", "<Prefix></Prefix>", days3)), "the rule quick also covers plain/r7/ and deletes after 3 days"},
		{"old-style broader prefix, 3 days", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("quick", "<Prefix>plain/</Prefix>", days3)), "the rule quick also covers plain/r7/ and deletes after 3 days"},
		{"size filter, 3 days", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("quick", "<Filter><ObjectSizeGreaterThan>1</ObjectSizeGreaterThan></Filter>", days3)), "the rule quick also covers plain/r7/ and deletes after 3 days"},
		{"a date", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("quick", "<Filter></Filter>", "<Expiration><Date>2020-01-01T00:00:00Z</Date></Expiration>")), "the rule quick also covers plain/r7/ and deletes on a fixed date"},
		// Lifecycle: copies archived before they expire.
		{"archived by the plain rule", lifecycle(plainRuleNoncurrent, swap(plainRuleR7, "<Expiration>", archive("GLACIER")+"<Expiration>")), "the rule expire-plain-r7 moves copies under plain/r7/ to GLACIER, where they can't be read back straight away"},
		{"archived bucket-wide", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("cold", "<Filter></Filter>", archive("STANDARD_IA")+archive("DEEP_ARCHIVE"))), "the rule cold moves copies under plain/r7/ to DEEP_ARCHIVE, where they can't be read back straight away"},
		{"archived on the day it expires", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("cold", "<Filter></Filter>", "<Transition><Days>7</Days><StorageClass>GLACIER</StorageClass></Transition>")), "the rule cold moves copies under plain/r7/ to GLACIER, where they can't be read back straight away"},
		{"archived on a date", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("cold", "<Filter></Filter>", "<Transition><Date>2027-06-01T00:00:00Z</Date><StorageClass>GLACIER</StorageClass></Transition>")), "the rule cold moves copies under plain/r7/ to GLACIER, where they can't be read back straight away"},
		{"archived in part", lifecycle(plainRuleNoncurrent, plainRuleR7, rule("cold", prefix("plain/r7/hosts/a"), archive("GLACIER"))), "the rule cold moves copies under plain/r7/ to GLACIER, where they can't be read back straight away"},
		// Lifecycle: old versions.
		{"noncurrent 30", lifecycle(swap(plainRuleNoncurrent, "<NoncurrentDays>7", "<NoncurrentDays>30"), plainRuleR7), "old versions under plain/ must go within 7 days, and the bucket keeps them for 30 days"},
		{"noncurrent off", lifecycle(swap(plainRuleNoncurrent, "Enabled", "Disabled"), plainRuleR7), "old versions under plain/ must go within 7 days, and the bucket keeps them for good"},
		{"noncurrent elsewhere", lifecycle(swap(plainRuleNoncurrent, "<Filter></Filter>", prefix("instances/")), plainRuleR7), "old versions under plain/ must go within 7 days, and the bucket keeps them for good"},
		{"noncurrent on part of plain/", lifecycle(swap(plainRuleNoncurrent, "<Filter></Filter>", prefix("plain/r7/hosts/")), plainRuleR7), "old versions under plain/ must go within 7 days, and the bucket keeps them for good"},
		{"noncurrent keeps the newest", lifecycle(swap(plainRuleNoncurrent, "<NoncurrentDays>7", "<NewerNoncurrentVersions>1</NewerNoncurrentVersions><NoncurrentDays>7"), plainRuleR7), "old versions under plain/ must go within 7 days, and the bucket keeps them for good"},
		// Versioning and Object Lock.
		{"versioning suspended", func(_ *testing.T, d *plainS3) { d.versioning = "Suspended" }, "versioning is off"},
		{"versioning never set", func(_ *testing.T, d *plainS3) { d.versioning = "" }, "versioning is off"},
		{"deployment versioning suspended", func(_ *testing.T, d *plainS3) { d.depVersioning = "Suspended" }, "the deployment bucket's versioning is off"},
		{"deployment versioning never set", func(_ *testing.T, d *plainS3) { d.depVersioning = "" }, "the deployment bucket's versioning is off"},
		{"default retention", func(_ *testing.T, d *plainS3) {
			d.lock = `<ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled><Rule><DefaultRetention><Mode>GOVERNANCE</Mode><Days>1</Days></DefaultRetention></Rule></ObjectLockConfiguration>`
		}, "the bucket has a default Object Lock retention, so copies couldn't be deleted on time"},
		// Policies: each statement, whole.
		{"no data policy", func(_ *testing.T, d *plainS3) { d.policy[plainTestData] = "" }, createOnly},
		{"create-only missing", func(_ *testing.T, d *plainS3) { d.policy[plainTestData] = plainPolicy(plainStNeverDeleted) }, createOnly},
		{"create-only allows", policy(plainTestData, plainStCreateOnly, `"Deny"`, `"Allow"`), createOnly},
		{"create-only action", policy(plainTestData, plainStCreateOnly, `s3:PutObject"`, `s3:PutObjectAcl"`), createOnly},
		{"create-only principal", policy(plainTestData, plainStCreateOnly, `"Principal":"*"`, `"Principal":{"AWS":"arn:aws:iam::123456789012:role/box"}`), createOnly},
		{"create-only resource", policy(plainTestData, plainStCreateOnly, `plain/*`, `plain/r7/hosts/*`), createOnly},
		{"create-only other bucket", policy(plainTestData, plainStCreateOnly, `:::data-ie/`, `:::data-ie2/`), createOnly},
		{"create-only condition value", policy(plainTestData, plainStCreateOnly, `"s3:if-none-match":"true"`, `"s3:if-none-match":"false"`), createOnly},
		{"create-only extra condition", policy(plainTestData, plainStCreateOnly, `"Condition":{`, `"Condition":{"StringEquals":{"aws:PrincipalAccount":"1"},`), createOnly},
		{"create-only lost a condition", policy(plainTestData, plainStCreateOnly, `,"Bool":{"s3:ObjectCreationOperation":"true"}`, ``), createOnly},
		{"create-only twice", func(_ *testing.T, d *plainS3) {
			d.policy[plainTestData] = plainPolicy(plainStCreateOnly, plainStCreateOnly, plainStNeverDeleted)
		}, createOnly},
		{"never-deleted missing", func(_ *testing.T, d *plainS3) { d.policy[plainTestData] = plainPolicy(plainStCreateOnly) }, neverDeleted},
		{"never-deleted action", policy(plainTestData, plainStNeverDeleted, `["s3:DeleteObject","s3:DeleteObjectVersion"]`, `"s3:DeleteObject"`), neverDeleted},
		{"never-deleted principal", policy(plainTestData, plainStNeverDeleted, `"Principal":"*"`, `"NotPrincipal":{"AWS":"arn:aws:iam::123456789012:role/box"}`), neverDeleted},
		{"never-deleted resource", policy(plainTestData, plainStNeverDeleted, `plain/*`, `plain/r8/*`), neverDeleted},
		{"never-deleted condition", policy(plainTestData, plainStNeverDeleted, `"Effect"`, `"Condition":{"Bool":{"aws:SecureTransport":"false"}},"Effect"`), neverDeleted},
		{"never-deleted unknown element", policy(plainTestData, plainStNeverDeleted, `"Effect"`, `"NotAction":"s3:GetObject","Effect"`), neverDeleted},
		{"no deployment policy", func(_ *testing.T, d *plainS3) { d.policy[plainTestDep] = "" }, movesFloor},
		{"operators missing", func(_ *testing.T, d *plainS3) { d.policy[plainTestDep] = plainPolicy(plainStOther, plainStMovesFloor) }, operators},
		{"operators action", policy(plainTestDep, plainStOperators, `"s3:PutObject",`, ``), operators},
		{"operators principal", policy(plainTestDep, plainStOperators, `"Principal":"*"`, `"Principal":{"AWS":"123456789012"}`), operators},
		{"operators resource", policy(plainTestDep, plainStOperators, `plain-verdicts/*`, `plain-verdicts/x*`), operators},
		{"operators everyone exempt", policy(plainTestDep, plainStOperators, `arn:aws:iam::123456789012:role/operator-*`, `*`), operators},
		{"operators every role exempt", policy(plainTestDep, plainStOperators, `role/operator-*`, `role/*`), operators},
		{"operators any account's", policy(plainTestDep, plainStOperators, `123456789012`, `*`), operators},
		{"operators one wide of two", policy(plainTestDep, plainStOperators, `role/operator-*"`, `role/operator-*","arn:aws:iam::123456789012:*"`), operators},
		{"operators and a box role", policy(plainTestDep, plainStOperators, `role/operator-*"`, `role/operator-*","arn:aws:iam::123456789012:role/carlos-box"`), operators},
		{"operators fewer than the moves floor's", policy(plainTestDep, plainStMovesFloor, `role/operator-*"`, `role/operator-*","arn:aws:iam::123456789012:role/ann"`), operators},
		{"moves floor missing", func(_ *testing.T, d *plainS3) { d.policy[plainTestDep] = plainPolicy(plainStOther, plainStOperators) }, movesFloor},
		{"one statement, not in a list", func(_ *testing.T, d *plainS3) {
			d.policy[plainTestDep] = `{"Version":"2012-10-17","Statement":` + plainStOperators + `}`
		}, movesFloor},
		{"moves floor does not parse", policy(plainTestDep, plainStMovesFloor, `"Principal":"*"`, `"NotPrincipal":"*"`), movesFloor},
		{"moves floor names nobody", policy(plainTestDep, plainStMovesFloor, `ArnNotLike`, `ArnNotEquals`), movesFloor},
		{"operators every role, in both statements", func(_ *testing.T, d *plainS3) {
			every := strings.NewReplacer(`role/operator-*`, `role/*`)
			d.policy[plainTestDep] = plainPolicy(every.Replace(plainStMovesFloor), every.Replace(plainStOperators))
		}, operators},
		{"operators everyone, in both statements", func(_ *testing.T, d *plainS3) {
			every := strings.NewReplacer(`arn:aws:iam::123456789012:role/operator-*`, `*`)
			d.policy[plainTestDep] = plainPolicy(every.Replace(plainStMovesFloor), every.Replace(plainStOperators))
		}, operators},
		{"operators empty list", policy(plainTestDep, plainStOperators, `["arn:aws:iam::123456789012:role/operator-*"]`, `[]`), operators},
		{"operators another condition", policy(plainTestDep, plainStOperators, `ArnNotLike`, `ArnNotLikeIfExists`), operators},
		// The probe.
		{"no probe", probes(), noProbe},
		{"a probe a day old", probes(plainPassing(plainTestData, ago(24*time.Hour))), noProbe},
		{"a probe of another bucket", probes(plainPassing("data-us", ago(time.Hour))), noProbe},
		{"a probe from the future", func(t *testing.T, d *plainS3) {
			clear(d.objects)
			putProbe(t, d, plainPassing(plainTestData, plainTestNow.Add(time.Minute)), plainTestNow)
		}, noProbe},
		{"an old probe saved late", func(t *testing.T, d *plainS3) {
			clear(d.objects)
			putProbe(t, d, plainPassing(plainTestData, ago(25*time.Hour)), ago(time.Hour))
		}, noProbe},
		{"a failed probe", probes(failed(ago(time.Hour))), "the latest probe failed (plain/r7/_probes/ie-1-1797237000.json)"},
		{"the latest failed, an older one passed", probes(plainPassing(plainTestData, ago(2*time.Hour)), failed(ago(time.Hour))), "the latest probe failed (plain/r7/_probes/ie-1-1797237000.json)"},
		{"the latest by S3's clock failed, its box runs slow", func(t *testing.T, d *plainS3) {
			r := failed(ago(3 * time.Hour))
			r.Box = "aa"
			putProbe(t, d, r, ago(time.Minute))
		}, "the latest probe failed (plain/r7/_probes/aa-1797229800.json)"},
		{"one of two latest failed", func(t *testing.T, d *plainS3) {
			r := failed(ago(time.Hour))
			r.Box = "aa" // S3 stamps it with ie-1's second
			putProbe(t, d, r, r.At)
		}, "the latest probe failed (plain/r7/_probes/aa-1797237000.json)"},
		{"one of two latest is not a result", func(_ *testing.T, d *plainS3) {
			d.put(plainTestData, "plain/r7/_probes/aa", []byte("?"), ago(time.Hour))
		}, "couldn't read the bucket's latest probe: plain/r7/_probes/aa isn't a probe result"},
		{"the latest failed, on the second page", func(t *testing.T, d *plainS3) {
			d.pageSize = 2
			for _, box := range []string{"a", "b", "c"} {
				r := plainPassing(plainTestData, ago(2*time.Hour))
				r.Box = box
				putProbe(t, d, r, r.At)
			}
			r := failed(ago(time.Minute))
			r.Box = "z"
			putProbe(t, d, r, r.At)
		}, "the latest probe failed (plain/r7/_probes/z-1797240540.json)"},
		{"ok with a step missing", func(t *testing.T, d *plainS3) {
			r := plainPassing(plainTestData, ago(time.Minute))
			delete(r.Steps, "read")
			putProbe(t, d, r, r.At)
		}, "the latest probe failed (plain/r7/_probes/ie-1-1797240540.json)"},
	}
	whole, err := json.Marshal(plainPassing(plainTestData, ago(time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"not JSON": "ok", "empty": "", "another document": `{"v":1}`, "a list": `[]`,
		"two documents":     `{"box":"ie-1","bucket":"data-ie","at":"2026-12-14T09:29:00Z","steps":{"create":"ok"},"ok":true} {}`,
		"under another key": `{"box":"ie-9","bucket":"data-ie","at":"2026-12-14T09:29:00Z","steps":{"create":"ok"},"ok":true}`,
		"too big":           string(whole) + strings.Repeat(" ", plainProbeMax),
	} {
		cases = append(cases, refusal{"an unexpected probe body: " + name, func(_ *testing.T, d *plainS3) {
			d.put(plainTestData, "plain/r7/_probes/ie-1-1797240540.json", []byte(body), ago(time.Minute))
		}, "couldn't read the bucket's latest probe: "})
	}
	for op, setting := range map[string]string{
		"HeadBucket": "region", "GetBucketLifecycleConfiguration": "lifecycle rules", "GetBucketVersioning " + plainTestData: "versioning",
		"GetObjectLockConfiguration": "Object Lock settings", "GetBucketPolicy " + plainTestData: "policy",
		"ListObjectsV2": "probe results", "GetObject": "latest probe",
	} {
		cases = append(cases, refusal{"denied " + op, func(_ *testing.T, d *plainS3) {
			d.fail[op] = plainFail{http.StatusForbidden, "AccessDenied"}
		}, "couldn't read the bucket's " + setting + ": "})
	}
	for op, setting := range map[string]string{"GetBucketVersioning": "versioning", "GetBucketPolicy": "policy"} {
		cases = append(cases, refusal{"denied deployment " + op, func(_ *testing.T, d *plainS3) {
			d.fail[op+" "+plainTestDep] = plainFail{http.StatusForbidden, "AccessDenied"}
		}, "couldn't read the deployment bucket's " + setting + ": "})
	}
	cases = append(cases, refusal{"no identity", func(_ *testing.T, d *plainS3) {
		d.fail["GetCallerIdentity"] = plainFail{http.StatusForbidden, "AccessDenied"}
	}, "couldn't find out which AWS identity this is: "},
		refusal{"a policy that is not JSON", func(_ *testing.T, d *plainS3) { d.policy[plainTestData] = "{" }, "couldn't read the bucket's policy: "})

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := newVerifyS3(t)
			c.set(t, d)
			code, out, errOut := runVerify(t, d, plainEvidence)
			want := "plain-verify: data-ie isn't approved, and nothing was saved: " + c.want
			if code != 1 || out != "" || !strings.HasPrefix(errOut, want) || (!strings.HasSuffix(want, ": ") && errOut != want+"\n") {
				t.Errorf("exit %d, stdout %q, stderr\n%q\nwant\n%q", code, out, errOut, want)
			}
			if w := d.writes(); len(w) != 0 {
				t.Errorf("wrote %v", w)
			}
		})
	}

	for _, offsite := range []string{"", " \t\n"} {
		d := newVerifyS3(t)
		code, _, errOut := runVerify(t, d, offsite)
		if code != 1 || errOut != "plain-verify: data-ie isn't approved, and nothing was saved: --offsite-excluded is empty. Say how you know offsite copies leave out plain/\n" {
			t.Errorf("evidence %q: exit %d, stderr %q", offsite, code, errOut)
		}
		if len(d.ops()) != 0 {
			t.Errorf("evidence %q: requests %q", offsite, d.ops())
		}
	}
	// Evidence too long for a box to read the approval is refused before
	// anything is saved.
	d := newVerifyS3(t)
	if code, _, errOut := runVerify(t, d, strings.Repeat("x", plaincopy.VerdictMax)); code != 1 ||
		!strings.HasPrefix(errOut, "plain-verify: data-ie isn't approved, and nothing was saved: boxes couldn't read this approval (") ||
		!strings.HasSuffix(errOut, "). If the --offsite-excluded text is long, shorten it or use a link\n") || len(d.writes()) != 0 {
		t.Errorf("long evidence: exit %d, stderr %q, writes %v", code, errOut, d.writes())
	}
}

func TestPlainVerifyWrites(t *testing.T) {
	shapes := map[string]func(*plainS3){
		"as the module renders it": func(*plainS3) {},
		"as S3 may give it back": func(d *plainS3) {
			d.policy[plainTestData] = `{"Version":"2012-10-17","Statement":[` +
				`{"Sid":"PlainCopiesAreCreateOnly","Effect":"Deny","Principal":{"AWS":"*"},"Action":["s3:PutObject"],` +
				`"Resource":["arn:aws:s3:::data-ie/plain/*"],"Condition":{"Bool":{"s3:ObjectCreationOperation":["true"]},"Null":{"s3:if-none-match":true}}},` +
				`{"Sid":"PlainCopiesAreNeverDeleted","Effect":"Deny","Principal":{"AWS":["*"]},"Action":["s3:DeleteObjectVersion","s3:DeleteObject"],"Resource":"arn:aws:s3:::data-ie/plain/*"}]}`
			d.policy[plainTestDep] = `{"Version":"2012-10-17","Statement":[` + plainStMovesFloor + `,` + strings.Replace(plainStOperators, `["arn:aws:iam::123456789012:role/operator-*"]`, `"arn:aws:iam::123456789012:role/operator-*"`, 1) + `]}`
		},
		"HeadBucket refused, with the region named": func(d *plainS3) { d.headDenied, d.region = true, "us-east-1" },
		"several operators, listed in any order": func(d *plainS3) {
			role := `"arn:aws:iam::123456789012:role/operator-*"`
			d.policy[plainTestDep] = plainPolicy(strings.Replace(plainStMovesFloor, role, role+`,"arn:aws:iam::123456789012:role/ann"`, 1),
				strings.Replace(plainStOperators, role, `"arn:aws:iam::123456789012:role/ann",`+role, 1))
		},
		"archive classes that read back at once": func(d *plainS3) {
			d.lifecycle += `<Rule><ID>ir</ID><Status>Enabled</Status><Filter></Filter><Transition><Days>0</Days><StorageClass>GLACIER_IR</StorageClass></Transition></Rule>` +
				`<Rule><ID>late</ID><Status>Enabled</Status><Filter></Filter><Transition><Days>90</Days><StorageClass>DEEP_ARCHIVE</StorageClass></Transition></Rule>` +
				`<Rule><ID>off</ID><Status>Disabled</Status><Filter></Filter><Transition><Days>0</Days><StorageClass>GLACIER</StorageClass></Transition></Rule>` +
				`<Rule><ID>elsewhere</ID><Status>Enabled</Status><Filter><Prefix>instances/</Prefix></Filter><Transition><Days>0</Days><StorageClass>GLACIER</StorageClass></Transition></Rule>`
		},
		"a bucket in another region": func(d *plainS3) { d.region = "us-east-1" },
		"rules that take nothing sooner": func(d *plainS3) {
			d.lifecycle += `<Rule><ID>off</ID><Status>Disabled</Status><Filter></Filter><Expiration><Days>1</Days></Expiration></Rule>` +
				`<Rule><ID>later</ID><Status>Enabled</Status><Filter></Filter><Expiration><Days>30</Days></Expiration></Rule>` +
				`<Rule><ID>elsewhere</ID><Status>Enabled</Status><Filter><Prefix>plain/r70/</Prefix></Filter><Expiration><Days>1</Days></Expiration></Rule>`
		},
		"Object Lock with no default": func(d *plainS3) {
			d.lock = `<ObjectLockConfiguration><ObjectLockEnabled>Enabled</ObjectLockEnabled></ObjectLockConfiguration>`
		},
	}
	for name, set := range shapes {
		t.Run(name, func(t *testing.T) {
			d := newVerifyS3(t)
			set(d)
			code, out, errOut := runVerify(t, d, plainEvidence)
			want := "data-ie is approved for daily copies until 18 Jan 2027.\nKeep these for the switch-on check:\n" +
				"  key      control/plain-verdicts/data-ie.json\n  version  v2\n"
			if code != 0 || errOut != "" || out != want {
				t.Fatalf("exit %d, stderr %q, stdout:\n%s\nwant:\n%s", code, errOut, out, want)
			}
			key := plaincopy.VerdictKey(plainTestData)
			if w := d.writes(); !slices.Equal(w, []plainReq{{"PutObject", plainTestDep, key, ""}}) {
				t.Fatalf("writes %v, want one of %s", w, key)
			}
			body := d.body(plainTestDep, key)
			var v plaincopy.Verdict
			if err := json.Unmarshal(body, &v); err != nil {
				t.Fatal(err)
			}
			wantV := plaincopy.Verdict{V: plaincopy.VerdictVersion, Bucket: plainTestData, Region: d.region,
				Checks:          []string{"expiry", "archive", "noncurrent", "versioning", "object-lock", "data-policy", "verdict-versioning", "verdict-policy", "probe", "offsite"},
				OffsiteEvidence: plainEvidence, ProbeKey: "plain/r7/_probes/ie-1-1797237000.json", Verifier: plainTestARN,
				VerifiedAt: plainTestNow, ExpiresAt: plainTestNow.Add(35 * 24 * time.Hour)}
			if !reflect.DeepEqual(v, wantV) {
				t.Errorf("verdict\n%+v\nwant\n%+v", v, wantV)
			}
			// The drill takes what was written, until it expires.
			open := func(context.Context, string) (io.ReadCloser, string, error) {
				return io.NopCloser(bytes.NewReader(body)), "", nil
			}
			for at, want := range map[time.Time]plaincopy.Reason{plainTestNow: plaincopy.OK, wantV.ExpiresAt: plaincopy.BucketUnverified} {
				if got, err := plaincopy.NewRunVerdict(open, plainTestData).Allows(context.Background(), func() time.Time { return at }); got != want || err != nil {
					t.Errorf("Allows at %s = %q, %v, want %q", at, got, err, want)
				}
			}
		})
	}

	t.Run("requests", func(t *testing.T) {
		d := newVerifyS3(t)
		if code, _, errOut := runVerify(t, d, plainEvidence); code != 0 {
			t.Fatal(errOut)
		}
		want := []string{"HeadBucket", "GetBucketLifecycleConfiguration", "GetBucketVersioning", "GetObjectLockConfiguration",
			"GetBucketPolicy", "GetBucketVersioning", "GetBucketPolicy", "ListObjectsV2", "GetObject", "GetCallerIdentity", "PutObject"}
		if got := d.ops(); !slices.Equal(got, want) {
			t.Errorf("requests %q, want %q", got, want)
		}
	})

	// Both latest results passed: each is read, and one is the verdict's.
	t.Run("two latest probes", func(t *testing.T) {
		d := newVerifyS3(t)
		r := plainPassing(plainTestData, plainTestNow.Add(-time.Hour))
		r.Box = "aa"
		putProbe(t, d, r, r.At)
		old := plainPassing(plainTestData, plainTestNow.Add(-2*time.Hour))
		old.OK = false // older than both, so never read
		putProbe(t, d, old, old.At)
		if code, _, errOut := runVerify(t, d, plainEvidence); code != 0 {
			t.Fatal(errOut)
		}
		if n := strings.Count(strings.Join(d.ops(), " "), "GetObject "); n != 2 {
			t.Errorf("read %d results, want 2: %q", n, d.ops())
		}
	})

	// A newer probe of another bucket says nothing of this one, and the
	// probe's own test objects are never read as results.
	t.Run("the latest probe of this bucket", func(t *testing.T) {
		d := newVerifyS3(t)
		putProbe(t, d, plainPassing("data-us", plainTestNow.Add(-time.Minute)), plainTestNow.Add(-time.Minute))
		d.put(plainTestData, plainProbeObjects+"ie-1-1797240599-x", []byte("not a result"), plainTestNow)
		if code, _, errOut := runVerify(t, d, plainEvidence); code != 0 {
			t.Fatal(errOut)
		}
	})

	// What plain-probe saves is what plain-verify accepts.
	t.Run("a real probe", func(t *testing.T) {
		d := newPlainS3(t)
		if code, out, _, _ := runProbe(t, d, nil); code != 0 {
			t.Fatal(out)
		}
		if code, _, errOut := runVerify(t, d, plainEvidence); code != 0 {
			t.Fatal(errOut)
		}
	})
}

func TestPlainVerifyWriteRefusedIsError(t *testing.T) {
	for _, c := range []struct {
		name, want string
		set        func(*plainS3)
	}{
		{"not an operator", "plain-verify: couldn't save the approval: " + plainTestARN + " isn't an operator of this deployment. Use an operator's access and run this again.\n",
			func(d *plainS3) { d.verdictDenied = true }},
		{"S3 down", "plain-verify: couldn't save the approval: ", func(d *plainS3) { d.fail["PutObject"] = plainFail{http.StatusServiceUnavailable, "SlowDown"} }},
		{"another 403", "plain-verify: couldn't save the approval: ", func(d *plainS3) {
			d.fail["PutObject"] = plainFail{http.StatusForbidden, "SignatureDoesNotMatch"}
		}},
		{"no version id", "plain-verify: the approval was saved at control/plain-verdicts/data-ie.json, but S3 gave it no version id, so the switch-on check will refuse it. Delete it and run this again.\n", func(d *plainS3) { d.noVersions = true }},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newVerifyS3(t)
			c.set(d)
			code, out, errOut := runVerify(t, d, plainEvidence)
			if code != 1 || out != "" || !strings.HasPrefix(errOut, c.want) {
				t.Errorf("exit %d, stdout %q, stderr %q, want %q", code, out, errOut, c.want)
			}
			if c.name != "not an operator" && strings.Contains(errOut, "isn't an operator") {
				t.Errorf("stderr blames the identity: %q", errOut)
			}
			// One try: a second would leave a version no run printed.
			if w := d.writes(); len(w) != 1 {
				t.Errorf("writes %v, want one", w)
			}
		})
	}
}

func TestPlainVerifyArguments(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		code int
	}{
		{"whole", []string{"--bucket", "b", "--offsite-excluded", "e"}, -1},
		{"no evidence is refused later, by name", []string{"--bucket", "b"}, -1},
		{"no bucket", []string{"--offsite-excluded", "e"}, 2},
		{"evidence left unquoted", []string{"--bucket", "b", "--offsite-excluded", "see", "the", "filter"}, 2},
		{"unknown flag", []string{"--force"}, 2},
		{"help", []string{"-h"}, 0},
	} {
		var w bytes.Buffer
		o, code := parsePlainVerifyArgs(&w, c.args)
		if code != c.code {
			t.Errorf("%s: code %d, want %d", c.name, code, c.code)
		}
		if c.code != -1 && !strings.Contains(w.String(), "usage: carlos ops plain-verify [flags]") {
			t.Errorf("%s: %q", c.name, w.String())
		}
		if c.name == "whole" && (o.bucket != "b" || o.offsite != "e") {
			t.Errorf("parsed %+v", o)
		}
		if c.name == "help" {
			for _, want := range []string{"data bucket to approve", "how you know that offsite copies of this bucket leave out plain/ (required; saved with the approval)"} {
				if !strings.Contains(w.String(), want) {
					t.Errorf("help lacks %q:\n%s", want, w.String())
				}
			}
		}
	}
}

// TestPlainOpsHelp: both commands are in the ops list, in the approved
// words, only wrapped.
func TestPlainOpsHelp(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = pw
	usage()
	os.Stderr = old
	pw.Close()
	b, err := io.ReadAll(pr)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(strings.Fields(string(b)), " ")
	for _, want := range []string{
		"carlos ops plain-probe check, from this box, that its data bucket takes daily copies and refuses to change or delete them. Saves the result in the bucket for plain-verify to read.",
		"carlos ops plain-verify check a data bucket's settings and its latest probe, then approve it for daily copies for 35 days. Run it from an operator shell.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the ops list lacks %q", want)
		}
	}
}
