# Run by the static BusyBox ash applet on a private application volume.
set -eu
b=/bin/busybox
echo "BusyBox on $("$b" uname -m)"
"$b" mkdir -p /tmp/work
cd /tmp/work
echo 'one two three' | "$b" tr a-z A-Z > result
"$b" cp result saved
"$b" ln -s saved link
test "$("$b" cat link)" = "ONE TWO THREE"
( echo background > child ) &
pid=$!
wait "$pid"
test "$("$b" cat child)" = background
"$b" mv saved final
test -f final
cd /
"$b" rm -rf /tmp/work
test ! -d /tmp/work
echo 'busybox ok'
