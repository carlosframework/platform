package edge

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestBackhaulHolderMemoryBounds(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	var c backhaulHolderCache
	owner := backhaulOwner{account: "acct", app: "shop"}
	c.remember("first", "a", owner, now)
	if got := c.get("first", owner, now.Add(10*time.Minute-time.Nanosecond)); got != "a" {
		t.Fatalf("before TTL: %q", got)
	}
	if got := c.get("first", owner, now.Add(10*time.Minute)); got != "" {
		t.Fatalf("at TTL: %q", got)
	}
	for i := 0; i < 50_001; i++ {
		c.remember(fmt.Sprint(i), "a", owner, now)
	}
	if len(c.entries) != 50_000 || c.order.Len() != 50_000 {
		t.Fatalf("size=%d order=%d", len(c.entries), c.order.Len())
	}
	if c.get("0", owner, now) != "" || c.get("50000", owner, now) != "a" {
		t.Fatal("oldest hint was not evicted")
	}
	c.remember("1", "b", owner, now.Add(time.Minute))
	c.remember("last", "a", owner, now.Add(time.Minute))
	if c.get("1", owner, now) != "b" || c.get("2", owner, now) != "" {
		t.Fatal("refresh did not move eviction order")
	}
	c.drop("1", "a", owner)
	if c.get("1", owner, now) != "b" {
		t.Fatal("old holder's failure dropped its replacement")
	}
	c.drop("1", "b", owner)
	if c.get("1", owner, now) != "" {
		t.Fatal("holder failure retained its hint")
	}
}

func TestBackhaulHolderMemoryConcurrent(t *testing.T) {
	var c backhaulHolderCache
	owner := backhaulOwner{account: "acct", app: "shop"}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				host := fmt.Sprint(j)
				c.remember(host, "a", owner, time.Now())
				c.get(host, owner, time.Now())
				c.drop(host, "a", owner)
			}
		}()
	}
	wg.Wait()
	if len(c.entries) != c.order.Len() {
		t.Fatalf("map/list diverged: %d/%d", len(c.entries), c.order.Len())
	}
}
