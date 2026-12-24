package media_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/media/mediatest"
)

// pairs is a query as a sorted multiset of decoded key=value pairs.
func pairs(t *testing.T, rawURL string) []string {
	t.Helper()
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse %q: %v", rawURL, err)
	}
	var out []string
	for k, vs := range u.Query() {
		for _, v := range vs {
			out = append(out, k+"="+v)
		}
	}
	sort.Strings(out)
	return out
}

// TestTransfersURLEscapesKeys (Review Focus 1): a source URL compacted by
// SplitPresigned and rebuilt by Transfers.URL keeps the SDK's escaped path
// and the same query parameters, the session token once.
func TestTransfersURLEscapesKeys(t *testing.T) {
	const fixture = "https://shop-store.s3.eu-west-1.amazonaws.com/uploads/IMG%200001%20%281%29.MOV" +
		"?X-Amz-Algorithm=AWS4-HMAC-SHA256" +
		"&X-Amz-Credential=ASIAEXAMPLEEXAMPLE12%2F20261116%2Feu-west-1%2Fs3%2Faws4_request" +
		"&X-Amz-Date=20261116T120000Z" +
		"&X-Amz-Expires=3600" +
		"&X-Amz-Security-Token=IQoJb3JpZ2luX2Vj%2Bab%2Fcd%3D%3D" +
		"&X-Amz-SignedHeaders=host%3Bif-match" +
		"&x-id=GetObject" +
		"&X-Amz-Signature=0a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f9"
	base, shared, rest, err := media.SplitPresigned(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rest, "X-Amz-Security-Token") || !strings.Contains(shared, "X-Amz-Security-Token=IQoJb3JpZ2luX2Vj%2Bab%2Fcd%3D%3D") {
		t.Fatalf("shared %q, rest %q: the token must be shared, raw", shared, rest)
	}
	if !strings.Contains(rest, "x-id=GetObject") || !strings.Contains(rest, "X-Amz-Signature=") || !strings.Contains(rest, "X-Amz-Date=") {
		t.Fatalf("rest %q lost a per-transfer parameter", rest)
	}
	tr := media.Transfers{Shared: shared, Source: media.Transfer{URL: base, Method: "GET", Query: rest}}
	got := tr.URL(tr.Source)
	if !strings.HasSuffix(base, "/uploads/IMG%200001%20%281%29.MOV") || !strings.Contains(got, "/uploads/IMG%200001%20%281%29.MOV?") {
		t.Fatalf("rebuilt URL %q does not keep the escaped path", got)
	}
	if a, b := pairs(t, got), pairs(t, fixture); !reflect.DeepEqual(a, b) {
		t.Fatalf("rebuilt query %v, want %v", a, b)
	}
	if n := strings.Count(got, "X-Amz-Security-Token="); n != 1 {
		t.Fatalf("the token appears %d times", n)
	}
	u, _ := url.Parse(got)
	if tok := u.Query().Get("X-Amz-Security-Token"); tok != "IQoJb3JpZ2luX2Vj+ab/cd==" {
		t.Fatalf("token decodes to %q", tok)
	}

	// The same through FakeGrants, which presigns the way the SDK does and
	// compacts with SplitPresigned: each phone-style key's source URL
	// fetches that object, and every output and the result URL is one the
	// fake accepts (ErrNotFound: nothing written there yet, not ErrDenied).
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	g := mediatest.NewFakeGrants(func() time.Time { return now })
	for _, key := range []string{"uploads/IMG 0001 (1).MOV", "uploads/vidéo.mov", "uploads/vidéo.mov", "a+b%20c.mov"} {
		g.Objects["shop-store/"+key] = mediatest.Object{Size: 1234, ETag: "9b2cf535f27731c974343645a3985328-12"}
		x, _ := media.NewExecutionID()
		tr, _, err := g.Grant(context.Background(), grantFor("shop-store", key, "9b2cf535f27731c974343645a3985328-12", x))
		if err != nil {
			t.Fatal(err)
		}
		src := tr.URL(tr.Source)
		if want := "/" + mediatest.EscapePath(key) + "?"; !strings.Contains(src, want) {
			t.Errorf("%q: source URL %q lacks %q", key, src, want)
		}
		if n := strings.Count(src, "X-Amz-Security-Token="); n != 1 {
			t.Errorf("%q: token %d times", key, n)
		}
		h, err := g.Fetch(src)
		if err != nil || h.Size != 1234 {
			t.Errorf("%q: Fetch(%q) = %+v, %v", key, src, h, err)
		}
		for _, o := range append(append([]media.Transfer(nil), tr.Outputs...), tr.Result) {
			if _, err := g.Fetch(tr.URL(o)); !errors.Is(err, media.ErrNotFound) {
				t.Errorf("%q: output %s URL %q: %v, want ErrNotFound", key, o.Name, tr.URL(o), err)
			}
		}
		if _, err := g.Fetch(strings.Replace(src, "X-Amz-Signature=", "X-Amz-Signature=f", 1)); !errors.Is(err, media.ErrDenied) {
			t.Errorf("%q: a tampered signature: %v", key, err)
		}
	}
	if mediatest.EscapePath("uploads/IMG 0001 (1).MOV") != "uploads/IMG%200001%20%281%29.MOV" {
		t.Errorf("EscapePath = %q", mediatest.EscapePath("uploads/IMG 0001 (1).MOV"))
	}

	for name, raw := range map[string]string{
		"no query":       "https://b.s3.test/k",
		"no host":        "/k?X-Amz-Algorithm=a&X-Amz-Credential=c&X-Amz-Expires=1&X-Amz-Security-Token=t",
		"token missing":  "https://b.s3.test/k?X-Amz-Algorithm=a&X-Amz-Credential=c&X-Amz-Expires=1&x-id=GetObject",
		"token repeated": "https://b.s3.test/k?X-Amz-Algorithm=a&X-Amz-Credential=c&X-Amz-Expires=1&X-Amz-Security-Token=t&X-Amz-Security-Token=u",
	} {
		if _, _, _, err := media.SplitPresigned(raw); err == nil {
			t.Errorf("SplitPresigned(%s) accepted %q", name, raw)
		}
	}
}

