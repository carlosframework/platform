package instancectl

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/demobuild"
)

var _ interface {
	BuildDemo(context.Context, []byte, io.Reader) (demobuild.BuildOutput, error)
	DemoBuildReadiness(context.Context) (demobuild.WorkerReady, error)
} = (*Client)(nil)

func TestDemoBuildOff(t *testing.T) {
	s := new(Server)
	for _, p := range []string{"/demo-build", "/demo-build/ready"} {
		r := httptest.NewRequest("POST", p, strings.NewReader("{}"))
		if strings.HasSuffix(p, "ready") {
			r.Method = "GET"
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != 404 {
			t.Fatalf("off route: %s: %d", p, w.Code)
		}
	}
}
