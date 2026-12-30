# Share files over NFSv4.2

Capybara can serve ordinary host files and mounted disks over IPv4 on TCP port 2049. NFS starts **off**. Starting it creates an empty export list. Each `add` requires a client rule and grants read-write access wherever the disk allows writes.

**Use a trusted network and filter TCP 2049 at the firewall.** There is no login or encryption. [AUTH_SYS](https://www.rfc-editor.org/rfc/rfc5531.html#section-14) carries client-supplied account information. Capybara checks the peer address and gives every matching client administrative file access, including permission to overwrite and delete files. It does not check the SSH password or use the supplied UID as proof of identity. Use [SFTP](machines.md#work-with-files) for authenticated, encrypted transfers.

## Share a directory or disk

In Capybara's Zsh, run `system disk` to find the local path. This example exports a mounted disk to a subnet and a directory to one machine.

```sh
system nfs on
system nfs add photos /mnt/PHOTOS 192.168.1.0/24
system nfs add reports /reports 192.168.1.20
system nfs
```

At the recovery console or in a one-shot SSH management command, omit `system`. For example, `ssh root@HOST 'nfs add reports /reports 192.168.1.20'`.

The order is `system nfs add NAME PATH CLIENT`.

- `NAME` is the client-visible name. Use a single label of up to 32 letters, digits, dots, underscores or hyphens. Names must be unique. Avoid `main`, `by-uuid` and `mnt`.
- `PATH` is an existing absolute directory, including the root of a mounted disk. Use its [UUID path](machines.md#choose-a-stable-disk-path) when labels are ambiguous. Quote paths with spaces, such as `'/mnt/PHOTOS/Camera Roll'`.
- `CLIENT` is a single IPv4 address, an aligned IPv4 CIDR such as `192.168.1.0/24`, or `'*'` for all reachable IPv4 clients. Quote the wildcard in Zsh to prevent filename expansion. Behind NAT, use the address Capybara sees.

On Linux, substitute the server address shown by `system nfs`.

```sh
sudo mkdir -p /mnt/capybara
sudo mount -t nfs -o vers=4.2,proto=tcp,sec=sys 192.168.1.10:/ /mnt/capybara
ls /mnt/capybara
```

The virtual root is read-only. In this example, `192.168.1.20` sees both `photos` and `reports`. Other clients in the subnet see only `photos`. A client can also mount `192.168.1.10:/photos` directly. Use the NFSv4 namespace for discovery. The server has no separate mount daemon or `showmount` interface.

## Share the host root

The first slash selects the client-visible root. The second slash selects the local root. Either command below grants access to every reachable IPv4 client. Use just one of them.

```sh
system nfs add / / '*'
system nfs add / '*'
```

For a single machine, use `system nfs add / / 192.168.1.20`. That client sees ordinary files under `server:/`, mounted disks under `server:/mnt`, and the secondary disk index under `server:/mnt/by-uuid`. This includes disks mounted later. The mount index itself is read-only. Host credentials and management settings, saved guest configurations, `/.ssh`, `/update`, synthetic system directories and WFS2 block volumes (`.volumes`) stay private. Personal files in ordinary directories are shared, including any secrets stored there.

**Grants add access.** Restricting the alias `photos` cannot hide `/mnt/PHOTOS` from a client with a whole-host grant. An authorized alias takes precedence over an ordinary root entry of the same name. The host mount index keeps the name `mnt`.

## Revoke access

Unmount on the client with `sudo umount /mnt/capybara` before planned maintenance. On Capybara use any of the following commands.

| Command | Effect |
| --- | --- |
| `system nfs` | Show the server address, each path, client rule and current disk mode |
| `system nfs remove photos` | Revoke the named export |
| `system nfs remove /` | Revoke whole-host access and retain named exports |
| `system nfs off` | Stop the listener, disconnect clients and clear all exports |

Rebooting also clears the list. To change a rule, remove the old export and add it again. Existing file handles become stale. A named export also goes stale when its directory is replaced or its disk is remounted. Re-add it after checking the mount. Clients may retain data they already cached. Unmount and mount again if the root view changes.

## Compatibility and tests

The server implements a subset of [NFSv4.2](https://www.rfc-editor.org/rfc/rfc7862.html) over RPC/TCP, using [NFSv4.1 sessions](https://www.rfc-editor.org/rfc/rfc8881.html#section-2.10). It supports directory operations, regular files, stable writes, truncation, mode and modification time where supported, advisory byte-range locks, `READ_PLUS` and `SEEK` over a dense byte stream. Exported files have a single owner. Disk format restrictions and read-only mounts still apply. Renames must stay within one export. Avoid concurrent editing through different aliases or local tools because NFS locks are scoped to an export.

Use `vers=4.2,sec=sys`. Earlier NFS versions, Kerberos, per-user ownership, ACLs, symlink and hard link creation, delegations, server-side copy and lock recovery across server restarts are unsupported. The server accepts up to eight connections and eight sessions, with 64 KiB reads and writes and a 60-second lease. The server can issue 255 distinct export or disk tags per run. Each external export tracks up to 65,536 paths, subject to available memory. Restart the service to reset these limits.

- `go test ./internal/nfs ./internal/shell` checks the wire format, sessions, replay, file operations and command parser.
- `make test` includes a QEMU test for admission, revocation and restart with a disposable main disk.
- `make test-nfs` uses Docker to prepare an Alpine kernel and initramfs, then boots the Linux client in a second QEMU machine. It uses a loopback-only forward and requires no NFS mount on the build host.
- `make PLATFORM=pc test-nfs` also tests [external filesystems](external-disks.md), including APFS, exFAT, ext4 and NTFS, a large directory, read-only media and stale handles across remounts. Install QEMU for both the server target and the build host architecture.
