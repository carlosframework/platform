package host

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"github.com/carlosframework/platform/internal/hadeparture"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"io"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	_ "unsafe"

	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/carlosframework/platform/internal/awsregiongroup"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/release"
	"net/http"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
)

type groupBudgetTransport struct{ calls int }

func (t *groupBudgetTransport) Do(r *http.Request) (*http.Response, error) {
	t.calls++
	return &http.Response{StatusCode: 503, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
}

func TestGroupBootRequestBudget(t *testing.T) {
	t.Run("SSM-pages-and-decryptions", groupSSMBudget)
	t.Run("bootstrap-SSM-S3-IMDS", groupBootstrapBudget)
	t.Run("install", groupInstallBudget)
	t.Run("closed-member-redelivery", groupClosedBudget)
	t.Run("runtime-S3-retry-bound", groupRuntimeS3Budget)
	t.Run("role-noop-absence-error", groupRoleBudget)
	t.Run("publication-conflicts-and-failed-CAS", testColdPlacementPublicationS3Budget)
	t.Run("lifecycle-wire-restart-exhaustion", groupLifecycleBudget)
	t.Run("operator-return-resume", groupReturnBudget)

	t.Run("metrics-wire-attempts", func(t *testing.T) {
		transport := &groupBudgetTransport{}
		cfg := aws.Config{Region: "eu-west-1", HTTPClient: transport, Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
		})}
		cfg = groupMetricsAWSConfig(cfg, "eu-west-2", true)
		c := cloudwatch.NewFromConfig(cfg)
		_, _ = c.PutMetricData(t.Context(), memwatchData("i-test", 20, 0, false, time.Now()))
		if transport.calls != 1 || c.Options().Region != "eu-west-2" {
			t.Fatalf("wire attempts=%d region=%s", transport.calls, c.Options().Region)
		}
		fixed := groupMetricsAWSConfig(aws.Config{Region: "eu-west-1", RetryMaxAttempts: 7}, "eu-west-2", false)
		if fixed.RetryMaxAttempts != 7 {
			t.Fatal("fixed retry policy changed")
		}
	})
}

// Test-only access to the production SSM adapter; no replacement pagination.
//
//go:linkname groupBudgetOpenSSM github.com/carlosframework/platform/internal/hostenv.openSSMParamsMode
func groupBudgetOpenSSM(context.Context, string, string, bool) (hostenv.Params, error)

func groupSSMBudget(t *testing.T) {
	for _, mode := range []string{"success", "empty-pages", "duplicate", "failure"} {
		t.Run(mode, func(t *testing.T) {
			calls, values := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var in struct {
					Path                      string
					MaxResults                int
					Recursive, WithDecryption bool
					NextToken                 string
				}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Error(err)
				}
				if r.Header.Get("X-Amz-Target") != "AmazonSSM.GetParametersByPath" || in.MaxResults != 10 || in.Recursive || !in.WithDecryption {
					t.Error("unexpected request", in)
				}
				w.Header().Set("Content-Type", "application/x-amz-json-1.1")
				if mode == "failure" {
					w.WriteHeader(500)
					fmt.Fprint(w, `{"__type":"InternalServerError"}`)
					return
				}
				out := map[string]any{"NextToken": fmt.Sprint(calls)}
				ps := []map[string]string{}
				if mode != "empty-pages" {
					for i := 0; i < 5; i++ {
						name := fmt.Sprintf("K%d_%d", calls, i)
						if mode == "duplicate" {
							name = "duplicate"
						}
						ps = append(ps, map[string]string{"Name": in.Path + "/" + name, "Type": "SecureString", "Value": "value"})
						values++
					}
				}
				out["Parameters"] = ps
				if mode == "success" && (calls == 10 || calls == 20) {
					delete(out, "NextToken")
				}
				_ = json.NewEncoder(w).Encode(out)
			}))
			defer server.Close()
			for k, v := range map[string]string{"AWS_ENDPOINT_URL_SSM": server.URL, "AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test", "AWS_SESSION_TOKEN": "", "AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "", "AWS_CONFIG_FILE": os.DevNull, "AWS_SHARED_CREDENTIALS_FILE": os.DevNull, "AWS_EC2_METADATA_DISABLED": "true"} {
				t.Setenv(k, v)
			}
			p, err := groupBudgetOpenSSM(t.Context(), "eu-west-2", "", true)
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.ByPath(t.Context(), "/carlos/dev/shared/")
			if err == nil {
				_, err = p.ByPath(t.Context(), "/carlos/dev/uk/")
			}
			if mode == "success" {
				if err != nil || calls != 20 || values != 100 || calls+2 != 22 || values+3+1 != 104 {
					t.Fatalf("calls=%d decryptions=%d err=%v", calls, values, err)
				}
			} else if err == nil || calls > 20 || mode == "empty-pages" && calls != 20 || mode == "failure" && calls != 1 {
				t.Fatalf("%s calls=%d values=%d err=%v", mode, calls, values, err)
			}
		})
	}
}

