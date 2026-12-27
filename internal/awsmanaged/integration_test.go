package awsmanaged_test

// The adapters composed as the console uses them: the real constructors
// (through rootaws), seen only through the provider-neutral contracts, with
// every byte through one stateful wire-level stand-in for EC2, S3 and IAM.
// This proves request and classification behaviour across adapter
// reconstruction. It is not a real box, real IAM enforcement or a live
// AWS answer; the console's durable lifecycle is proved separately in
// internal/console with the same contracts.

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/smithy-go/logging"
	"github.com/carlosframework/platform/internal/awsmanaged"
	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/fleetstore"
)

const (
	itAccount    = "123456789012"
	itRegion     = "eu-west-1"
	itDeployment = "production"
	itFleet      = "shop"
	itImage      = "ami-0123456789abcdef0"
	itSubnet     = "subnet-0123456789abcdef0"
	itSG         = "sg-0123456789abcdef0"
	itUserPath   = "/carlos-managed-fleet/"
	itBoundary   = "arn:aws:iam::" + itAccount + ":policy/carlos-managed-fleet-boundary"
	itPrefix     = "carlos-fleet-"

	// Sentinels: what a box's user data, its serial console and AWS error
	// messages may carry. None may leave the adapter.
	itToken      = "enrol-token-SENTINEL-7f3a9c"
	itPrivateKey = "-----BEGIN PRIVATE KEY-----PRIVKEY-SENTINEL-41d2-----END PRIVATE KEY-----"
	itAWSMessage = "aws-message-SENTINEL-echo"
	itSecretMark = "SECRETSENTINEL"
)

func itIdentity() compute.Identity {
	return compute.Identity{Deployment: itDeployment, Fleet: itFleet, Label: "box-1", Operation: "0123456789abcdef0123456789abcdef"}
}

func itSpec() compute.LaunchSpec {
	return compute.LaunchSpec{
		Identity: itIdentity(), Region: itRegion, InstanceType: "t4g.small", Image: itImage, Subnet: itSubnet,
		SecurityGroups: []string{itSG}, RootGB: 20, ClientToken: "carlos-0123456789abcdef0123456789abcdef-1",
		UserData: `{"token":"` + itToken + `","key":"` + itPrivateKey + `"}`,
	}
}

func itComputeConfig() awsmanaged.ComputeConfig {
	return awsmanaged.ComputeConfig{Deployment: itDeployment, AccountID: itAccount, Regions: []string{itRegion}}
}

func itStorageConfig() awsmanaged.StorageConfig {
	return awsmanaged.StorageConfig{Deployment: itDeployment, AccountID: itAccount, IAMRegion: "us-east-1", BucketPrefix: itPrefix,
		UserPath: itUserPath, BoundaryARN: itBoundary, Regions: []string{itRegion}}
}

// itEnv keeps the SDK off every ambient credential, profile and file.
// Metadata stays enabled in the environment: the test constructors must
// switch it off in process.
func itEnv(t *testing.T) {
	none := filepath.Join(t.TempDir(), "none")
	for k, v := range map[string]string{"AWS_EC2_METADATA_DISABLED": "false", "AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "", "AWS_ACCESS_KEY_ID": "",
		"AWS_SECRET_ACCESS_KEY": "", "AWS_SESSION_TOKEN": "", "AWS_CONFIG_FILE": none, "AWS_SHARED_CREDENTIALS_FILE": none,
		"AWS_REGION": "ap-south-1", "AWS_DEFAULT_REGION": "ap-south-1"} {
		t.Setenv(k, v)
	}
}

type itInstance struct {
	id, state string
	tags      [][2]string
	form      string
}

type itBucket struct {
	region string
	tags   [][2]string
	conf   map[string][]byte // versioning, encryption, publicAccessBlock, lifecycle: last PUT body
}

type itKey struct {
	id, status string
	n          int
}

type itUser struct {
	path, boundary string
	inline         map[string]string
	keys           []itKey
}

type itFault struct {
	status int
	code   string
}

// awsWorld is one account's EC2, S3 and IAM as seen over HTTP. It keeps
// state across adapter reconstruction, answers in each service's wire
// shape, and records every request and response so tests can say where a
// byte travelled. Every error message echoes the sentinels, as AWS errors
// can echo request content.
type awsWorld struct {
	t  *testing.T
	mu sync.Mutex

	instances []*itInstance
	tokens    map[string]*itInstance
	runForms  []string
	// splitPages answers every filtered DescribeInstances with an empty
	// first page, then one reservation per page.
	splitPages  bool
	failPage    int // a DescribeInstances request for this page (1-based) is refused
	console     string
	lose        map[string]bool // the call takes effect, then its reply is lost
	fail        map[string]itFault
	calls       map[string]int
	describeIDs []string // NextToken of each DescribeInstances request

	buckets map[string]*itBucket
	users   map[string]*itUser
	nextKey int
	secrets map[string]string // key ID -> minted secret

	requests  []string // method, URL, headers and body of every request
	responses []string // every response body, by request
	actions   []string // action or S3 operation of every request
	mutations int      // state changes (create, put, delete, launch, terminate)
}

func newAWSWorld(t *testing.T) *awsWorld {
	return &awsWorld{t: t, tokens: map[string]*itInstance{}, lose: map[string]bool{}, fail: map[string]itFault{}, calls: map[string]int{},
		buckets: map[string]*itBucket{}, users: map[string]*itUser{}, secrets: map[string]string{}}
}

func itReply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"text/xml;charset=UTF-8"}}, Body: io.NopCloser(strings.NewReader(body))}
}

func (w *awsWorld) message() string {
	return itAWSMessage + " " + itToken + " " + itPrivateKey + " " + strings.Join(slices.Sorted(maps.Values(w.secrets)), " ")
}

func (w *awsWorld) ec2Error(status int, code string) *http.Response {
	return itReply(status, `<Response><Errors><Error><Code>`+code+`</Code><Message>`+xmlText(w.message())+`</Message></Error></Errors><RequestID>req</RequestID></Response>`)
}

