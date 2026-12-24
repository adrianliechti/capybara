# Use the standard library and runtime from the target image. Run rustc on
# the build CPU so cross builds don't require an emulated compiler.
FROM rust:1.98.1-slim-trixie AS target
ARG TARGETARCH
RUN set -eu; mkdir -p /out/root/lib /target/lib/rustlib; \
    cp -r /usr/local/rustup/toolchains/*/lib/rustlib/*-unknown-linux-gnu /target/lib/rustlib; \
    cd /usr/lib/*-linux-gnu; \
    cp -L ld-linux-*.so.* libc.so.6 libgcc_s.so.1 /out/root/lib; \
    if [ "$TARGETARCH" = amd64 ]; then ln -s lib /out/root/lib64; fi

FROM --platform=$BUILDPLATFORM rust:1.98.1-slim-trixie AS toolchain
ARG BUILDARCH
ARG TARGETARCH
RUN set -eu; if [ "$BUILDARCH" != "$TARGETARCH" ]; then \
        case "$TARGETARCH" in arm64) cc=gcc-aarch64-linux-gnu ;; amd64) cc=gcc-x86-64-linux-gnu ;; esac; \
        apt-get update; apt-get install -y --no-install-recommends "$cc" "libc6-dev-$TARGETARCH-cross"; \
    fi
COPY --from=target /target /target

# Build the same unmodified tests as test-rust-stdlib. Cargo records absolute
# paths in the build container. Export the executables beside the manifest.
FROM toolchain AS tests
ARG TESTS
WORKDIR /src
RUN rustup component add rust-src
COPY rust-stdlib/Cargo.toml rust-stdlib/Cargo.lock ./
RUN set -eu; src="$(rustc --print sysroot)/lib/rustlib/src/rust/library/std/tests"; \
    mkdir -p tests/common /suite; \
    cp "$src/pipe_subprocess.rs" .; cp "$src/common/mod.rs" tests/common/; \
    for name in $TESTS; do cp "$src/$name.rs" tests/; done; \
    case "$TARGETARCH" in arm64) cpu=aarch64 ;; amd64) cpu=x86_64 ;; esac; \
    triple="$cpu-unknown-linux-gnu"; \
    RUSTFLAGS="--sysroot=/target -C linker=$cpu-linux-gnu-gcc" \
        cargo test --locked --release --no-run --target "$triple" --message-format=json-render-diagnostics >/suite/artifacts.jsonl; \
    cp "target/$triple/release/pipe" /suite/; \
    find "target/$triple/release/deps" -type f -executable ! -name 'pipe-*' -exec cp -t /suite {} +

FROM scratch AS stdlib
COPY --from=tests /suite/ /
COPY --from=target /out/ /

FROM toolchain AS build
COPY main.rs /src/main.rs
RUN set -eu; case "$TARGETARCH" in arm64) cpu=aarch64 ;; amd64) cpu=x86_64 ;; esac; \
    rustc --target "$cpu-unknown-linux-gnu" --sysroot=/target \
        -C linker="$cpu-linux-gnu-gcc" -O /src/main.rs -o /main

FROM scratch
COPY --from=build /main /
COPY --from=target /out/ /
