package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/carlosframework/platform/internal/release"
)

// carlos ship --mail submit: the build's mail transport declaration
// (release.Manifest.Mail, platform mail submission decision 10). The apps
// have no manifest file to hold it, so the declaration is a ship flag.
// deploy and canary deploy take the same flag and carry it to the same
// ship (apiSession.shipMail), so the console's checks and the echo below
// hold for all three: a rootfs release is refused at the console's door,
// and a re-ship of a version with a different declaration is its 409.
const shipMailFlagHelp = "declare this build's mail transport. the one value is submit: the build sends through carlos's submission socket when CARLOS_MAIL=submit is set"
const shipBadMail = "--mail %q: the one value is submit"
const shipMailNoEcho = "ship: this console predates --mail and stored the release without it. Nothing was promoted. Upgrade the console, then ship under a new version"

// validShipMail refuses any --mail value but "" and release.MailSubmit, in
// one line, before the mode split, so both doors refuse the same value.
// deploy and canary deploy call it before they ask the console anything.
func validShipMail(mail string) error {
	if release.ValidateMail(mail) != nil {
		return fmt.Errorf(shipBadMail, mail)
	}
	return nil
}

// checkMailEcho refuses a console that did not echo the declaration it was
// sent: a console older than the field stores the release without it, and a
// build that says it can submit would be shipped as one that cannot.
func checkMailEcho(sent string, body []byte) error {
	if sent == "" {
		return nil
	}
	var echo struct {
		Mail string `json:"mail"`
	}
	if err := json.Unmarshal(body, &echo); err != nil || echo.Mail != sent {
		return errors.New(shipMailNoEcho)
	}
	return nil
}
