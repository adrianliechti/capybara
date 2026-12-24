# Runtime dependencies for the GNU CPython distribution and manylinux wheel.
FROM debian:trixie-slim AS runtime
ARG TARGETARCH
RUN set -eu; mkdir -p /out/lib; cd /usr/lib/*-linux-gnu; \
    cp -L ld-linux-*.so.* libc.so.6 libdl.so.2 libgcc_s.so.1 libm.so.6 \
        libpthread.so.0 librt.so.1 libstdc++.so.6 libutil.so.1 /out/lib; \
    if [ "$TARGETARCH" = amd64 ]; then ln -s lib /out/lib64; fi

FROM scratch
COPY --from=runtime /out/ /
