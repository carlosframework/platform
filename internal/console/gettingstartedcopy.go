package console

// gettingStartedCopy is every string on the Getting started card. Every
// field has {console} filled in by gettingStartedCopyFor; keep them all
// strings.
type gettingStartedCopy struct {
	Title, Hide, Show, Done, Skipped, MarkDone, Skip, Copy, Copied string

	ConnectTitle, ConnectBody, ConnectPrompt, ConnectCLI  string
	DeployTitle, DeployBody, DeployPrompt, DeployCreate   string
	SecretsTitle, SecretsBody, SecretsPrompt, SecretsLink string
	DomainTitle, DomainBody, DomainCLI, DomainLink        string

	SaveFailed string
}

var approvedGettingStartedCopy = gettingStartedCopy{
	Title:    "Getting started",
	Hide:     "Hide",
	Show:     "Show getting started",
	Done:     "Done",
	Skipped:  "Skipped",
	MarkDone: "Mark done",
	Skip:     "Skip",
	Copy:     "Copy",
	Copied:   "Copied",

	ConnectTitle:  "Connect your agent or terminal",
	ConnectBody:   "Ask your agent to sign in. It runs one command and gives you a link to approve.",
	ConnectPrompt: "Sign in to {console} with the carlos CLI: run carlos auth login --no-wait and give me the link it prints.",
	ConnectCLI:    "carlos auth login --no-wait",

	DeployTitle:  "Put your first app live",
	DeployBody:   "Ask your agent to deploy your app.",
	DeployPrompt: "Deploy this app to {console}. Use the carlos CLI; my account is ready.",
	DeployCreate: "Create an app here instead",

	SecretsTitle:  "Add your app's secrets",
	SecretsBody:   "If your app needs API keys or passwords, give them to your agent, or set them yourself with carlos secrets set.",
	SecretsPrompt: "Set the secrets my app needs on {console}",
	SecretsLink:   "Set secrets in settings",

	DomainTitle: "Use your own domain",
	DomainBody:  "Point a domain you own at your app. Your agent can attach it with the carlos CLI.",
	DomainCLI:   "carlos domains attach --app <app> <hostname>",
	DomainLink:  "Attach a domain in settings",

	SaveFailed: "Could not save that. Please try again.",
}