func (w *awsWorld) s3Error(status int, code string) *http.Response {
	return itReply(status, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>`+code+`</Code><Message>`+xmlText(w.message())+`</Message><RequestId>r</RequestId></Error>`)
}

func (w *awsWorld) iamError(status int, code string) *http.Response {
	return itReply(status, `<ErrorResponse><Error><Type>Sender</Type><Code>`+code+`</Code><Message>`+xmlText(w.message())+`</Message></Error><RequestId>r</RequestId></ErrorResponse>`)
}

func xmlText(s string) string {
	var b bytes.Buffer
	for _, r := range s {
		switch r {
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '&':
			b.WriteString("&amp;")
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Do routes by host. Anything outside the three services is refused and
// fails the test: every destination, IAM included, is intercepted.
func (w *awsWorld) Do(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDTEST/") {
		w.t.Errorf("request to %s signed with %q", r.URL.Host, r.Header.Get("Authorization"))
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	var head bytes.Buffer
	_ = r.Header.Write(&head)
	w.requests = append(w.requests, r.Method+" "+r.URL.String()+"\n"+head.String()+"\n"+string(body))
	var resp *http.Response
	var action string
	lost := false
	switch host := r.URL.Host; {
	case host == "ec2."+itRegion+".amazonaws.com":
		form := parseForm(w.t, body)
		action = form.Get("Action")
		resp, lost = w.ec2(form)
	case host == "iam.amazonaws.com":
		form := parseForm(w.t, body)
		action = form.Get("Action")
		resp, lost = w.iam(form)
	case strings.HasSuffix(host, ".s3."+itRegion+".amazonaws.com"):
		bucket := strings.TrimSuffix(host, ".s3."+itRegion+".amazonaws.com")
		action, resp, lost = w.s3(r, bucket, body)
	default:
		w.t.Errorf("request outside EC2, S3 and IAM: %s %s", r.Method, r.URL)
		return nil, errors.New("blocked")
	}
	w.actions = append(w.actions, action)
	w.calls[action]++
	raw, _ := io.ReadAll(resp.Body)
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	w.responses = append(w.responses, string(raw))
	if lost {
		return nil, errors.New("connection reset by peer")
	}
	return resp, nil
}

func parseForm(t *testing.T, body []byte) url.Values {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		t.Fatal(err)
	}
	return form
}

var itStateCodes = map[string]string{"pending": "0", "running": "16", "shutting-down": "32", "terminated": "48"}

func (w *awsWorld) instanceXML(in *itInstance) string {
	var tags strings.Builder
	for _, kv := range in.tags {
		tags.WriteString(`<item><key>` + kv[0] + `</key><value>` + kv[1] + `</value></item>`)
	}
	return `<item><instanceId>` + in.id + `</instanceId><instanceState><code>` + itStateCodes[in.state] + `</code><name>` + in.state + `</name></instanceState>` +
		`<placement><availabilityZone>` + itRegion + `a</availabilityZone></placement><launchTime>2026-11-08T12:00:00.000Z</launchTime><tagSet>` + tags.String() + `</tagSet></item>`
}

func (w *awsWorld) reservationXML(in *itInstance) string {
	return `<item><reservationId>r-` + in.id[2:] + `</reservationId><ownerId>` + itAccount + `</ownerId><instancesSet>` + w.instanceXML(in) + `</instancesSet></item>`
}

func (in *itInstance) tag(k string) (string, bool) {
	for _, kv := range in.tags {
		if kv[0] == k {
			return kv[1], true
		}
	}
	return "", false
}

func (w *awsWorld) byID(id string) *itInstance {
	for _, in := range w.instances {
		if in.id == id {
			return in
		}
	}
	return nil
}

func indexed(form url.Values, prefix string) []string {
	var out []string
	for i := 1; form.Has(prefix + strconv.Itoa(i)); i++ {
		out = append(out, form.Get(prefix+strconv.Itoa(i)))
	}
	return out
}

func (w *awsWorld) ec2(form url.Values) (*http.Response, bool) {
	action := form.Get("Action")
	if f, ok := w.fail[action]; ok {
		return w.ec2Error(f.status, f.code), false
	}
	switch action {
	case "DescribeImages":
		return itReply(200, `<DescribeImagesResponse><requestId>req</requestId><imagesSet><item><imageId>`+itImage+`</imageId>`+
			`<imageState>available</imageState><architecture>arm64</architecture><rootDeviceType>ebs</rootDeviceType><rootDeviceName>/dev/sda1</rootDeviceName>`+
			`<blockDeviceMapping><item><deviceName>/dev/sda1</deviceName><ebs><snapshotId>snap-0123456789abcdef0</snapshotId><volumeSize>8</volumeSize></ebs></item></blockDeviceMapping>`+
			`</item></imagesSet></DescribeImagesResponse>`), false
	case "RunInstances":
		norm := form.Encode()
		w.runForms = append(w.runForms, norm)
		token := form.Get("ClientToken")
		in := w.tokens[token]
		switch {
		case in != nil && in.form != norm:
			return w.ec2Error(400, "IdempotentParameterMismatch"), false
		case in == nil:
			in = &itInstance{id: fmt.Sprintf("i-%017x", 0xabc000+len(w.instances)), state: "pending", form: norm}
			for i := 1; form.Has(fmt.Sprintf("TagSpecification.1.Tag.%d.Key", i)); i++ {
				in.tags = append(in.tags, [2]string{form.Get(fmt.Sprintf("TagSpecification.1.Tag.%d.Key", i)), form.Get(fmt.Sprintf("TagSpecification.1.Tag.%d.Value", i))})
			}
			w.instances = append(w.instances, in)
			w.tokens[token] = in
			w.mutations++
		}
		return itReply(200, `<RunInstancesResponse><requestId>req</requestId><reservationId>r-1</reservationId><ownerId>`+itAccount+`</ownerId><instancesSet>`+
			w.instanceXML(in)+`</instancesSet></RunInstancesResponse>`), w.lose[action]
	case "DescribeInstances":
		next := form.Get("NextToken")
		w.describeIDs = append(w.describeIDs, next)
		page := 0
		if next != "" {
			page, _ = strconv.Atoi(strings.TrimPrefix(next, "page-"))
		}
		if w.failPage != 0 && page+1 == w.failPage {
			return w.ec2Error(403, "UnauthorizedOperation"), false
		}
		var match []*itInstance
		if ids := indexed(form, "InstanceId."); len(ids) > 0 {
			for _, id := range ids {
				in := w.byID(id)
				if in == nil {
					return w.ec2Error(400, "InvalidInstanceID.NotFound"), false
				}
				match = append(match, in)
			}
		} else {
			for _, in := range w.instances {
				ok := true
				for i := 1; form.Has(fmt.Sprintf("Filter.%d.Name", i)); i++ {
					key, _ := strings.CutPrefix(form.Get(fmt.Sprintf("Filter.%d.Name", i)), "tag:")
					v, has := in.tag(key)
					ok = ok && has && slices.Contains(indexed(form, fmt.Sprintf("Filter.%d.Value.", i)), v)
				}
				if ok {
					match = append(match, in)
				}
			}
		}
		var res strings.Builder
		token := ""
		if w.splitPages && len(indexed(form, "InstanceId.")) == 0 {
			// Page 0 is empty; page n holds match[n-1].
			if page > 0 && page <= len(match) {
				res.WriteString(w.reservationXML(match[page-1]))
			}
			if page < len(match) {
				token = "page-" + strconv.Itoa(page+1)
			}
		} else {
			for _, in := range match {
				res.WriteString(w.reservationXML(in))
			}
		}
		out := `<DescribeInstancesResponse><requestId>req</requestId><reservationSet>` + res.String() + `</reservationSet>`
		if token != "" {
			out += `<nextToken>` + token + `</nextToken>`
		}
		return itReply(200, out+`</DescribeInstancesResponse>`), false
	case "TerminateInstances":
		id := form.Get("InstanceId.1")
		in := w.byID(id)
		if in == nil {
			return w.ec2Error(400, "InvalidInstanceID.NotFound"), false
		}
		prev := in.state
		in.state = "shutting-down"
		w.mutations++
		return itReply(200, `<TerminateInstancesResponse><requestId>req</requestId><instancesSet><item><instanceId>`+id+`</instanceId>`+
			`<currentState><code>32</code><name>shutting-down</name></currentState><previousState><code>`+itStateCodes[prev]+`</code><name>`+prev+`</name></previousState>`+
			`</item></instancesSet></TerminateInstancesResponse>`), w.lose[action]
	case "GetConsoleOutput":
		return itReply(200, `<GetConsoleOutputResponse><requestId>req</requestId><instanceId>`+form.Get("InstanceId")+`</instanceId>`+
			`<timestamp>2026-11-08T12:00:00.000Z</timestamp><output>`+base64.StdEncoding.EncodeToString([]byte(w.console))+`</output></GetConsoleOutputResponse>`), false
	}
	w.t.Errorf("unexpected EC2 action %s", action)
	return w.ec2Error(400, "UnexpectedAction"), false
}

var itTagRE = regexp.MustCompile(`<Tag><Key>([^<]*)</Key><Value>([^<]*)</Value></Tag>`)

func (w *awsWorld) s3(r *http.Request, name string, body []byte) (string, *http.Response, bool) {
	q := r.URL.Query()
	sub := ""
	for _, k := range []string{"location", "tagging", "versioning", "encryption", "publicAccessBlock", "lifecycle"} {
		if q.Has(k) {
			sub = k
		}
	}
	op := r.Method + " " + sub
	if f, ok := w.fail[op]; ok {
		return op, w.s3Error(f.status, f.code), false
	}
	b := w.buckets[name]
	if op == "PUT " {
		if b != nil {
			return op, w.s3Error(409, "BucketAlreadyOwnedByYou"), false
		}
		b = &itBucket{region: itRegion, conf: map[string][]byte{}}
		if !bytes.Contains(body, []byte("<LocationConstraint>"+itRegion+"</LocationConstraint>")) {
			w.t.Errorf("create without the region: %s", body)
		}
		for _, m := range itTagRE.FindAllSubmatch(body, -1) {
			b.tags = append(b.tags, [2]string{string(m[1]), string(m[2])})
		}
		w.buckets[name] = b
		w.mutations++
		return op, itReply(200, ""), w.lose["CreateBucket"]
	}
	if r.Header.Get("X-Amz-Expected-Bucket-Owner") != itAccount {
		w.t.Errorf("%s without the expected owner", op)
		return op, w.s3Error(403, "AccessDenied"), false
	}
	if b == nil {
		return op, w.s3Error(404, "NoSuchBucket"), false
	}
	switch {
	case op == "GET location":
		return op, itReply(200, `<LocationConstraint xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`+b.region+`</LocationConstraint>`), false
	case op == "GET tagging":
		var tags strings.Builder
		for _, kv := range b.tags {
			tags.WriteString(`<Tag><Key>` + kv[0] + `</Key><Value>` + kv[1] + `</Value></Tag>`)
		}
		return op, itReply(200, `<Tagging><TagSet>`+tags.String()+`</TagSet></Tagging>`), false
	case r.Method == http.MethodPut && sub != "":
		// The stored document is what the next GET answers: a readback
		// sees exactly what the adapter wrote.
		b.conf[sub] = body
		w.mutations++
		return op, itReply(200, ""), false
	case r.Method == http.MethodGet && sub != "":
		if raw, ok := b.conf[sub]; ok {
			return op, itReply(200, string(raw)), false
		}
		switch sub {
		case "versioning":
			return op, itReply(200, `<VersioningConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"/>`), false
		case "encryption":
			return op, w.s3Error(404, "ServerSideEncryptionConfigurationNotFoundError"), false
		case "publicAccessBlock":
			return op, w.s3Error(404, "NoSuchPublicAccessBlockConfiguration"), false
		case "lifecycle":
			return op, w.s3Error(404, "NoSuchLifecycleConfiguration"), false
		}
	}
	w.t.Errorf("unexpected S3 request %s %s", r.Method, r.URL)
	return op, w.s3Error(400, "UnexpectedRequest"), false
}

