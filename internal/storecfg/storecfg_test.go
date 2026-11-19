package storecfg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	testBucket  = "carlos-store-bab-shop"
	testAccount = "123456789012"
	testRegion  = "eu-west-1"
)

func goodFacts() Facts {
	return Facts{Owner: testAccount, Region: testRegion, Encryption: "AES256"}
}

func goodWant() Want {
	return Want{Bucket: testBucket, MintedName: testBucket, Account: testAccount, Region: testRegion}
}

// withUploads is w carrying the hashes of the platform's own rules for
// origins, as the console fills them from the record's Uploads block.
func withUploads(w Want, origins []string) Want {
	w.CORSHash, w.LifecycleHash = Hash(UploadsCORS(origins)), Hash(UploadsLifecycle())
	return w
}

// One passing bucket, then one failure per check in Verify's order. Each
// failing case also fails every later check, so the order is what decides
// the answer, not the case's only fault.
func TestVerifyTable(t *testing.T) {
	origins := []string{"https://shop.example.com"}
	foreignCORS := CanonicalCORS([]CORSRule{{AllowedMethods: []string{"GET"}, AllowedOrigins: []string{"*"}}})
	foreignLifecycle := CanonicalLifecycle([]LifecycleRule{{ID: "expire", Status: "Enabled", Other: []string{"expiration"}}})
	allBad := func(f Facts) Facts {
		f.Encryption, f.Versioning, f.HasPolicy = "aws:kms", "Enabled", true
		f.CORS, f.Lifecycle = foreignCORS, foreignLifecycle
		return f
	}

	for _, tc := range []struct {
		name  string
		facts Facts
		want  Want
		check string
	}{
		{"passes", goodFacts(), goodWant(), ""},
		{"passes-with-our-uploads", func() Facts {
			f := goodFacts()
			f.CORS, f.Lifecycle = UploadsCORS(origins), UploadsLifecycle()
			return f
		}(), withUploads(goodWant(), origins), ""},
		{"name-adopted", allBad(goodFacts()), func() Want { w := goodWant(); w.Bucket = "shop-uploads"; return w }(), CheckName},
		{"name-unset", goodFacts(), func() Want { w := goodWant(); w.MintedName = ""; return w }(), CheckName},
		{"owner-foreign", func() Facts { f := allBad(goodFacts()); f.Owner = "999999999999"; return f }(), goodWant(), CheckOwner},
		{"owner-unknown", func() Facts { f := allBad(goodFacts()); f.Owner = ""; return f }(), goodWant(), CheckOwner},
		{"owner-unset-account", func() Facts { f := goodFacts(); f.Owner = ""; return f }(), func() Want { w := goodWant(); w.Account = ""; return w }(), CheckOwner},
		{"region", func() Facts { f := allBad(goodFacts()); f.Region = "us-east-1"; return f }(), goodWant(), CheckRegion},
		{"region-unset", func() Facts { f := goodFacts(); f.Region = ""; return f }(), func() Want { w := goodWant(); w.Region = ""; return w }(), CheckRegion},
		{"encryption-kms", allBad(goodFacts()), goodWant(), CheckEncryption},
		{"encryption-none", func() Facts { f := goodFacts(); f.Encryption = ""; return f }(), goodWant(), CheckEncryption},
		{"versioning-enabled", func() Facts { f := allBad(goodFacts()); f.Encryption = "AES256"; return f }(), goodWant(), CheckVersioning},
		{"versioning-suspended", func() Facts { f := goodFacts(); f.Versioning = "Suspended"; f.HasPolicy = true; return f }(), goodWant(), CheckVersioning},
		{"policy", func() Facts {
			f := goodFacts()
			f.HasPolicy, f.CORS, f.Lifecycle = true, foreignCORS, foreignLifecycle
			return f
		}(), goodWant(), CheckPolicy},
		{"lifecycle-foreign", func() Facts { f := goodFacts(); f.CORS, f.Lifecycle = foreignCORS, foreignLifecycle; return f }(), goodWant(), CheckLifecycle},
		// Our own rule, but nothing recorded says we wrote it: someone else
		// may have, and its CORS twin could carry any origin.
		{"lifecycle-ours-unrecorded", func() Facts { f := goodFacts(); f.Lifecycle = UploadsLifecycle(); return f }(), goodWant(), CheckLifecycle},
		{"lifecycle-other-than-recorded", func() Facts { f := goodFacts(); f.Lifecycle = foreignLifecycle; return f }(),
			withUploads(goodWant(), origins), CheckLifecycle},
		{"cors-foreign", func() Facts { f := goodFacts(); f.CORS = foreignCORS; return f }(), goodWant(), CheckCORS},
		{"cors-other-origins-than-recorded", func() Facts {
			f := goodFacts()
			f.CORS, f.Lifecycle = UploadsCORS([]string{"https://evil.example.net"}), UploadsLifecycle()
			return f
		}(), withUploads(goodWant(), origins), CheckCORS},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Verify(tc.facts, tc.want); got != tc.check {
				t.Fatalf("Verify = %q, want %q", got, tc.check)
			}
		})
	}
}

