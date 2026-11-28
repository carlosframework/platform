package console

// pushCopy is the push doors' refusal copy (platform push submission copy
// deck, docs/superpowers/plans/platform-push-submission-copy.json; Luna,
// 2026-11-20).
var pushCopy = struct {
	OperatorOnly string // PPS-C9
	Unreadable   string // PPS-C10
	SayPaused    string // PPS-C13, pending copy review
	WriteFailed  string // PPS-C14, pending copy review
}{
	OperatorOnly: "only a platform operator can pause or resume push notifications",
	Unreadable:   "can't read this app's push status; try again",
	SayPaused:    "send paused (true or false)",
	WriteFailed:  "can't change this app's push pause; nothing changed, try again",
}
