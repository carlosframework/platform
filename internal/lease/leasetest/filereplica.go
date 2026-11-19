package leasetest

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"

	"github.com/superfly/ltx"
)

// PutFileReplica copies a litestream file replica (dir/ltx/<level>/<file>,
// the layout litestream's file client writes) into bucket under prefix, in
// the layout litestream's S3 client reads: prefix<level as %04x>/<file>.
// prefix is slash-terminated, as replicagen.Prefix returns it. It returns
// the keys it wrote, sorted.
func (f *VersionedBucket) PutFileReplica(bucket, prefix, dir string) ([]string, error) {
	levels, err := os.ReadDir(filepath.Join(dir, "ltx"))
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, lv := range levels {
		level, err := strconv.Atoi(lv.Name())
		if err != nil || !lv.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(dir, "ltx", lv.Name()))
		if err != nil {
			return nil, err
		}
		for _, e := range files {
			if _, _, err := ltx.ParseFilename(e.Name()); err != nil {
				continue
			}
			body, err := os.ReadFile(filepath.Join(dir, "ltx", lv.Name(), e.Name()))
			if err != nil {
				return nil, err
			}
			key := fmt.Sprintf("%s%04x/%s", prefix, level, e.Name())
			f.Put(bucket, key, body)
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys, nil
}
