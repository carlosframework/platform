package console

import (
	"testing"
	"time"
)

func TestReleaseSummary(t *testing.T) {
	now := time.Now()
	chans := []ChannelView{
		{Name: "stable", Version: "d388035", PromotedAt: now.Add(-48 * time.Hour), Actor: "paul@keymail.dev"},
		{Name: "beta", Version: "e91ac22", PromotedAt: now.Add(-20 * time.Hour), BakedUntil: now.Add(4 * time.Hour)},
		{Name: "canary/rc-1", Version: "aaa1111"},
	}
	s := assembleReleaseSummary(chans)
	if !s.HasLive || s.LiveVersion != "d388035" || s.LiveActor != "paul@keymail.dev" {
		t.Errorf("live = %+v", s)
	}
	if s.NextVersion != "e91ac22" || !s.NextBakedUntil.Equal(now.Add(4*time.Hour)) {
		t.Errorf("next = %+v", s)
	}

	same := assembleReleaseSummary([]ChannelView{
		{Name: "stable", Version: "v1"}, {Name: "beta", Version: "v1"},
	})
	if same.NextVersion != "" {
		t.Errorf("same version on beta must not be Next, got %q", same.NextVersion)
	}

	bad := assembleReleaseSummary([]ChannelView{{Name: "stable", Err: "boom"}, {Name: "beta", Version: "v2"}})
	if bad.HasLive || bad.LiveErr == "" || bad.NextVersion != "" {
		t.Errorf("unreadable stable = %+v", bad)
	}
}
