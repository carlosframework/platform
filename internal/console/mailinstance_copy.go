package console

// mailInstanceCopy is every user-facing string of the instance-sender doors
// (instance senders design §5), as approved in copy review.
var mailInstanceCopy = struct {
	InvalidHost, NoInstance, AddressSyntax, AddressNotASCII, AddressTooLong, AddressDomain string
	AddressTaken, DomainShared, DomainNotApp, TooMany, SenderRemoving, AddressPending      string
	AddressConcurrent, SubmissionOff, InstanceSendersExist, AppUserNotReaped               string
	SenderInventory, WriteFailed, InstanceDeleteHasSender, DomainInUse, DomainHeld         string
	MailNoApp                                                                              string
}{
	InvalidHost:             "That host name can't name an instance.",
	NoInstance:              "This app has no instance at %s.",
	AddressSyntax:           "%s isn't a single email address. Give just the address, like paul@example.com, with no name or angle brackets.",
	AddressNotASCII:         "%s has characters outside plain ASCII, which these addresses can't use.",
	AddressTooLong:          "%s is longer than 254 characters.",
	AddressDomain:           "%s doesn't end in a valid domain name.",
	AddressTaken:            "That address is already in use by another instance.",
	DomainShared:            "%s is shared with another app, so its addresses can't be given to one instance.",
	DomainNotApp:            "This app doesn't send from %s. Add the domain to the app first: carlos email domains add --app %s %s",
	TooMany:                 "An instance can have at most 50 addresses.",
	SenderRemoving:          "This instance's email sender is being removed. Run carlos email instance rm again to finish, then try again.",
	AddressPending:          "That address is still being released. Try again in a moment.",
	AddressConcurrent:       "That address changed while this was running. Try again.",
	SubmissionOff:           "This app doesn't send through the platform's mailer yet. Turn that on first: carlos email submission on --app %s",
	InstanceSendersExist:    "This app still has instance senders. Remove them first with carlos email instance rm.",
	AppUserNotReaped:        "This app's SMTP credential hasn't been retired yet. Per-instance mode can start a week after submission went on, once that credential is gone.",
	SenderInventory:         "Couldn't read every sender of this app. Try again.",
	WriteFailed:             "Couldn't change this instance's email. Try again.",
	InstanceDeleteHasSender: "This instance still has an email sender. Remove it first: carlos email instance rm --app %s --host %s",
	DomainInUse:             "%d instance addresses use %s. Revoke them first with carlos email addresses rm.",
	DomainHeld:              "%s is held for one app's instance addresses, so another app can't share it.",
	MailNoApp:               "A mail credential works for one app. Name it with --app.",
}
