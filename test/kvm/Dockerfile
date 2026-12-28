FROM alpine:3.23 AS build
RUN apk add --no-cache build-base linux-headers
WORKDIR /test
ARG TARGETARCH
COPY main.c guest.S amd64.c ./
RUN if [ "$TARGETARCH" = arm64 ]; then set -- main.c guest.S; else set -- amd64.c; fi; \
    cc -O2 -static -Wall -Wextra -Werror -o /kvm.elf "$@"
FROM scratch
COPY --from=build /kvm.elf /
