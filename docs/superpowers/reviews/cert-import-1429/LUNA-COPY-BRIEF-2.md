# Copy review: certificate import (#1429), Luna pass 2

You are the copy-review gate; Paul delegated copy review to Luna. Do not run any copy-review skill or start a server. Same feature and readers as pass 1 (LUNA-COPY-RESULT-1.md in this directory; its verdicts are applied).

Review only the strings added or changed since pass 1:
1. internal/console/domaincert_copy.go: the constants marked as not yet reviewed by Luna, and the wildcard-covered refusal ("this hostname is covered by a wildcard certificate already, so an import would not be served" or as written).
2. docs/site/cli.md, section "carlos domains cert remove": the timing paragraph (edges usually stop serving within seconds, at worst within 30 minutes; detaching removes the import within minutes).

Facts the text must keep: the 500 case means the certificate was written but could not be confirmed, and the issuer's cleanup removes it within minutes; the operator should try again. The 503 case means the deployment's storage lacks conditional delete. The wildcard refusal applies to imports only.

Answer with a table: key | new text (or "approved") | why; full text for any doc paragraph you change; then flags for substance. Do not edit files.
