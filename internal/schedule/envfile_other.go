//go:build !unix

package schedule

import "os"

// openEnvNoFollow is the unix open's stand-in where there is no O_NOFOLLOW
// or O_NONBLOCK (windows). The agent only runs on Linux; this keeps the
// cross-compiled builds working and still refuses a link it can see and a
// non-file once opened. It is check-then-open, so weaker than the unix one.
func openEnvNoFollow(path string) (*os.File, error) {
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil, errEnvSymlink
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, errEnvNotRegular
	}
	return f, nil
}