func iamOK(action, result string) *http.Response {
	return itReply(200, `<`+action+`Response xmlns="https://iam.amazonaws.com/doc/2010-05-08/"><`+action+`Result>`+result+`</`+action+`Result><ResponseMetadata><RequestId>r</RequestId></ResponseMetadata></`+action+`Response>`)
}

func (w *awsWorld) userXML(name string, u *itUser) string {
	return `<User><UserName>` + name + `</UserName><Path>` + u.path + `</Path><Arn>arn:aws:iam::` + itAccount + `:user` + u.path + name + `</Arn>` +
		`<UserId>AIDAEXAMPLE</UserId><CreateDate>2026-11-08T12:00:00Z</CreateDate><PermissionsBoundary><PermissionsBoundaryType>Policy</PermissionsBoundaryType>` +
		`<PermissionsBoundaryArn>` + u.boundary + `</PermissionsBoundaryArn></PermissionsBoundary></User>`
}

func keyMeta(user string, k itKey) string {
	return `<member><UserName>` + user + `</UserName><AccessKeyId>` + k.id + `</AccessKeyId><Status>` + k.status + `</Status><CreateDate>2026-11-08T12:00:` +
		fmt.Sprintf("%02d", k.n%60) + `Z</CreateDate></member>`
}

func (w *awsWorld) iam(form url.Values) (*http.Response, bool) {
	action := form.Get("Action")
	if f, ok := w.fail[action]; ok {
		return w.iamError(f.status, f.code), false
	}
	name := form.Get("UserName")
	u := w.users[name]
	if action == "CreateUser" {
		if u != nil {
			return w.iamError(409, "EntityAlreadyExists"), false
		}
		u = &itUser{path: form.Get("Path"), boundary: form.Get("PermissionsBoundary"), inline: map[string]string{}}
		w.users[name] = u
		w.mutations++
		return iamOK(action, w.userXML(name, u)), false
	}
	if u == nil {
		return w.iamError(404, "NoSuchEntity"), false
	}
	switch action {
	case "GetUser":
		return iamOK(action, w.userXML(name, u)), false
	case "PutUserPolicy":
		u.inline[form.Get("PolicyName")] = form.Get("PolicyDocument")
		w.mutations++
		return iamOK(action, ""), false
	case "GetUserPolicy":
		doc, ok := u.inline[form.Get("PolicyName")]
		if !ok {
			return w.iamError(404, "NoSuchEntity"), false
		}
		return iamOK(action, `<UserName>`+name+`</UserName><PolicyName>`+form.Get("PolicyName")+`</PolicyName><PolicyDocument>`+url.PathEscape(doc)+`</PolicyDocument>`), false
	case "ListUserPolicies":
		var names strings.Builder
		for _, n := range slices.Sorted(maps.Keys(u.inline)) {
			names.WriteString(`<member>` + n + `</member>`)
		}
		return iamOK(action, `<PolicyNames>`+names.String()+`</PolicyNames><IsTruncated>false</IsTruncated>`), false
	case "ListAttachedUserPolicies":
		return iamOK(action, `<AttachedPolicies/><IsTruncated>false</IsTruncated>`), false
	case "ListGroupsForUser":
		return iamOK(action, `<Groups/><IsTruncated>false</IsTruncated>`), false
	case "ListAccessKeys":
		// One key per page: rotation must read them all.
		i := 0
		if m := form.Get("Marker"); m != "" {
			i, _ = strconv.Atoi(strings.TrimPrefix(m, "m"))
		}
		var page, tail string
		if i < len(u.keys) {
			page = keyMeta(name, u.keys[i])
		}
		if i+1 < len(u.keys) {
			tail = `<IsTruncated>true</IsTruncated><Marker>m` + strconv.Itoa(i+1) + `</Marker>`
		} else {
			tail = `<IsTruncated>false</IsTruncated>`
		}
		return iamOK(action, `<AccessKeyMetadata>`+page+`</AccessKeyMetadata>`+tail), false
	case "DeleteAccessKey":
		id := form.Get("AccessKeyId")
		i := slices.IndexFunc(u.keys, func(k itKey) bool { return k.id == id })
		if i < 0 {
			return w.iamError(404, "NoSuchEntity"), false
		}
		u.keys = slices.Delete(u.keys, i, i+1)
		w.mutations++
		return iamOK(action, ""), false
	case "CreateAccessKey":
		w.nextKey++
		k := itKey{id: fmt.Sprintf("AKIAFLEET%011d", w.nextKey), status: "Active", n: w.nextKey}
		secret := fmt.Sprintf("wJalr%s%04dEXAMPLEKEY", itSecretMark, w.nextKey)
		u.keys = append(u.keys, k)
		w.secrets[k.id] = secret
		w.mutations++
		return iamOK(action, `<AccessKey><UserName>`+name+`</UserName><AccessKeyId>`+k.id+`</AccessKeyId><Status>Active</Status><SecretAccessKey>`+secret+
			`</SecretAccessKey><CreateDate>2026-11-08T12:00:00Z</CreateDate></AccessKey>`), w.lose[action]
	}
	w.t.Errorf("unexpected IAM action %s", action)
	return w.iamError(400, "UnexpectedAction"), false
}

