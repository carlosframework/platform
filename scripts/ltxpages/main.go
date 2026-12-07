// Command ltxpages prints, for each LTX file named on the command line,
// its header's TXID range and commit (database size in pages) and the
// page numbers it holds: one line per file,
//
//	<path> <min> <max> <commit> <page size> <pages> <pgno,pgno,...>
//
// It only reads the files. scripts/scan-1786.py --bucket-only uses it to
// check that a compacted file holds every page its database grew by
// (discussion #1786).
package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/superfly/ltx"
)

func main() {
	failed := false
	for _, path := range os.Args[1:] {
		if err := one(path); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", path, err)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
}

func one(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := ltx.NewDecoder(f)
	if err := dec.DecodeHeader(); err != nil {
		return err
	}
	h := dec.Header()
	buf := make([]byte, h.PageSize)
	var pages []string
	for {
		var ph ltx.PageHeader
		if err := dec.DecodePage(&ph, buf); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		pages = append(pages, strconv.FormatUint(uint64(ph.Pgno), 10))
	}
	// Close checks the index, trailer and file checksum: a file a restore
	// would reject is an error here too.
	if err := dec.Close(); err != nil {
		return err
	}
	fmt.Printf("%s %d %d %d %d %d %s\n", path, h.MinTXID, h.MaxTXID, h.Commit, h.PageSize, len(pages), strings.Join(pages, ","))
	return nil
}
