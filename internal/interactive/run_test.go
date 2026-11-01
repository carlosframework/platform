package interactive

// The run relay's shared pieces (Task 16, ruling R7): the run grant's kind,
// its key and door, and the chunk frame.

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/runs"
)

const testRunID = "run_aaaaaaaaaaaaaaaaaaaaaaaaab"

func testRunGrant() Grant {
	g := testGrant()
	g.Kind, g.ID, g.Attach = KindRun, testRunID, RunAttachURL("https://console.example.com", testRunID)
	return g
}

// signRaw signs g as SignGrant does, without SignGrant's shape check, so
// the verifier's own refusal is what a test sees.
func signRaw(t *testing.T, priv ed25519.PrivateKey, g Grant) []byte {
	t.Helper()
	payload, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(payload)
	wire, err := json.Marshal(signedGrant{Payload: b64, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(grantDomain+b64)))})
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func TestRunGrantVerifiesByKind(t *testing.T) {
	pub, priv := testKey(t)
	g := testRunGrant()
	wire, err := SignGrant(priv, g)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := VerifyGrant(pub, wire, grantNow); err != nil || got != g {
		t.Fatalf("a run grant: %+v %v", got, err)
	}
	// A session grant with no kind (Task 2's) and with KindSession both
	// verify as sessions.
	for _, kind := range []string{"", KindSession} {
		s := testGrant()
		s.Kind = kind
		if _, err := VerifyGrant(pub, signRaw(t, priv, s), grantNow); err != nil {
			t.Errorf("a session grant of kind %q: %v", kind, err)
		}
	}
	tty := testGrant()
	for name, bad := range map[string]Grant{
		"a session id under kind run": func() Grant {
			b := testRunGrant()
			b.ID, b.Attach = tty.ID, RunAttachURL("https://console.example.com", tty.ID)
			return b
		}(),
		"a run id under kind session": func() Grant {
			b := testGrant()
			b.Kind, b.ID, b.Attach = KindSession, testRunID, AttachURL("https://console.example.com", testRunID)
			return b
		}(),
		"a run id with no kind": func() Grant {
			b := testGrant()
			b.ID, b.Attach = testRunID, AttachURL("https://console.example.com", testRunID)
			return b
		}(),
		"a run grant at the session door": func() Grant {
			b := testRunGrant()
			b.Attach = AttachURL("https://console.example.com", testRunID)
			return b
		}(),
		"a session grant at the run door": func() Grant {
			b := testGrant()
			b.Attach = RunAttachURL("https://console.example.com", b.ID)
			return b
		}(),
		"a run grant naming another run": func() Grant {
			b := testRunGrant()
			b.Attach = RunAttachURL("https://console.example.com", "run_aaaaaaaaaaaaaaaaaaaaaaaaac")
			return b
		}(),
		"an unknown kind": func() Grant {
			b := testRunGrant()
			b.Kind = "job"
			return b
		}(),
	} {
		if _, err := SignGrant(priv, bad); !errors.Is(err, ErrGrantShape) {
			t.Errorf("SignGrant, %s: %v, want ErrGrantShape", name, err)
		}
		if _, err := VerifyGrant(pub, signRaw(t, priv, bad), grantNow); !errors.Is(err, ErrGrantShape) {
			t.Errorf("VerifyGrant, %s: %v, want ErrGrantShape", name, err)
		}
	}
	// The kind is inside the signature: rewriting it breaks the signature.
	var w signedGrant
	if err := json.Unmarshal(wire, &w); err != nil {
		t.Fatal(err)
	}
	payload, _ := base64.StdEncoding.DecodeString(w.Payload)
	w.Payload = base64.StdEncoding.EncodeToString(bytes.Replace(payload, []byte(`"kind":"run"`), []byte(`"kind":"session"`), 1))
	forged, _ := json.Marshal(w)
	if _, err := VerifyGrant(pub, forged, grantNow); !errors.Is(err, ErrGrantSignature) {
		t.Errorf("a rewritten kind: %v, want ErrGrantSignature", err)
	}
}

func TestRunGrantKeyAndDoor(t *testing.T) {
	if got, want := RunGrantKey("bah", "shop", testRunID), runs.Prefix("bah", "shop", testRunID)+"grant.json"; got != want {
		t.Errorf("RunGrantKey = %q, want %q", got, want)
	}
	if got := RunAttachURL("https://console.example.com", testRunID); got != "https://console.example.com/api/box/runs/"+testRunID {
		t.Errorf("RunAttachURL = %q", got)
	}
	// The run door and the session door do not overlap.
	if strings.HasPrefix(RunAttachPathPrefix, AttachPathPrefix) || strings.HasPrefix(AttachPathPrefix, RunAttachPathPrefix) {
		t.Error("the run door and the session door share a prefix")
	}
}

func TestRunFramesChunk(t *testing.T) {
	full := bytes.Repeat([]byte{'x'}, runs.ChunkBytes)
	p := RunChunk(7, runs.StreamErr[0], full)
	if 1+len(p) != RunMaxFrame {
		t.Fatalf("a full chunk's frame is %d bytes, want RunMaxFrame %d", 1+len(p), RunMaxFrame)
	}
	seq, stream, body, err := ParseRunChunk(p)
	if err != nil || seq != 7 || stream != runs.StreamErr || !bytes.Equal(body, full) {
		t.Fatalf("ParseRunChunk = %d %q %d bytes %v", seq, stream, len(body), err)
	}
	ok := RunChunk(1, runs.StreamOut[0], []byte("a"))
	for name, bad := range map[string][]byte{
		"no body":          RunChunk(1, runs.StreamOut[0], nil),
		"a body too large": RunChunk(1, runs.StreamOut[0], append(full, 'y')),
		"seq 0":            RunChunk(0, runs.StreamOut[0], []byte("a")),
		"another stream":   RunChunk(1, 'x', []byte("a")),
		"a reserved byte":  func() []byte { b := bytes.Clone(ok); b[10] = 1; return b }(),
		"a short header":   ok[:RunChunkHeader-1],
	} {
		if _, _, _, err := ParseRunChunk(bad); !errors.Is(err, ErrBadRunChunk) {
			t.Errorf("%s: %v, want ErrBadRunChunk", name, err)
		}
	}
}
