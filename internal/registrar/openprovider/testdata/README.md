# Openprovider response fixtures

Source: [https://developer.openprovider.com/data/swagger.spec.js](https://developer.openprovider.com/data/swagger.spec.js), the schema loaded by the `/v1` reference on 2026-11-01. Each fixture starts from the named definition's `example`. The table records every substitution; other fields retain the reference values.

| Fixture | Definition | Substitutions |
| --- | --- | --- |
| `login.json` | `authLoginResponse` | None; the token is the public example token. |
| `check-reference.json` | `domainCheckDomainResponse` | None. |
| `check.json` | `domainCheckDomainResponse` | `data.results[0]`: domain `example.com` → `shop.example`, status `active` → `free`, reason → empty; `price.reseller` → EUR 8.99. |
| `contact-create.json` | `customerCreateCustomerResponse` | None. |
| `contact-get.json` | `customerGetCustomerResponse` | None. |
| `contact-update.json` | `customerUpdateCustomerResponse` | `data.success`: false → true. The schema uses a boolean; the customer quickstart's string `"true"` is not used. |
| `register.json` | `domainCreateDomainResponse` | None. |
| `lookup.json` | `domainListDomainsResponse` | First result's domain → `{name: "shop", extension: "example"}`, status `PRE` → `ACT`; total 999 → 1. |
| `balance.json` | `resellerGetResellerResponse` | None. |
| `taken.json` | `errorError` | Code 0 → 311; description → `Domain already registered or reserved`. |
| `transfer_check.json` | `domainCheckDomainResponse` (`check-reference.json`) | Domain `example.com` → `shop.example`; `whois` → a synthetic ICANN-format WHOIS text with `Domain Status: clientTransferProhibited`. The reference does not document the `whois` text's format. |
| `transfer_price.json` | `priceGetPriceResponse` (`GET /v1/domains/prices`) | `data.price.reseller` → EUR 8.99. |
| `transfer_request.json` | The "Transfer a domain" response example in the `/v1` domain quickstart (the `DomainQuickstart` tag description in the same schema file) | None: status `REQ`, the example's echoed `auth_code`. |
| `transfer_status.json` | `domainListDomainsResponse` (`lookup.json`) | Status `ACT` → `REQ`; type `NEW` → `TRANSFER`; nameservers → `ns1.dns.example`, `ns2.dns.example`; `auth_code` and `internal_auth_code` → empty. |
| `transfer_refused.json` | `errorError` | Code 0 → 358; description → `Provided authorization code is incorrect`. |
| `transfer_status_echo.json` | `errorError` | Synthetic: code 0 → 399; a description echoing the test auth code, for the status read's secrecy test. |

Transfer request fields and the `ACT`/`REQ`/`FAI` statuses come from the `/v1` quickstart and [https://openprovider.help/books/api-integrations/page/14-domains-api-how-to-transfer-a-domain](https://openprovider.help/books/api-integrations/page/14-domains-api-how-to-transfer-a-domain) (which documents `period`, absent from the `/v1` request schema). The transfer price's `operation=transfer` comes from [https://openprovider.help/books/api-integrations/page/3-domains-api-how-to-retrieve-domain-price](https://openprovider.help/books/api-integrations/page/3-domains-api-how-to-retrieve-domain-price), and the check's `with_whois` from [https://openprovider.help/books/api-integrations/page/2-domains-api-check-domain](https://openprovider.help/books/api-integrations/page/2-domains-api-check-domain). Transfer refusal codes (313, 317, 318, 322, 326, 327, 328, 352, 358, 369, 514, 542, 547, 19004) and the status-read codes 320 and 500 come from the error catalogue below. `PEN` and `REJ` appear only in the schema's `DomainStatisticsByStatus`.

Code 311 comes from [https://openprovider.help/books/api-integrations/page/api-error-codes](https://openprovider.help/books/api-integrations/page/api-error-codes). Its description here is shortened. The same catalogue supplies privacy refusal codes 19006/19007 and unknown-error code 199 used in tests.

`TestTransferStatusPicksItsOwnRecord` builds a synthetic list from `transfer_status.json`: the one record repeated with its `id`, `status` and `creation_date` changed, standing for an earlier failed transfer of the domain and its retry. The record's `id` and `creation_date` are the reference's `domainListDomainsResponse` fields; the transfer answer's `id` is the field `register.json` (`domainCreateDomainResponse`) carries, which the quickstart's transfer example leaves out. `creation_date` is read as UTC: the reference gives no zone.

Other test responses are synthetic variants for missing fields, pending or deleted registrations, errors, and empty results. Tests also change the premium flag and return a different customer handle to distinguish creation from update. These variants are not captured API responses. No live customer data or credentials are included.
