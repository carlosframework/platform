# Copy pass brief: plan stage notices (plans 4b)

You are reviewing user-facing strings for a hosting console (the carlos platform). Paul, the owner, delegated this review to you. Apply his house rules and return improved strings.

## House rules

- No em dashes or en dashes used as dashes. Where you would use one, end the sentence with a full stop and start a new one.
- Plain words, short sentences, no jargon, no marketing tone, no exclamation marks.
- CLI strings (keys starting `cli.`) are entirely lower case, with no full stop at the very end. Banner strings use normal sentence case.
- Keep the one `%s` placeholder in each string.
- Do not name the product.
- Facts that must stay true: email for the whole account is paused because it sent twice its plan's daily limit, and it resumes at midnight UTC; for storage, new uploads are refused but downloads and deletes still work; storage writes come back once usage is under the plan's limit.

## How the strings combine

`%s` is a usage phrase. Examples: `100 of 50 emails today`, `3 GB of 1 GB object storage`.

- banner, email: Email is paused until midnight UTC: this account sent 100 of 50 emails today.
- banner, storage: New uploads to this account's storage are refused: 3 GB of 1 GB object storage. Downloads and deletes still work.

## Strings

| key | current |
|---|---|
| `banner.email_paused` | Email is paused until midnight UTC: this account sent %s. |
| `cli.email_paused` | email is paused until midnight utc: this account sent %s |
| `banner.storage_denied` | New uploads to this account's storage are refused: %s. Downloads and deletes still work. |
| `cli.storage_denied` | new uploads are refused: %s. downloads and deletes still work |

## Answer

Return a Markdown table with columns `key`, `new`, `why` for every key, `new` equal to `current` where no change is needed. Then a section `Flags` for anything Paul must decide. Do not edit any files.
