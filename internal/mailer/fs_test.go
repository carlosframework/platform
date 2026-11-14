package mailer

import (
	"os"
	"testing"
	"time"
)

func osChtimes(path string, t time.Time) error { return os.Chtimes(path, t, t) }

func removeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
