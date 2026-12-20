#!/bin/sh
# Builds the image helper for both Linux architectures, static, into out/:
#
#	image-helper/build.sh            # both, after the crate's own tests
#	image-helper/build.sh arm64      # one
#
# It needs Docker, which also runs the other architecture's container, and
# nothing else. CI has neither Docker nor Rust, and the helper's Go tests
# (internal/imagehelper, and the two-edge ones in internal/edge) skip unless
# CARLOS_IMAGE_HELPER names a file, so run them on Linux:
#
#	CARLOS_IMAGE_HELPER=$PWD/image-helper/out/carlos-image-linux-arm64 go test ./internal/imagehelper
#
# Once a platform's helper is pinned (internal/imagehelper/pin.go), the file
# must be the pinned one; add CARLOS_IMAGE_HELPER_DEV=1 to test a build of
# your own source instead.
#
# A new version is a new `version` in Cargo.toml: it names the engine, and so
# every cached image is made again.
set -eu
cd "$(dirname "$0")"

# rust 1.100.1 on Alpine 3.25.0
image=rust@sha256:2f8c15e04967a212aa08ed42123f793030e0db65b3d5da840b54cc48ef4bd51b

mkdir -p out
for arch in ${*:-arm64 amd64}; do
	docker run --rm --platform "linux/$arch" --cpus 4 \
		-v "$PWD:/src:ro" -v "$PWD/out:/out" -w /src "$image" sh -euc '
			apk add -q build-base cmake nasm cargo-audit
			export CARGO_TARGET_DIR=/tmp/target CARGO_BUILD_JOBS=4
			# paste is unmaintained: a macro of rav1e that leaves nothing in the file.
			cargo audit --deny warnings --ignore RUSTSEC-2024-0436
			cargo test --release --locked
			cargo build --release --locked
			# Static: nothing on the box is loaded with it.
			if readelf -d /tmp/target/release/carlos-image | grep NEEDED; then exit 1; fi
			cp /tmp/target/release/carlos-image /out/carlos-image-linux-'"$arch"
done
cd out && shasum -a 256 carlos-image-linux-*
