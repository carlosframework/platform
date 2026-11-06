//go:build linux && rootrunner

package host

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestG2PoolTenantConcurrentPosts(t *testing.T) {
	dir := t.TempDir()
	dbpath, socket := filepath.Join(dir, "tenant.db"), filepath.Join(dir, "tenant.sock")
	binary, err := os.Executable()
	g2Must(t, err)
	cmd := exec.Command(binary, "--db", dbpath, "--socket", socket)
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "PATH=/usr/bin:/bin"}
	g2Must(t, cmd.Start())
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	t.Cleanup(transport.CloseIdleConnections)
	client := &http.Client{Transport: transport, Timeout: 10 * time.Second}
	g2Wait(t, "local fixture tenant", 10*time.Second, func() bool {
		response, err := client.Get("http://tenant/")
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == 200
	})
	post := func(id string) error {
		response, err := client.Post("http://tenant/", "text/plain", strings.NewReader(id))
		if err != nil {
			return err
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			return err
		}
		if response.StatusCode != 200 {
			return fmt.Errorf("status=%d body=%s", response.StatusCode, raw)
		}
		var delivery g2Delivery
		if err := json.Unmarshal(raw, &delivery); err != nil {
			return err
		}
		if delivery.Deliveries[id] < 1 {
			return fmt.Errorf("response missing committed ID %q", id)
		}
		return nil
	}
	const count = 50
	start := make(chan struct{})
	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			errs[i] = post(fmt.Sprintf("concurrent-%02d", i))
		}()
	}
	close(start)
	wg.Wait()
	failed := 0
	for i, err := range errs {
		if err != nil {
			failed++
			t.Errorf("POST %02d: %v", i, err)
		}
	}
	db, err := sql.Open("sqlite", dbpath)
	g2Must(t, err)
	defer db.Close()
	var commits, ids int
	g2Must(t, db.QueryRow("SELECT count(*), coalesce(sum(deliveries),0) FROM deliveries").Scan(&ids, &commits))
	t.Logf("concurrent POSTs=%d committed IDs=%d deliveries=%d errors=%d", count, ids, commits, failed)
	if failed != 0 || ids != count || commits != count {
		t.Fatalf("want 50 committed IDs, 50 deliveries, 0 errors")
	}
	response, err := client.Get("http://tenant/")
	g2Must(t, err)
	defer response.Body.Close()
	var delivery g2Delivery
	g2Must(t, json.NewDecoder(response.Body).Decode(&delivery))
	for i := range count {
		if delivery.Deliveries[fmt.Sprintf("concurrent-%02d", i)] != 1 {
			t.Fatalf("missing or duplicate delivery: %+v", delivery.Deliveries)
		}
	}
	g2Must(t, post("concurrent-00"))
	var duplicates int
	g2Must(t, db.QueryRow("SELECT deliveries FROM deliveries WHERE id='concurrent-00'").Scan(&duplicates))
	if duplicates != 2 {
		t.Fatalf("duplicate delivery hidden: count=%d", duplicates)
	}
	response, err = client.Get("http://tenant/api/status")
	g2Must(t, err)
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	g2Must(t, err)
	if response.StatusCode != 200 || string(raw) != `{"due":0}` {
		t.Fatalf("API fixture response: %d %s", response.StatusCode, raw)
	}
}
