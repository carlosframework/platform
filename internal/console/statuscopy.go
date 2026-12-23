package console

// StatusCopy is filled only with language approved through the repository's
// copy-review gate.
type StatusCopy struct {
	ObservedLabel string
}

var approvedStatusCopy = StatusCopy{
	ObservedLabel: "Observed versions",
}
