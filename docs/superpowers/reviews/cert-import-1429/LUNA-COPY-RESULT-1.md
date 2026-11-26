Verdict: changes requested. No files changed and no server started.

| Key | New text | Why |
|---|---|---|
| `certNoSuchHost` | approved | Clear and neutral. |
| `certOperatorOnly` | `only a platform operator (an ops account owner or system operator) can import or remove a certificate` | Removes the internal environment-variable name from user-facing copy. |
| `certBodyTooLarge` | `the request is too large. Send the certificate and key in a request no larger than 64 KiB` | The limit applies to the request body, not independently to both files. |
| `certBodyUnreadable` | approved | Clear and actionable. |
| `certKeyMissing` | approved | Clear. |
| `certKeyEncrypted` | approved | Clear and actionable. |
| `certKeyExtra` | `the key file must hold one private-key block and no other PEM blocks` | More precise than “nothing else”; non-PEM text outside blocks is ignored. |
| `certKeyUnreadable` | approved | Appropriate for the technical audience. |
| `certKeyAlgorithm` | approved | Accurate and clear. |
| `certChainMissing` | approved | Clear. |
| `certChainTooLong` | approved | Accurate. |
| `certChainExtra` | `the certificate file must hold only certificate blocks, with the hostname's certificate first` | Describes the accepted PEM structure precisely. |
| `certChainUnreadable` | approved | Clear. |
| `certKeyMismatch` | approved | Clear. |
| `certLeafIsCA` | approved | Clear and actionable. |
| `certNotYetValid` | approved | Clear. |
| `certExpiresSoon` | `the certificate expires in seven days or less. Import a renewed one` | Matches the inclusive implementation check. |
| `certWrongName` | approved | Clear. |
| `certWrongUsage` | approved | Clear. |
| `certChainExpired` | approved | Clear. |
| `certNotTrusted` | approved | Accurate and actionable. |
| `certWildcardOnly` | approved | Clear. |
| `certReadFailed` | `could not look up the hostname. Try again` | “Read the hostname” is unnatural. |
| `certWriteFailed` | approved | Clear. |
| `certRemoveFailed` | approved | Clear. |
| `certAuditImport` | `imported a certificate for %s: SHA-256 %s, issued by %s, expires %s` | Standardizes the hash name. |
| `certAuditRemove` | `removed the imported certificate for %s: SHA-256 %s, issued by %s, expires %s` | Standardizes the hash name. |
| `certAuditRemoveUnknown` | approved | Clear. |
| `certAuditWildcard` | ` (wildcard allowed)` | Plain language instead of flag syntax in an Activity row. |
| `domainsCertUsage` | See full block below. | Improves grammar, makes the key unencrypted requirement visible, and says “only platform operators”. |
| `domainsCertHelp` | See full block below. | Removes fragments and gives a direct follow-up. |
| `domainsCertImportUsage` | approved | Accurate. |
| `domainsCertRemoveUsage` | approved | Accurate. |
| `certFlagApp` | `app the hostname is attached to` | Matches the feature’s actual requirement. |
| `certFlagCert` | `PEM file holding the hostname's certificate, followed by its intermediates` | More precise. |
| `certFlagKey` | `PEM file holding the certificate's unencrypted private key` | Makes the passphrase restriction explicit. |
| `certFlagAllowWildcard` | approved | Clear. |
| `certFlagConsole` | approved | Clear. |
| `certFlagAccount` | approved | Consistent with the CLI’s account resolution. |
| `certFlagAccountID` | `account sqid; treats the value only as a sqid and overrides --account` | Removes unexplained all-caps wording. |
| `certFilesRequired` | approved | Clear. |
| `certFileUnreadable` | approved | Clear. |
| `certFileTooLarge` | `domains cert import: the %s file is larger than 64 KiB` | Removes the unsupported claim about what certificates or keys “need”. |
| `certImportFailed` | approved | Clear wrapper. |
| `certRemoveFailed` | approved | Clear wrapper. |
| `certUnreadable` | approved | Appropriate for a malformed API response. |
| `certImported` | `imported a certificate for %s: issued by %s, expires %s, SHA-256 %s` | Standardizes the hash name. |
| `certImportedWildcard` | approved | Clear. |
| `certCheckBeforeDNS` | approved | Clear and actionable. |
| `certRemoved` | approved | Clear. |
| `certNotPresent` | approved | Clear. |

`domainsCertUsage`:

```text
usage: carlos domains cert <import|remove> [flags] <hostname>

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
```

`domainsCertHelp`:

```text
  cert <import|remove> --app <a> [flags] <hostname>
                  serve a certificate you already hold for an attached
                  hostname before you point DNS for it here, or stop
                  serving the imported certificate.
                  Only platform operators can use this. Run
                  carlos domains cert for details.
```

| Key | New text | Why |
|---|---|---|
| `cli.md: carlos domains cert import para 1` | `A hostname whose DNS zone you don't control gets its certificate only after its DNS points here, so moving it means a few minutes of certificate errors. If you already hold a valid certificate and key for the name, import them first. Every edge then serves that certificate before you move DNS. Only platform operators can use this.` | Removes the sentence fragment. |
| `cli.md: carlos domains cert import para 2 and validation list` | See full text below. | Adds the server-auth check, uses “covers” for wildcard compatibility, and states the seven-day boundary clearly. |
| `cli.md: carlos domains cert import para 3` | `Revocation is not checked. A certificate that covers the hostname only through a wildcard, such as \`*.example.com\`, requires \`--allow-wildcard\` and is still served for this one hostname only.` | More direct wording. |
| `cli.md: carlos domains cert import para 4` | `Every box must run a release that supports imported certificates before you import. Then, before you move DNS, check that an edge other than the hub serves it:` | “Supports” is clearer than “serves” for a release capability. |
| `cli.md: carlos domains cert import para 5` | approved | Accurate and clear. |
| `cli.md: carlos domains cert remove para 1` | `This stops serving the imported certificate. Edges stop serving it on their next certificate update, usually within seconds.` | Removes the fragment and avoids an absolute timing promise. |
| `cli.md: import and remove examples` | approved | Commands are clear and correctly scoped. |

Revised validation paragraph and list:

```text
The hostname must already be attached to the app. `--cert` is the
certificate for the hostname followed by its intermediates, and `--key` is
its unencrypted private key. Both files must be in PEM form. The console
checks them before it stores anything:

- the key is RSA with 2048 to 4096 bits, or ECDSA on P-256 or P-384, and
  matches the certificate;
- the certificate chain reaches a publicly trusted authority, the
  certificate covers the hostname, and it is issued for use by web servers;
- the certificate is valid now and expires more than seven days from now.
```

Flags:

- The remove path promises that every edge drops the certificate “within seconds”, but the implementation depends on the next mirror update and has a slower backstop. The softened wording above should match that behavior.
- The usage text says the certificate works on every edge, but that is only true after every box has a release supporting imported certificates. The documentation states this precondition; the compact usage text may still overpromise when read alone.