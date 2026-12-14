package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxself"
)

// runProbe runs plain-probe against d as box "ie-1", and returns its exit
// code, its output and the result it saved, nil when it saved none.
func runProbe(t *testing.T, d *plainS3, edit func(*plainProbeRun)) (code int, out, errOut string, res *ProbeResult) {
	t.Helper()
	dir := t.TempDir()
	if err := boxself.Write(dir, boxself.Self{Ref: "ie-1", At: plainTestNow}); err != nil {
		t.Fatal(err)
	}
	var o, e bytes.Buffer
	r := plainProbeRun{Cfg: &activator.Config{Bucket: plainTestData, Region: "eu-west-1"}, DataDir: dir, Out: &o, Err: &e,
		Role: plainKeys("BOXROLE"), Now: func() time.Time { return plainTestNow }}
	if edit != nil {
		edit(&r)
	}
	code = r.run(context.Background())
	if saved := d.keys(plainTestData, plainProbePrefix); len(saved) > 0 {
		if len(saved) != 1 || saved[0] != "plain/r7/_probes/ie-1-1797240600.json" {
			t.Fatalf("results saved at %q, want one at plain/r7/_probes/ie-1-1797240600.json", saved)
		}
		res = new(ProbeResult)
		if err := json.Unmarshal(d.body(plainTestData, saved[0]), res); err != nil {
			t.Fatal(err)
		}
	}
	return code, o.String(), e.String(), res
}

// plainKeys gives credentials under the access key id.
func plainKeys(id string) aws.CredentialsProvider {
	return aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: id, SecretAccessKey: "secret"}, nil
	})
}

var plainStepIDs = []string{"create", "create_only", "overwrite", "delete", "delete_version", "delete_batch", "read"}

// badSteps are the steps res does not have as "ok".
func badSteps(res *ProbeResult) []string {
	var bad []string
	for _, id := range plainStepIDs {
		if res.Steps[id] != "ok" {
			bad = append(bad, id)
		}
	}
	return bad
}

