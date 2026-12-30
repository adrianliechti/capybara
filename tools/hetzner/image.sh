#!/bin/sh
# Make a Hetzner Cloud snapshot of a disk image. Hetzner has no upload, so a
# temporary server writes the image to its own disk from the rescue system.
# Needs hcloud with a context or HCLOUD_TOKEN, ssh and xz. The server is billed
# until the script deletes it, and the snapshot for as long as it is there.
#
# usage: image.sh DISK.img x86|arm VERSION
#
# LOCATION, SERVER_TYPE, PRIMARY_IPV4 and PRIMARY_IPV6 are optional. The last two
# are IDs of Primary IPs without a server, for a project at its limit.
set -eu
umask 077

fail() { echo "$*" >&2; exit 1; }
[ $# = 3 ] || fail "usage: $0 DISK.img x86|arm VERSION"
image=$1 arch=$2 version=$3
[ -f "$image" ] && [ -r "$image" ] || fail "Cannot read $image"
case $arch in
x86) type=${SERVER_TYPE:-cx23} ;; # the smallest disk that all other types can take
arm) type=${SERVER_TYPE:-cax11} ;;
*) fail "The architecture is x86 or arm" ;;
esac
location=${LOCATION:-hel1}

dir=$(mktemp -d)
name=capybara-image-$(date +%s)
server= key=

# Only what this run has created is deleted, by its ID.
cleanup() {
    status=$?
    trap - EXIT
    trap '' HUP INT TERM
    if [ -n "$server" ]; then
        hcloud server delete "$server" || { status=1; echo "DELETE SERVER $server ($name) YOURSELF. It costs money." >&2; }
    fi
    if [ -n "$key" ]; then
        hcloud ssh-key delete "$key" || { status=1; echo "Delete the SSH key $key ($name) yourself." >&2; }
    fi
    rm -rf "$dir"
    exit $status
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

echo "Compressing $image"
xz -T0 -3 -c "$image" >"$dir/image.xz"

ssh-keygen -q -t ed25519 -N '' -C "$name" -f "$dir/key"
hcloud ssh-key create --name "$name" --public-key-from-file "$dir/key.pub"
key=$(hcloud ssh-key describe "$name" -o format='{{.ID}}')

# It has never started, so what answers later is the rescue system.
set -- --name "$name" --type "$type" --image debian-13 --location "$location" \
    --ssh-key "$key" --start-after-create=false --label purpose=capybara-image
[ -z "${PRIMARY_IPV4:-}" ] || set -- "$@" --primary-ipv4 "$PRIMARY_IPV4"
[ -z "${PRIMARY_IPV6:-}" ] || set -- "$@" --primary-ipv6 "$PRIMARY_IPV6"
created=0
hcloud server create "$@" || created=$?
server=$(hcloud server describe "$name" -o format='{{.ID}}' 2>/dev/null) || server=
[ "$created" = 0 ] && [ -n "$server" ] || fail "The temporary server was not created"

hcloud server enable-rescue --ssh-key "$key" "$server" >/dev/null # prints a password
hcloud server poweron "$server"
address=$(hcloud server ip "$server")

# Nothing tells the host key of a rescue system in advance.
remote() {
    ssh -i "$dir/key" -o IdentitiesOnly=yes -o BatchMode=yes -o ConnectTimeout=5 -o ServerAliveInterval=15 \
        -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR "root@$address" "$@"
}
echo "Waiting for the rescue system at $address"
tries=0
until remote true 2>/dev/null; do
    tries=$((tries + 1))
    [ $tries -lt 60 ] || fail "The rescue system does not answer"
    sleep 3
done

# Zeros on the rest of the disk keep the snapshot small, and Capybara makes its
# volumes at the first start only where it finds them.
size=$(wc -c <"$image" | tr -d ' ')
sum=$(shasum -a 256 "$image" | cut -d' ' -f1)
remote 'test "$(hostname)" = rescue && ! grep -q "^/dev/sda" /proc/mounts && blkdiscard --force /dev/sda' ||
    fail "This is not the rescue system, or its disk is in use"
echo "Writing the image"
remote 'bash -c "set -o pipefail; xz -dc | dd of=/dev/sda bs=4M iflag=fullblock conv=sparse,fsync status=none"' <"$dir/image.xz"
written=$(remote "blockdev --flushbufs /dev/sda; head -c $size /dev/sda | sha256sum" | cut -d' ' -f1)
[ "$written" = "$sum" ] || fail "The disk does not have what was written"

remote poweroff || true
tries=0
until [ "$(hcloud server describe "$server" -o format='{{.Status}}')" = off ]; do
    tries=$((tries + 1))
    [ $tries -lt 40 ] || fail "The server does not switch off"
    sleep 3
done
echo "Making the snapshot"
hcloud server create-image --type snapshot --description "capybara-$arch-$version" \
    --label os=capybara --label "arch=$arch" --label "version=$version" "$server"
