// Package pushsubmit is the part of platform push submission that the
// agent and the box-local pusher share (platform push submission design,
// docs/superpowers/specs/2026-11-20-platform-push-submission-design.md §4):
// the pusher's socket today, and the wire types and request rules beside it
// as the verb is built. It does no I/O of its own.
package pushsubmit

// PusherSocket is the box-local pusher's socket (carlos-pusher.socket), in
// /run/carlos-pusher: 0750 root:carlos, so the agent can dial it and no
// carlos process can replace it, and hidden from every instance template.
const PusherSocket = "/run/carlos-pusher/pusher.sock"
