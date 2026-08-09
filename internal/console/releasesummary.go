// The Versions tab's first-glance strip: what is live, and what is next in
// line — the two facts a visitor came for, computed here so the template
// renders them without touching the ladder. "Next" is beta's version when it
// differs from stable's: the ladder's one real candidate step. Everything
// deeper (rungs, gates, canaries) stays in the pipeline disclosure.
package console

import "time"

type ReleaseSummary struct {
	HasLive        bool
	LiveVersion    string
	LivePromotedAt time.Time
	LiveActor      string
	LiveErr        string
	// NextVersion is beta's candidate when it differs from live; "" when
	// there is nothing next. NextBakedUntil zero means it can go live now.
	NextVersion    string
	NextBakedUntil time.Time
}

func assembleReleaseSummary(channels []ChannelView) ReleaseSummary {
	var s ReleaseSummary
	var beta ChannelView
	for _, ch := range channels {
		switch ch.Name {
		case "stable":
			if ch.Err != "" {
				s.LiveErr = ch.Err
				continue
			}
			s.HasLive = true
			s.LiveVersion = ch.Version
			s.LivePromotedAt = ch.PromotedAt
			s.LiveActor = ch.Actor
		case "beta":
			beta = ch
		}
	}
	if s.LiveErr == "" && beta.Err == "" && beta.Version != "" && beta.Version != s.LiveVersion {
		s.NextVersion = beta.Version
		s.NextBakedUntil = beta.BakedUntil
	}
	return s
}