func groupInstallBudget(t *testing.T) {
	for _, floor := range []string{"", "v1.2.0"} {
		t.Run(floor, func(t *testing.T) {
			f := newChannelFixture(t, floor)
			groupChannelMarker(t, f, "absent-expected")
			s := &coldBudgetStore{Store: f.store}
			f.a.openStore = func(context.Context) (release.Store, ed25519.PublicKey, error) { return s, f.pub, nil }
			if _, err := f.in.run(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := 4
			if floor != "" {
				want = 5
			}
			if s.g != want || s.p+s.l+s.d != 0 {
				t.Fatalf("G/P/L/D=%d/%d/%d/%d", s.g, s.p, s.l, s.d)
			}
		})
	}
}
func groupRoleBudget(t *testing.T) {
	r, s, _, _, _ := roleReaderFixture(t)
	now := time.Now()
	r.pass(t.Context(), now)
	if s.gets != 2 {
		t.Fatal("absence", s.gets)
	}
	for i := 1; i < int(r.gate.MaxAge()/time.Second); i++ {
		r.pass(t.Context(), now.Add(time.Duration(i)*time.Second))
	}
	if s.gets != 2 {
		t.Fatal("noop", s.gets)
	}
	r, s, _, _, _ = roleReaderFixture(t)
	s.fail = "control/box-roles/@region-ie.json"
	for i := 0; i < 3600; i++ {
		r.pass(t.Context(), now.Add(time.Duration(i)*time.Second))
	}
	if s.gets > 128 {
		t.Fatal("error budget", s.gets)
	}
}

type groupWireFunc func(*http.Request) (*http.Response, error)

func (f groupWireFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }
func groupLifecycleBudget(t *testing.T) {
	signer := boxidtest.NewSigner(t)
	_, raw := signer.Record(t, "self", "123456789012", "eu-west-1", "i-0123456789abcdef0")
	for _, mode := range []string{"success", "lost", "rejected"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			c := groupLaunchFixture(t, nil)
			cfg := aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("test", "test", ""), HTTPClient: groupWireFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				if deadline, ok := r.Context().Deadline(); !ok || time.Until(deadline) > 2*time.Second {
					t.Error("missing completion timeout")
				}
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), "LifecycleActionResult=CONTINUE") || strings.Contains(string(body), "LifecycleActionToken") {
					t.Error("unexpected completion", string(body))
				}
				code := 200
				reply := `<CompleteLifecycleActionResponse><CompleteLifecycleActionResult/></CompleteLifecycleActionResponse>`
				if mode == "lost" {
					code = 503
					reply = `<ErrorResponse><Error><Code>ServiceUnavailable</Code></Error></ErrorResponse>`
				}
				if mode == "rejected" {
					code = 400
					reply = `<ErrorResponse><Error><Code>Throttling</Code></Error></ErrorResponse>`
				}
				return &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(reply)), Request: r}, nil
			})}
			adapter, err := awsregiongroup.New(cfg, raw, boxid.Verifier{Account: "123456789012", Certs: signer.Certs()}, boxid.Expect{Box: "self", AWSRegion: "eu-west-1", TofuInstanceID: c.binding.Instance}, c.binding.launch())
			if err != nil {
				t.Fatal(err)
			}
			c.complete = adapter
			clock := time.Now().Truncate(time.Second)
			c.now = func() time.Time { return clock }
			waits := []time.Duration{}
			c.wait = func(_ context.Context, d time.Duration) error {
				waits = append(waits, d)
				clock = clock.Add(d)
				return nil
			}
			err = c.Complete(t.Context(), c.binding.launch())
			if (err == nil) != (mode == "success") {
				t.Fatal(mode, err)
			}
			fresh := &groupReceiptCompleter{dir: c.dir, binding: c.binding, bootID: c.bootID, complete: adapter, now: c.now, wait: c.wait}
			_ = fresh.Complete(t.Context(), c.binding.launch())
			want := 1
			if mode == "rejected" {
				want = 4
			}
			if calls != want {
				t.Fatalf("wire attempts %d want %d", calls, want)
			}
			if mode == "rejected" && fmt.Sprint(waits) != "[1s 2s 4s]" {
				t.Fatal("backoff", waits)
			}
		})
	}
}
func groupReturnBudget(t *testing.T) {
	for _, hook := range []bool{false, true} {
		o := heldTransaction(t)
		o.c.hook = hook
		o.c.loseExit = true
		finishLocal(o)
		if err := o.observeReady(); err != nil {
			t.Fatal(err)
		}
		_ = o.returnMember()
		o = &fakeMaintenanceOperator{c: o.c, j: o.j}
		if err := o.returnMember(); err != nil {
			t.Fatal(err)
		}
		want := 0
		if hook {
			want = 1
		}
		if len(o.c.writes) != 4+want || o.c.operatorCompletions != want || o.c.reads > 1440 {
			t.Fatalf("writes %v completion=%d reads=%d", o.c.writes, o.c.operatorCompletions, o.c.reads)
		}
	}
}

