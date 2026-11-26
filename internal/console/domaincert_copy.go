package console

// Every sentence the imported-certificate door (apidomaincert.go, #1429)
// can answer with or write to an Activity row, in one place for review.
// None of them carries a byte of what the caller sent: each refusal names
// the check that failed, never the input.

const (
	// certNoSuchHost is the domains family's neutral not-found, the same
	// bytes detach and the per-host read answer.
	certNoSuchHost = "no such hostname"

	// certOperatorOnly answers a signed-in member who is not a platform
	// operator.
	certOperatorOnly = "only a platform operator (an ops account owner or system operator) can import or remove a certificate"

	certBodyTooLarge   = "the request is too large. Send the certificate and key in a request no larger than 64 KiB"
	certBodyUnreadable = `send a JSON body with "cert" and "key" fields holding PEM text`

	certKeyMissing    = "the key file holds no private key"
	certKeyEncrypted  = "the private key is protected by a passphrase. Export it without one and try again"
	certKeyExtra      = "the key file must hold one private-key block and no other PEM blocks"
	certKeyUnreadable = "the private key could not be read. Use a PEM key in PKCS #8, PKCS #1 or SEC 1 form"
	certKeyAlgorithm  = "the private key must be RSA with 2048 to 4096 bits, or ECDSA on P-256 or P-384"

	certChainMissing    = "the certificate file holds no certificate"
	certChainTooLong    = "the certificate file holds more than five certificates"
	certChainExtra      = "the certificate file must hold only certificate blocks, with the hostname's certificate first"
	certChainUnreadable = "a certificate in the certificate file could not be read"

	certKeyMismatch  = "the key does not match the certificate"
	certLeafIsCA     = "the first certificate is a CA certificate. Put the certificate for the hostname first"
	certNotYetValid  = "the certificate is not valid yet"
	certExpiresSoon  = "the certificate expires in seven days or less. Import a renewed one"
	certWrongName    = "the certificate does not cover this hostname"
	certWrongUsage   = "the certificate is not issued for use by web servers"
	certChainExpired = "a certificate in the chain has expired or is not valid yet"
	certNotTrusted   = "the certificate does not lead to a publicly trusted authority. Include the intermediate certificates after it. Self-signed and private certificates are not accepted"
	// certWildcardCovered: the name is under a wildcard the deployment
	// serves; the door refuses an import there (#1429 option 1). Reviewed
	// by Luna, pass 2.
	certWildcardCovered = "this hostname is already covered by a wildcard certificate, so an imported certificate would not be served"
	certWildcardOnly    = "the certificate covers this hostname only through a wildcard. Import it again with --allow-wildcard to use it for this hostname"

	certReadFailed   = "could not look up the hostname. Try again"
	certWriteFailed  = "could not save the certificate. Try again"
	certRemoveFailed = "could not remove the certificate. Try again"

	// certStoreUnsupported: the deployment's store cannot delete
	// conditionally, so the import invariant cannot be kept.
	certStoreUnsupported = "this deployment's storage does not support conditional deletes, so it cannot hold imported certificates"
	// certWithdrawFailed: the entry was written, could not be confirmed
	// against the claim, and could not be withdrawn. Reviewed by Luna,
	// pass 2.
	certWithdrawFailed = "the certificate was written, but the confirmation read failed. If the claim still matches, it is a valid import and stays; otherwise, the issuer's cleanup removes it. Import it again to confirm it, or remove it with carlos domains cert remove"

	// The Activity rows. %s are the host, the leaf's SHA-256 (hex), the
	// issuer's common name and the expiry (RFC 3339).
	certAuditImport        = "imported a certificate for %s: SHA-256 %s, issued by %s, expires %s"
	certAuditRemove        = "removed the imported certificate for %s: SHA-256 %s, issued by %s, expires %s"
	certAuditRemoveUnknown = "removed the imported certificate for %s"
	certAuditWildcard      = " (wildcard allowed)"
)
