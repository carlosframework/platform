# 🤖 Rails apps on CARLOS via tebako — feasibility (2026-08-21)

> 🤖 Written by an LLM (Claude) from a working prototype, not from reading.
> Every number below was measured on a 4-core x86_64 Linux box on
> 2026-08-21 with tebako 0.1.9 + ruby 3.4.2 + Rails 8.1.3.1. The prototype
> is reproducible from §6.

**Status:** Exploration. No platform change is proposed yet; §8 lists the
one that would be needed if we take this on.

**Question.** CARLOS's exec backend runs a tenant as `<bin> --socket <path>
--db <path>` — one file, no interpreter, no install step. Can
[tebako](https://www.tebako.org/) turn a Rails app into that file?

**Answer.** Yes, with five changes to a stock Rails app and one thing the
platform would have to provide. A default Rails 8 app, pressed to a 34 MB
binary, boots to a 200 in **2.4 s**, serves reads and writes against the
SQLite file CARLOS hands it, and stops on SIGTERM in **83 ms** — offline,
with no writable `$HOME`, from a shared read-only runtime cache. That is
inside every gate the exec backend applies.

## 1. The contract the binary has to satisfy

From the code, not the docs (`internal/activator/backend_exec.go`):

| # | Requirement | Where |
|---|---|---|
| 1 | `exec.Command(bin, "--socket", rt.Socket, "--db", dbPath)` — argv is exactly this, and the app binds the unix socket itself | `backend_exec.go:551` |
| 2 | Health: `GET http://carlos/` over that socket must answer `< 500` within **30 s**, polled every 150 ms | `waitHealthy`, `spawnHealthTimeout` |
| 3 | Stop: SIGTERM, then SIGKILL when the stop context expires | `childProc.Stop` |
| 4 | First boot only: the route's seed argv followed by `--db <path>`, exit 0 or the wake fails | `ExecBackend.Seed` |
| 5 | Env is the two merged `EnvironmentFile` layers; the agent owns `CARLOS_CONTROL_SOCKET`/`CARLOS_PURGE` in both directions | `instanceEnv`, `childEnv` |
| 6 | stdout/stderr are teed line-wise into `carlos logs` | `teeStd` |
| 7 | One artifact per `GOOS-GOARCH` key; the fleet's is **`linux-arm64`** | `deploy.go:42` |
| 8 | One ship request is capped at **256 MiB** across all parts | `apiShipMaxBytes` |

Nothing here says "Go". Points 1–6 are what a Rails app has to be taught;
7–8 are what the artifact has to fit.

## 2. What tebako is now (this matters)

The tebako most of the web documents — the Ruby gem, `tebako press`
building a ruby from source, `--tebako-mount`, versions 0.9–0.12 — is the
**old line**. The repo was rewritten as a Rust stack and reset to
**v0.1.9 (2026-08-15)**. What replaced it:

- A **tpkg** container: a ~2 MB Rust bootstrap + 1–8 payload images +
  a trailer, stitched into one file.
- **TFS**, a userland VFS: the app tree is mounted read-only at
  `/__tfs__`, the app at `/__tfs__/local`.
- Prebuilt **runtime images** (ruby 3.1–4.0, linux gnu/musl × x86_64/arm64,
  macOS, Windows) — press no longer builds a ruby.
- `--jail` host-access policy, defaulting to **`open`**: host reads and
  writes pass through. That is why `--db /data/x.db` just works.

Rails appears **nowhere** in the current docs. It is not a supported
scenario; it is a thing that happens to work.

## 3. What was measured

Default `rails new` (Rails 8.1.3.1, sqlite3, puma, propshaft, importmap,
turbo/stimulus, Active Storage, Action Mailer, scaffolded `Post`
resource), pressed with ruby 3.4.2.

| | fat (`-m fat`) | lean (`-m lean`) |
|---|---|---|
| artifact | 89.7 MB | **34.2 MB** |
| shared runtime cache on the box | 64 MB | 64 MB |
| press time (warm) | ~70 s | ~70 s |

