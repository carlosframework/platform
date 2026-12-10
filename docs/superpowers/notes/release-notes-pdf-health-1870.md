# Release notes draft: a PDF door health check, and why requests were refused

Draft for the release that ships #1870. Approved unchanged in Paul's copy
review jnnd2v22rdqy67jnak72eyze3a (2026-12-10).

---

**The PDF door has a health check, and `carlos system pdf status` says why requests were refused.** An app can call `GET` or `POST /api/cli/apps/{account}/{app}/pdf/health` with its Service credential to check the credential and the engine. The check costs no render, rate token or allowance, and is not recorded as a request. Refused requests now record a reason and the route asked for, and `carlos system pdf status` lists refusals by reason and by app, with a `--json` form. Only the console and the CLI change; no box roll is needed.
