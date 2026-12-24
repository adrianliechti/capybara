# Export the C and Go test programs, their loader and shared libraries.
ARG LIBC=musl
FROM alpine:3.23 AS musl
RUN apk add --no-cache gcc binutils musl-dev

FROM debian:trixie-slim AS glibc
RUN apt-get update && apt-get install -y --no-install-recommends gcc binutils libc6-dev

FROM ${LIBC} AS build
ARG LIBC
WORKDIR /src
COPY --from=golang:1.26-alpine /usr/local/go /usr/local/go
COPY counter.c cgo.go ./
RUN set -eu; \
    mkdir -p /out/root/lib; \
    gcc -Wall -Wextra -Werror -O2 -fPIC -shared -Wl,-soname,libcount.so.1 counter.c -o /out/root/lib/libcount.so.1; \
    ln -s /out/root/lib/libcount.so.1 libcount.so; \
    CGO_ENABLED=1 /usr/local/go/bin/go build -trimpath -o /out/go cgo.go

COPY main.c plugin.c ./
RUN set -eu; \
    mkdir -p /out/root/bin; \
    gcc -Wall -Wextra -Werror -O2 -fPIC -shared plugin.c -o /out/root/lib/plugin.so; \
    for kind in pie no-pie; do \
        gcc -Wall -Wextra -Werror -O2 -$kind -Wl,-z,now,-z,relro -o /out/$kind main.c -L/out/root/lib -l:libcount.so.1 -ldl -pthread; \
    done; \
    mv /out/no-pie /out/root/bin/child; \
    loader=$(readelf -lW /out/pie | sed -n 's/.*Requesting program interpreter: \(.*\)\]/\1/p'); \
    test -n "$loader"; mkdir -p "/out/root$(dirname "$loader")"; \
    cp -L "$loader" /out/root/lib/loader.so; \
    ln -s /lib/loader.so "/out/root$loader"; \
    echo "$loader" >/out/interpreter; \
    if [ "$LIBC" = glibc ]; then \
        cp -L "$(gcc -print-file-name=libc.so.6)" /out/root/lib; \
    fi

FROM scratch
COPY --from=build /out/ /
