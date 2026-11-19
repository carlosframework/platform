package activator

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
)

// A manifest well past the release record's own read cap (64 KiB) still
// keeps: the record stays small, the manifest is kept in a file of its
// own beside it, and the kept wake continues from it with no read: GET
// and PUT on the lock, nothing else.
func TestLargeManifestReleaseThenKeep(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	files := map[string]string{}
	for i := 0; i < 600; i++ {
		files[fmt.Sprintf("upload-%04d-%s.txt", i, strings.Repeat("x", 40))] = fmt.Sprint(i)
	}
	writeFiles(t, s.b, s.rt, files)
	s.stopForTest(e)
	if v := s.lockView(t); !s.stoppedFor(e) || v.Lock.Release == nil || !v.Lock.Release.Clean {
		t.Fatalf("want a clean release: %+v", v.Lock.Release)
	}
	p := s.b.pathsFor(s.rt)
	base, err := readFilesBaseline(p)
	if err != nil || !base.Found || len(base.Body) <= maxRecordBytes {
		t.Fatalf("the kept manifest is %d bytes (%v); the test needs one over %d", len(base.Body), err, maxRecordBytes)
	}
	if fi, err := os.Stat(recordPath(p, s.rt.Host)); err != nil || fi.Size() > maxRecordBytes {
		t.Fatalf("the release record: %v, %v", fi, err)
	}
	lock := s.lockKey()
	n := len(s.fx.Requests())
	if _, err := s.wakeForTest(context.Background()); err != nil {
		t.Fatal(err)
	}
	reqs := s.wakePathRequests(s.fx.Requests()[n:])
	// The lock's GET and PUT, and head.json's one GET (none there: the
	// switch is off, region HA storage generations §9).
	if restoreCalls(s.b) != 0 || strings.Join(reqs, ",") != "GET "+lock+",PUT "+lock+",GET "+s.headKey() {
		t.Fatalf("a kept wake with a large manifest made %v (%d restores)", reqs, restoreCalls(s.b))
	}
}
