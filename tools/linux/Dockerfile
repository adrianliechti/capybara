# Compile on the build machine, including when building an x86 guest on Arm.
FROM --platform=$BUILDPLATFORM debian:trixie-slim AS source
RUN apt-get update && apt-get install -y --no-install-recommends build-essential \
    linux-source-6.12 bc bison flex libelf-dev libssl-dev xz-utils cpio lz4 \
    device-tree-compiler python3 file rsync \
    && mkdir /src && tar xJf /usr/src/linux-source-6.12.tar.xz -C /src --strip-components=1
WORKDIR /src
ARG TARGETARCH
ARG BUILDARCH
RUN set -eu; case "$TARGETARCH" in \
    amd64) arch=x86_64; triplet=x86_64-linux-gnu ;; \
    arm64) arch=arm64; triplet=aarch64-linux-gnu ;; \
    *) exit 1 ;; esac; \
    if [ "$TARGETARCH" != "$BUILDARCH" ]; then \
      apt-get install -y --no-install-recommends gcc-$(echo "$triplet" | tr _ -) libc6-dev-$TARGETARCH-cross; \
      dpkg --add-architecture "$TARGETARCH"; apt-get update; \
    fi; \
    echo "export ARCH=$arch CROSS_COMPILE=$triplet-" >/env; \
    mkdir /out; cd /tmp; apt-get download busybox-static:$TARGETARCH; \
    dpkg-deb -x busybox-static*.deb /busybox

FROM source AS kernel
COPY kernel.sh /tmp/
RUN sh /tmp/kernel.sh

FROM scratch AS kernel-files
COPY --from=kernel /out/ /

FROM kernel AS build
WORKDIR /vm
COPY init bench.c arm64.dts ./
RUN set -eu; . /env; mkdir -p root/bin root/dev root/proc root/sys root/tmp; \
    cp /busybox/usr/bin/busybox root/bin/busybox; \
    ln -s busybox root/bin/sh; cp init root/init; chmod +x root/init; \
    ${CROSS_COMPILE}gcc -static -O2 -Wall -Wextra -Werror -s -o root/bench bench.c; \
    (cd root; find . -print0 | cpio --null --quiet -o -H newc --owner=0:0) | lz4 -l -9 -q >/out/initrd; \
    if [ "$ARCH" = arm64 ]; then \
      sed "s/INITRD_END/$(printf '0x%x' $((0x46000000 + $(stat -c %s /out/initrd))))/" arm64.dts \
        | dtc -I dts -O dtb -o /out/guest.dtb; \
    fi
COPY main.c console.c arm64.c amd64.c machine.h ./
RUN . /env; ${CROSS_COMPILE}gcc -O2 -static -Wall -Wextra -Werror -s \
    -o /out/linux.elf main.c console.c -pthread $(if [ "$ARCH" = arm64 ]; then echo arm64; else echo amd64; fi).c

FROM scratch AS vm
COPY --from=build /out/linux.elf /out/release /out/config /
