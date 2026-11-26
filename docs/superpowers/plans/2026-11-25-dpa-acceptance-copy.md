# DPA acceptance: copy deck

Every new user-facing string of the DPA acceptance plan
(`2026-11-25-dpa-acceptance.md`). The gate is
`internal/console/approved_dpa_copy_test.go`
(`TestDPACopyDeckIsApprovedAndApplied`).

Approved 2026-11-25 by Paul in copy review (copy-review skill), all 94 rows unchanged from the draft. Rows DPA-C95 to DPA-C97 (the docs page heading and its menu entry) were approved unedited in a second review the same day. Row DPA-C98 (the rate-limit sentence) was approved unedited on 2026-11-25, and row DPA-C99 (the letterhead form's remove-logo checkbox) on 2026-11-26, each in its own review. The text below is the approved text, verbatim. The screens were reviewed as a mockup built from the console mockup kit in the same review.

The rules are the burst deck's (`2026-10-31-probe-burst-limit-copy.md`):
one table, `| id | where | old | new | checked by | status |`; `where` is a
repository path then a note, with the copy-review id in brackets; `\n` in
`new` is a line break; a row whose text has `{placeholders}` or line breaks
is checked by the named test, which renders it filled in; other rows are
found literally by the gate once their id is in `dpaCopyBuilt`.

| id | where | old | new | checked by | status |
| --- | --- | --- | --- | --- | --- |
| DPA-C01 | internal/console/templates/account_settings.html (data processing section) [dpa.pane.heading] | (new) | Data processing agreement | gate | approved |
| DPA-C02 | internal/console/templates/account_settings.html (data processing section) [dpa.pane.intro] | (new) | If your apps keep personal data about people in the EU or UK, the law asks for an agreement between you and us about how we handle it. Read it, then accept it for your company. | gate | approved |
| DPA-C03 | internal/console/templates/account_settings.html (data processing section) [dpa.pane.agreement_heading] | (new) | Data processing agreement, version {version} | TestDPAPaneCopy | approved |
| DPA-C04 | internal/console/templates/account_settings.html (data processing section) [dpa.form.heading] | (new) | Who is accepting it | gate | approved |
| DPA-C05 | internal/console/templates/account_settings.html (data processing section) [dpa.form.hint] | (new) | These details go into the agreement as the customer. | gate | approved |
| DPA-C06 | internal/console/templates/account_settings.html (data processing section) [dpa.form.legal_name] | (new) | Company's legal name | gate | approved |
| DPA-C07 | internal/console/templates/account_settings.html (data processing section) [dpa.form.legal_name_placeholder] | (new) | Shop Limited | gate | approved |
| DPA-C08 | internal/console/templates/account_settings.html (data processing section) [dpa.form.address] | (new) | Registered address | gate | approved |
| DPA-C09 | internal/console/templates/account_settings.html (data processing section) [dpa.form.country] | (new) | Country | gate | approved |
| DPA-C10 | internal/console/templates/account_settings.html (data processing section) [dpa.form.signer_name] | (new) | Your name | gate | approved |
| DPA-C11 | internal/console/templates/account_settings.html (data processing section) [dpa.form.signer_role] | (new) | Your role | gate | approved |
| DPA-C12 | internal/console/templates/account_settings.html (data processing section) [dpa.form.signer_role_placeholder] | (new) | Director | gate | approved |
| DPA-C13 | internal/console/templates/account_settings.html (data processing section) [dpa.form.submit] | (new) | Accept the agreement | gate | approved |
| DPA-C14 | internal/console/templates/account_settings.html (data processing section) [dpa.form.note] | (new) | You accept it for the company named above. We'll ask you to confirm it's you first. | gate | approved |
| DPA-C15 | internal/console/dpapane.go (message) [dpa.form.err.required] | (new) | Fill this in. | gate | approved |
| DPA-C16 | internal/console/dpapane.go (message) [dpa.form.err.too_long] | (new) | That's longer than {n} characters. | TestDPAPaneCopy | approved |
| DPA-C17 | internal/console/dpapane.go (message) [dpa.form.err.country] | (new) | Choose a country from the list. | gate | approved |
| DPA-C18 | internal/console/dpapane.go (message) [dpa.pane.changed] | (new) | We published a new version while you were reading. Review it and accept again. | gate | approved |
| DPA-C19 | internal/console/dpapane.go (message) [dpa.pane.already] | (new) | An agreement is already in force for this account. | gate | approved |
| DPA-C20 | internal/console/dpapane.go (message) [dpa.flash.accepted] | (new) | You accepted the data processing agreement. | gate | approved |
| DPA-C21 | internal/console/templates/account_settings.html (data processing section) [dpa.pane.inforce] | (new) | Version {version} is in force for {legal_name} since {date}, accepted by {signer_name} ({signer_role}). | TestDPAPaneCopy | approved |
| DPA-C22 | internal/console/templates/account_settings.html (data processing section) [dpa.pane.pending] | (new) | Version {version} applies from {date}: {summary} | TestDPAPaneCopy | approved |
| DPA-C23 | internal/console/templates/account_settings.html (data processing section) [dpa.pane.pending_link] | (new) | Read version {version} | TestDPAPaneCopy | approved |
| DPA-C24 | internal/console/templates/account_settings.html (data processing section) [dpa.pane.pending_object] | (new) | If you object, write to {privacy_address} before then. | TestDPAPaneCopy | approved |
| DPA-C25 | internal/console/templates/account_settings.html (data processing section) [dpa.pane.record_link] | (new) | See the record | gate | approved |
| DPA-C26 | internal/console/templates/account_settings.html (data processing section) [dpa.pane.none_member] | (new) | No data processing agreement is in force for this account. An owner of the account can accept one here. | gate | approved |
| DPA-C27 | internal/console/templates/dpa_record.html (record page) [dpa.record.title] | (new) | Data processing agreement | gate | approved |
| DPA-C28 | internal/console/templates/dpa_record.html (record page) [dpa.record.lede] | (new) | The record of what was accepted, and by whom. | gate | approved |
| DPA-C29 | internal/console/templates/dpa_record.html (record page) [dpa.record.row.customer] | (new) | Customer | gate | approved |
| DPA-C30 | internal/console/templates/dpa_record.html (record page) [dpa.record.row.accepted_by] | (new) | Accepted by | gate | approved |
| DPA-C31 | internal/console/templates/dpa_record.html (record page) [dpa.record.row.when] | (new) | When | gate | approved |
| DPA-C32 | internal/console/templates/dpa_record.html (record page) [dpa.record.row.version_accepted] | (new) | Version accepted | gate | approved |
| DPA-C33 | internal/console/templates/dpa_record.html (record page) [dpa.record.row.version_in_force] | (new) | Version in force | gate | approved |
| DPA-C34 | internal/console/templates/dpa_record.html (record page) [dpa.record.row.fingerprint] | (new) | Fingerprint of the text | gate | approved |
| DPA-C35 | internal/console/templates/dpa_record.html (record page) [dpa.record.row.processor] | (new) | Processor | gate | approved |
| DPA-C36 | internal/console/templates/dpa_record.html (record page) [dpa.record.processor] | (new) | {entity}, {office}. Company number {company_number}. | TestDPARecordCopy | approved |
| DPA-C37 | internal/console/templates/dpa_record.html (record page) [dpa.record.processor_vat] | (new) | VAT number {vat_number}. | TestDPARecordCopy | approved |
| DPA-C38 | internal/console/templates/dpa_record.html (record page) [dpa.record.fingerprint_hint] | (new) | The fingerprint changes if a single character of the agreement changes, so it proves which text was accepted. | gate | approved |
| DPA-C39 | internal/console/templates/dpa_record.html (record page) [dpa.record.print] | (new) | Print this record | gate | approved |
| DPA-C40 | internal/console/templates/dpa_record.html (record page) [dpa.record.back] | (new) | Back to settings | gate | approved |
| DPA-C41 | internal/console/templates/dpa_record.html (record page) [dpa.record.none_owner] | (new) | No agreement is in force yet. You can accept one in account settings. | gate | approved |
| DPA-C42 | internal/console/dpapane.go (confirmation email) [dpa.email.subject] | (new) | Data processing agreement accepted for {legal_name} | TestDPAAcceptEmailCopy | approved |
| DPA-C43 | internal/console/dpapane.go (confirmation email) [dpa.email.body] | (new) | You accepted version {version} of the data processing agreement with {entity} for {legal_name}, on {date} at {time} UTC.\n\nCustomer: {legal_name}, {address}, {country}\nAccepted by: {signer_name}, {signer_role} ({accepted_by})\nAgreement: {url}\nFingerprint of the text: {sha256}\n\nThe record is in your account settings: {record_url}\n\nQuestions: {privacy_address} | TestDPAAcceptEmailCopy | approved |
| DPA-C44 | internal/console/opshell.go (rail) [opl.rail] | (new) | Legal | gate | approved |
| DPA-C45 | internal/console/templates/ops_legal.html (operator page) [opl.subtitle] | (new) | The agreements customers accept, and the letterhead they're printed on. | gate | approved |
| DPA-C46 | internal/console/templates/ops_legal.html (operator page) [opl.noletterhead] | (new) | Customers can't accept a data processing agreement until the letterhead is set. | gate | approved |
| DPA-C47 | internal/console/templates/ops_legal.html (operator page) [opl.docs.heading] | (new) | Published versions | gate | approved |
| DPA-C48 | internal/console/templates/ops_legal.html (operator page) [opl.docs.col.kind] | (new) | Document | gate | approved |
| DPA-C49 | internal/console/templates/ops_legal.html (operator page) [opl.docs.col.version] | (new) | Version | gate | approved |
| DPA-C50 | internal/console/templates/ops_legal.html (operator page) [opl.docs.col.published] | (new) | Published | gate | approved |
| DPA-C51 | internal/console/templates/ops_legal.html (operator page) [opl.docs.col.applies] | (new) | Applies from | gate | approved |
| DPA-C52 | internal/console/templates/ops_legal.html (operator page) [opl.docs.col.fingerprint] | (new) | Fingerprint | gate | approved |
| DPA-C53 | internal/console/oplegal.go (message) [opl.kind.dpa] | (new) | Data processing agreement | gate | approved |
| DPA-C54 | internal/console/oplegal.go (message) [opl.kind.terms] | (new) | Terms | gate | approved |
| DPA-C55 | internal/console/oplegal.go (message) [opl.kind.privacy] | (new) | Privacy policy | gate | approved |
| DPA-C56 | internal/console/templates/ops_legal.html (operator page) [opl.publish.heading] | (new) | Publish a version | gate | approved |
| DPA-C57 | internal/console/templates/ops_legal.html (operator page) [opl.publish.kind] | (new) | Document | gate | approved |
| DPA-C58 | internal/console/templates/ops_legal.html (operator page) [opl.publish.version] | (new) | Version | gate | approved |
| DPA-C59 | internal/console/templates/ops_legal.html (operator page) [opl.publish.url] | (new) | Page address | gate | approved |
| DPA-C60 | internal/console/templates/ops_legal.html (operator page) [opl.publish.body_url] | (new) | Agreement text address | gate | approved |
| DPA-C61 | internal/console/templates/ops_legal.html (operator page) [opl.publish.summary] | (new) | What changed | gate | approved |
| DPA-C62 | internal/console/templates/ops_legal.html (operator page) [opl.publish.effective] | (new) | Applies from | gate | approved |
| DPA-C63 | internal/console/templates/ops_legal.html (operator page) [opl.publish.no_notice] | (new) | This change doesn't need notice (a typo fix) | gate | approved |
| DPA-C64 | internal/console/templates/ops_legal.html (operator page) [opl.publish.baseline] | (new) | Record the version already in force | gate | approved |
| DPA-C65 | internal/console/templates/ops_legal.html (operator page) [opl.publish.baseline_hint] | (new) | Nothing is sent. This records what customers already have, and the date it took effect. | gate | approved |
| DPA-C66 | internal/console/templates/ops_legal.html (operator page) [opl.publish.submit] | (new) | Publish | gate | approved |
| DPA-C67 | internal/console/oplegal.go (message) [opl.publish.err.floor] | (new) | A change that needs notice applies at least 35 days after publishing. | gate | approved |
| DPA-C68 | internal/console/oplegal.go (message) [opl.publish.err.fetch] | (new) | Couldn't fetch {which}: {reason}. | TestOpLegalCopy | approved |
| DPA-C69 | internal/console/oplegal.go (message) [opl.publish.err.canonical] | (new) | The agreement text has {what}, which isn't allowed. It may only use headings, paragraphs, lists, links and emphasis. | TestOpLegalCopy | approved |
| DPA-C70 | internal/console/oplegal.go (message) [opl.publish.err.exists] | (new) | That version is already published. Give the new one its own version. | gate | approved |
| DPA-C71 | internal/console/oplegal.go (message) [opl.publish.done] | (new) | Published {kind} version {version}. | TestOpLegalCopy | approved |
| DPA-C72 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.heading] | (new) | Letterhead | gate | approved |
| DPA-C73 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.logo] | (new) | Logo (optional) | gate | approved |
| DPA-C74 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.entity] | (new) | Company name | gate | approved |
| DPA-C75 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.office] | (new) | Registered office | gate | approved |
| DPA-C76 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.number] | (new) | Company number | gate | approved |
| DPA-C77 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.vat] | (new) | VAT number (optional) | gate | approved |
| DPA-C78 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.signatory] | (new) | Signs as | gate | approved |
| DPA-C79 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.privacy] | (new) | Privacy email | gate | approved |
| DPA-C80 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.footer] | (new) | Footer line (optional) | gate | approved |
| DPA-C81 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.signatory_hint] | (new) | For example: For and on behalf of Team Tito Limited | gate | approved |
| DPA-C82 | internal/console/templates/ops_legal.html (operator page) [opl.letterhead.submit] | (new) | Save letterhead | gate | approved |
| DPA-C83 | internal/console/oplegal.go (message) [opl.letterhead.err.logo] | (new) | The logo must be a PNG or SVG under 200 KB, with no scripts or links. | gate | approved |
| DPA-C84 | internal/console/oplegal.go (message) [opl.letterhead.done] | (new) | Letterhead saved. New acceptances use it; earlier ones keep theirs. | gate | approved |
| DPA-C85 | internal/console/templates/ops_legal.html (operator page) [opl.list.heading] | (new) | Accepted agreements | gate | approved |
| DPA-C86 | internal/console/templates/ops_legal.html (operator page) [opl.list.col.account] | (new) | Account | gate | approved |
| DPA-C87 | internal/console/templates/ops_legal.html (operator page) [opl.list.col.customer] | (new) | Customer | gate | approved |
| DPA-C88 | internal/console/templates/ops_legal.html (operator page) [opl.list.col.country] | (new) | Country | gate | approved |
| DPA-C89 | internal/console/templates/ops_legal.html (operator page) [opl.list.col.accepted] | (new) | Version accepted | gate | approved |
| DPA-C90 | internal/console/templates/ops_legal.html (operator page) [opl.list.col.inforce] | (new) | In force | gate | approved |
| DPA-C91 | internal/console/templates/ops_legal.html (operator page) [opl.list.col.by] | (new) | Accepted by | gate | approved |
| DPA-C92 | internal/console/templates/ops_legal.html (operator page) [opl.list.col.when] | (new) | When | gate | approved |
| DPA-C93 | internal/console/templates/ops_legal.html (operator page) [opl.list.empty] | (new) | No account has accepted an agreement yet. | gate | approved |
| DPA-C94 | docs/site/data-processing.md (guide) [dpa.docs.section] | (new) | An account owner can accept the data processing agreement under Settings. Read it, fill in your company's details and press Accept the agreement. Any member of the account can open the record of what was accepted, and when. If a new version is published, you'll see when it applies to your account, and you can object before then. | gate | approved |
| DPA-C95 | docs/site/data-processing.md (page heading) [docs.dpa.title] | (new) | Data processing agreement | gate | approved |
| DPA-C96 | docs/site/nav.json (menu label) [docs.dpa.nav_label] | (new) | Data processing agreement | gate | approved |
| DPA-C97 | docs/site/nav.json (menu description) [docs.dpa.nav_blurb] | (new) | Accept the agreement that covers personal data in your apps, and keep a record of it. | gate | approved |
| DPA-C98 | internal/console/dpapane.go (rate limit) [dpa.ratelimit] | (new) | Too many requests. Wait a minute and try again. | gate | approved |
| DPA-C99 | internal/console/templates/ops_legal.html (letterhead form) [opl.letterhead.remove_logo] | (new) | Remove the logo | gate | approved |
