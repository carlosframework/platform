package console

// undeclareCopy is every person-facing string of the undeclare door and of
// the two env prefix refusals that point at it (#1895), in one place so the
// copy review reads them together.
var undeclareCopy = struct {
	PrefixNotSMTP, PrefixLocked                             string
	NotDeclared, SubmissionOn, InstanceSenders, Standalones string
	Reserved, Shared, OldName, Changed, Failed              string
}{
	PrefixNotSMTP: "%[1]s can't be an email prefix because it doesn't end in _SMTP. Use %[1]s_SMTP.",
	PrefixLocked:  "Email for %[1]s is already set up under the prefix %[2]s. To change it, run carlos email undeclare --app %[1]s, then enable email again with the new prefix. The app can't send in between.",

	NotDeclared:     "%s has no email set up, so there is nothing to undeclare.",
	SubmissionOn:    "Email submission is on for %[1]s. Switch it off first: carlos email submission off --app %[1]s.",
	InstanceSenders: "%[1]s has instances with their own email senders. Remove each one first: carlos email instance rm --app %[1]s --host <host>.",
	Standalones:     "%[1]s has standalone email credentials (%[2]s), and they would keep sending. Revoke each one first: carlos email credentials revoke --app %[1]s --name <name>.",
	Reserved:        "This app's email belongs to the console and can't be undeclared.",
	Shared:          "%s's email credential belongs to another app, so it can't be removed here. Ask the platform operator.",
	OldName:         "%s's email credential was made when the app had a different name, so it can't be removed here. Ask the platform operator.",
	Changed:         "The email setup changed while it was being undeclared. Run the same command again to finish.",
	Failed:          "Couldn't finish undeclaring email, and some of it may already be gone. Run the same command again to finish.",
}
