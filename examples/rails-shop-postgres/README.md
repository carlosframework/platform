A small Rails 8 app that runs on CARLOS as a rootfs app and keeps its data in a separate Postgres server on your network. It is the Postgres sibling of `examples/rails-shop`, reduced to what a small database test needs: one table, one page that writes to it, and nothing else.

The guide `Run a Rails app on your own boxes` covers how a rootfs app is built and shipped. This app follows it, with three differences:

- The database is the one `DATABASE_URL` names. It uses the pg adapter in development and production, and there is no SQLite. In production, web, release and a console all stop at boot with "DATABASE_URL is not set" when the variable is missing.
- Every release is shipped with `--stateless`, so the platform gives the instance no local database, no `CARLOS_DB` and no `Litestream`.
- There is no worker, no `Active Storage` and no store, so `carlos store create` is not needed.

## What it serves

`GET /` returns `shop is running` without touching the database, so web passes its health check even when nobody has visited yet.

`POST /visits` adds a row to the visits table and returns the count. `GET /visits` only reads it. Both answers look like this:

```json
{"visits":2,"adapter":"PostgreSQL","database":"shop","server":"10.0.5.20","version":"17.12"}
```

`server` is the address that answered the Postgres connection, so on CARLOS it should be the private address in `DATABASE_URL`. `version` is whatever version that server runs. A count that goes up on POST and stays put on GET shows the app both wrote and read Postgres.

## Migrations

processes.json declares a release process that runs bin/rails db:migrate. The platform runs it on every deploy, including the first, before the new web starts. For a stateless release it runs once per instance, not once per instance copy, and it must be safe to run again. An instance has more than one copy only after `carlos apps set shop --copies 2` or higher; a deploy then runs release once for the instance and switches its copies one box at a time, and adding copies later does not run it again. [Stateless replicas](https://carlosframework.com/docs/stateless-replicas) has the details. Rails records each migration in schema_migrations, so a second run does nothing.

`db:migrate` creates tables, not the database, so `DATABASE_URL` has to name a database that already exists.

## Deploy it on CARLOS

You need a Postgres server that the box can reach on its private address, a database and a user for the app, and a fleet with at least one box. The Postgres server's own firewall or security group has to let the box in; CARLOS does not change that.

Build the image for arm64 and save it, as the guide does:

```sh
docker buildx build --platform linux/arm64 --load -t shop:1 .
docker save -o shop.tar shop:1
```

An instance cannot reach a private address unless its app allows it. Only a system operator can set the egress allow list. Give it the Postgres server's address, here 10.0.5.20, with no port:

```sh
carlos apps create --app shop --place fleet/home
carlos instances enable --app shop
carlos apps set shop --egress-allow 10.0.5.20
carlos apps show shop
```

The egress allow list takes effect only on a box where every instance runs nested, and not while host claims are on. Nested is the instance layout in which each instance has its own directory and sees only its own files; `carlos status --layout` shows each box's layout. Host claims are a mode a console runs in; while they are on, the `EGRESS` column below shows `not yet supported under claims`. The [`carlos apps` reference](https://carlosframework.com/docs/cli#carlos-apps) has the rest of the rules for the allow. `--egress-allow` replaces the app's whole list, so pass every address the app needs each time.

A fleet needs its own secrets key before an app on it can hold a secret. If the fleet has none, register it with `carlos fleets secrets-key <fleet> <pubkey>`. [carlos fleets](https://carlosframework.com/docs/cli#carlos-fleets) shows how.

Set `DATABASE_URL` and `SECRET_KEY_BASE` as secrets. Rails will not boot in production without a secret key base, even though this app keeps no cookies. A lone `-` reads the value from stdin, so the database password stays out of the command line:

```sh
carlos secrets set --app shop SECRET_KEY_BASE=$(openssl rand -hex 64)
op read op://shop/postgres/url | carlos secrets set --app shop DATABASE_URL -
```

`op read` is the 1Password CLI, and `op://shop/postgres/url` is an example item path. Any command that prints the URL works.

If `carlos secrets set` says the fleet has no secrets key, register it with `carlos fleets secrets-key <fleet> <pubkey>` and run the command again.

The URL looks like `postgres://shop:PASSWORD@10.0.5.20:5432/shop`. Add `?sslmode=require` if the server takes TLS.

Percent-encode the user name and password when they hold anything but letters, digits and `-._~`: a space is `%20`, `@` is `%40`, `:` is `%3A`, `/` is `%2F`, `#` is `%23` and `%` is `%25`. The app checks the URL before Rails reads it. If it is not a `postgres://` or `postgresql://` URL with a host and a database name, web, release and a console stop at boot with "DATABASE_URL is not a valid Postgres URL", and the line never quotes the URL or its password.

Ship with `--stateless`, promote, and create the instance:

```sh
carlos ship --app shop --version v1 --stateless --rootfs shop.tar --processes processes.json
carlos promote --app shop v1
carlos instances create --app shop --host shop.k3x.example.com
```

Ship every later release with `--stateless` too.

The first start runs `release`, which migrates the empty database, then starts web. Check it, then count a visit:

```sh
carlos instances list --app shop
carlos logs --app shop -f
curl -X POST https://shop.k3x.example.com/visits
curl https://shop.k3x.example.com/visits
```

The `EGRESS` column of `carlos instances list` shows the allow as the box applies it. If release failed because the box could not reach Postgres yet, fix the cause and try that instance again:

```sh
carlos instances retry --app shop shop.k3x.example.com
```

## Try it on your machine

A throwaway Postgres in a container is enough. These commands work the same with `podman` in place of `docker`. Postgres is published only on `127.0.0.1`, so `psql` on your machine can reach it and nothing else can:

```sh
docker network create shop-pg
docker run -d --name shop-pg-db --network shop-pg -p 127.0.0.1:5432:5432 \
  -e POSTGRES_USER=shop -e POSTGRES_PASSWORD=shop -e POSTGRES_DB=shop \
  docker.io/library/postgres:17-alpine
```

Build the image for your machine, run `release` once, then start `web` on `127.0.0.1:3000`:

```sh
docker build -t shop-pg:local .
docker run --rm --network shop-pg -e SECRET_KEY_BASE=placeholder \
  -e DATABASE_URL=postgres://shop:shop@shop-pg-db:5432/shop \
  shop-pg:local bin/rails db:migrate
docker run -d --name shop-pg-web --network shop-pg -p 127.0.0.1:3000:3000 \
  -e SECRET_KEY_BASE=placeholder \
  -e DATABASE_URL=postgres://shop:shop@shop-pg-db:5432/shop \
  shop-pg:local bundle exec puma -C config/puma.rb
curl -X POST http://127.0.0.1:3000/visits
```

`SECRET_KEY_BASE=placeholder` is for this local run only. On CARLOS, use the random key you set as a secret above.

To check that a bad `DATABASE_URL` never puts its password in what release prints, run `bin/check-secret-free-boot` against the image. It boots release with URLs that are wrong in different ways, all holding a dummy password, and fails if the password shows up. With the network and the Postgres container named, it tries a wrong password against that server too:

```sh
DB_NETWORK=shop-pg DB_HOST=shop-pg-db bin/check-secret-free-boot shop-pg:local
```

Set `DOCKER=podman` to run it with podman.

When you are done, remove both containers and the network:

```sh
docker rm -f shop-pg-web shop-pg-db
docker network rm shop-pg
```