func (w *awsWorld) snapshot() (mutations int, calls map[string]int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.mutations, maps.Clone(w.calls)
}

func (w *awsWorld) liveKeys(t *testing.T) []string {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, u := range w.users {
		for _, k := range u.keys {
			out = append(out, k.id)
		}
	}
	sort.Strings(out)
	return out
}

func (w *awsWorld) deleteKey(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, u := range w.users {
		u.keys = slices.DeleteFunc(u.keys, func(k itKey) bool { return k.id == id })
	}
}

func newITCompute(t *testing.T, w *awsWorld) compute.Provisioner {
	t.Helper()
	c, err := awsmanaged.NewComputeWith(context.Background(), itComputeConfig(), w)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func newITStorage(t *testing.T, w *awsWorld) fleetstore.Provisioner {
	t.Helper()
	s, err := awsmanaged.NewStorageWith(context.Background(), itStorageConfig(), w)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func itAmbiguous(t *testing.T, err error) {
	t.Helper()
	if err == nil || errors.Is(err, compute.ErrLaunchRejected) || errors.Is(err, compute.ErrLaunchConflict) || errors.Is(err, os.ErrNotExist) ||
		errors.Is(err, compute.ErrIdentityMismatch) || errors.Is(err, fleetstore.ErrDeliveredKeyStillLive) {
		t.Fatalf("want an ambiguous error, got %v", err)
	}
}

// TestAWSManagedAdapterRecovery: what the worker relies on after a lost
// reply or a console restart, through the real constructors and the wire.
func TestAWSManagedAdapterRecovery(t *testing.T) {
	t.Run("compute", func(t *testing.T) {
		itEnv(t)
		w := newAWSWorld(t)
		ctx := context.Background()
		spec := itSpec()

		// The reply to the first dispatch is lost after EC2 acted on it.
		w.lose["RunInstances"] = true
		_, err := newITCompute(t, w).Launch(ctx, spec)
		itAmbiguous(t, err)
		w.lose["RunInstances"] = false
		if len(w.instances) != 1 || w.calls["RunInstances"] != 1 {
			t.Fatalf("fixture: %d instances after %d launches", len(w.instances), w.calls["RunInstances"])
		}
		original := w.instances[0].id

		// A restarted console's adapter discovers it by identity. The
		// instance is only on the second page: a reader that stopped at the
		// empty first page would see nothing and relaunch.
		w.splitPages = true
		p := newITCompute(t, w)
		found, err := p.Find(ctx, itRegion, itIdentity())
		if err != nil || len(found) != 1 || found[0].CloudID != original || found[0].Identity != itIdentity() {
			t.Fatalf("discovery: %+v %v", found, err)
		}
		if !slices.Equal(w.describeIDs, []string{"", "page-1"}) || w.calls["RunInstances"] != 1 {
			t.Fatalf("discovery read pages %q and launched %d times", w.describeIDs, w.calls["RunInstances"])
		}

		// A failed later page is never a usable absence.
		w.failPage = 2
		if got, err := newITCompute(t, w).Find(ctx, itRegion, itIdentity()); got != nil {
			t.Fatalf("partial listing returned %+v", got)
		} else {
			itAmbiguous(t, err)
		}
		w.failPage = 0

		// Discovery that lags (or a crash before it) relaunches the frozen
		// spec under the same token: the same bytes, the same instance.
		again, err := newITCompute(t, w).Launch(ctx, spec)
		if err != nil || again.CloudID != original || len(w.instances) != 1 {
			t.Fatalf("frozen relaunch: %+v %v (%d instances)", again, err, len(w.instances))
		}
		if len(w.runForms) != 2 || w.runForms[0] != w.runForms[1] {
			t.Fatalf("frozen request changed across reconstruction:\n%s\n%s", w.runForms[0], w.runForms[len(w.runForms)-1])
		}

		// The same token with other parameters is a conflict, never a
		// rejection: the original stays the only instance and still owned.
		changed := spec
		changed.RootGB = 30
		_, err = newITCompute(t, w).Launch(ctx, changed)
		if !errors.Is(err, compute.ErrLaunchConflict) || errors.Is(err, compute.ErrLaunchRejected) || len(w.instances) != 1 {
			t.Fatalf("changed spec: %v (%d instances)", err, len(w.instances))
		}
		if found, err = newITCompute(t, w).Find(ctx, itRegion, itIdentity()); err != nil || len(found) != 1 || found[0].CloudID != original {
			t.Fatalf("conflict lost the original: %+v %v", found, err)
		}

		// A lost terminate reply: the next adapter sees the instance going.
		w.lose["TerminateInstances"] = true
		itAmbiguous(t, newITCompute(t, w).Terminate(ctx, itRegion, original, itIdentity()))
		w.lose["TerminateInstances"] = false
		got, err := newITCompute(t, w).Lookup(ctx, itRegion, original)
		if err != nil || got.CloudID != original || got.State != compute.StateShuttingDown {
			t.Fatalf("after lost terminate reply: %+v %v", got, err)
		}
		// Only the exact ID's NotFound is absence.
		if _, err = newITCompute(t, w).Lookup(ctx, itRegion, "i-0fffffffffffffff0"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("absent ID: %v", err)
		}
		if _, ok := p.(*awsmanaged.Compute); !ok {
			t.Fatal("not the real adapter")
		}
	})

	t.Run("storage", func(t *testing.T) {
		itEnv(t)
		w := newAWSWorld(t)
		ctx := context.Background()

		// The create reply is lost after S3 made the bucket with its tags.
		w.lose["CreateBucket"] = true
		_, err := newITStorage(t, w).EnsureFleetStorage(ctx, itFleet, itRegion)
		itAmbiguous(t, err)
		w.lose["CreateBucket"] = false
		if len(w.buckets) != 1 || w.calls["PUT "] != 1 {
			t.Fatalf("fixture: %d buckets after %d creates", len(w.buckets), w.calls["PUT "])
		}

		// A new adapter adopts it through its tags and finishes preparation.
		got, err := newITStorage(t, w).EnsureFleetStorage(ctx, itFleet, itRegion)
		if err != nil || got.Region != itRegion || w.buckets[got.Bucket] == nil || w.calls["PUT "] != 1 {
			t.Fatalf("prepare after lost create: %+v %v (%d creates)", got, err, w.calls["PUT "])
		}
		b := w.buckets[got.Bucket]
		for _, sub := range []string{"versioning", "encryption", "publicAccessBlock", "lifecycle"} {
			if len(b.conf[sub]) == 0 {
				t.Fatalf("bucket %s was never set", sub)
			}
		}
		if len(w.users) != 1 {
			t.Fatalf("users: %d", len(w.users))
		}
		for name, u := range w.users {
			if u.path != itUserPath || u.boundary != itBoundary || len(u.inline) != 1 || len(u.keys) != 0 || itPrefix+name != got.Bucket {
				t.Fatalf("fleet user %s: %+v", name, u)
			}
		}

		// Preparation again, from another restart, changes nothing.
		before, _ := w.snapshot()
		again, err := newITStorage(t, w).EnsureFleetStorage(ctx, itFleet, itRegion)
		if after, _ := w.snapshot(); err != nil || again != got || after != before {
			t.Fatalf("second preparation: %+v %v, %d mutations", again, err, after-before)
		}

		// First rotation mints k1; the secret comes back from that call only.
		k1, err := newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, "", nil)
		if err != nil || k1.ID == "" || !strings.Contains(string(k1.Secret), itSecretMark) {
			t.Fatalf("mint: %v", err)
		}
		// No recoverable secret: a restarted adapter names the key, never its secret.
		named, err := newITStorage(t, w).FleetCredentials(ctx, itFleet)
		if err != nil || named.ID != k1.ID || len(named.Secret) != 0 {
			t.Fatalf("FleetCredentials: id %q, %d secret bytes, %v", named.ID, len(named.Secret), err)
		}

		// The mint reply is lost after IAM made the key. The next adapter
		// refuses until an operator has deleted that key.
		w.lose["CreateAccessKey"] = true
		_, err = newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, k1.ID, []string{k1.ID})
		itAmbiguous(t, err)
		w.lose["CreateAccessKey"] = false
		if live := w.liveKeys(t); len(live) != 2 {
			t.Fatalf("fixture: %v", live)
		}
		before, _ = w.snapshot()
		_, err = newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, k1.ID, []string{k1.ID})
		if after, _ := w.snapshot(); !errors.Is(err, fleetstore.ErrUnknownKeyLive) || after != before {
			t.Fatalf("after a lost mint: %v, %d mutations", err, after-before)
		}
		for _, id := range w.liveKeys(t) {
			if id != k1.ID {
				w.deleteKey(id)
			}
		}
		k2, err := newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, k1.ID, []string{k1.ID})
		if err != nil || k2.ID == k1.ID || !slices.Equal(w.liveKeys(t), sortedPair(k1.ID, k2.ID)) {
			t.Fatalf("rotation after lost mint: %v, live %v", err, w.liveKeys(t))
		}

		// k1 was delivered and is still live, and k2 is now the keep: a
		// restarted adapter refuses before any reap or mint.
		before, _ = w.snapshot()
		_, err = newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, k2.ID, []string{k1.ID, k2.ID})
		if after, _ := w.snapshot(); !errors.Is(err, fleetstore.ErrDeliveredKeyStillLive) || after != before {
			t.Fatalf("double loss: %v, %d mutations", err, after-before)
		}
		if strings.Contains(err.Error(), k1.ID) || strings.Contains(err.Error(), k2.ID) {
			t.Fatalf("refusal names a key: %v", err)
		}
		// After an operator deletes k1, rotation keeps k2 and mints k3.
		w.deleteKey(k1.ID)
		k3, err := newITStorage(t, w).RotateFleetCredentials(ctx, itFleet, k2.ID, []string{k1.ID, k2.ID})
		if err != nil || !slices.Equal(w.liveKeys(t), sortedPair(k2.ID, k3.ID)) {
			t.Fatalf("after operator deletion: %v, live %v", err, w.liveKeys(t))
		}

		// Each minted secret travelled in exactly one response, its mint.
		for id, secret := range w.secrets {
			n := 0
			for i, resp := range w.responses {
				if strings.Contains(resp, secret) && !strings.Contains(w.responses[i], "<Error>") {
					n++
					if w.actions[i] != "CreateAccessKey" {
						t.Fatalf("secret of %s in a %s response", id, w.actions[i])
					}
				}
			}
			if n != 1 {
				t.Fatalf("secret of %s in %d responses", id, n)
			}
		}
	})

	t.Run("no recoverable secret API", func(t *testing.T) {
		// The adapters' exported surface is exactly the contracts. Nothing
		// lists, reads or re-derives a secret; FleetCredentials names a key.
		for _, c := range []struct {
			typ   reflect.Type
			iface reflect.Type
		}{
			{reflect.TypeFor[*awsmanaged.Compute](), reflect.TypeFor[compute.Provisioner]()},
			{reflect.TypeFor[*awsmanaged.Storage](), reflect.TypeFor[fleetstore.Provisioner]()},
		} {
			var got, want []string
			for i := 0; i < c.typ.NumMethod(); i++ {
				got = append(got, c.typ.Method(i).Name)
			}
			for i := 0; i < c.iface.NumMethod(); i++ {
				want = append(want, c.iface.Method(i).Name)
			}
			if !slices.Equal(got, want) {
				t.Errorf("%v methods %v, want exactly %v", c.typ, got, want)
			}
		}
		credFields := reflect.TypeFor[fleetstore.Credentials]()
		if credFields.NumField() != 2 || credFields.Field(0).Tag.Get("json") != "id" || credFields.Field(1).Tag.Get("json") != "secret" {
			t.Fatalf("credential wire shape changed: %v", credFields)
		}
	})
}

