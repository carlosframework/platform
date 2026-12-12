# Sourced by every .amadan/ci.d step: the Go toolchain CI builds and tests
# with, pinned to what the release builds use rather than whatever the
# runner has installed.
#
# go1.26.12. Go 1.26.11 deadlocked a server that writes its response while
# another goroutine still reads an Expect: 100-continue request body (#897):
# the edge's reverse proxy does that when an upstream refuses early, and
# TestDemoAPIAliasStreaming's "early" subtests hung on it, so CI and releases
# stayed on go1.26.10. Go 1.26.12 no longer hangs there, and it fixes
# GO-2026-6859 and GO-2026-7037/7039/7049/7051/7052 (net/http, httputil,
# mime/multipart; 7052 is CPU exhaustion in ReverseProxy, which the edge is).
#
# What 1.26.12 still does differently from 1.26.10 on that path: over
# HTTP/1.1 the early response waits until the client stops waiting for
# 100 Continue and starts its body (the test's client waits 1 s, as curl
# does), so an early refusal of an Expect: 100-continue upload reaches the
# client about a second later than on 1.26.10. HTTP/2 is unaffected. The
# early subtests stay the witness: they fail if the path hangs again.
#
# A `toolchain go1.26.12` line in go.mod would not do this: the go command
# only switches to a toolchain line NEWER than the local one. GOTOOLCHAIN
# does downgrade. "+auto" still lets a go.mod that needs a newer Go fetch it.
GOTOOLCHAIN=go1.26.12+auto
export GOTOOLCHAIN

# Cgo off, as every build that ships is (make build, build-console,
# media-image-binary, the cross check) and as the builds the tests start
# themselves, code-health's scan and the census already ask for. The
# hosted machines have a C compiler, so Go's own default there is cgo
# ON, which compiled the whole tree once more than anything else used:
# on 2026-12-12 that was 3.4 GiB of the 18.5 GiB build cache a passing
# branch run leaves (cache-measure branch, runs 187c6abc and c18ed828),
# and the hosted build cache saves nothing over its limit. No package of
# this repo has cgo files (census_scope_test's checkRootNoCgo keeps it
# that way, and sets cgo on itself to look). The race check needs cgo
# and turns it back on (.amadan/test-gate.sh, GATE_RACE=1).
CGO_ENABLED=0
export CGO_ENABLED
go version
