package release

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
)

// NewS3StoreFromConfig builds the store over a caller's config with the
// same client options as every other store (newS3Client): it honours
// CARLOS_S3_ENDPOINT through s3compat, reads by key, and folds a missing
// key into os.ErrNotExist exactly as NewS3Store's store does.
func TestNewS3StoreFromConfig(t *testing.T) {
	var gets atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		if r.Method != http.MethodGet {
			http.Error(w, "no", http.StatusMethodNotAllowed)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/b/present.json") {
			w.Header().Set("ETag", `"e1"`)
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `<Error><Code>NoSuchKey</Code><Message>no</Message></Error>`)
	}))
	defer srv.Close()
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	cfg := aws.Config{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("AKID", "SECRET", "")}
	s := NewS3StoreFromConfig(cfg, "b")
	body, etag, err := s.Get(context.Background(), "present.json")
	if err != nil || string(body) != `{"ok":true}` || etag != `"e1"` {
		t.Fatalf("Get = %q %q %v", body, etag, err)
	}
	if _, _, err := s.Get(context.Background(), "absent.json"); err == nil || !strings.Contains(err.Error(), "file does not exist") {
		t.Fatalf("missing key = %v, want os.ErrNotExist", err)
	}
	if gets.Load() != 2 {
		t.Fatalf("%d requests reached the endpoint, want 2", gets.Load())
	}
}
