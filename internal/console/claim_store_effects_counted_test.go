package console

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3fake"
)

// A claim create's store walk reads through claimEffectStore. It passes
// the data boundary's page counts through, so a create's timing line counts
// a listing of more than one S3 page as its pages (#1653 Step 0).
func TestClaimEffectStoreCountsEveryListPage(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ts := httptest.NewServer(s3fake.New(release.NewDirStore(root)))
	t.Cleanup(ts.Close)
	data := &release.S3Store{Bucket: "carlos-pages", Client: awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider("x", "y", ""),
		BaseEndpoint:               aws.String(ts.URL),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})}
	for i := 0; i < 1001; i++ {
		p := filepath.Join(root, "apps", "acc", fmt.Sprintf("app%04d", i), "stores", "e.json")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var s release.Store = claimEffectStore{data: data}
	keys, pages, err := s.(release.CountedLister).ListWithCount(t.Context(), "apps/acc/")
	if err != nil || len(keys) != 1001 || pages != 2 {
		t.Fatalf("listing = %d keys, %d pages, %v; want 1001 on 2 pages", len(keys), pages, err)
	}
	dirs, pages, err := s.(release.CountedDirLister).ListDirsWithCount(t.Context(), "apps/acc/")
	if err != nil || len(dirs) != 1001 || pages != 2 {
		t.Fatalf("directory listing = %d dirs, %d pages, %v; want 1001 on 2 pages", len(dirs), pages, err)
	}
}
