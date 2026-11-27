| key | new text | why |
|---|---|---|
| contactField | `%s: ` | keep |
| contactFieldDefault | `%s [%s]: ` | keep |
| contactRequired | `enter a value for %s` | `Postal Code is required` reads like a heading with Title Case labels; this is more natural and actionable |
| contactPhoneRequired | `enter a phone number. domain registries require one. for example +353 87 123 4567` | clearer action and simpler grammar |
| contactPhoneChars | `use digits, spaces, dashes, dots and brackets. for an international number, start with + and the calling code. for example +353 87 123 4567` | includes dots, which are accepted, and clarifies the international-number rule |
| contactPhoneCode | `start with + and the calling code. for example +353 87 123 4567` | keep |
| contactPhoneSplit | `put a space after the calling code. for example +353 87 123 4567` | keep |
| contactPhoneNumber | `enter the number after the calling code. for example +353 87 123 4567` | keep |
| contactEmailInvalid | `enter an email address. for example name@example.com` | more direct than “that does not look like” |
| contactCountryInvalid | `use the country's two-letter code. for example IE` | keep |
| contactPickHeader | `saved contacts:` | keep |
| contactPickLine | `  %d  %s\n` | keep |
| contactPickPrompt | `choose a contact by number, or enter n for a new one [1]: ` | “use which contact?” is unidiomatic |
| contactPickInvalid | `enter a number from 1 to %d, or n for a new contact` | keep |
| contactSaveOffer | `save these details as a contact? [Y/n] ` | keep |
| contactSavedAs | `saved as contact %s. use it next time with --contact %s\n` | keep |
| contactSaveFailed | `could not save the contact: %v. save the details below as contact.json, then pass --contact-file contact.json next time:\n` | makes clear that the JSON below should be saved |
| spinCheck | `checking %s…` | keep |
| spinStartBuy | `starting the purchase…` | keep |
| spinStartTransfer | `starting the transfer…` | keep |
| spinSaveContact | `saving the contact…` | keep |
| spinWait | `waiting for %s…` | keep |

### Flags

- P1: none.
- Apply the six copy changes above; the remaining strings pass.
- Placeholders, command names, flags, trailing spaces, newlines, and ellipsis usage are preserved.
- No files were edited.

## Follow-up

contactPhoneLength | that number is too short or too long. enter it with its calling code, for example +353 87 123 4567 | Consistent with the approved phone-validation wording and example.

Flags: none