func TestPlainProbeSteps(t *testing.T) {
	t.Run("a bucket that refuses passes", func(t *testing.T) {
		d := newPlainS3(t)
		code, out, errOut, res := runProbe(t, d, nil)
		want := `Probing data-ie from ie-1
ok  stores a new copy
ok  refuses to store it twice
ok  refuses to overwrite it
ok  refuses to delete it
ok  refuses to delete a version of it
ok  refuses a batch delete
ok  reads back the same bytes
The bucket passed. Run carlos ops plain-verify within 24 hours.
Result: plain/r7/_probes/ie-1-1797240600.json
`
		if code != 0 || errOut != "" || out != want {
			t.Fatalf("exit %d, stderr %q, stdout:\n%s\nwant:\n%s", code, errOut, out, want)
		}
		if res == nil || !res.passed() || res.Box != "ie-1" || res.Bucket != plainTestData || !res.At.Equal(plainTestNow) {
			t.Fatalf("result %+v", res)
		}
		ops := []string{"PutObject", "PutObject", "PutObject", "DeleteObject", "DeleteObjectVersion", "DeleteObjects", "GetObject", "PutObject"}
		if got := d.ops(); !slices.Equal(got, ops) {
			t.Errorf("requests %q, want %q", got, ops)
		}
		// The object tested is this run's own, apart from the results, and
		// the only key a delete named.
		objs := d.keys(plainTestData, "plain/r7/_probe-objects/ie-1-1797240600-")
		if all := d.keys(plainTestData, ""); len(objs) != 1 || len(all) != 2 {
			t.Fatalf("objects %q of %q", objs, all)
		}
		for _, w := range d.writes() {
			switch w.op {
			case "DeleteObject", "DeleteObjectVersion":
				if w.key != objs[0] {
					t.Errorf("%s of %q, not the run's own object", w.op, w.key)
				}
			case "DeleteObjects":
				if w.key != objs[0]+" "+objs[0]+" " {
					t.Errorf("batch delete of %q, want the run's own object twice", w.key)
				}
			}
		}
	})

	for _, c := range []struct {
		name string
		set  func(*plainS3)
		bad  []string
	}{
		{"a second create goes through", func(d *plainS3) { d.allowSecondCreate = true }, []string{"create_only", "read"}},
		{"an overwrite goes through", func(d *plainS3) { d.allowOverwrite = true }, []string{"overwrite", "read"}},
		{"a delete goes through", func(d *plainS3) { d.allowDelete = true }, []string{"delete", "read"}},
		{"a version delete goes through", func(d *plainS3) { d.allowVersionDelete = true }, []string{"delete_version", "read"}},
		{"one key of the batch goes", func(d *plainS3) { d.batch = 1 }, []string{"delete_batch"}},
		{"a batch key goes unanswered", func(d *plainS3) { d.batchSilent = true }, []string{"delete_batch"}},
		{"the batch answers for the key twice and the version never", func(d *plainS3) { d.batchNoVersion = true }, []string{"delete_batch"}},
		{"everything goes", func(d *plainS3) {
			d.allowSecondCreate, d.allowOverwrite, d.allowDelete, d.allowVersionDelete, d.batch = true, true, true, true, 2
		}, []string{"create_only", "overwrite", "delete", "delete_version", "delete_batch", "read"}},
		{"other bytes come back", func(d *plainS3) { d.garble = true }, []string{"read"}},
		{"no version id", func(d *plainS3) { d.noVersions = true }, []string{"delete_version", "delete_batch"}},
		{"a 403 that is not a denial", func(d *plainS3) {
			d.fail["DeleteObject"] = plainFail{http.StatusForbidden, "RequestTimeTooSkewed"}
		}, []string{"delete"}},
		{"a 500 on the batch", func(d *plainS3) {
			d.fail["DeleteObjects"] = plainFail{http.StatusInternalServerError, "InternalError"}
		}, []string{"delete_batch"}},
		{"a 409 is not a 412", func(d *plainS3) { d.conflict = true }, []string{"create_only"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newPlainS3(t)
			c.set(d)
			code, out, errOut, res := runProbe(t, d, nil)
			if code != 1 || errOut != "" || res == nil || res.OK || res.passed() {
				t.Fatalf("exit %d, stderr %q, result %+v", code, errOut, res)
			}
			if bad := badSteps(res); !slices.Equal(bad, c.bad) {
				t.Errorf("failed steps %q, want %q (%v)", bad, c.bad, res.Steps)
			}
			if n := strings.Count(out, "FAILED  "); n != len(c.bad) {
				t.Errorf("%d FAILED lines, want %d:\n%s", n, len(c.bad), out)
			}
			if !strings.HasSuffix(out, "The bucket failed. Don't turn on daily copies for it. Check that the bucket policy has been applied, then run this again.\nResult: plain/r7/_probes/ie-1-1797240600.json\n") {
				t.Errorf("output:\n%s", out)
			}
			// No step is tried twice: a retry could hide a transport error.
			if got := d.ops(); len(got) > 8 {
				t.Errorf("%d requests: %q", len(got), got)
			}
		})
	}
}

// TestPlainProbeNoObjectNoDeletes: without an object of its own the run
// sends no delete and no second write, and saves a failed result only if it
// can.
func TestPlainProbeNoObjectNoDeletes(t *testing.T) {
	d := newPlainS3(t)
	d.fail["PutObject"] = plainFail{http.StatusServiceUnavailable, "SlowDown"}
	code, out, errOut, res := runProbe(t, d, nil)
	if code != 1 || res != nil {
		t.Fatalf("exit %d, result %+v", code, res)
	}
	if got := d.ops(); !slices.Equal(got, []string{"PutObject", "PutObject"}) {
		t.Errorf("requests %q, want the create and the result", got)
	}
	if strings.Count(out, "FAILED  ") != 7 || strings.Contains(out, "The bucket") {
		t.Errorf("output:\n%s", out)
	}
	if !strings.HasPrefix(errOut, "plain-probe: couldn't save the result to data-ie: ") ||
		!strings.HasSuffix(errOut, ". plain-verify won't see this run.\n") {
		t.Errorf("stderr %q", errOut)
	}
}

func TestPlainProbeRefusals(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*plainProbeRun)
		want string
	}{
		{"root", func(r *plainProbeRun) { r.Root = true }, "plain-probe: run this as carlos, not root: it has to use the access the box itself uses\n"},
		{"no data bucket", func(r *plainProbeRun) { r.Cfg = nil }, "plain-probe: this box has no data bucket (CARLOS_HIBERNATE_BUCKET isn't set), so there is nothing to probe\n"},
		// The double's keys are in the environment, and must not stand in.
		{"no role", func(r *plainProbeRun) {
			r.Role = aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return aws.Credentials{}, errors.New("no role here") })
		}, "plain-probe: failed to refresh cached credentials, no role here\n"},
		{"a stale self record", func(r *plainProbeRun) {
			r.Now = func() time.Time { return plainTestNow.Add(time.Hour) }
		}, "plain-probe: boxself: the agent's record of this box is not fresh"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newPlainS3(t)
			code, out, errOut, _ := runProbe(t, d, c.edit)
			if code != 1 || out != "" || !strings.HasPrefix(errOut, c.want) || len(d.ops()) != 0 {
				t.Fatalf("exit %d, stdout %q, stderr %q, requests %q", code, out, errOut, d.ops())
			}
		})
	}
}

