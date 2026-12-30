FROM alpine:3.23
RUN apk add --no-cache e2fsprogs e2fsprogs-extra exfatprogs ntfs-3g-progs sleuthkit
COPY check.sh /check.sh
WORKDIR /tmp
USER 1000:1000
CMD ["sh", "/check.sh"]
