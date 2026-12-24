package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediahandler"
)

// TestCodecDispatch: "codec" reads media.PayloadEnv and media.ProgressEnv,
// removes them from the environment (so no child inherits the transfers),
// logs to stderr and answers the handler's exit; with an argument it is refused before it
// reads anything.
func TestCodecDispatch(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv(mediahandler.ScratchEnv, scratch)

	t.Setenv(media.PayloadEnv, `{"v":2}`)
	t.Setenv(media.ProgressEnv, "X-Amz-Signature=ab")
	var stdout, stderr bytes.Buffer
	if code := dispatch([]string{media.CodecCommand}, &stdout, &stderr); code != media.ExitFailed {
		t.Fatalf("codec with a bad payload = %d, want %d", code, media.ExitFailed)
	}
	if _, ok := os.LookupEnv(media.PayloadEnv); ok {
		t.Error("codec left the payload in its environment")
	}
	if _, ok := os.LookupEnv(media.ProgressEnv); ok {
		t.Error("codec left the progress transfer in its environment")
	}
	if stdout.Len() != 0 || !strings.HasPrefix(stderr.String(), "codec: payload refused: ") || strings.Count(stderr.String(), "\n") != 1 {
		t.Errorf("codec printed %q / %q, want one refusal line on stderr", stdout.String(), stderr.String())
	}
	if ents, _ := os.ReadDir(scratch); len(ents) != 0 {
		t.Errorf("a refused payload touched the scratch: %v", ents)
	}

	t.Setenv(media.PayloadEnv, `{"v":2}`)
	stdout.Reset()
	stderr.Reset()
	if code := dispatch([]string{media.CodecCommand, "x"}, &stdout, &stderr); code != media.ExitFailed {
		t.Fatalf("codec with an argument = %d, want %d", code, media.ExitFailed)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("codec with an argument printed %q / %q", stdout.String(), stderr.String())
	}
	if _, ok := os.LookupEnv(media.PayloadEnv); !ok {
		t.Error("codec with an argument read the payload")
	}
}