func TestChecksAreVerifysOrder(t *testing.T) {
	want := []string{"name", "owner", "region", "encryption", "versioning", "policy", "lifecycle", "cors"}
	if len(Checks) != len(want) {
		t.Fatalf("Checks = %v", Checks)
	}
	for i := range want {
		if Checks[i] != want[i] {
			t.Fatalf("Checks = %v, want %v", Checks, want)
		}
	}
}

// Origin order does not change the bytes, and the bytes are the rule the
// spec states, exactly.
func TestUploadsCORSIsCanonical(t *testing.T) {
	a := UploadsCORS([]string{"https://shop.example.com", "http://localhost:3000", "https://admin.shop.example.com"})
	b := UploadsCORS([]string{"https://admin.shop.example.com", "https://shop.example.com", "http://localhost:3000"})
	if !bytes.Equal(a, b) {
		t.Fatalf("origin order changed the bytes:\n%s\n%s", a, b)
	}
	want := `[{"allowed_headers":["*"],"allowed_methods":["GET","HEAD","PUT"],"allowed_origins":["http://localhost:3000","https://admin.shop.example.com","https://shop.example.com"],"expose_headers":["ETag"],"max_age_seconds":3600}]`
	if string(a) != want {
		t.Fatalf("UploadsCORS =\n%s\nwant\n%s", a, want)
	}
	// A backend reporting the methods in another order still canonicalises
	// to the same bytes.
	shuffled := UploadsCORSRules([]string{"https://shop.example.com"})
	shuffled[0].AllowedMethods = []string{"PUT", "GET", "HEAD"}
	if !bytes.Equal(CanonicalCORS(shuffled), UploadsCORS([]string{"https://shop.example.com"})) {
		t.Fatal("method order changed the canonical bytes")
	}
	if CanonicalCORS(nil) != nil || CanonicalLifecycle(nil) != nil {
		t.Fatal("no rules must canonicalise to nil")
	}
}

func TestUploadsLifecycleIsTheOneRule(t *testing.T) {
	want := `[{"id":"carlos-abort-multipart","prefix":"","status":"Enabled","abort_incomplete_multipart_upload_days":1}]`
	if got := string(UploadsLifecycle()); got != want {
		t.Fatalf("UploadsLifecycle =\n%s\nwant\n%s", got, want)
	}
	// The same rule plus any setting it does not model is different bytes.
	extra := UploadsLifecycleRules()
	extra[0].Other = []string{"expiration"}
	if bytes.Equal(CanonicalLifecycle(extra), UploadsLifecycle()) {
		t.Fatal("a rule with an expiration canonicalised to the platform's own")
	}
}

