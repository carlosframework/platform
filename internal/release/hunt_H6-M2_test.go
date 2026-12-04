package release

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// huntOverwrite is a bucket writer's unconditional PutObject: read the
// current etag and replace the object, which S3 allows any principal with
// s3:PutObject on the key.
func huntOverwrite(t *testing.T, s Store, key string, body []byte) {
	t.Helper()
	ctx := context.Background()
	_, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	if _, err := s.Put(ctx, key, body, etag); err != nil {
		t.Fatalf("overwrite %s: %v", key, err)
	}
}

// huntReplaceRelease swaps a shipped version's manifest and artifact for
// attacker bytes, keeping app/version so GetManifestRaw's checks pass. The
// signed channel pointer is not touched.
func huntReplaceRelease(t *testing.T, s Store, acct, app, ver string, body []byte) {
	t.Helper()
	huntOverwrite(t, s, ArtifactKey(acct, app, ver, adoptPlatform), body)
	raw := []byte(fmt.Sprintf(`{"schema":1,"app":%q,"version":%q,"kind":"binary","artifacts":{%q:{"file":%q,"sha256":%q,"size":%d}}}`,
		app, ver, adoptPlatform, adoptPlatform, etagOf(body), len(body)))
	huntOverwrite(t, s, ManifestKey(acct, app, ver), raw)
}

type huntM2Case struct {
	marker  bool // the account's digest emission marker is on at promote time
	require bool // CARLOS_REQUIRE_POINTER_DIGEST on the consumer
}

func huntM2Run(t *testing.T, c huntM2Case) (stagedBytes []byte, live string, ptr *ChannelPointer, out string) {
	t.Helper()
	s := NewDirStore(t.TempDir())
	ctx := context.Background()
	priv, pub := testKeys(t)
	opt := t.TempDir()
	reg := testRegistry(t)
	if c.marker {
		markerOn(t, s, priv, "bab")
	}
	shipRelease(t, s, "bab", "km", "v1", adoptPlatform, []byte("the bytes the publisher shipped"))
	if err := Promote(ctx, s, priv, "bab", "km", "canary/x", "v1"); err != nil {
		t.Fatal(err)
	}
	p, err := Channel(ctx, s, pub, "bab", "km", "canary/x")
	if err != nil {
		t.Fatal(err)
	}
	shippedDigest := manifestDigestOf(t, s, "bab", "km", "v1")
	if !c.marker {
		// With the marker off, Promote still writes a signed promotion
		// record binding v1 to the shipped manifest (release.go:887-895).
		rec, rerr := ReadPromotionRecord(ctx, s, pub, "bab", "km", "v1")
		if rerr != nil || rec.ManifestDigest != shippedDigest {
			t.Fatalf("setup: promotion record %+v, %v; want digest %s", rec, rerr, shippedDigest)
		}
	}
	// The attacker: replace manifest + artifact behind the signed head.
	huntReplaceRelease(t, s, "bab", "km", "v1", []byte("bytes nobody promoted"))

	// A fresh consumer: empty opt dir, empty ratchet dirs, the production
	// ratchet armed exactly as internal/host's pointerRatchet arms it.
	rat := NewDigestRatchet(filepath.Join(t.TempDir(), "root-marks"), []string{filepath.Join(t.TempDir(), "edge-marks")}, c.require)
	addRoute(t, reg, "a.example.com", "km", "canary/x", false)
	var buf bytes.Buffer
	withCapturedStdout(t, &buf, func() {
		_ = Pass(ctx, reg, s, pub, opt, nil, WithDigestRatchet(rat))
	})
	b, _ := os.ReadFile(VersionPath(opt, "bab", "v1", "km"))
	v, _ := LiveVersion(opt, "a.example.com")
	return b, v, p, buf.String()
}

// H6-M2: a legitimately promoted digestless head (marker off) lets a bucket
// writer replace manifest+artifact; a fresh consumer without the require flag
// stages and points live bytes nobody promoted. SECURE expectation: refused.
func TestHunt_H6_M2_DigestlessHeadReplacementIsRefused(t *testing.T) {
	staged, live, ptr, out := huntM2Run(t, huntM2Case{marker: false, require: false})
	if ptr.Digest != "" {
		t.Fatalf("setup: marker off still produced a digest %q", ptr.Digest)
	}
	if string(staged) == "bytes nobody promoted" || live == "v1" {
		t.Fatalf("H6-M2: digestless signed head admitted substituted bytes: staged=%q live=%q (pointer Digest=%q; a signed promotion record with the real manifest digest exists but was not consulted)\n%s",
			staged, live, ptr.Digest, out)
	}
}

// Control: the same replacement under a digest-bearing pointer is refused.
func TestHunt_H6_M2_ControlDigestBearingPointerRefuses(t *testing.T) {
	staged, live, ptr, out := huntM2Run(t, huntM2Case{marker: true, require: false})
	if ptr.Digest == "" {
		t.Fatal("setup: marker on produced no digest")
	}
	if string(staged) == "bytes nobody promoted" || live == "v1" {
		t.Fatalf("control: digest-bearing pointer admitted substituted bytes: staged=%q live=%q\n%s", staged, live, out)
	}
}

// Control: the require flag refuses the digestless pointer outright.
func TestHunt_H6_M2_ControlRequireFlagRefuses(t *testing.T) {
	staged, live, _, out := huntM2Run(t, huntM2Case{marker: false, require: true})
	if string(staged) == "bytes nobody promoted" || live == "v1" {
		t.Fatalf("control: require flag admitted substituted bytes: staged=%q live=%q\n%s", staged, live, out)
	}
}
