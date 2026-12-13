| where | current text | verdict | final text | reason |
|---|---|---|---|---|
| `docs/site/cli.md` | A request that does not stream gets the whole reply at once, so `chunk_delay` does not apply, and `fail_after` counts bytes instead of chunks. | revise | For a request that does not stream, the fake writes one JSON body. `chunk_delay` does not apply, and `fail_after` writes the first N bytes of that body before dropping the connection. | Clarifies what “counts bytes” means and matches the stated behavior. |

FLAGS: none