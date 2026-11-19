# The media engine image

This is the arm64 container image that converts video and audio. It holds Debian 13’s slim base image, Debian’s ffmpeg with the libraries it needs, and the `carlos-media` binary. `debs.lock` pins every package by version and sha256, and it pins the base image by digest. Nothing in the image is setuid or setgid. The base has no certificate bundle, so `carlos-media` carries its own TLS roots, and the build refuses a binary that doesn’t.

`cmd/mediaimage` assembles the image directly, with no container runtime. The same commit and lock give the same image digest.

## Build the image

```sh
make media-image
```

You need `xz` and the Go version releases use, which `.amadan/go-toolchain.sh` pins. The first build downloads the packages into `dist/media-image-cache`; later builds reuse them. The image lands in `dist/media-image`, and `dist/media-image/image.json` records its digest, build time and ffmpeg version.

The build stops if a download doesn’t match the lock, if any program in the image needs a library the image doesn’t hold, or if it runs on a different Go version.

## Push it to a deployment

Each deployment has its own image repository. Push under the release tag:

```sh
export CARLOS_REGISTRY_PASSWORD="$(aws ecr get-login-password --profile <profile> --region <region>)"
go run ./cmd/mediaimage push \
  --layout dist/media-image \
  --repo <account>.dkr.ecr.<region>.amazonaws.com/<repository> \
  --tag <release-tag>
```

The command prints the image digest once it has read the image back from the registry. Tags in these repositories can’t be changed, so give each release its own tag. Pushing the same image under the same tag again is safe. Pushing a different image under a used tag is refused.

Dev goes first, then flagship.

## Pin the image in the deployment’s root

Copy the three values from `image.json` into the `media-engine` module:

```hcl
image_digest   = "sha256:..." # digest
image_built_at = "2026-11-18T00:00:00Z" # built_at
image_ffmpeg   = "7:7.1.5-0+deb13u1" # ffmpeg
```

Applying that change is a production infrastructure change, so it needs the usual scoped approval.

## Roll back

Set the three values back to the previous image’s values and apply.

## Refresh the packages

Debian’s security fixes reach the image through a new lock. Once a week, on a branch named `media-image-lock-<date>`:

```sh
make media-image-lock
```

You need `gpgv` and `xz`. The command checks Debian’s signature on each suite against `debian-archive-keyring.gpg` and stops if a signature or an index doesn’t match. Commit only `debs.lock`. The next platform release builds an image from it. `carlos system media status` warns when the running image is more than 30 days old.

The weekly run belongs to an amadan scheduled job if amadan CI has schedules. If it doesn’t, it belongs to a Paseo schedule on docs-t1. The media conversion spike report settles which one, and the first release sets it up.

To move to a newer Debian base image as well, name its digest:

```sh
make media-image-lock MEDIA_IMAGE_BASE=docker.io/library/debian@sha256:<digest>
```

`debian-archive-keyring.gpg` is an unchanged copy of the keyring in Debian’s `debian-archive-keyring` 2025.1 package. It is committed so that the keys you trust show up in review. When Debian starts signing with a new key, replace the file with the one from a newer package.

## When a build stops on a library

Debian’s install scripts don’t run here, so links they would have made are missing. If a new package reaches a library through `update-alternatives`, add the link to `alternativeLinks` in `cmd/mediaimage/build.go`. If a package ships an optional plugin that can never load, add it to `unloadableFiles` in the same file.
