package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

// credentialsFixture is a console whose app titogo has a granted store, with
// write credentials switched on and the doors in phase 2 unless a test says
// otherwise.
type credentialsFixture struct {
	*consoleFixture
	t     *testing.T
	prov  *objstore.MemProvisioner
	token string
}

func newCredentials(t *testing.T, code string) *credentialsFixture {
	t.Helper()
	fx, prov, _, token := grantedMediaStore(t, code)
	fx.srv.cfg.StoreDeployment.WriteCredentials = true
	setWriteCredentialsPhase(t, 2)
	return &credentialsFixture{consoleFixture: fx, t: t, prov: prov, token: token}
}

type credentialsReply struct {
	status int
	raw    string
	header http.Header
	ans    writeCredentialAnswer
	err    struct{ Error, Code string }
}

func (c *credentialsFixture) post(path, body string) credentialsReply {
	c.t.Helper()
	status, hdr, raw := rawReq(c.t, http.MethodPost, storeURL(c.consoleFixture, "titogo")+path, c.token, body)
	r := credentialsReply{status: status, raw: raw, header: hdr}
	if status == http.StatusOK && path == "/credentials" {
		if err := json.Unmarshal([]byte(raw), &r.ans); err != nil {
			c.t.Fatalf("answer %q: %v", raw, err)
		}
	} else {
		_ = json.Unmarshal([]byte(raw), &r.err)
	}
	return r
}

func (c *credentialsFixture) mint(prefix string, ttl int) credentialsReply {
	c.t.Helper()
	b, _ := json.Marshal(map[string]any{"access": "write", "prefix": prefix, "ttl_seconds": ttl})
	return c.post("/credentials", string(b))
}

func TestStoreCredentialsMint(t *testing.T) {
	c := newCredentials(t, "code-wc-mint")
	r := c.mint("recordings/", 4*3600)
	if r.status != http.StatusOK {
		t.Fatalf("mint: %d %s", r.status, r.raw)
	}
	bucket := mediaMintedName(c.consoleFixture)
	a := r.ans
	if a.AccessKey == "" || a.Secret == "" || a.SessionToken == "" || a.Bucket != bucket || a.Region != "eu-west-1" ||
		a.Prefix != "recordings/" || a.ExpiresAt.IsZero() {
		t.Fatalf("answer = %+v", a)
	}
	if got := r.header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	// The field names LiveKit's S3Upload takes.
	for _, k := range []string{`"access_key"`, `"secret"`, `"session_token"`, `"region"`, `"bucket"`, `"prefix"`, `"expires_at"`} {
		if !strings.Contains(r.raw, k) {
			t.Fatalf("answer has no %s: %s", k, r.raw)
		}
	}
	if len(c.prov.Sessions) != 1 || c.prov.Sessions[0].User != objstore.WriterName(objstore.UserNameIn(c.sqid, "titogo", "")) {
		t.Fatalf("sessions = %+v", c.prov.Sessions)
	}
	// The audit row names the scope and never the secret.
	auditedBy(t, c.consoleFixture, "titogo", "store-credential-mint", "alice@keymail.dev", "recordings/")
	events, err := c.st.Events(OpsAccountID, "titogo", 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if strings.Contains(e.Detail, a.Secret) || strings.Contains(e.Detail, a.SessionToken) {
			t.Fatalf("audit row carries a credential: %+v", e)
		}
	}
}

func TestStoreCredentialsRevoke(t *testing.T) {
	c := newCredentials(t, "code-wc-revoke")
	if r := c.post("/credentials/revoke", ""); r.status != http.StatusConflict || r.err.Code != "no_write_credentials" {
		t.Fatalf("revoke before a mint: %d %s", r.status, r.raw)
	}
	if r := c.mint("recordings/", 3600); r.status != http.StatusOK {
		t.Fatalf("mint: %d %s", r.status, r.raw)
	}
	r := c.post("/credentials/revoke", "")
	if r.status != http.StatusOK || !strings.Contains(r.raw, `"revoked_before"`) {
		t.Fatalf("revoke: %d %s", r.status, r.raw)
	}
	// A mint straight after is refused while the revocation settles.
	if r := c.mint("recordings/", 3600); r.status != http.StatusConflict || r.err.Code != "revocation_settling" || r.header.Get("Retry-After") == "" {
		t.Fatalf("mint after revoke: %d %s %v", r.status, r.raw, r.header)
	}
}