| measurement | value |
|---|---|
| cold start → first HTTP 200 (`/`) | **2.42 s** (locked-down config) / 2.67 s |
| `GET /up` (Rails health) | 200 |
| `POST /posts` → row in the SQLite file CARLOS named | 302, row present |
| SIGTERM → process gone | **83 ms**, graceful |
| RSS, single instance, `eager_load = true` | **237 MB** |
| three concurrent instances, one read-only cache | 3 × ~237 MB, all 200 |
| seed path (`<bin> seed --db …`, runs migrations) | 2.7 s |

Against the contract: 2.4 s is 12× inside the 30 s health gate; 237 MB is
under the unit template's `MemoryMax=512M`, though not by much; 34 MB is
7× inside the ship cap.

## 4. The five changes a stock Rails app needs

1. **An entrypoint that speaks the contract.** `bin/carlos` parses
   `--socket`/`--db`, unlinks a stale socket, and runs Puma
   programmatically bound to `unix://<socket>`. It also implements the
   `seed` verb (§6 has it in full).
2. **Everything Rails writes moves off the image.** The app tree is
   read-only. `tmp`, `log`, Active Storage's disk root and the cache store
   are pointed at a state directory beside the `--db` path. Rails 8
   already logs to STDOUT in production, which is what `carlos logs`
   wants.
