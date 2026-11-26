# DPA PDF: copy deck

Every new user-facing string of the DPA PDF plan (`2026-11-26-dpa-pdf.md`). The gate is
`internal/console/approved_dpa_pdf_copy_test.go` (`TestDPAPDFCopyDeckIsApprovedAndApplied`).

Approved 2026-11-26 by Paul in copy review, all 18 rows unchanged from the draft, with an
HTML mockup of the PDF as the preview. Rules as `2026-11-25-dpa-acceptance-copy.md`: a row
with `{placeholders}` is checked by the named test, which renders it filled in; other rows are
found literally by the gate once their id is in `dpaPDFCopyBuilt`. The PDF also reuses approved
DPA-C36/C37 (processor line) and DPA-C38 (fingerprint hint) from the acceptance deck.

| id | where | old | new | checked by | status |
| --- | --- | --- | --- | --- | --- |
| PDF-C01 | internal/console/templates/dpa_pdf.html (pdf) [pdf.title] | (new) | Data processing agreement | gate | approved |
| PDF-C02 | internal/console/templates/dpa_pdf.html (pdf) [pdf.version_line] | (new) | Version {version} | TestDPAPDFCopy | approved |
| PDF-C03 | internal/console/templates/dpa_pdf.html (pdf) [pdf.parties.heading] | (new) | The parties | gate | approved |
| PDF-C04 | internal/console/templates/dpa_pdf.html (pdf) [pdf.parties.processor] | (new) | Processor | gate | approved |
| PDF-C05 | internal/console/templates/dpa_pdf.html (pdf) [pdf.parties.customer] | (new) | Customer | gate | approved |
| PDF-C06 | internal/console/templates/dpa_pdf.html (pdf) [pdf.exec.heading] | (new) | Acceptance | gate | approved |
| PDF-C07 | internal/console/templates/dpa_pdf.html (pdf) [pdf.exec.customer_line] | (new) | Accepted electronically in the {console} console by {accepted_by}, on {date} at {time} UTC. | TestDPAPDFCopy | approved |
| PDF-C08 | internal/console/templates/dpa_pdf.html (pdf) [pdf.exec.signer_line] | (new) | For the customer: {signer_name}, {signer_role}, {legal_name}. | TestDPAPDFCopy | approved |
| PDF-C09 | internal/console/templates/dpa_pdf.html (pdf) [pdf.exec.processor_line] | (new) | For the processor: {signatory}. The agreement was formed when the customer accepted it. | TestDPAPDFCopy | approved |
| PDF-C10 | internal/console/templates/dpa_pdf.html (pdf) [pdf.exec.document] | (new) | Agreement text: {url} | TestDPAPDFCopy | approved |
| PDF-C11 | internal/console/templates/dpa_pdf.html (pdf) [pdf.exec.fingerprint] | (new) | Fingerprint of the text (SHA-256): {sha256} | TestDPAPDFCopy | approved |
| PDF-C12 | internal/console/templates/dpa_pdf.html (pdf) [pdf.exec.fingerprint_hint] | (new) | The fingerprint changes if a single character of the agreement changes, so it proves which text was accepted. | gate | approved |
| PDF-C13 | internal/console/templates/dpa_pdf.html (pdf) [pdf.exec.record] | (new) | Record {id} in the {console} console. | TestDPAPDFCopy | approved |
| PDF-C14 | internal/console/templates/dpa_pdf_footer.html (footer) [pdf.footer.page] | (new) | Page {page} of {pages} | TestDPAPDFCopy | approved |
| PDF-C15 | internal/console/dpapdfroute.go (filename) [pdf.filename] | (new) | data-processing-agreement-v{version}.pdf | TestDPAPDFCopy | approved |
| PDF-C16 | internal/console/templates/dpa_record.html (button) [record.download] | (new) | Download PDF | gate | approved |
| PDF-C17 | internal/console/dpapdfroute.go (message) [record.pdf_failed] | (new) | We couldn't make the PDF just now. Try again in a minute, or print this page instead. | gate | approved |
| PDF-C18 | internal/console/dpapane.go (confirmation email) [email.pdf_line] | (new) | Download it as a PDF: {pdf_url} | TestDPAAcceptEmailPDFLine | approved |
