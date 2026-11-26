package main

// Every sentence `carlos domains cert` prints (domains_cert_cli.go, #1429),
// in one place for review. None of them prints a byte of the certificate
// or key files.

const domainsCertUsage = `usage: carlos domains cert <import|remove> [flags] <hostname>

  import --app <a> --cert <file> --key <file> [--allow-wildcard] [flags] <hostname>
                  serve a certificate you already hold for an attached
                  hostname before you point DNS for it here. --cert is the
                  certificate for the hostname followed by its intermediates.
                  --key is its unencrypted private key. Both are PEM files.
                  --allow-wildcard accepts a certificate that covers the
                  hostname only through a wildcard. Only platform operators
                  can use this.
  remove --app <a> [flags] <hostname>
                  stop serving the imported certificate.

  --account    <a>       account (sqid or name; default "ops")
  --account-id <id>      account sqid, matched as a sqid ONLY
  --console    <origin>  console to act through (default: the only logged-in one)
`

// domainsCertHelp is cert's paragraph in carlos domains's usage.
const domainsCertHelp = `  cert <import|remove> --app <a> [flags] <hostname>
                  serve a certificate you already hold for an attached
                  hostname before you point DNS for it here, or stop
                  serving the imported certificate.
                  Only platform operators can use this. Run
                  carlos domains cert for details.
`

const domainsCertImportUsage = `usage: carlos domains cert import --app <a> --cert <file> --key <file> [--allow-wildcard] [--account <a>] [--account-id <id>] [--console <origin>] <hostname>
`

const domainsCertRemoveUsage = `usage: carlos domains cert remove --app <a> [--account <a>] [--account-id <id>] [--console <origin>] <hostname>
`

const (
	certFlagApp           = "app the hostname is attached to"
	certFlagCert          = "PEM file holding the hostname's certificate, followed by its intermediates"
	certFlagKey           = "PEM file holding the certificate's unencrypted private key"
	certFlagAllowWildcard = "accept a certificate that covers the hostname only through a wildcard"
	certFlagConsole       = "console to act through (default: the only logged-in one)"
	certFlagAccount       = "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)"
	certFlagAccountID     = "account sqid; treats the value only as a sqid and overrides --account"

	// certFilesRequired is the refusal when either file flag is missing.
	certFilesRequired = "domains cert import: --cert and --key are both required"
	// certFileUnreadable is a local read failure: %s is the flag, %w the
	// error, which names the path and never the contents.
	certFileUnreadable = "domains cert import: could not read the %s file: %w"
	// certFileTooLarge: %s is the flag.
	certFileTooLarge = "domains cert import: the %s file is larger than 64 KiB"
	certImportFailed = "domains cert import: %w"
	certRemoveFailed = "domains cert remove: %w"
	certUnreadable   = "unreadable response: %w"

	// certImported: host, issuer, expiry date, SHA-256.
	certImported = "imported a certificate for %s: issued by %s, expires %s, SHA-256 %s"
	// certImportedWildcard follows certImported for a wildcard import.
	certImportedWildcard = "It covers %s through a wildcard and is served for this hostname only."
	// certCheckBeforeDNS is the reminder after every import: host twice.
	certCheckBeforeDNS = "Before you move DNS, check that an edge other than the hub serves it:\n  curl -v --resolve %s:443:<edge address> https://%s/ -o /dev/null"

	certRemoved    = "removed the imported certificate for %s"
	certNotPresent = "%s had no imported certificate"
)
