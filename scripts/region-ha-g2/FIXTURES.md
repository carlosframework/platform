# G2 fixtures.

## Frozen body and log formats.

Tasks 6 and 8 parse these formats. The exported constants in `fixture/main.go` define the exact bytes. Every HTTP body ends with one LF. `LogFormat` has no LF. The stdout logger adds it after writing the response, without a timestamp or prefix.

| Constant | Body or log line, before the final LF. |
| --- | --- |
| `ResponseFormat` | `g2fixture box=<hostname> hits=<count> max=<max n> rid=<rid>` |
| `RangesFormat` | Comma-separated inclusive ranges, such as `1-120,125-300`. A single number has no hyphen. An empty database gives only LF. |
| `FetchFormat` | `fetch status=<code> ms=<n>` |
| `FetchErrorFormat` | `fetch error=<class>` |
| `HairpinNotConfigured` | `hairpin address not configured.` |
| `LogFormat` | `g2fixture status=<code> host=<r.Host> path=<sanitised path> rid=<rid>` |
| `InvalidNumberBody` | `n must be a positive integer.` |
| `DatabaseErrorBody` | `database error.` |
| `NotFoundBody` | `not found.` |
| `MethodNotAllowedBody` | `method not allowed.` |
| `MisdirectedBody` | `misdirected request.` |

`POST /write?n=<int>` inserts a positive decimal integer of at most 9223372036854775807. A duplicate is ignored. A 200 write response means the write was saved locally and the WAL was fsynced. It does not mean the write was replicated. `GET /` reports the same database count and maximum without writing. An empty database reports `hits=0 max=0`. `box` is the operating system hostname. In both the body and log, `rid` keeps only `[A-Za-z0-9._:-]` from `X-Request-Id`, then truncates to 64 characters. An empty result becomes `-`. Invalid numbers return 400. Database failures return 500 without `hits=`. `GET /ranges` reports the stored numbers in ascending order. Responses use `Cache-Control: no-store`.

The log prefix remains `g2fixture status=<code> host=<host> path=`. The logged path comes from the decoded request path. It keeps `[A-Za-z0-9._~/%-]`, replaces every other character with `_`, then truncates to 128 characters. Spaces, newlines and control characters cannot introduce fields or log lines. This changes only the log, not request routing.

Set `G2_FIXTURE_HOSTS` to the fixture's own hostname. This optional comma-separated list matches the request Host exactly, including any port. Spaces around list entries are ignored. When configured, every request with an unlisted Host returns 421. This includes `/fetch`, which refuses before making an outgoing request. When unset, all hosts are accepted.

The activator's readiness probe logs `host=carlos path=/` on wake. With the host list set to the fixture's hostname, this probe gets 421, which the activator accepts because it is below 500. Match evidence on the fixture host so readiness probes do not enter the drill evidence.

For T4, confirm that a backhauled request logs the exact fixture hostname without a port. The trigger accepts a plain lowercase DNS name with at least one dot and matches `g2fixture status=200 host=<fixture> path=/` only at the start of a line. Another app on the box can still print that line. Keep the drill's journal sources controlled during the approved window.

Deliver the trigger through Bash so it works when `/run` is mounted with `noexec`:

```sh
systemd-run --unit=g2-firstserve --collect /bin/bash /run/g2-firstserve.sh --fixture <host>
```

Do not pass `--setenv` or `-E`. `PROC_ROOT` and `ID_CMD` are only for offline tests. Record the delivered script's SHA-256 in the window log. The script removes itself only when its path is under `/run`.

Read and save the stamp promptly through the window's approved SSM session. The Auto Scaling Group (ASG) terminates the box. The stamp records `match_read_utc`, `stop_utc` and `pid`. The first time is when the script read the matching line, not the journal entry's original time. The second is immediately before STOP. Both times are UTC. The script also prints both times and the PID.

`GET /fetch` makes an HTTPS GET of `/` on the incoming Host, and uses that hostname as the TLS server name. A Host port is retained in the URL and removed from SNI. The connection goes only to `G2_HAIRPIN_ADDR`, with no proxy or redirect following and a five-second timeout. TLS certificates must validate against the system trust store. The outer response is 200 when an HTTP response arrives, including a redirect; `status` is that response's code and `ms` is elapsed whole milliseconds. An unset address returns 503. A request failure returns 502 with class `timeout`, `tls`, `connect` or `request`. `request` means the URL could not be built; other transport failures use `connect`. No error body contains raw network errors.

## Create the window fixtures.

These commands are for the approved drill window. The build task does not run them. Replace all angle-bracket placeholders. Use the window's console and account. Configure them so new instances land in `<pool>` in `<region>`. Signed-in `instances enable` cannot set the pool. Confirm that placement before creating fixtures.