func sortedPair(a, b string) []string {
	out := []string{a, b}
	sort.Strings(out)
	return out
}

// itLog captures what the SDK's own logger (stderr by default) would write.
type itLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *itLog) logger() logging.Logger {
	return logging.LoggerFunc(func(_ logging.Classification, format string, v ...any) {
		l.mu.Lock()
		defer l.mu.Unlock()
		fmt.Fprintf(&l.b, format+"\n", v...)
	})
}

func (l *itLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// itBodyLogModes are the client log modes that write requests, responses or
// signing material, any of which can carry user data or a minted secret.
const itBodyLogModes = aws.LogRequest | aws.LogRequestWithBody | aws.LogResponse | aws.LogResponseWithBody | aws.LogSigning

// itWireUserData is UserData exactly as it went on the wire in the first
// recorded RunInstances request.
func itWireUserData(t *testing.T, w *awsWorld) string {
	t.Helper()
	for i, req := range w.requests {
		if w.actions[i] != "RunInstances" {
			continue
		}
		_, body, _ := strings.Cut(req, "\n\n")
		for _, field := range strings.Split(body, "&") {
			if v, ok := strings.CutPrefix(field, "UserData="); ok && v != "" {
				return v
			}
		}
	}
	t.Fatal("no RunInstances user data on the wire")
	return ""
}

// TestAWSManagedSecretSurfaces: the enrol token and private key in user
// data, the minted secret, and every AWS error message stay out of adapter
// errors, diagnostics, both the Go and the SDK logs, and every request other
// than their own.
func TestAWSManagedSecretSurfaces(t *testing.T) {
	itEnv(t)
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	w := newAWSWorld(t)
	ctx := context.Background()
	// The adapters' load path resolves no request, response or signing
	// logging for any client it makes.
	for _, region := range []string{itRegion, itStorageConfig().IAMRegion} {
		mode, err := awsmanaged.LoadedLogMode(ctx, region, w)
		if err != nil || mode&itBodyLogModes != 0 {
			t.Fatalf("%s clients log mode %b: %v", region, mode, err)
		}
	}
	sdkLog := &itLog{}
	pc, err := awsmanaged.NewComputeLogged(ctx, itComputeConfig(), w, sdkLog.logger(), 0)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := awsmanaged.NewStorageLogged(ctx, itStorageConfig(), w, sdkLog.logger(), 0)
	if err != nil {
		t.Fatal(err)
	}
	var p compute.Provisioner = pc
	var s fleetstore.Provisioner = sc
	var errs []error

	inst, err := p.Launch(ctx, itSpec())
	if err != nil {
		t.Fatal(err)
	}
	// Boot output carries the token, the key and near-miss breadcrumbs;
	// only the exact known codes come back.
	w.console = "cloud-init: token=" + itToken + "\nCARLOS_BOOT:enrol_pending\n" + itPrivateKey + "\nCARLOS_BOOT:joining " + itToken +
		"\nCARLOS_BOOT:" + itToken + "\nCARLOS_BOOT:joining\r\n"
	diag, err := p.ConsoleOutput(ctx, itRegion, inst.CloudID)
	if err != nil || diag != "enrol_pending\njoining" {
		t.Fatalf("diagnostics %q %v", diag, err)
	}
	if _, err = s.EnsureFleetStorage(ctx, itFleet, itRegion); err != nil {
		t.Fatal(err)
	}
	cred, err := s.RotateFleetCredentials(ctx, itFleet, "", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Every failing call answers with a message that echoes the secrets.
	for _, f := range []struct {
		action string
		fault  itFault
		call   func() error
	}{
		{"DescribeImages", itFault{400, "InvalidAMIID.NotFound"}, func() error { _, err := p.Launch(ctx, itSpec()); return err }},
		{"DescribeImages", itFault{403, "UnauthorizedOperation"}, func() error { _, err := p.Launch(ctx, itSpec()); return err }},
		{"RunInstances", itFault{400, "InsufficientInstanceCapacity"}, func() error { _, err := p.Launch(ctx, itSpec()); return err }},
		{"RunInstances", itFault{400, "IdempotentParameterMismatch"}, func() error { _, err := p.Launch(ctx, itSpec()); return err }},
		{"RunInstances", itFault{403, "AuthFailure"}, func() error { _, err := p.Launch(ctx, itSpec()); return err }},
		{"DescribeInstances", itFault{403, "UnauthorizedOperation"}, func() error { _, err := p.Find(ctx, itRegion, itIdentity()); return err }},
		{"DescribeInstances", itFault{400, "InvalidInstanceID.NotFound"}, func() error { _, err := p.Lookup(ctx, itRegion, inst.CloudID); return err }},
		{"DescribeInstances", itFault{400, "InvalidInstanceID.NotFound"}, func() error { return p.Terminate(ctx, itRegion, inst.CloudID, itIdentity()) }},
		{"TerminateInstances", itFault{403, "UnauthorizedOperation"}, func() error { return p.Terminate(ctx, itRegion, inst.CloudID, itIdentity()) }},
		{"GetConsoleOutput", itFault{403, "UnauthorizedOperation"}, func() error { _, err := p.ConsoleOutput(ctx, itRegion, inst.CloudID); return err }},
		{"GET location", itFault{403, "AccessDenied"}, func() error { _, err := s.EnsureFleetStorage(ctx, itFleet, itRegion); return err }},
		{"GET versioning", itFault{400, "InvalidRequest"}, func() error { _, err := s.EnsureFleetStorage(ctx, itFleet, itRegion); return err }},
		{"GetUser", itFault{403, "AccessDenied"}, func() error { _, err := s.FleetCredentials(ctx, itFleet); return err }},
		{"ListAccessKeys", itFault{400, "InvalidInput"}, func() error {
			_, err := s.RotateFleetCredentials(ctx, itFleet, cred.ID, []string{cred.ID})
			return err
		}},
		{"CreateAccessKey", itFault{409, "LimitExceeded"}, func() error {
			_, err := s.RotateFleetCredentials(ctx, itFleet, cred.ID, []string{cred.ID})
			return err
		}},
	} {
		w.mu.Lock()
		w.fail[f.action] = f.fault
		w.mu.Unlock()
		err := f.call()
		w.mu.Lock()
		delete(w.fail, f.action)
		w.mu.Unlock()
		if err == nil {
			t.Fatalf("%s %s did not fail", f.action, f.fault.code)
		}
		errs = append(errs, err)
	}
	// The delivered-key refusal names no key.
	w.mu.Lock()
	for _, u := range w.users {
		u.keys = append(u.keys, itKey{id: "AKIAFLEETOLDDELIVERED", status: "Inactive", n: 99})
	}
	w.mu.Unlock()
	_, err = s.RotateFleetCredentials(ctx, itFleet, cred.ID, []string{"AKIAFLEETOLDDELIVERED", cred.ID})
	if !errors.Is(err, fleetstore.ErrDeliveredKeyStillLive) {
		t.Fatal(err)
	}
	errs = append(errs, err)
	named, err := s.FleetCredentials(ctx, itFleet)
	if err != nil || len(named.Secret) != 0 {
		t.Fatalf("FleetCredentials returned %d secret bytes: %v", len(named.Secret), err)
	}

	userData := base64.StdEncoding.EncodeToString([]byte(itSpec().UserData))
	wireUserData := itWireUserData(t, w)
	secrets := []string{itToken, itPrivateKey, "PRIVKEY-SENTINEL", itAWSMessage, string(cred.Secret), itSecretMark, userData, wireUserData}
	surfaces := map[string]string{"diagnostics": diag, "logs": logs.String(), "sdk logs": sdkLog.String()}
	for i, err := range errs {
		surfaces[fmt.Sprintf("error %d", i)] = err.Error()
		if strings.Contains(err.Error(), "AKIAFLEETOLDDELIVERED") {
			t.Errorf("error %d names a key: %v", i, err)
		}
	}
	for name, text := range surfaces {
		for _, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Errorf("%s carries %q: %s", name, secret, text)
			}
		}
	}
	// On the wire: the token and key travel only inside RunInstances user
	// data (base64), and no request ever carries a minted secret.
	for i, req := range w.requests {
		for _, secret := range []string{itToken, itPrivateKey, "PRIVKEY-SENTINEL", itSecretMark, string(cred.Secret)} {
			if strings.Contains(req, secret) {
				t.Errorf("%s request carries %q", w.actions[i], secret)
			}
		}
		_, body, _ := strings.Cut(req, "\n\n")
		form, _ := url.ParseQuery(body)
		if strings.Contains(form.Get("UserData"), userData) != (w.actions[i] == "RunInstances") {
			t.Errorf("%s request user data %q", w.actions[i], form.Get("UserData"))
		}
		if strings.Contains(req, userData) || strings.Contains(req, url.QueryEscape(userData)) {
			if w.actions[i] != "RunInstances" {
				t.Errorf("user data outside RunInstances: %s", w.actions[i])
			}
		}
	}

	// Detector control: with body logging forced on, the same capture sees
	// the wire user data and a minted secret, so the clean result above is
	// the adapter's, not a blind capture.
	control := &itLog{}
	cw := newAWSWorld(t)
	cp, err := awsmanaged.NewComputeLogged(ctx, itComputeConfig(), cw, control.logger(), aws.LogRequestWithBody|aws.LogResponseWithBody)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cp.Launch(ctx, itSpec()); err != nil {
		t.Fatal(err)
	}
	cs, err := awsmanaged.NewStorageLogged(ctx, itStorageConfig(), cw, control.logger(), aws.LogRequestWithBody|aws.LogResponseWithBody)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = cs.EnsureFleetStorage(ctx, itFleet, itRegion); err != nil {
		t.Fatal(err)
	}
	minted, err := cs.RotateFleetCredentials(ctx, itFleet, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := control.String(); !strings.Contains(got, itWireUserData(t, cw)) || !strings.Contains(got, string(minted.Secret)) {
		t.Fatalf("control capture missed a logged body (%d bytes)", len(got))
	}
}

// itRunReject answers RunInstances with code, a message echoing the
// sentinels and an ARN, and a request ID of its own; every other request
// reaches the world.
type itRunReject struct {
	*awsWorld
	code string
}

const (
	itRequestID = "req-SENTINEL-6c1f2a"
	itARN       = "arn:aws:iam::" + itAccount + ":role/SENTINEL-launch-role"
)

func (d itRunReject) Do(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	if strings.HasPrefix(r.URL.Host, "ec2.") && parseForm(d.t, body).Get("Action") == "RunInstances" {
		d.mu.Lock()
		d.calls["RunInstances"]++
		msg := xmlText(d.message() + " " + itARN)
		d.mu.Unlock()
		return itReply(400, `<Response><Errors><Error><Code>`+d.code+`</Code><Message>`+msg+`</Message></Error></Errors><RequestID>`+itRequestID+`</RequestID></Response>`), nil
	}
	return d.awsWorld.Do(r)
}

// TestAWSManagedLaunchReason: through the real constructor and the wire,
// each RunInstances rejection code reaches the console as a fixed
// provider-neutral reason, and the error text carries no AWS message,
// request ID or ARN. The adapter's own refusals before dispatch are
// settings.
func TestAWSManagedLaunchReason(t *testing.T) {
	itEnv(t)
	ctx := context.Background()
	leaks := []string{itAWSMessage, itToken, itPrivateKey, "PRIVKEY-SENTINEL", itRequestID, itARN, "SENTINEL", "arn:"}
	check := func(t *testing.T, err error, want compute.LaunchReason) {
		t.Helper()
		if !errors.Is(err, compute.ErrLaunchRejected) || errors.Is(err, compute.ErrLaunchConflict) || errors.Is(err, compute.ErrLaunchNotSent) {
			t.Fatalf("want a rejection, got %v", err)
		}
		if got := compute.LaunchRejectionReason(err); got != want {
			t.Fatalf("reason %q, want %q (%v)", got, want, err)
		}
		for _, s := range leaks {
			if strings.Contains(err.Error(), s) {
				t.Fatalf("error carries %q: %v", s, err)
			}
		}
	}
	for code, want := range map[string]compute.LaunchReason{
		"InsufficientInstanceCapacity": compute.LaunchReasonCapacity,
		"InstanceLimitExceeded":        compute.LaunchReasonInstanceLimit,
		"InvalidAMIID.Malformed":       compute.LaunchReasonSettings,
		"InvalidSubnetID.NotFound":     compute.LaunchReasonSettings,
		"InvalidGroup.NotFound":        compute.LaunchReasonSettings,
		"InvalidParameterValue":        compute.LaunchReasonSettings,
		"Unsupported":                  compute.LaunchReasonSettings,
		"UnauthorizedOperation":        compute.LaunchReasonSettings,
	} {
		t.Run(code, func(t *testing.T) {
			w := newAWSWorld(t)
			p, err := awsmanaged.NewComputeWith(ctx, itComputeConfig(), itRunReject{w, code})
			if err != nil {
				t.Fatal(err)
			}
			_, err = p.Launch(ctx, itSpec())
			check(t, err, want)
			if w.calls["RunInstances"] != 1 || len(w.instances) != 0 {
				t.Fatalf("calls %v, %d instances", w.calls, len(w.instances))
			}
		})
	}
	t.Run("pre-dispatch", func(t *testing.T) {
		w := newAWSWorld(t)
		p := newITCompute(t, w)
		bad := itSpec()
		bad.InstanceType = "m5.large"
		_, err := p.Launch(ctx, bad)
		check(t, err, compute.LaunchReasonSettings)
		w.fail["DescribeImages"] = itFault{400, "InvalidAMIID.NotFound"}
		_, err = p.Launch(ctx, itSpec())
		check(t, err, compute.LaunchReasonSettings)
		if w.calls["RunInstances"] != 0 {
			t.Fatalf("calls %v", w.calls)
		}
	})
}
