package mailer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// The mailer never uses IMDS (design §5, decision 2; plan round 1 P2-3):
// its configs come from its static key with the two named regions, and
// building them, building the clients and retrieving credentials touch no
// metadata endpoint, even one the environment points at and leaves on.
func TestMailerNeverUsesIMDS(t *testing.T) {
	var hits atomic.Int32
	imds := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "no", http.StatusNotFound)
	}))
	defer imds.Close()
	t.Setenv("AWS_EC2_METADATA_SERVICE_ENDPOINT", imds.URL)
	t.Setenv("AWS_EC2_METADATA_DISABLED", "false")
	t.Setenv("AWS_REGION", "ap-south-1")
	t.Setenv("AWS_DEFAULT_REGION", "ap-south-1")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDFROMENV")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "envsecret")
	ctx := context.Background()
	k := Key{ID: "AKIDMAILER", Secret: "mailersecret"}

	sesCfg, s3Cfg, err := awsConfigs(ctx, k, "eu-west-1", "us-east-1")
	if err != nil {
		t.Fatal(err)
	}
	if sesCfg.Region != "eu-west-1" || s3Cfg.Region != "us-east-1" {
		t.Fatalf("regions %q and %q, want eu-west-1 and us-east-1", sesCfg.Region, s3Cfg.Region)
	}
	for _, cfg := range []struct {
		name string
		get  func() (string, error)
	}{
		{"ses", func() (string, error) { c, err := sesCfg.Credentials.Retrieve(ctx); return c.AccessKeyID, err }},
		{"s3", func() (string, error) { c, err := s3Cfg.Credentials.Retrieve(ctx); return c.AccessKeyID, err }},
	} {
		id, err := cfg.get()
		if err != nil || id != "AKIDMAILER" {
			t.Fatalf("%s credentials: %q %v, want the mailer's static key, never the environment's", cfg.name, id, err)
		}
	}
	ses, store, err := AWSClients("eu-west-1", "us-east-1", "bucket")(ctx, k)
	if err != nil || ses == nil || store == nil {
		t.Fatalf("AWSClients: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("the metadata endpoint was called %d times", hits.Load())
	}

	// A profile in the environment is refused, not followed.
	t.Setenv("AWS_PROFILE", "someone")
	if _, _, err := AWSClients("eu-west-1", "us-east-1", "bucket")(ctx, k); err == nil {
		t.Fatal("AWS_PROFILE was followed")
	}
}
