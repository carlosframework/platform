package edge

import (
	"context"
	"strings"
	"testing"
)

type completedDrain struct{}

func (completedDrain) Shutdown(context.Context) {}

func TestShutdownTiming(t *testing.T) {
	logs := captureLog(t)
	e := &Edge{}
	e.conns.active = map[uint64]trackedRequest{1: {}}
	e.plain.active = map[uint64]trackedRequest{1: {}}
	e.sigtermShutdown(completedDrain{})
	if !strings.Contains(logs.String(), "HTTP drain finished") || !strings.Contains(logs.String(), "tracked_requests=2") {
		t.Fatal(logs.String())
	}
}
