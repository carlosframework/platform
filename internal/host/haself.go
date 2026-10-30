package host

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
)

// haIMDSClient is the client the box's lease identity reads IMDS with. A
// read is bounded by haIdentityRead, so a box off EC2 starts at most that
// late.
var haIMDSClient = &http.Client{Timeout: haIdentityRead}

// haSelfNow is this box's identity as a lease owner (lease.SetSelf): its
// reference is the label it publishes metrics under, and its instance id,
// account and region come from one identity-document read, given 2
// seconds, "" when that read fails (or the document lacks one).
// agentEntry calls it after the group-reference wait, so a group box's
// label is its resolved group reference.
func haSelfNow(getenv func(string) string, client *http.Client) hafresh.Self {
	iid, account, region, _ := readIdentity(client, imdsBase)
	return hafresh.Self{Ref: metricsBoxLabel(getenv, readMachineID()), IID: iid, Account: account, Region: region, Boot: readBootID(bootIDPath)}
}

// bootIDPath is where the kernel publishes this boot's id; a test points
// it elsewhere.
var bootIDPath = "/proc/sys/kernel/random/boot_id"

// readBootID is the kernel boot id at path, trimmed, "" when it can't be
// read (off Linux, say). A legacy lock names it, so the next boot can tell
// its own earlier boot's lock from a live one (#451).
func readBootID(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// startHASelfRetry is RunAgent's rule for the retry: a startup identity
// that is not Complete starts haSelfRetry, in its own goroutine, and a
// complete one starts nothing. It reports whether it started.
func startHASelfRetry(ctx context.Context, startup hafresh.Self, getenv func(string) string, client *http.Client, every time.Duration, set func(hafresh.Self)) bool {
	if startup.Complete() {
		return false
	}
	go haSelfRetry(ctx, getenv, client, every, set)
	return true
}

// haSelfRetry asks again, every tick, for an identity the startup read
// missed or only half got, and hands it to set once it is Complete. It
// returns then, or when ctx ends.
func haSelfRetry(ctx context.Context, getenv func(string) string, client *http.Client, every time.Duration, set func(hafresh.Self)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if s := haSelfNow(getenv, client); s.Complete() {
			set(s)
			return
		}
	}
}

// haIdentityRead is the whole of one identity read: token and document.
const haIdentityRead = 2 * time.Second

// readIdentity reads the instance id, account id and region from the
// identity document (IMDSv2), the token and the document together within
// haIdentityRead. A field the document lacks comes back "".
func readIdentity(client *http.Client, base string) (iid, account, region string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), haIdentityRead)
	defer cancel()
	get := func(method, path string, hdr map[string]string) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, method, base+path, nil)
		if err != nil {
			return nil, err
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("IMDS %s answered %d", path, resp.StatusCode)
		}
		return body, nil
	}
	tok, err := get(http.MethodPut, "/latest/api/token", map[string]string{"X-aws-ec2-metadata-token-ttl-seconds": "60"})
	if err != nil {
		return "", "", "", fmt.Errorf("IMDS token: %w", err)
	}
	token := strings.TrimSpace(string(tok))
	if token == "" {
		return "", "", "", fmt.Errorf("IMDS token: empty")
	}
	doc, err := get(http.MethodGet, imdsIdentityDocument, map[string]string{"X-aws-ec2-metadata-token": token})
	if err != nil {
		return "", "", "", err
	}
	var d struct {
		InstanceID string `json:"instanceId"`
		AccountID  string `json:"accountId"`
		Region     string `json:"region"`
	}
	if err := json.Unmarshal(doc, &d); err != nil {
		return "", "", "", fmt.Errorf("IMDS identity document: %w", err)
	}
	return strings.TrimSpace(d.InstanceID), strings.TrimSpace(d.AccountID), strings.TrimSpace(d.Region), nil
}
