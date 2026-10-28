| id | current | new | why |
|---|---|---|---|
| CPF-20 | How long the console took to send the first byte of each page over its last 2,048 requests. A warm request was served from memory and should answer within 150 ms. A cold request had to fetch from S3 or a box and should answer within 500 ms. | This page shows the time to first byte for the last 2,048 page requests. Warm requests make no S3 or box requests before the first byte. They use memory and the console database and have a 150 ms budget. Cold requests make at least one S3 or box request before the first byte and have a 500 ms budget. | Defines both budgets clearly |
| CPF-25 | How long each change took to answer, timed from when the console had read the whole request, so upload time does not count. Changes should answer within 500 ms. | Each change is timed from when the console has read the whole request to its first byte. Upload time does not count. The budget is 500 ms. | Uses the exact timing point |
| CPF-27 | The console has made <n> S3 requests since it started that no page request or background job caused. | The console has made <n> S3 requests since it started outside page requests and background jobs. | Shorter and clearer |
| CPF-29 | S3 per run | Average S3 requests | States that the value is an average |

Flagged rows:

| id | problem |
|---|---|
| None | No rows flagged. |

Changed: 4. Flagged: 0. Left alone: 6.