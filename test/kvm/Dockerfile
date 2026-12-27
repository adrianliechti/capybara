FROM alpine:3.23 AS build
RUN apk add --no-cache build-base linux-headers
WORKDIR /test
COPY main.c guest.S ./
RUN cc -O2 -static -Wall -Wextra -Werror -o /kvm.elf main.c guest.S
FROM scratch
COPY --from=build /kvm.elf /