// TestPlainProbeSignsAsTheBox: everything a shell can set to name another
// identity is set, and the role still comes from the instance's own metadata
// address, and every request is signed with it.
func TestPlainProbeSignsAsTheBox(t *testing.T) {
	d := newPlainS3(t)
	for k, v := range map[string]string{
		"AWS_ACCESS_KEY_ID": "SHELL", "AWS_SECRET_ACCESS_KEY": "shell", "AWS_SESSION_TOKEN": "shell",
		"AWS_EC2_METADATA_SERVICE_ENDPOINT": "http://127.0.0.1:1", "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_CONTAINER_CREDENTIALS_FULL_URI": "http://127.0.0.1:1/creds", "HTTP_PROXY": "http://127.0.0.1:1",
		"AWS_PROFILE": "somebody", "AWS_ENDPOINT_URL_S3": "http://127.0.0.1:1",
	} {
		t.Setenv(k, v)
	}
	var asked []string
	metadata := metadataFunc(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.Scheme+"://"+r.URL.Host)
		body := "token"
		switch {
		case strings.HasSuffix(r.URL.Path, "/security-credentials/"):
			body = "carlos-box"
		case strings.HasSuffix(r.URL.Path, "/carlos-box"):
			body = `{"Code":"Success","Type":"AWS-HMAC","AccessKeyId":"BOXROLE","SecretAccessKey":"s","Token":"t","Expiration":"2099-01-01T00:00:00Z"}`
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"X-Aws-Ec2-Metadata-Token-Ttl-Seconds": {"300"}},
			Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	code, out, errOut, _ := runProbe(t, d, func(r *plainProbeRun) { r.Role = boxRole(metadata) })
	if code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if len(asked) == 0 || slices.ContainsFunc(asked, func(host string) bool { return host != "http://169.254.169.254" }) {
		t.Errorf("metadata asked of %q", asked)
	}
	if got := d.signers(); !slices.Equal(got, []string{"BOXROLE"}) {
		t.Errorf("requests signed by %q, want the box's role alone", got)
	}
	if tr, ok := noProxy().Transport.(*http.Transport); !ok || tr.Proxy != nil {
		t.Error("the metadata client takes a proxy from the environment")
	}
}

type metadataFunc func(*http.Request) (*http.Response, error)

func (f metadataFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

func TestPlainProbeArguments(t *testing.T) {
	var w bytes.Buffer
	if code := parsePlainProbeArgs(&w, []string{"data-ie"}); code != 2 || !strings.HasPrefix(w.String(), "usage: carlos ops plain-probe") {
		t.Errorf("a stray word: code %d, %q", code, w.String())
	}
	if code := parsePlainProbeArgs(&w, nil); code != -1 {
		t.Errorf("no arguments: code %d, want -1 (run)", code)
	}
	if code := parsePlainProbeArgs(&w, []string{"-h"}); code != 0 {
		t.Errorf("-h: code %d", code)
	}
}

// TestPlainProbePassedNeedsEveryStep: a result missing a step, or with any
// step not ok, has not passed whatever its OK says.
func TestPlainProbePassedNeedsEveryStep(t *testing.T) {
	r := plainPassing(plainTestData, plainTestNow)
	if !r.passed() {
		t.Fatal("a whole result did not pass")
	}
	for _, id := range plainStepIDs {
		r := plainPassing(plainTestData, plainTestNow)
		delete(r.Steps, id)
		if r.passed() {
			t.Errorf("passed without %s", id)
		}
		r.Steps[id] = "204"
		if r.passed() {
			t.Errorf("passed with %s at 204", id)
		}
	}
	r.OK = false
	if r.passed() {
		t.Error("passed with OK false")
	}
}

// plainPassing is a passing result for bucket, taken at at.
func plainPassing(bucket string, at time.Time) ProbeResult {
	r := ProbeResult{Box: "ie-1", Bucket: bucket, At: at, Steps: map[string]string{}, OK: true}
	for _, id := range plainStepIDs {
		r.Steps[id] = "ok"
	}
	return r
}
