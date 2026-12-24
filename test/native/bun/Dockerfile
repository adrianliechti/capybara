# Optional Bun test fixture. See docs/native.md for usage.
FROM alpine:3.23 AS sysroot
RUN apk add --no-cache musl-dev libc-dev linux-headers g++ libstdc++-dev

# Run the compiler on the build host even when targeting the other CPU.
FROM --platform=$BUILDPLATFORM debian:sid-slim AS build
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    ca-certificates curl git tar gzip unzip xz-utils zstd zip build-essential autoconf \
    automake pkgconf libtool-bin perl cmake python3 nasm ninja-build golang-go clang-23 \
    llvm-23 lld-23 libclang-rt-23-dev rustup ccache libssl-dev file patch && \
    rm -rf /var/lib/apt/lists/*
ENV PATH=/usr/lib/llvm-23/bin:$PATH RUSTUP_TOOLCHAIN=nightly-2026-11-14
WORKDIR /workspace
ARG BUILDARCH
RUN set -eu; case "$BUILDARCH" in \
      arm64) arch=aarch64; sha=24f0230bcb70747cf48920197a22ba4e057d67636381a3a764b6a77f7062f159 ;; \
      amd64) arch=x64-baseline; sha=95e57eecbe15d4570b0353bad0e9eee33656c8a4e533aee867781adbe2da701d ;; \
      *) exit 1 ;; \
    esac; \
    curl -fLsS --retry 4 "https://github.com/oven-sh/bun/releases/download/bun-v1.5.0/bun-linux-$arch.zip" -o /tmp/bun.zip; \
    echo "$sha  /tmp/bun.zip" | sha256sum -c -; \
    unzip -j /tmp/bun.zip '*/bun' -d /usr/local/bin; rm /tmp/bun.zip; bun --version
ENV GIT_SHA=9749a871ac9f4fec0bc51eea60116890314e5e37
RUN set -eu; curl -fLsS --retry 4 https://codeload.github.com/oven-sh/bun/tar.gz/refs/tags/bun-v1.5.0 -o /tmp/src.tar.gz; \
    echo 'be9dd039f54e742b026598a6e2a7de29cdf6760505301261b61b94edd3f07355  /tmp/src.tar.gz' | sha256sum -c -; \
    tar -xzf /tmp/src.tar.gz --strip-components=1; rm /tmp/src.tar.gz; \
    bun install --frozen-lockfile --ignore-scripts
ARG TARGETARCH
RUN set -eu; case "$TARGETARCH" in arm64) cpu=aarch64 ;; amd64) cpu=x86_64 ;; *) exit 1 ;; esac; \
    rustup toolchain install "$RUSTUP_TOOLCHAIN" --no-self-update --profile minimal \
      --component rust-src --target "$cpu-unknown-linux-musl"
ENV LINUX_MUSL_SYSROOT=/opt/target
COPY --from=sysroot /usr/include /opt/target/usr/include
COPY --from=sysroot /usr/lib /opt/target/usr/lib
COPY --from=sysroot /lib /opt/target/lib
COPY static.patch /tmp/
RUN patch -p1 < /tmp/static.patch
ARG JOBS=2
RUN set -eu; case "$TARGETARCH" in arm64) set -- --arch=aarch64 ;; amd64) set -- --arch=x64 --baseline=on ;; esac; \
    CARGO_BUILD_JOBS="$JOBS" CMAKE_BUILD_PARALLEL_LEVEL="$JOBS" bun scripts/build.ts \
      --profile=release --os=linux "$@" --abi=musl --build-type=MinSizeRel \
      --lto=off --rust-lto=off --debug-info=none --build-dir=build/standalone -j"$JOBS"; \
    file build/standalone/bun; \
    readelf -h build/standalone/bun | grep -E 'Type: +EXEC'; \
    readelf -lW build/standalone/bun > /tmp/segments; \
    if grep -E 'INTERP|DYNAMIC' /tmp/segments; then exit 1; fi; \
    mkdir /out; cp build/standalone/bun "/out/bun-$TARGETARCH-static"

FROM scratch
COPY --from=build /out/ /
