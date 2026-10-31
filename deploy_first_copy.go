package main

// First-deploy strings (#493), approved in copy-review/result.json.
// Placeholders use {name} and are filled by fillDeployCopy.

const (
	// deployFirstAppExists refuses when the app name is already taken, live or
	// in the Trash. Placeholders: {app}.
	deployFirstAppExists = "app {app} already exists. If it is in the Trash, restore it before deploying."
	// deployFirstAppCreated is printed after the app is created.
	// Placeholders: {app}, {account}.
	deployFirstAppCreated = "created app {app} in account {account}"
	// deployFirstAppListFailed wraps a failure to check the account's apps.
	// Placeholders: {app}, {error}.
	deployFirstAppListFailed = "could not check whether {app} exists: {error}"
	// deployFirstChannelRequired refuses an instance create with no channel.
	deployFirstChannelRequired = "no release channel was chosen, so no instance was created."
	// deployFirstDomainMissing refuses a default host when the instances
	// manifest carries no domain. Placeholders: {app}.
	deployFirstDomainMissing = "the console did not provide an instance domain for {app}. No instance was created."
	// deployFirstInstanceCreated is printed after the first instance is
	// created. Placeholders: {host}, {channel}.
	deployFirstInstanceCreated = "created instance {host} on channel {channel}"
	// deployFirstEnvBadPair refuses an env argument that is not KEY=value.
	// Placeholders: {n} (1-based position).
	deployFirstEnvBadPair = "env argument {n} is not a KEY=value pair"
	// deployFirstEnvBadName refuses an env variable name. Placeholders: {n}.
	deployFirstEnvBadName = "env argument {n} has an invalid variable name. Use letters, digits and underscores, starting with a letter or underscore."
	// deployFirstEnvBadValue refuses an env value. Placeholders: {n}.
	deployFirstEnvBadValue = "env argument {n} contains a backslash, quote, newline or NUL in its value."
	// deployFirstEnvHostMissing refuses when a watched host has no route
	// record. Placeholders: {host}.
	deployFirstEnvHostMissing = "cannot determine the environment bundle for {host}. No environment variables were changed."
	// deployFirstEnvMixed refuses when the watched hosts are bound to more
	// than one config bundle.
	deployFirstEnvMixed = "the selected instances use different environment bundles. Select one with --host. No environment variables were changed."
	// deployFirstEnvNoHosts refuses when routes exist but none is watched.
	deployFirstEnvNoHosts = "no instance serves the selected channel. No environment variables were changed."
)