func groupBootstrapBudget(t *testing.T) {
	raw, err := os.ReadFile("../../infra/modules/region-host/group-init.sh.tftpl")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(raw), "import base64, datetime, hashlib")
	end := strings.Index(string(raw)[start:], "\nPY\n")
	if start < 0 || end < 0 {
		t.Fatal("boot fragment missing")
	}
	program := `
import ast, builtins, io, json, os, subprocess, hashlib, urllib.request, datetime
source = SOURCE
floor = FLOOR
failcheck = FAILCHECK
import sys, types
checks = 0
verifier = types.ModuleType('carlos_group_boot_verify')
def check(*args, **kwargs):
 global checks
 checks += 1
 if failcheck: raise SystemExit('group_boot_hash')
verifier.check = check
sys.modules['carlos_group_boot_verify'] = verifier
root='/carlos/dev/ie/boot/'
os.environ.update(dict(CARLOS_DEPLOYMENT='dev',CARLOS_REGION='ie',AWS_REGION='eu-west-1',CARLOS_BOOTSTRAP_OBJECT_KEY=root+'bootstrap-object',CARLOS_BOOTSTRAP_HASH_KEY=root+'bootstrap-sha256',CARLOS_TERMINATION_QUEUE_URL='queue',CARLOS_DEPLOYMENT_BUCKET='deploy',CARLOS_GROUP_ACCOUNT='123456789012',CARLOS_PLACEMENT_REGION='ie',CARLOS_INGRESS_KEY=root+'ingress',CARLOS_GROUP_DATA_BUCKET='data',CARLOS_GROUP_NAME='dev-ie',CARLOS_LAUNCH_HOOK_NAME='carlos-initial-launch',CARLOS_POOLS='hapair',CARLOS_RELEASE='v1.2.3'))
calls=[];decryptions=0;metadata=[]
def run(args,timeout):
 global decryptions
 assert timeout==90 and args[0]=='aws' and args[1:3]==['--region','eu-west-1']
 calls.append(args)
 if 'get-parameters' in args:
  names=args[args.index('--names')+1:args.index('--with-decryption')]
  obj=dict(key='bootstrap/dev/ie/one',version='1',known_readers=[],deployment_aws_region='eu-west-1')
  if floor is not None: obj['floor']=floor
  vals=[json.dumps(obj),hashlib.sha256(b'bootstrap').hexdigest(),'queue']
  assert len(names)==3
  decryptions+=3
  return json.dumps(dict(Parameters=[dict(Name=n,Value=v) for n,v in zip(names,vals)])).encode()
 if 'get-parameter' in args:
  decryptions+=1
  return json.dumps(dict(Parameter=dict(Name=root+'ingress',Value='["8.8.8.8"]'))).encode()
 assert 'get-object' in args and '--version-id' in args
 return b'{}'
subprocess.check_output=run
def urlopen(request,timeout):
 assert timeout==2
 path=request.full_url.removeprefix('http://169.254.169.254')
 metadata.append(path)
 if path.endswith('/token'): return io.BytesIO(b'token')
 if path.endswith('/signature'):return io.BytesIO(b'signature')
 if path.endswith('/public-ipv4'):return io.BytesIO(b'1.1.1.1')
 if path.endswith('/local-ipv4'):return io.BytesIO(b'172.31.7.19')
 if path.endswith('/mac'):return io.BytesIO(b'0e:12:34:56:78:9a')
 if path.endswith('/vpc-ipv4-cidr-blocks'):return io.BytesIO(b'172.31.0.0/16')
 assert path.endswith('/document')
 return io.BytesIO(json.dumps(dict(accountId='123456789012',region='eu-west-1',instanceId='i-0123456789abcdef0',privateIp='172.31.7.19',pendingTime=datetime.datetime.now(datetime.timezone.utc).isoformat())).encode())
urllib.request.build_opener=lambda *args:type("Opener",(),{"open":staticmethod(urlopen)})()
verified_identity=False
def verify_identity(args,timeout):
 global verified_identity
 assert args==['/var/lib/carlos-group-boot/bootstrap','instance-control','--group-hairpin-verify-identity'] and timeout==10
 assert checks==1, 'bootstrap executed without the shared verification'
 verified_identity=True
subprocess.check_call=verify_identity
realopen=builtins.open
def fakeopen(path,*args,**kwargs):
 if path=='/var/lib/carlos-group-boot/bootstrap':return io.BytesIO(b'bootstrap')
 if path=='/proc/sys/kernel/random/boot_id':return io.StringIO('boot')
 raise AssertionError('unexpected file '+path)
builtins.open=fakeopen
os.chmod=lambda *args:None
writes=[];marker=None
def write(path,body,mode=0o644):
 global marker
 if path=='/var/lib/carlos-group-boot/bootstrap.sha256':
  assert body==hashlib.sha256(b'bootstrap').hexdigest().encode() and mode==0o600
 if path=='/etc/carlos/group.json':
  marker=json.loads(body)
  assert marker['floor']==floor
  unsigned=dict(marker);unsigned.pop('config_digest')
  assert marker['config_digest']==hashlib.sha256(json.dumps(unsigned,sort_keys=True,separators=(',', ':')).encode()).hexdigest()
 if path=='/etc/carlos/group-ingress.json':
  assert verified_identity, 'snapshot published before signed identity verification'
  snapshot=json.loads(body)
  assert snapshot['public_ipv4']=='1.1.1.1' and snapshot['primary_ipv4']=='172.31.7.19' and snapshot['private_cidr']=='172.31.0.0/16'
 writes.append(path)
tree=ast.parse(source)
tree.body=[n for n in tree.body if not isinstance(n,ast.FunctionDef) or n.name!='write']
try:
 exec(compile(tree,'group-init.sh.tftpl','exec'))
except SystemExit as err:
 if failcheck:
  assert str(err)=='group_boot_hash' and checks==1 and not verified_identity and '/etc/carlos/group-ingress.json' not in writes,(err,writes)
  print('mutated bootstrap refused before exec')
  raise SystemExit(0)
 assert floor not in ('required','absent-expected') and str(err)=='group_boot_object',err
 assert len(calls)==1 and not metadata and not writes,(calls,metadata,writes)
 print('invalid floor refused before bootstrap fetch')
 raise SystemExit(0)
assert floor in ('required','absent-expected'), 'invalid floor accepted'
assert len(calls)==3 and decryptions==4 and len(metadata)==7,(calls,decryptions,metadata)
assert not failcheck and checks==1 and len(writes)==5,(checks,writes)
print(json.dumps(marker))
`
	source, _ := json.Marshal(string(raw)[start : start+end])
	program = strings.Replace(program, "SOURCE", string(source), 1)
	for _, floor := range []string{"absent-expected", "required", "", "none", "missing", "hash-mutation"} {
		t.Run(floor, func(t *testing.T) {
			value := fmt.Sprintf("%q", floor)
			failcheck := "False"
			if floor == "missing" {
				value = "None"
			}
			if floor == "hash-mutation" {
				value, failcheck = `"required"`, "True"
			}
			cmd := exec.Command("python3", "-c", strings.Replace(strings.Replace(program, "FAILCHECK", failcheck, 1), "FLOOR", value, 1))
			cmd.Dir = t.TempDir()
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("boot budget: %v %s", err, out)
			}
			if floor == "absent-expected" || floor == "required" {
				c, err := hostenv.ParseGroupConfig(out)
				if err != nil || c.Floor != floor {
					t.Fatalf("boot marker does not parse in Go: %v %s", err, out)
				}
			}
		})
	}
}

