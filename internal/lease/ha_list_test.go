package lease_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/locktest"
)

func TestListDepartureLocks(t *testing.T) {
	for _, failPage := range []int{0, 1, 2} {
		t.Run(fmt.Sprint(failPage), func(t *testing.T) {
			f := locktest.NewLockFixture(t)
			for i := range 1001 {
				f.PutLock(fmt.Sprintf("fleet/h-%04d.example.com", i), []byte("lock"))
			}
			for _, key := range []string{"fleet/h/files/0/lock.json", "fleet/h/lock.json.bak", "fleet/lock.json", "other/h/lock.json"} {
				f.PutObject(key, []byte("unrelated"))
			}
			for i := range 2000 {
				f.PutObject(fmt.Sprintf("fleet/h/files/%d", i), []byte("data"))
			}
			r, err := lease.NewLockReader(t.Context(), "eu-west-1")
			if err != nil {
				t.Fatal(err)
			}
			if failPage != 0 {
				f.FailNth("LIST", failPage, http.StatusForbidden)
			}
			keys, err := r.ListLocks(t.Context(), f.Bucket, "fleet")
			if failPage != 0 {
				if err == nil || keys != nil {
					t.Fatalf("partial listing escaped: keys=%d err=%v", len(keys), err)
				}
				return
			}
			if err != nil || len(keys) != 1002 {
				t.Fatalf("listing keys=%d err=%v", len(keys), err)
			}
			for i := range 1001 {
				if !keys[fmt.Sprintf("fleet/h-%04d.example.com", i)] {
					t.Fatal("missing lock", i)
				}
			}
			if !keys["fleet/h"] {
				t.Fatal("non-lock directory omitted")
			}
			if len(f.Requests()) != 2 {
				t.Fatal("pagination", f.Requests())
			}
		})
	}
}