Build the binary from the repository root. The activator supplies `--socket <socket>` and `--db <database>` when it starts the app. The database uses SQLite WAL, explicit `synchronous(FULL)` and a 5000 ms busy timeout.

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o <binary> ./scripts/region-ha-g2/fixture
```

Create a separate app for each label below. Set `<app>` to the chosen app identifier and `<label>` to its fixture label. Create fresh instances without copying or importing an existing database.

| Fixture label. | Replication class. |
| --- | --- |
| `g2-stream` | `stream` |
| `g2-batched` | `batched` |
| `g2-daily` | `daily` |
| `g2-hairpin` | `stream` |

```sh
carlos apps create --app <app> --region <region>
carlos instances enable --app <app> --channel edge
carlos env set --app <app> G2_FIXTURE_HOSTS=<label>.<domain>
carlos deploy --app <app> --version <v> --channel edge <binary>
carlos instances create --app <app> --host <label>.<domain> --channel edge
carlos instances list --app <app>
```

Read back each saved instance record using the window's operator credentials. Save it with the drill evidence. Check `ha: true` and `pool: <pool>` before sending numbered writes. For a home-region fixture in dev ie, `region` must be `""` or absent, as required by card G1.1 and `internal/provision/provision.go:60`. If it is anything else, stop. The formatted `instances list` output does not prove these fields.

```sh
aws --profile <profile> --region <aws-region> s3 cp s3://<control-bucket>/apps/<account-id>/<app>/instances/<label>.<domain>.json <record.json>
```

For the hairpin app, set the selected Network Load Balancer (NLB) address before its first wake. If its egress policy restricts private addresses, the window must already allow this destination.

```sh
carlos env set --app <app> G2_HAIRPIN_ADDR=<nlb-ip>:443
```

The route must hibernate and have a database path set. The replication class takes effect only at the instance's next wake. Set it on every serving box before the fixture's first wake, and on every replacement before it can serve. Keep requests away from the fixture until this setup is complete.

On each box, open the window's approved Systems Manager (SSM) session and run the following command with `<h>` set to the fixture's full hostname. Set `<class>` from the table.

```sh
carlos route --host <h> --replication <class>
```

If the fixture is already awake, put it to sleep through the API after setting the class. Wait until it is asleep, then wake it again with a request to its own hostname. This also loads the configured environment. An awake instance keeps its old replication interval until it sleeps and wakes.

After the wake, run box-local `carlos instances` on every serving box and save the `REPL` column as evidence. `REPL` contains the registry setting, so the readback alone does not prove that an already running instance adopted the interval. Keep the sleep and wake evidence with it. Signed-in `carlos routes` has a `REPLICATION` column, but that console view is not per-box proof.

```sh
carlos instances
```

Repeat the setup on every replacement before it can serve and before each drill. `carlos route --replication` edits only the box where it runs. Instance records do not carry the class, so setting it on one box does not configure the others. Stop the drill if any serving box has the wrong class or has not woken since the class was set.

## Once-timers for drill 1

In the approved window, use a root shell on the serving box while the fixture is awake. Register one timer for about t0 plus 25 minutes and another for t0 plus 48 hours. Use a different `<timer-name>` and `<reserved-n>` for each timer. Names must match `[a-z0-9][a-z0-9-]{0,31}`. Set `<at-utc>` to the intended UTC time in RFC3339 form. The request body has exactly `at` and `path` (`internal/schedule/control.go:104`). Delivery always uses POST, so there is no method field (`internal/schedule/runner.go:743`). Query parameters are allowed in the path (`internal/schedule/declaration.go:40`).

Reserve 9000000001 through 9000000999 for these timers. Allocate a fresh number for each registration and record the fixture, timer name, number and due time in the window evidence. The probe's default run-unique range starts at the run's epoch seconds times 1000000 plus one. At the drill date it is above this reservation and cannot collide. If you override `--write-base`, keep the entire run range outside the reservation and distinct from every other run.

Use the serving instance's `CARLOS_CONTROL_SOCKET` value for `<control-socket>`. The control socket is the app socket path with `.control` appended (`internal/activator/backend_exec.go:2395`). For the flat layout it is `/run/carlos/<host>.sock.control` (`internal/provision/provision.go:3180`). For the nested layout it is `/run/carlos/instances/<instance-id>/app.sock.control` (`internal/provision/provision.go:3243`). The instance identifier is defined in `internal/provision/provision.go:3221`. If a generation uses a different app socket, use that generation's control socket.

Read `CARLOS_ADMIN_TOKEN` from the instance's own `<host>.env` file, without sourcing it as shell code. Its path is `<data-dir>/<host>.env` for the flat layout or `<data-dir>/instances/<instance-id>/<host>.env` for the nested layout (`internal/activator/paths.go:40`). The control handler reads that token on each request (`internal/activator/backend_exec.go:2408`). Supply it as `<instance-admin-token>` below. Keep the token out of saved evidence.

```sh
curl --fail-with-body --silent --show-error --noproxy '*' \
  --unix-socket '<control-socket>' \
  --request PUT \
  --header 'Authorization: Bearer <instance-admin-token>' \
  --header 'Content-Type: application/json' \
  --data '{"at":"<at-utc>","path":"/write?n=<reserved-n>"}' \
  'http://<host>/schedule/<timer-name>'
```

Save the returned timer record. Read it back through the same socket with `GET /schedule` and the same bearer (`internal/schedule/control.go:225`). Stop if either request fails or the name, path or due time differs. Register the second timer with its own name, reserved number and time. Do not register a finished timer again.

After each due time, read the fixture through the entry selected for the drill:

```sh
curl --fail-with-body --silent --show-error --noproxy '*' \
  --resolve '<host>:443:<entry-ip>' 'https://<host>/ranges'
```

The returned ranges must contain the reserved number exactly once, either as a single number or inside one inclusive range. Each successful delivery also produces `g2fixture status=200 host=<host> path=/write rid=-` in the fixture log. The fixture logs only the path, so the query number is absent from that line (`scripts/region-ha-g2/fixture/main.go:78`). Match it to the schedule event containing the timer name and `/write?n=<reserved-n>` (`internal/schedule/runner.go:684`). Save that event, the fixture line and the ranges. The 48 hour timer also needs the adopter's marker evidence required by the card.

The fixture ignores duplicate numbers (`scripts/region-ha-g2/fixture/main.go:172`). One occurrence in `/ranges` proves a stored write, but cannot prove there was only one delivery attempt. Check the schedule events for duplicate attempts before recording the card's once-only result.
