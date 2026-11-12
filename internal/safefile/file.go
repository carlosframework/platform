package safefile

import (
	"io"
	"os"
	"strings"
)

// StagePrefix begins every staging directory the Linux writer makes beside
// its target: StagePrefix followed by 32 lowercase hex digits.
const StagePrefix = ".carlos-write-"

// IsStageName reports whether name is exactly a writer staging directory's
// name, the only names Reap and ReapStages remove.
func IsStageName(name string) bool {
	if !strings.HasPrefix(name, StagePrefix) || len(name) != len(StagePrefix)+32 {
		return false
	}
	for _, c := range name[len(StagePrefix):] {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func WriteFile(path string, body []byte, mode os.FileMode) error {
	return Write(path, mode, func(w io.Writer) error { _, err := w.Write(body); return err })
}

func ReadFile(path string) ([]byte, error) {
	f, err := OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}
