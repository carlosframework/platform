package release

import (
	"sync"

	"github.com/carlosframework/platform/internal/s3meter"
)

// The S3 operations a DirStore method stands for, named as the SDK names
// them, so a DirStore count reads like the process meter's (s3meter).
const (
	opGetObject     = "GetObject"
	opPutObject     = "PutObject"
	opListObjectsV2 = "ListObjectsV2"
	opDeleteObject  = "DeleteObject"
	opDeleteObjects = "DeleteObjects"
)

// listPageSize is the most keys one ListObjectsV2 page returns.
const listPageSize = 1000

// RequestCounter counts the S3 requests a DirStore stands in for, by
// operation and key class (s3meter.ClassOf, except that a flat listing of
// exactly apps/ is s3meter.ClassAppsFlat, as the meter counts it), so a
// test can say what a pass would cost against the real bucket. Each DirStore call that would be one S3 request counts
// once; a listing counts one ListObjectsV2 per 1,000 keys it returns (at
// least one), and a batch delete one DeleteObjects per 1,000 keys. The
// store's own change-index read and CAS count as the GetObject and PutObject
// they are.
//
// A nil *RequestCounter counts nothing, so DirStore.Requests can be left
// unset. Safe for concurrent use.
type RequestCounter struct {
	mu sync.Mutex
	n  map[opClass]int
}

type opClass struct {
	op    string
	class s3meter.Class
}

// Count records one op request on key (or listing prefix; "" for a request
// on many keys, which is class other).
func (c *RequestCounter) Count(op, key string) { c.add(op, s3meter.ClassOf(key), 1) }

// countList records the ListObjectsV2 pages a flat listing of n keys under
// prefix takes: one per 1,000, and one for an empty listing.
func (c *RequestCounter) countList(prefix string, n int) { c.countListing(prefix, "", n) }

// countDirs is countList for a delimited listing (ListDirs).
func (c *RequestCounter) countDirs(prefix string, n int) { c.countListing(prefix, "/", n) }

func (c *RequestCounter) countListing(prefix, delimiter string, n int) {
	class := s3meter.ClassOf(prefix)
	if s3meter.FineClassOf(prefix, delimiter) == s3meter.ClassAppsFlat {
		class = s3meter.ClassAppsFlat
	}
	c.add(opListObjectsV2, class, max(1, (n+listPageSize-1)/listPageSize))
}

func (c *RequestCounter) add(op string, class s3meter.Class, n int) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n == nil {
		c.n = map[opClass]int{}
	}
	c.n[opClass{op, class}] += n
}

// Get is the number of op requests counted in class since the last Reset.
func (c *RequestCounter) Get(op string, class s3meter.Class) int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[opClass{op, class}]
}

// Reset zeroes every count.
func (c *RequestCounter) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n = nil
}
