# Census claims: agent-start-demo-analytics-fix
# Author claims only. Envelope review map: internal/analytics day.go:186-190 UpsertDay returns nil for tmp-demo- apps before any store I/O (drops writes only);
# internal/edge analytics.go:54-65 analyticsEnabled refuses demo routes/reserved demo hosts (reads demo config already loaded, no new I/O).
internal/edge/analytics.go:Edge.observeAnalytics	analytics.go:121 also refuses requests whose Host is a reserved demo name (demoAuthority/demoReserved over already-loaded demo config); only suppresses an observation, no new read, open or follow.
internal/edge/analytics.go:Edge.analyticsEnabled	analytics.go:61-63 returns false for rt.IsDemo() or a reserved demo route Host (new read registry:Host, compared against already-loaded demo config); can only disable analytics, opens or follows nothing.
