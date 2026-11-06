package host

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/alerting"
)

// The agent's wiring of the detector: a report pages an operator at the
// incident level, naming the host, the revision and the items, off the
// caller's goroutine.
func TestARawSecretReportPagesAnOperator(t *testing.T) {
	type page struct{ level, subject, body string }
	got := make(chan page, 1)
	release := make(chan struct{})
	eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence}
	wireRawSecretPages(eb, func(ctx context.Context, level, subject, body string) error {
		<-release // a slow sink
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the page has no deadline")
		}
		got <- page{level, subject, body}
		return nil
	}, "box-1")
	if eb.OnRawSecret == nil {
		t.Fatal("OnRawSecret is not wired")
	}
	done := make(chan struct{})
	go func() {
		eb.OnRawSecret("shop.example.com", 7, []string{"host.env", "instance.key"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the report waited on the sink")
	}
	close(release)
	select {
	case p := <-got:
		if p.level != alerting.LevelIncident {
			t.Fatalf("level %q, want %q", p.level, alerting.LevelIncident)
		}
		if !strings.Contains(p.subject, "shop.example.com") {
			t.Fatalf("subject %q does not name the host", p.subject)
		}
		for _, want := range []string{"shop.example.com", "revision 7", "host.env, instance.key", "box-1"} {
			if !strings.Contains(p.body, want) {
				t.Fatalf("body %q does not say %q", p.body, want)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no page was sent")
	}
}
