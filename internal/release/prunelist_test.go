package release

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPruneListDirsRequestCount(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Query().Get("delimiter") != "/" || r.URL.Query().Get("prefix") != "apps/" {
			t.Errorf("query: %s", r.URL.RawQuery)
		}
		if r.URL.Query().Get("continuation-token") == "" {
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>next</NextContinuationToken><CommonPrefixes><Prefix>apps/bbb/</Prefix></CommonPrefixes></ListBucketResult>`)
		} else {
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated><CommonPrefixes><Prefix>apps/aaa/</Prefix></CommonPrefixes></ListBucketResult>`)
		}
	}))
	defer srv.Close()
	rgwEnv(t, srv.URL)
	st, err := NewS3Store(context.Background(), "bucket")
	if err != nil {
		t.Fatal(err)
	}
	dirs, n, err := st.ListDirsWithCount(context.Background(), "apps/")
	if err != nil || n != 2 || calls != 2 || fmt.Sprint(dirs) != "[apps/aaa/ apps/bbb/]" {
		t.Fatalf("dirs=%v requests=%d actual=%d err=%v", dirs, n, calls, err)
	}
	dirs, err = st.ListDirs(context.Background(), "apps/")
	if err != nil || calls != 4 || fmt.Sprint(dirs) != "[apps/aaa/ apps/bbb/]" {
		t.Fatalf("legacy listing: %v %d %v", dirs, calls, err)
	}
}
