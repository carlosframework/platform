package host

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"time"
)

// mailerHealthTimeout bounds the status tick's mailer health call.
const mailerHealthTimeout = 2 * time.Second

// mailerArmed is the box report's MailerArmed (platform mail submission
// plan, gap G6 (b)): the mailer's socket exists AND its GET /v1/health
// answers 200 within timeout. The agent cannot look at the key itself:
// /etc/carlos-mailer is 0750 root:carlos-mailer, which uid carlos cannot
// traverse (design §5). The socket exists only once carlos-mailer-arm.path
// has seen the key, and the health call fails while the mailer refuses to
// start (no region, no loadable key), so the two together are the proxy.
// The mailer's peer rule admits this call: it is the agent's main process.
func mailerArmed(sock string, timeout time.Duration) bool {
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
	resp, err := client.Get("http://mailer/v1/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return resp.StatusCode == http.StatusOK
}