func groupRuntimeS3Budget(t *testing.T) {
	f := locktest.NewLockFixture(t)
	s, err := release.NewDeploymentS3StoreIn(t.Context(), f.Bucket, "eu-west-1")
	if err != nil {
		t.Fatal(err)
	}
	r := s.Client.Options().Retryer.MaxAttempts()
	if r != 3 {
		t.Fatalf("runtime retry bound r=%d, expected 3", r)
	}
	for i := 0; i < r; i++ {
		f.FailNextMatching("GET", 503, func(key string, _ []byte) bool { return key == "budget/absent" })
	}
	start := len(f.Requests())
	if _, _, err = s.Get(t.Context(), "budget/absent"); err == nil {
		t.Fatal("failed transport succeeded")
	}
	if n := len(f.Requests()) - start; n != r {
		t.Fatalf("logical=1 wire=%d r=%d", n, r)
	}
	t.Logf("runtime S3: logical=1 wire=%d r=%d; publication ceiling 7G+7P logical, at most r times on the wire", r, r)
}

type groupBudgetQueue struct {
	receives, deletes atomic.Int32
	done              chan struct{}
}

func (q *groupBudgetQueue) Receive(ctx context.Context, _ time.Duration) ([]hadeparture.Message, error) {
	n := q.receives.Add(1)
	if n <= 3 {
		return []hadeparture.Message{{ID: "event", Receipt: fmt.Sprint(n), Body: terminationHint("i-1123456789abcdef0")}}, nil
	}
	close(q.done)
	<-ctx.Done()
	return nil, ctx.Err()
}
func (q *groupBudgetQueue) Delete(context.Context, string) error { q.deletes.Add(1); return nil }
func groupClosedBudget(t *testing.T) {
	cfg, _, _ := departureArmFixture(t)
	a := readyGroupAdmission(t)
	cfg.Admitted = a.startAllowed
	cfg.BeginWork = a.beginDepartureWork
	q := &groupBudgetQueue{done: make(chan struct{})}
	cfg.MakeQueue = func(context.Context) (hadeparture.Queue, error) { return q, nil }
	c, life, err := armHADepartures(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer life.Stop(context.Background())
	select {
	case <-q.done:
	case <-time.After(3 * time.Second):
		t.Fatal("redelivery stalled")
	}
	for _, failed := range []bool{false, true} {
		if failed {
			a.Close()
		}
		if _, err = c.ScanPass(t.Context()); err != nil {
			t.Fatal(err)
		}
		_ = c.ackIID(t.Context(), "i-1123456789abcdef0")
		if q.deletes.Load() != 0 {
			t.Fatal("closed member acknowledged redelivery")
		}
	}
	if q.receives.Load() != 4 {
		t.Fatal("unexpected receive loop", q.receives.Load())
	}
}
