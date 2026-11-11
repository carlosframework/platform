# Sourced by every .amadan/ci.d step: the Go toolchain CI builds and tests
# with, pinned to what the release builds use rather than whatever the
# runner has installed.
#
# go1.26.10, because Go 1.26.11's net/http deadlocks a server that writes
# its response while another goroutine still reads the request body under
# Expect: 100-continue (chunkWriter.writeHeader now takes the body's lock
# through bodyRemains(), and body.Read holds it while blocked on the
# network). The edge's reverse proxy does exactly that when an upstream
# refuses early, and TestDemoAPIAliasStreaming's "early" cases hang on it.
# Both CI runners moved to 1.26.11 on 2026-11-11 (carlos/platform #897);
# releases are built on 1.26.10.
#
# A `toolchain go1.26.10` line in go.mod would not do this: the go command
# only switches to a toolchain line NEWER than the local one. GOTOOLCHAIN
# does downgrade. "+auto" still lets a go.mod that needs a newer Go fetch it.
#
# Re-check when Go ships a fix for the deadlock: move this to that version
# (it also carries GO-2026-6859), with the early subtests as the witness.
GOTOOLCHAIN=go1.26.10+auto
export GOTOOLCHAIN
go version