func TestStoreCredentialsRefusals(t *testing.T) {
	t.Run("phase 1", func(t *testing.T) {
		c := newCredentials(t, "code-wc-phase")
		setWriteCredentialsPhase(t, writeCredentialsReleasedPhase)
		for _, path := range []string{"/credentials", "/credentials/revoke"} {
			if r := c.post(path, `{"access":"write","prefix":"recordings/","ttl_seconds":3600}`); r.status != http.StatusServiceUnavailable || r.err.Code != "write_credentials_not_released" {
				t.Fatalf("%s in phase 1: %d %s", path, r.status, r.raw)
			}
		}
		if len(c.prov.Sessions) != 0 || c.prov.WriterWrites != 0 {
			t.Fatal("a phase 1 console minted")
		}
		if _, _, err := c.srv.cfg.Releases.Get(context.Background(), release.ConsoleStoreWritersFloorKey); err == nil {
			t.Fatal("a phase 1 console wrote the console floor")
		}
	})
	t.Run("not configured", func(t *testing.T) {
		c := newCredentials(t, "code-wc-off")
		c.srv.cfg.StoreDeployment.WriteCredentials = false
		if r := c.mint("recordings/", 3600); r.status != http.StatusServiceUnavailable || r.err.Code != "write_credentials_not_configured" {
			t.Fatalf("mint switched off: %d %s", r.status, r.raw)
		}
	})
	t.Run("body", func(t *testing.T) {
		c := newCredentials(t, "code-wc-body")
		for _, tc := range []struct{ body, code string }{
			{`{"access":"read","prefix":"recordings/","ttl_seconds":3600}`, "bad_access"},
			{`{"access":"write","prefix":"derived/","ttl_seconds":3600}`, "bad_prefix"},
			{`{"access":"write","prefix":"rec*/","ttl_seconds":3600}`, "bad_prefix"},
			{`{"access":"write","prefix":"recordings/","ttl_seconds":60}`, "bad_ttl"},
			{`{"access":"write","prefix":"recordings/","ttl_seconds":172800}`, "bad_ttl"},
		} {
			if r := c.post("/credentials", tc.body); r.status != http.StatusBadRequest || r.err.Code != tc.code {
				t.Fatalf("%s: %d %s, want %s", tc.body, r.status, r.raw, tc.code)
			}
		}
		if r := c.post("/credentials", `{"access":"write","prefix":"recordings/","ttl_seconds":3600,"extra":1}`); r.status != http.StatusBadRequest {
			t.Fatalf("unknown field: %d %s", r.status, r.raw)
		}
		if len(c.prov.Sessions) != 0 {
			t.Fatal("a refused body minted")
		}
	})
	t.Run("no store", func(t *testing.T) {
		fx, prov, _, token := mediaStoreFixture(t, "code-wc-nostore")
		fx.srv.cfg.StoreDeployment.WriteCredentials = true
		setWriteCredentialsPhase(t, 2)
		c := &credentialsFixture{consoleFixture: fx, t: t, prov: prov, token: token}
		if r := c.mint("recordings/", 3600); r.status != http.StatusConflict || r.err.Code != "no_store" {
			t.Fatalf("mint with no store: %d %s", r.status, r.raw)
		}
	})
	t.Run("endpoint store", func(t *testing.T) {
		c := newCredentials(t, "code-wc-endpoint")
		ctx := context.Background()
		rec, etag, _ := objstore.GetIn(ctx, c.srv.cfg.Releases, c.sqid, "titogo", "")
		rec.Provisioned.Endpoint = "https://s3.example.com"
		if _, err := objstore.PutIn(ctx, c.srv.cfg.Releases, c.sqid, "titogo", "", rec, etag); err != nil {
			t.Fatal(err)
		}
		if r := c.mint("recordings/", 3600); r.status != http.StatusConflict || r.err.Code != "write_credentials_unsupported" {
			t.Fatalf("mint on an S3-compatible store: %d %s", r.status, r.raw)
		}
	})
	t.Run("host claim", func(t *testing.T) {
		c := newCredentials(t, "code-wc-claim")
		c.srv.cfg.HostClaim = true
		if r := c.mint("recordings/", 3600); r.status != http.StatusServiceUnavailable || r.err.Code != "claims_console" {
			t.Fatalf("mint on a host-claim console: %d %s", r.status, r.raw)
		}
	})
}

// The secret and token never reach the console's log, whatever happens.
func TestStoreCredentialsNeverLogTheSecret(t *testing.T) {
	c := newCredentials(t, "code-wc-log")
	logs := captureLog(t)
	r := c.mint("recordings/", 3600)
	if r.status != http.StatusOK {
		t.Fatalf("mint: %d %s", r.status, r.raw)
	}
	_ = c.post("/credentials/revoke", "")
	if out := logs.String(); strings.Contains(out, r.ans.Secret) || strings.Contains(out, r.ans.SessionToken) {
		t.Fatalf("console log carries a credential: %s", out)
	}
}

// setWriteCredentialsPhase opens or shuts the doors for one test. Callers
// must not be parallel.
func setWriteCredentialsPhase(t *testing.T, phase int) {
	t.Helper()
	prev := writeCredentialsPhase
	writeCredentialsPhase = phase
	t.Cleanup(func() { writeCredentialsPhase = prev })
}
