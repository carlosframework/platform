package host

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// pusherHealthTimeout bounds the status tick's pusher health call.
const pusherHealthTimeout = 2 * time.Second

// pusherArmed is the box report's PusherArmed (platform push submission
// design §4.3), a copy of mailerArmed: the pusher's socket exists AND its
// GET /v1/health answers 200 within timeout. The agent cannot look at the
// key or the grant file itself: /etc/carlos-pusher is 0750
// root:carlos-pusher, which uid carlos cannot traverse (design §5). The
// socket exists only once carlos-pusher-arm.path has seen the grant file,
// and the health call fails while the pusher's configuration is refused or
// it will not start, so the two together are the proxy. "Armed" never means
// "this app may send": the grants are not visible here. The pusher's peer
// rule admits this call: it is the agent's main process.
func pusherArmed(sock string, timeout time.Duration) bool {
	fi, err := os.Stat(sock)
	if err != nil || fi.Mode()&os.ModeSocket == 0 {
		return false
	}
	client := &http.Client{Timeout: timeout, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
	}}
	resp, err := client.Get("http://pusher/v1/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return resp.StatusCode == http.StatusOK
}