func grantFor(bucket, key, etag, x string) media.GrantRequest {
	r := media.GrantRequest{Bucket: bucket, SourceKey: key, SourceETag: etag, OutputPrefix: media.OutputPrefix(key, etag, media.PresetVideo720p, x), Execution: x}
	for _, n := range media.OutputNames(media.PresetVideo720p) {
		r.Outputs = append(r.Outputs, media.OutputFile{Name: n, ContentType: media.ContentType(n)})
	}
	return r
}

// TestPayloadCarriesNoJobID (spec §10): the task never sees a job id, an
// account or an app name. The bucket name in the hosts is the one
// exception: a store bucket's name carries both.
func TestPayloadCarriesNoJobID(t *testing.T) {
	const account, app, bucket = "k7q2x", "shop", "carlos-k7q2x-shop"
	const key, etag = "uploads/a1b2.mov", "9b2cf535f27731c974343645a3985328"
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	g := mediatest.NewFakeGrants(func() time.Time { return now })
	g.Objects[bucket+"/"+key] = mediatest.Object{Size: 5 << 20, ETag: etag}
	jobID := media.JobID(key, etag, media.PresetVideo720p, media.ClassShort)
	x, _ := media.NewExecutionID()
	tr, exp, err := g.Grant(context.Background(), grantFor(bucket, key, etag, x))
	if err != nil {
		t.Fatal(err)
	}
	if !exp.Equal(now.Add(media.GrantLifetime)) {
		t.Fatalf("expiry %s", exp)
	}
	p := media.Payload{
		V: media.PayloadVersion, Execution: x, Preset: media.PresetVideo720p,
		Limits: media.JobLimits{SourceBytes: 40 << 30, GrantedMS: 600000, GrantedBy: "class", MaxMS: 7200000, MaxHiMS: 1800000, OutputBytes: media.MaxPutBytes},
		Expiry: exp.Unix(), Transfers: tr,
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if strings.Contains(s, jobID) {
		t.Fatalf("the payload holds the job id: %s", s)
	}
	var tree any
	if err := json.Unmarshal(b, &tree); err != nil {
		t.Fatal(err)
	}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, c := range v {
				if l := strings.ToLower(k); l == "account" || l == "app" {
					t.Errorf("the payload has a %q key", k)
				}
				walk(c)
			}
		case []any:
			for _, c := range v {
				walk(c)
			}
		}
	}
	walk(tree)
	if rest := strings.ReplaceAll(s, bucket+".s3.test", ""); strings.Contains(rest, account) || strings.Contains(rest, app) {
		t.Fatalf("the account or app name appears outside the bucket host: %s", rest)
	}
	if !strings.Contains(s, bucket+".s3.test") {
		t.Fatal("the bucket host is missing, so the exception above checked nothing")
	}
}

