You are the copy-review gate for this set. Paul delegated copy review to you on 2026-10-25, so your verdicts ARE the review. Do NOT run the copy-review skill or start any server. Do not edit files.

# Copy pass: carlos domains contact prompts and busy line (CLI)

`carlos domains buy` and `carlos domains transfer` ask for the registrant's contact details when the account has no usable saved contact.

The form now does the following:
- It asks one field at a time. Each field shows a default as `Label [value]: `, and Enter keeps it.
- It checks each answer as it is typed. A bad answer prints a reason line and asks the same field again.
- It takes the phone number as one field, after the country, so a number without + uses the country's calling code.
- When no purchase or transfer started, it offers to save what was typed as a contact.

The form opens with a choice of saved contacts. A busy line (a spinner, on a terminal only, on stderr, cleared before any other output) shows while the CLI waits on the console.

Reference for the surrounding approved strings: the `domainsBuyCopy` and `domainsTransferCopy` maps in domains_buy_copy.go, on branch cli-contact-prompts, in the worktree /home/paulca/.cache/tmp/cli-contact-prompts.

## House rules for cli strings

- Lower case, no final full stop (prompts keep their trailing space; output lines keep their `\n`).
- Plain short words: lead with the state, then what to do.
- No em or en dashes.
- No exclamation marks.
- Keep every placeholder (`%s`, `%d`, `%v`), the same number of each and in the same order.
- Keep command names and flags exactly as written: `--contact`, `--contact-file`, `contact.json`, `[Y/n]`, `n`.
- Example values are data: `+353 87 123 4567`, `name@example.com`, `IE`.
- The `…` in busy lines is the single ellipsis character; keep it or replace it with nothing, never with three dots.

## Fixed by Paul (do not review)

The field labels are Title Case (Paul's ruling, 2026-11-27):
- First Name
- Last Name
- Company (optional)
- Email
- Street
- House Number (optional)
- City
- State or Province (optional)
- Postal Code
- Country
- Phone

A label fills `%s` in `contactField` / `contactFieldDefault`. A label also fills `contactRequired`'s `%s`, giving for example `Postal Code is required`. Say if that reads badly, and propose the fix as a new text for `contactRequired` only.

## Strings to review (key: draft)

- contactField: `%s: `
- contactFieldDefault: `%s [%s]: `
- contactRequired: `%s is required`
- contactPhoneRequired: `a phone number is required, because domain registries need one. for example +353 87 123 4567`
- contactPhoneChars: `use digits, spaces, dashes and brackets, with + before the calling code. for example +353 87 123 4567`
- contactPhoneCode: `start with + and the calling code. for example +353 87 123 4567`
- contactPhoneSplit: `put a space after the calling code. for example +353 87 123 4567`
- contactPhoneNumber: `enter the number after the calling code. for example +353 87 123 4567`
- contactEmailInvalid: `that does not look like an email address. for example name@example.com`
- contactCountryInvalid: `use the country's two-letter code. for example IE`
- contactPickHeader: `saved contacts:`
- contactPickLine: `  %d  %s\n`
- contactPickPrompt: `use which contact? a number, or n for a new one [1]: `
- contactPickInvalid: `enter a number from 1 to %d, or n for a new contact`
- contactSaveOffer: `save these details as a contact? [Y/n] `
- contactSavedAs: `saved as contact %s. use it next time with --contact %s\n`
- contactSaveFailed: `could not save the contact: %v. to use these details next time, save this as contact.json and pass --contact-file contact.json:\n` (followed by the JSON)
- spinCheck: `checking %s…` (%s is the domain)
- spinStartBuy: `starting the purchase…`
- spinStartTransfer: `starting the transfer…`
- spinSaveContact: `saving the contact…`
- spinWait: `waiting for %s…` (%s is the domain)

Note: sentences inside one line are joined with ". " and the line stays lower case after the full stop. That is the existing CLI pattern; keep it unless it misleads.

Answer with a `key | new text | why` table for every key (new text = the draft when you keep it), then a Flags section.

## Follow-up

You are the copy-review gate for this set. Paul delegated copy review to you on 2026-10-25, so your verdict IS the review. Do NOT run the copy-review skill or start any server. Do not edit files.

This is a follow-up to /home/paulca/.cache/cli-contact-prompts/LUNA-BRIEF.md (same CLI contact form; your verdict on it is in LUNA-RESULT.md). The same house rules for cli strings apply.

Changes since your pass:
- The phone field now accepts any number without a space after the calling code, so `contactPhoneSplit` was removed.
- One new string. It appears when the whole number, calling code included, has fewer than 7 or more than 15 digits:
  - contactPhoneLength: `that number is too short or too long. enter it with its calling code, for example +353 87 123 4567`

Keep it consistent with your approved siblings. For example, contactPhoneRequired reads `enter a phone number. domain registries require one. for example +353 87 123 4567`.

Answer with a `key | new text | why` row, then Flags.
