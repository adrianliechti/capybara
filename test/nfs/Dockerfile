FROM alpine:3.23
RUN apk add --no-cache linux-virt nfs-utils iproute2 coreutils cpio kmod
COPY --chmod=755 init /init
