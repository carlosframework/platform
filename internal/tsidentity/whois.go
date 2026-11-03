// Package tsidentity resolves visitor identities through tailscaled's LocalAPI.
package tsidentity

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"time"

	"github.com/carlosframework/platform/internal/edge"
)

const maxWhoisBody = 1 << 20

type identity struct {
	client *http.Client
}

// New uses HTTP over socketPath with the caller's context and a request
// timeout. A nonpositive timeout uses the devbox default of two seconds.
func New(socketPath string, timeout time.Duration) edge.VisitorIdentity {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	dialer := &net.Dialer{}
	return &identity{client: &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, "unix", socketPath)
			},
			// Calls are cached by the edge; no idle socket needs to outlive a lookup.
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (i *identity) Who(ctx context.Context, remote netip.AddrPort) (edge.Visitor, bool, error) {
	remote = netip.AddrPortFrom(remote.Addr().Unmap(), remote.Port())
	endpoint := "http://local-tailscaled.sock/localapi/v0/whois?" + url.Values{"addr": {remote.String()}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return edge.Visitor{}, false, err
	}
	resp, err := i.client.Do(req)
	if err != nil {
		return edge.Visitor{}, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return edge.Visitor{}, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return edge.Visitor{}, false, fmt.Errorf("tailscale whois: HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxWhoisBody+1))
	if err != nil {
		return edge.Visitor{}, false, fmt.Errorf("tailscale whois: read response: %w", err)
	}
	if len(body) > maxWhoisBody {
		return edge.Visitor{}, false, fmt.Errorf("tailscale whois: response exceeds %d bytes", maxWhoisBody)
	}
	var result struct {
		Node struct {
			ComputedName string
			Tags         []string
		}
		UserProfile struct {
			LoginName   string
			DisplayName string
		}
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return edge.Visitor{}, false, fmt.Errorf("tailscale whois: decode response: %w", err)
	}
	if len(result.Node.Tags) > 0 || result.UserProfile.LoginName == "" {
		return edge.Visitor{}, false, nil
	}
	return edge.Visitor{Login: result.UserProfile.LoginName, Name: result.UserProfile.DisplayName, Node: result.Node.ComputedName}, true, nil
}
