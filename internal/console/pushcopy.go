package console

// pushCopy is the push doors' refusal copy (platform push submission copy
// deck, docs/superpowers/plans/platform-push-submission-copy.json; follow-up
// reviewed by Luna, 2026-12-04).
var pushCopy = struct {
	OperatorOnly string // PPS-C9
	Unreadable   string // PPS-C10
	SayPaused    string // PPS-C13, approved by delegation (Luna, 2026-12-04)
	WriteFailed  string // PPS-C14, approved by delegation (Luna, 2026-12-04)
}{
	OperatorOnly: "only a platform operator can pause or resume push notifications",
	Unreadable:   "can't read this app's push status; try again",
	SayPaused:    "paused must be true or false",
	WriteFailed:  "can't change whether this app's push notifications are paused; nothing changed, try again",
}