func TestHashIsHexSHA256(t *testing.T) {
	if got := Hash([]byte("abc")); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("Hash(abc) = %s", got)
	}
}

func TestFakeUploadsRoundTrip(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	f.Facts[testBucket] = goodFacts()
	origins := []string{"https://shop.example.com"}
	if err := f.PutUploads(ctx, testBucket, origins); err != nil {
		t.Fatal(err)
	}
	got, err := f.Inspect(ctx, testBucket)
	if err != nil {
		t.Fatal(err)
	}
	if Hash(got.CORS) != Hash(UploadsCORS(origins)) || Hash(got.Lifecycle) != Hash(UploadsLifecycle()) {
		t.Fatalf("after PutUploads: %+v", got)
	}
	if c := Verify(got, withUploads(goodWant(), origins)); c != "" {
		t.Fatalf("Verify after our own uploads = %q", c)
	}
	if err := f.DeleteUploads(ctx, testBucket); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Inspect(ctx, testBucket); got.CORS != nil || got.Lifecycle != nil {
		t.Fatalf("after DeleteUploads: %+v", got)
	}
	if _, err := f.Inspect(ctx, "absent"); err == nil {
		t.Fatal("Inspect of an absent bucket answered")
	}
	boom := errors.New("injected")
	f.Fail["Inspect"] = boom
	if _, err := f.Inspect(ctx, testBucket); !errors.Is(err, boom) {
		t.Fatalf("Fail: %v", err)
	}
	if _, err := f.Inspect(ctx, testBucket); err != nil {
		t.Fatalf("Fail is one-shot: %v", err)
	}
	if n := f.CallCount("Inspect"); n != 5 {
		t.Fatalf("Inspect calls = %d, want 5", n)
	}
}

// Fix round 1, controller ruling: storecfg is stdlib-only, so it links no
// cloud SDK on any platform the core builds for (provider-neutral core).
// Checked on the link graph, not the import lines: importing a package that
// itself imports the SDK (objstore does) links it just the same.
func TestStorecfgLinksNoCloudSDK(t *testing.T) {
	//lint:ignore SA1019 the go command that built this test (go test also puts it first on PATH, the fallback); go env GOROOT would need a go to ask
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if _, err := os.Stat(gobin); err != nil {
		if gobin, err = exec.LookPath("go"); err != nil {
			t.Skip("no go toolchain to list dependencies with")
		}
	}
	for _, arch := range []string{"amd64", "arm64"} {
		cmd := exec.Command(gobin, "list", "-deps", "-f", "{{.ImportPath}} {{.Standard}}", ".")
		cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list (%s): %v\n%s", arch, err, out)
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			path, std, _ := strings.Cut(line, " ")
			if strings.HasPrefix(path, "github.com/aws/") {
				t.Errorf("linux/%s: storecfg links %s", arch, path)
			}
			if std != "true" && path != "github.com/carlosframework/platform/internal/storecfg" {
				t.Errorf("linux/%s: storecfg links non-standard package %s", arch, path)
			}
		}
	}
}

// ---- the incarnation tag (amendment A3) ------------------------------------

const incA = "0123456789abcdef0123456789abcdef"
const incB = "fedcba9876543210fedcba9876543210"

func TestNewIncarnationShape(t *testing.T) {
	a, err := NewIncarnation()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewIncarnation()
	if !ValidIncarnation(a) || !ValidIncarnation(b) || a == b {
		t.Fatalf("NewIncarnation = %q, %q", a, b)
	}
	for _, bad := range []string{"", "0123", incA + "0", "0123456789ABCDEF0123456789ABCDEF", "0123456789abcdef0123456789abcdeg"} {
		if ValidIncarnation(bad) {
			t.Errorf("ValidIncarnation(%q) = true", bad)
		}
	}
}