func TestPayloadValidate(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	g := mediatest.NewFakeGrants(func() time.Time { return now })
	x := "0123456789abcdef0123456789abcdef"
	tr, exp, err := g.Grant(context.Background(), grantFor("b", "k.mov", "e", x))
	if err != nil {
		t.Fatal(err)
	}
	good := media.Payload{V: 1, Execution: x, Preset: media.PresetVideo720p, Expiry: exp.Unix(), Transfers: tr}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(p *media.Payload){
		"version":        func(p *media.Payload) { p.V = 2 },
		"execution":      func(p *media.Payload) { p.Execution = "XYZ" },
		"upper hex":      func(p *media.Payload) { p.Execution = strings.ToUpper(x) },
		"preset":         func(p *media.Payload) { p.Preset = "gif" },
		"audio names":    func(p *media.Payload) { p.Preset = media.PresetAudioAAC },
		"two outputs":    func(p *media.Payload) { p.Transfers.Outputs = p.Transfers.Outputs[:2] },
		"source method":  func(p *media.Payload) { p.Transfers.Source.Method = "PUT" },
		"output method":  func(p *media.Payload) { p.Transfers.Outputs[0].Method = "GET" },
		"output url":     func(p *media.Payload) { p.Transfers.Outputs[1].URL = "https://elsewhere.test/x" },
		"result method":  func(p *media.Payload) { p.Transfers.Result.Method = "GET" },
		"no prefix":      func(p *media.Payload) { p.Transfers.OutPrefix = "" },
		"no source url":  func(p *media.Payload) { p.Transfers.Source.URL = "" },
		"output renamed": func(p *media.Payload) { p.Transfers.Outputs[2].Name = "poster.png" },
	} {
		p := good
		p.Transfers.Outputs = append([]media.Transfer(nil), good.Transfers.Outputs...)
		mutate(&p)
		if err := p.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestPayloadValidateQuotesNoValue: Validate's reasons name fields, never
// their values. The codec logs the reason, and a field could hold a
// presigned URL (plan 3 Task 2 review).
func TestPayloadValidateQuotesNoValue(t *testing.T) {
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	g := mediatest.NewFakeGrants(func() time.Time { return now })
	x := "0123456789abcdef0123456789abcdef"
	tr, exp, err := g.Grant(context.Background(), grantFor("b", "k.mov", "e", x))
	if err != nil {
		t.Fatal(err)
	}
	good := media.Payload{V: 1, Execution: x, Preset: media.PresetVideo720p, Expiry: exp.Unix(), Transfers: tr}
	secret := media.Transfers{Shared: tr.Shared}.URL(tr.Source) // a whole presigned URL
	for name, mutate := range map[string]func(p *media.Payload){
		"version":     func(p *media.Payload) { p.V = 7349 },
		"execution":   func(p *media.Payload) { p.Execution = secret },
		"preset":      func(p *media.Payload) { p.Preset = secret },
		"output name": func(p *media.Payload) { p.Transfers.Outputs[0].Name = secret },
		"output count": func(p *media.Payload) {
			p.Transfers.Outputs = append(p.Transfers.Outputs, media.Transfer{Name: secret})
		},
		"output method": func(p *media.Payload) { p.Transfers.Outputs[1].Method = secret },
		"output url":    func(p *media.Payload) { p.Transfers.Outputs[1].URL = secret },
		"source method": func(p *media.Payload) { p.Transfers.Source.Method = secret },
		"result method": func(p *media.Payload) { p.Transfers.Result.Method = secret },
	} {
		p := good
		p.Transfers.Outputs = append([]media.Transfer(nil), good.Transfers.Outputs...)
		mutate(&p)
		err := p.Validate()
		if err == nil {
			t.Fatalf("%s: accepted", name)
		}
		for _, bit := range []string{secret, "X-Amz", "s3.test", "7349", "4 outputs"} {
			if strings.Contains(err.Error(), bit) {
				t.Errorf("%s: %q quotes %q", name, err, bit)
			}
		}
	}
}

// TestWorstCasePayloadFits: the longest admitted key, a multipart ETag, a
// 1,400-character token and 64-hex signatures, inside the RunTask override
// structure plan 3 builds, fit MaxOverrideBytes (spec §5.5).
func TestWorstCasePayloadFits(t *testing.T) {
	key := "uploads/" + strings.Repeat("€", 168) // 8 + 504 = 512 bytes, 3-byte runes
	if len(key) != 512 || !media.ValidKey(key) {
		t.Fatalf("key is %d bytes", len(key))
	}
	const etag = "9b2cf535f27731c974343645a3985328-10000"
	bucket := "carlos-" + strings.Repeat("b", 56) // 63, the longest bucket name
	const deployBucket = "carlos-deployment-bucket-with-a-long-name-0123456789"
	const region = "ap-southeast-2"
	tokenRaw := strings.Repeat("IQoJb3JpZ2luX2VjE+/=", 70) // 1,400 characters with "+", "/" and "="
	if len(tokenRaw) != 1400 {
		t.Fatalf("token is %d characters", len(tokenRaw))
	}
	token := url.QueryEscape(tokenRaw)
	x := "0123456789abcdef0123456789abcdef"
	sig := strings.Repeat("ab", 32)
	presign := func(bucket, k, xid, signed string) string {
		return "https://" + bucket + ".s3." + region + ".amazonaws.com/" + mediatest.EscapePath(k) +
			"?X-Amz-Algorithm=AWS4-HMAC-SHA256" +
			"&X-Amz-Credential=ASIAEXAMPLEEXAMPLE12%2F20261116%2F" + region + "%2Fs3%2Faws4_request" +
			"&X-Amz-Date=20261116T120000Z&X-Amz-Expires=3600" +
			"&X-Amz-Security-Token=" + token +
			"&X-Amz-SignedHeaders=" + signed + "&x-id=" + xid + "&X-Amz-Signature=" + sig
	}
	split := func(raw string) (string, string, string) {
		b, s, r, err := media.SplitPresigned(raw)
		if err != nil {
			t.Fatal(err)
		}
		return b, s, r
	}
	prefix := media.OutputPrefix(key, etag, media.PresetVideo720p, x)
	sb, shared, sr := split(presign(bucket, key, "GetObject", "host%3Bif-match"))
	tr := media.Transfers{
		Shared:    shared,
		Source:    media.Transfer{URL: sb, Method: "GET", Query: sr, Header: map[string]string{"If-Match": `"` + etag + `"`}},
		OutPrefix: "https://" + bucket + ".s3." + region + ".amazonaws.com/" + mediatest.EscapePath(prefix),
	}
	for _, n := range media.OutputNames(media.PresetVideo720p) {
		_, _, r := split(presign(bucket, prefix+n, "PutObject", "content-type%3Bhost%3Bif-none-match"))
		tr.Outputs = append(tr.Outputs, media.Transfer{Name: n, Method: "PUT", Query: r, Header: map[string]string{"Content-Type": media.ContentType(n), "If-None-Match": "*"}})
	}
	rb, _, rr := split(presign(deployBucket, media.ResultKey(x), "PutObject", "content-type%3Bhost%3Bif-none-match"))
	tr.Result = media.Transfer{URL: rb, Method: "PUT", Query: rr, Header: map[string]string{"Content-Type": "application/json", "If-None-Match": "*"}}
	_, _, progress := split(presign(deployBucket, media.ProgressKey(x), "PutObject", "content-type%3Bhost"))
	p := media.Payload{
		V: 1, Execution: x, Preset: media.PresetVideo720p,
		Limits: media.JobLimits{SourceBytes: 40 << 30, GrantedMS: 7200000, GrantedBy: "allowance", MaxMS: 7200000, MaxHiMS: 1800000, OutputBytes: media.MaxPutBytes},
		Expiry: time.Date(2026, 11, 16, 13, 0, 0, 0, time.UTC).Unix(), Transfers: tr,
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	type env struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	}
	type container struct {
		Name        string `json:"name"`
		Environment []env  `json:"environment"`
	}
	override := struct {
		ContainerOverrides []container    `json:"containerOverrides"`
		EphemeralStorage   map[string]int `json:"ephemeralStorage"`
	}{
		ContainerOverrides: []container{
			{Name: media.ContainerCodec, Environment: []env{{media.PayloadEnv, string(payload)}, {media.ProgressEnv, progress}}},
			{Name: media.ContainerDeadline, Environment: []env{{media.DeadlineEnv, "3000"}, {media.ExpiryEnv, "1795352400"}}},
		},
		EphemeralStorage: map[string]int{"sizeInGiB": 48},
	}
	b, err := json.Marshal(override)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("payload %d bytes; override %d of %d bytes", len(payload), len(b), media.MaxOverrideBytes)
	if len(b) > media.MaxOverrideBytes {
		t.Fatalf("the worst-case override is %d bytes, over %d", len(b), media.MaxOverrideBytes)
	}
}
