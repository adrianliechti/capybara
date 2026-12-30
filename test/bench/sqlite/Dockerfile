FROM debian:trixie-slim AS build
RUN apt-get update && apt-get install -y --no-install-recommends gcc libc6-dev libsqlite3-dev
COPY main.c /src/
WORKDIR /src
RUN gcc -O2 -static -Wall -Wextra -fno-ident -Wl,--wrap=pwrite64,--wrap=fdatasync \
        -o /sqlite main.c -lsqlite3 -lm -ldl -lpthread

FROM scratch
COPY --from=build /sqlite /