3. **Bootsnap has to go.** Its C extension opens files with syscalls that
   the runtime's VFS does not answer: `bs_fetch:open_current_file:open:
   /__tfs__/…/yaml.rb (Errno::ENOENT)` at boot, before Rails loads. Delete
   the gem and the `require` in `config/boot.rb`. (This is the general
   shape of the risk: a native extension doing its own file IO inside the
   image.)
4. **No relative paths — cwd is the host's.** `Dir.chdir` into the image
   fails `ENOENT`, so tebako's own `--cwd` press option is broken for this
   runtime, and cwd stays wherever the agent was. Anything Rails resolves
   relative to cwd silently resolves to the wrong place: migrations ran
   against an **empty** `db/migrate` and reported success, leaving a
   database with `schema_migrations` and no tables. Fixed by setting
   `ActiveRecord::Migrator.migrations_paths` (and
   `DatabaseTasks.migrations_paths`) to absolutes under `Rails.root`.
   Assume other gems have the same latent bug.
5. **Gems with system-library dependencies are out.** `image_processing`
   wants libvips/ImageMagick, which are not in the image and not on the
   box; dropped, with `config.active_storage.variant_processor =
   :disabled`. Packaging such a tool as a second payload is a tebako
   feature, but it is work, not a flag.

Assets precompile before press and ride in the image read-only;
`public_file_server.enabled = true` because the edge proxies everything to
the socket. `SECRET_KEY_BASE` comes from `carlos env` — a generated one
would invalidate every session on each wake.

## 5. Three frictions on the tebako side

**5a. A "fat" package is not self-contained (blocker without §8).**
`-m fat` embeds the 55 MB interpreter but, when the runtime is image-era,
still writes `;image` into the runtime_ref — so on first run the bootstrap
goes to GitHub for the 10 MB `.tfs` and installs it into `$HOME/.tebako`.
With no cache and no egress the binary does not run at all:

```
tebako-bootstrap: runtime "ruby@3.4.2;tebako=0.16.3;image;sha256=…" is
pre-era — no readable release manifest at …/v0.16.3/manifest.json —
refusing to install or execute            [exit 75]
```

`tebako inspect` calls the package **lean** even when pressed `-m fat`.
Pinning a pre-image runtime (`--tebako-version 0.15.9`) is refused by
0.1.9's contract gate, so there is no true fat package today.

**5b. The linux-gnu ruby SDK assumes clang and bakes in the factory's
paths.** Any gem without a precompiled platform gem fails to build during
press on a gcc host:

```
cc: error: unrecognized command-line option '-fdeclspec'
cc1: error: /root/.build/deps/include: Permission denied
cc1: error: /root/.build/deps/vcpkg_installed/x86_64-linux/include: Permission denied
```

`-fdeclspec` is clang-only; `/root/.build` and `/mnt/w` are the build
machine's directories, baked into the SDK's compile flags. Worked around
with a 10-line `cc`/`clang` shim on PATH that drops those three flags
(§6). Installing clang would presumably also do it. `sqlite3` and
`nokogiri` ship precompiled and are unaffected; `bigdecimal` is not.

**5c. Every run prints two lines to stderr** — an unsigned-trailer warning
and `runtime ruby-3.4.2 (cached)` — which land in `carlos logs` on every
wake. Signing the package (`--sign`) removes the first.

Also worth knowing: the DwarFS backend is **GPL-3.0** (`docs/spec/11` §8);
the pure-Rust alternative (limnifs) is specified but not shipped. A tenant
shipping a proprietary Rails app should look at that before we recommend
this path publicly.

## 6. The configuration that works on CARLOS

Press **lean**, and give the box a **shared, read-only runtime cache**:

```
TEBAKO_HOME=/opt/carlos/tebako     # seeded once, chmod a-w, shared by all tenants
TEBAKO_OFFLINE=1                   # cache hit or hard error — never a fetch at wake
```

Verified in exactly that shape: `env -i HOME=/nonexistent
TEBAKO_HOME=<read-only dir> TEBAKO_OFFLINE=1` with egress blocked — seed
migrated, serve answered 200 on `/` and `/up`, three tenants ran
concurrently off the one cache. This is the honest deployment story
anyway: one 64 MB ruby on the box, N × 34 MB tenant artifacts, exactly the
economics of a shared base image without a container runtime.

Reproduction, end to end:

```bash
# 0. the gcc shim (§5b) — drop clang-only and factory-absolute flags
cat > ccshim/cc <<'SH'
#!/bin/bash
args=()
for a in "$@"; do
  case "$a" in
    -fdeclspec) continue ;;
    -I/root/.build/*|-L/root/.build/*|-I/mnt/w/*|-L/mnt/w/*) continue ;;
  esac
  args+=("$a")
done
exec /usr/bin/gcc "${args[@]}"
SH
chmod +x ccshim/cc && cp ccshim/cc ccshim/clang

# 1. a stock app, minus what §4 rules out
rails new app --skip-solid --skip-kamal --skip-docker
#   Gemfile:  remove bootsnap, image_processing, thruster
#   boot.rb:  remove require "bootsnap/setup"
#   database.yml production:  database: <%= ENV.fetch("CARLOS_DB") { … } %>
#   storage.yml:              root: <%= ENV.fetch("CARLOS_STATE") { … } %>
#   production.rb:            paths["tmp"], paths["log"] under CARLOS_STATE,
#                             cache_store = :memory_store,
#                             public_file_server.enabled = true
#   application.rb:           active_storage.variant_processor = :disabled
RAILS_ENV=production SECRET_KEY_BASE_DUMMY=1 bin/rails assets:precompile

# 2. press
PATH=$PWD/ccshim:$PATH tebako press -r ./app -e bin/carlos -o out/app -m lean -R 3.4.2

# 3. run it the way CARLOS does
out/app seed --db /data/x.db
out/app --socket /run/carlos/x.sock --db /data/x.db
```

`bin/carlos`, in full:

```ruby
#!/usr/bin/env ruby
# frozen_string_literal: true
#   serve:  <bin> --socket <path> --db <path>
#   seed:   <bin> seed --db <path>
require "fileutils"

argv = ARGV.dup
mode = (argv.first && !argv.first.start_with?("-")) ? argv.shift : "serve"
socket = db = nil
until argv.empty?
  case (flag = argv.shift)
  when "--socket", "-socket" then socket = argv.shift
  when "--db", "-db"         then db = argv.shift
  else abort "carlos: unknown argument #{flag.inspect}"
  end
end
abort "carlos: --db is required" if db.nil? || db.empty?
abort "carlos: --socket is required to serve" if mode == "serve" && (socket.nil? || socket.empty?)

# The one writable place we are guaranteed: the directory holding the database.
state = File.join(File.dirname(File.expand_path(db)), ".#{File.basename(db, '.*')}-state")
%w[tmp tmp/cache tmp/pids tmp/storage storage log].each { |d| FileUtils.mkdir_p(File.join(state, d)) }

ENV["RAILS_ENV"]  ||= "production"
ENV["CARLOS_DB"]    = File.expand_path(db)
ENV["CARLOS_STATE"] = state
ENV["TMPDIR"]       = File.join(state, "tmp")
# SECRET_KEY_BASE comes from `carlos env` — never generate one here.

require_relative "../config/environment"

case mode
when "seed"
  # cwd is the HOST's, never Rails.root — a tebako image cannot be chdir'd
  # into, so every relative Rails path has to be made absolute by hand.
  abs = [Rails.root.join("db/migrate").to_s]
  ActiveRecord::Migrator.migrations_paths = abs
  ActiveRecord::Tasks::DatabaseTasks.migrations_paths = abs
  ActiveRecord::Base.connection_pool.migration_context.migrate
when "serve"
  require "puma"
  require "puma/configuration"
  require "puma/launcher"
  File.unlink(socket) if File.exist?(socket)
  config = Puma::Configuration.new do |c|
    c.bind "unix://#{socket}"
    c.app Rails.application
    c.workers 0
    c.threads 1, Integer(ENV.fetch("RAILS_MAX_THREADS", "5"))
    c.environment ENV["RAILS_ENV"]
    c.log_requests false
  end
  Puma::Launcher.new(config).run
else
  abort "carlos: unknown mode #{mode.inspect}"
end
```

## 7. What this buys, in CARLOS terms

- **Hibernation works.** 2.4 s wake, 83 ms stop, and the state that
  matters is the SQLite file CARLOS already replicates. Rails 8 opens
  SQLite in WAL mode, which is what litestream needs.
- **`carlos deploy` works unchanged.** One file, one `-target` key, the
  edge stamps `X-Carlos-Version` — the app has nothing to emit.
- **The seed hook is `db:migrate`.** A route's seed argv is `["seed"]` and
  first boot migrates. Ordinary redeploys do NOT re-run it, so a schema
  change on an existing instance still needs an answer (see §9).
- **Config and secrets are the existing env-file path.** `carlos env` sets
  `SECRET_KEY_BASE` and anything else; no new mechanism.

## 8. What the platform would have to provide

Exactly one thing: **the shared runtime cache** (§6) — seeded on each box,
read-only, with `TEBAKO_HOME`/`TEBAKO_OFFLINE` in the tenant's env. That
is a provisioning-pass change plus two env vars, not a new subsystem.
Until 5a is fixed upstream, the alternative is a tenant binary that
reaches GitHub on every cold box, which is not something the fleet should
do at wake time.

Second-order, if we productise it: `TEBAKO_RUNTIME_MIRROR` accepts
`file://` and `https://`, so the deployment bucket could serve runtimes
and the seeding step becomes a normal bucket read on the path the fleet
already trusts.

## 9. Not answered here

- **arm64.** The fleet ships `linux-arm64`; `tebako press` has no
  cross-compile flag and native gems are built for the host. Pressing must
  happen on arm64 (CI runner or the box). Runtime images for
  `linux-gnu-arm64` and `linux-musl-arm64` do exist — untested.
- **Unit backing.** `carlos-app@.service` sets `DynamicUser=yes`,
  `ProtectHome=yes` and `ProtectSystem=strict`; the bootstrap wants a
  readable `TEBAKO_HOME` and writes a journal + lock into it. Untested,
  and `MemoryDenyWriteExecute=yes` would additionally forbid YJIT. The
  exec backend — the hibernating default — is what was measured.
- **Memory at fleet scale.** 237 MB RSS per tenant against a 512 MB unit
  cap. How much of that is shared mapping of the runtime image across
  co-tenants was not measured.
- **Active Storage on local disk.** The state dir beside the `--db` path
  is per-box and not replicated; blobs must go to the object-storage
  primitive, not `:local`.
- **The GPL-3.0 DwarFS question** for tenants shipping proprietary apps
  (§5c).
- **A real Rails app**, as opposed to a scaffold: no Redis, no background
  jobs, no Action Cable, no multi-database Solid stack (`--skip-solid`
  was used — Rails 8's default cache/queue/cable want a *second* SQLite
  database, and CARLOS hands the app exactly one `--db`).

## 10. Verdict

The mechanism works and the numbers are good — better than expected for a
runtime CARLOS was not designed for. The blocker is not Rails and not the
contract; it is 5a, a tebako packaging defect that makes "single binary"
untrue today, and the fix on our side (a shared read-only runtime cache)
is small and independently sensible.

Recommendation: treat this as proven-in-principle, file 5a and 5b upstream
with the reproductions above, and decide the arm64 press story before
anything further. The multi-database question in §9 is the one that would
most change the shape of a `rails new` template for CARLOS.
