package main

// instanceCLICopy is the CLI output of the instance verbs (instance senders
// design §5), as approved in copy review.
var instanceCLICopy = struct {
	Sending, Paused, Held, Removing, Line, NoAddresses, Pending string
	Created, Removed, AddressAdded, AddressRemoved              string
	PerInstanceOn, PerInstanceOff                               string
}{
	Sending:        "sending",
	Paused:         "paused (%s)",
	Held:           "held (%s)",
	Removing:       "removing",
	Line:           "%s: %s \u2014 %s; today %d/%d sent, %d bounced",
	NoAddresses:    "no addresses",
	Pending:        "pending: %s",
	Created:        "email sender ready for %s",
	Removed:        "email sender removed for %s",
	AddressAdded:   "%s can now send as %s",
	AddressRemoved: "%s can no longer send as %s",
	PerInstanceOn:  "per-instance mode on for %s: each instance sends only as its own sender",
	PerInstanceOff: "per-instance mode off for %s",
}
