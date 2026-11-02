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

Code 311 comes from [https://openprovider.help/books/api-integrations/page/api-error-codes](https://openprovider.help/books/api-integrations/page/api-error-codes). Its description here is shortened. The same catalogue supplies privacy refusal codes 19006/19007 and unknown-error code 199 used in tests.

Other test responses are synthetic variants for missing fields, pending or deleted registrations, errors, and empty results. Tests also change the premium flag and return a different customer handle to distinguish creation from update. These variants are not captured API responses. No live customer data or credentials are included.