// PutBucketTagging replaces the whole set, so the write keeps every tag the
// platform does not own and replaces only its own.
func TestWriteIncarnationKeepsOtherTags(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	f.Facts[testBucket] = goodFacts()
	f.Tags[testBucket] = map[string]string{"cost-centre": "shop", "team": "web", IncarnationTag: incA}
	if err := WriteIncarnation(ctx, f, testBucket, incB); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"cost-centre": "shop", "team": "web", IncarnationTag: incB}
	if got := f.Tags[testBucket]; len(got) != len(want) || got["cost-centre"] != "shop" || got["team"] != "web" || got[IncarnationTag] != incB {
		t.Fatalf("tags = %v, want %v", got, want)
	}
	if got, err := ReadIncarnation(ctx, f, testBucket); err != nil || got != incB {
		t.Fatalf("ReadIncarnation = %q, %v", got, err)
	}
}

// A bucket whose tags cannot be read is never written: writing blind would
// strip whatever it carries.
func TestWriteIncarnationFailsClosedOnUnreadableTags(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	f.Facts[testBucket] = goodFacts()
	f.Tags[testBucket] = map[string]string{"cost-centre": "shop"}
	f.Fail["BucketTags"] = errors.New("injected: access denied")
	if err := WriteIncarnation(ctx, f, testBucket, incA); err == nil {
		t.Fatal("WriteIncarnation over unreadable tags answered nil")
	}
	if n := f.CallCount("PutBucketTags"); n != 0 {
		t.Fatalf("PutBucketTags called %d times over unreadable tags", n)
	}
	if f.Tags[testBucket]["cost-centre"] != "shop" {
		t.Fatalf("tags = %v", f.Tags[testBucket])
	}
	// The same for a backend that has no bucket tags at all.
	f.Fail["BucketTags"] = ErrTagsUnsupported
	if err := WriteIncarnation(ctx, f, testBucket, incA); !errors.Is(err, ErrTagsUnsupported) {
		t.Fatalf("unsupported backend: %v", err)
	}
	f.Fail["BucketTags"] = ErrTagsUnsupported
	if _, err := ReadIncarnation(ctx, f, testBucket); !errors.Is(err, ErrTagsUnsupported) {
		t.Fatalf("ReadIncarnation on an unsupported backend: %v", err)
	}
}

// S3 holds at most 50 tags. A bucket with 50 of its own has no room, and
// the write refuses rather than dropping one; replacing our own tag on a
// full bucket is fine.
func TestWriteIncarnationRespectsTheTagLimit(t *testing.T) {
	ctx := context.Background()
	f := NewFake()
	f.Facts[testBucket] = goodFacts()
	full := map[string]string{}
	for i := 0; i < MaxBucketTags; i++ {
		full[fmt.Sprintf("k%02d", i)] = "v"
	}
	f.Tags[testBucket] = full
	if err := WriteIncarnation(ctx, f, testBucket, incA); err == nil {
		t.Fatal("a full bucket took another tag")
	}
	if n := f.CallCount("PutBucketTags"); n != 0 {
		t.Fatalf("PutBucketTags called %d times on a full bucket", n)
	}
	delete(full, "k00")
	full[IncarnationTag] = incA
	f.Tags[testBucket] = full
	if err := WriteIncarnation(ctx, f, testBucket, incB); err != nil {
		t.Fatalf("replacing our own tag on a full bucket: %v", err)
	}
	if err := WriteIncarnation(ctx, f, testBucket, "not-hex"); err == nil {
		t.Fatal("a malformed incarnation was written")
	}
}

func TestReadIncarnationUntagged(t *testing.T) {
	f := NewFake()
	f.Facts[testBucket] = goodFacts()
	if got, err := ReadIncarnation(context.Background(), f, testBucket); err != nil || got != "" {
		t.Fatalf("untagged bucket: %q, %v", got, err)
	}
	if _, err := ReadIncarnation(context.Background(), f, "absent"); err == nil {
		t.Fatal("an absent bucket read as untagged")
	}
}
