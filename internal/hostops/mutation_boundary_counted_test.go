package hostops

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3fake"
)

// #1653 Step 0 counts list pages through the store a console's walk holds,
// which on a claim console is this boundary over the S3 store. The boundary
// forwards the counted listings, so a listing of more than one S3 page is
// counted as its pages, not as one.

// writeRaw puts body at key under root as a file: the S3 fake serves a
// DirStore's root, and a thousand synced Puts would be most of the test.
func writeRaw(t *testing.T, root, key, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMutationBoundaryCountsEveryListPage(t *testing.T) {
	root := t.TempDir()
	ts := httptest.NewServer(s3fake.New(release.NewDirStore(root)))
	t.Cleanup(ts.Close)
	s3 := &release.S3Store{Bucket: "carlos-pages", Client: awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider("x", "y", ""),
		BaseEndpoint:               aws.String(ts.URL),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})}
	// 1,005 environment stores of one app (a store listing of two pages),
	// and 1,001 apps in one account (a directory listing of two pages).
	for e := 0; e < 1005; e++ {
		env := fmt.Sprintf("e%04d", e)
		writeRaw(t, root, objstore.KeyIn("acc", "site", env), fmt.Sprintf(`{"schema":1,"app":"site","environment":%q}`, env))
	}
	for a := 0; a < 1000; a++ {
		writeRaw(t, root, release.AppPrefix("acc", fmt.Sprintf("app%04d", a))+"config.json", "{}")
	}
	boundary, err := NewMutationBoundary(true, s3, func(context.Context, MutationTarget) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	keys, pages, err := boundary.(release.CountedLister).ListWithCount(ctx, objstore.StoresPrefix("acc", "site"))
	if err != nil || len(keys) != 1005 || pages != 2 {
		t.Fatalf("store listing through the boundary = %d keys, %d pages, %v; want 1005 keys on 2 pages", len(keys), pages, err)
	}
	dirs, pages, err := boundary.(release.CountedDirLister).ListDirsWithCount(ctx, "apps/acc/")
	if err != nil || len(dirs) != 1001 || pages != 2 {
		t.Fatalf("directory listing through the boundary = %d dirs, %d pages, %v; want 1001 on 2 pages", len(dirs), pages, err)
	}
	// And as the create's ceiling reads it: the step carries both pages.
	tr := objstore.NewTrace(time.Now())
	end := tr.Step("ceiling")
	envs, err := objstore.StoreEnvironments(objstore.WithTrace(ctx, tr), boundary, "acc", "site")
	end()
	if err != nil || len(envs) != 1005 {
		t.Fatalf("StoreEnvironments through the boundary = %d, %v", len(envs), err)
	}
	if line := tr.Line(time.Now()); !strings.Contains(line, "(pages 2)") {
		t.Fatalf("ceiling through the boundary: %s, want its 2 pages", line)
	}
}
