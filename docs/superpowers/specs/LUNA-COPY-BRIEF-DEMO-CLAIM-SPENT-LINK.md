You are the copy-review gate itself for this set. Paul delegated copy review to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. Do not edit any file. You are writing a review report into your final answer.

Context: a person opens a private link to keep a temporary demo app that an AI agent built for them. Demos last 24 hours. These are the messages when the link can no longer be used. They show on a web page, and the same text goes back to the person's agent in a JSON error. Audience: a person, often not technical.

Facts:
- Expired: the demo's 24 hours ended and it is deleted. Nothing can be recovered. The next step is to ask their agent to build it again, which makes a new demo with a new link.
- Already kept: someone already kept this demo as a permanent app in a console account. If it was them, it is in their console account. The link can't be used again.
- Taken down: the platform operator removed it. Nothing can be recovered.
- Unknown: the link is wrong or incomplete, for example cut off when copied. They should copy the whole link again from where their agent gave it.

House rules: plain words, short sentences, no marketing tone, no exclamation marks, no em or en dashes used as dashes, sentence case, full stops on sentences. Do not name the product.

Answer with one markdown table, `| key | new | why |`, `unchanged` in why if kept. Nothing else.

| key | Draft |
|---|---|
| demoClaimExpired | This demo has expired. Its 24 hours ended and it has been deleted. Ask your agent to build it again for a new link. |
| demoClaimAlreadyKept | This demo has already been kept as a permanent app. If you kept it, you will find it in your console account. |
| demoClaimTakenDown | This demo was taken down and cannot be kept. |
| demoClaimLinkBroken | This link does not work. Copy the whole link again from where your agent gave it to you. |
