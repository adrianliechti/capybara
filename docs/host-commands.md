# Pi host command reference

[Using the shell](host-shell.md) · [System commands](#system-commands) · [Management console](#management-console)

## Local and SSH shell

This table covers the 144 distinct names in the static Zsh builtin registry and `/bin` on the [Pi image with host tools](host-shell.md#build). The registry contains 101 names. Zsh gives seven of them reserved word precedence. There are 46 files in `/bin`, with three overlaps. Use `/bin/echo`, `/bin/printf` or `/bin/pwd` to force the Rust implementation.

Run `help` for the installed commands, `enable` to list the builtin registry, `enable -r` for the full shell grammar and `whence -w NAME` to check precedence. This inventory covers command lookup. A name in the registry can still need a terminal, a running job or a supported kernel feature.

| Name | Selected by Zsh | External path | External provider |
| --- | --- | --- | --- |
| `-` | Zsh builtin | — | — |
| `.` | Zsh builtin | — | — |
| `:` | Zsh builtin | — | — |
| `[` | Zsh builtin | — | — |
| `alias` | Zsh builtin | — | — |
| `autoload` | Zsh builtin | — | — |
| `awk` | External | `/bin/awk` | uutils/awk |
| `basename` | External | `/bin/basename` | uutils/coreutils |
| `bg` | Zsh builtin | — | — |
| `bindkey` | Zsh builtin | — | — |
| `break` | Zsh builtin | — | — |
| `builtin` | Zsh builtin | — | — |
| `bye` | Zsh builtin | — | — |
| `cat` | External | `/bin/cat` | uutils/coreutils |
| `cd` | Zsh builtin | — | — |
| `chdir` | Zsh builtin | — | — |
| `chmod` | External | `/bin/chmod` | uutils/coreutils |
| `command` | Zsh builtin | — | — |
| `compadd` | Zsh builtin | — | — |
| `comparguments` | Zsh builtin | — | — |
| `compcall` | Zsh builtin | — | — |
| `compctl` | Zsh builtin | — | — |
| `compdescribe` | Zsh builtin | — | — |
| `compfiles` | Zsh builtin | — | — |
| `compgroups` | Zsh builtin | — | — |
| `compquote` | Zsh builtin | — | — |
| `compset` | Zsh builtin | — | — |
| `comptags` | Zsh builtin | — | — |
| `comptry` | Zsh builtin | — | — |
| `compvalues` | Zsh builtin | — | — |
| `continue` | Zsh builtin | — | — |
| `coreutils` | External | `/bin/coreutils` | uutils/coreutils |
| `cp` | External | `/bin/cp` | uutils/coreutils |
| `cut` | External | `/bin/cut` | uutils/coreutils |
| `date` | External | `/bin/date` | uutils/coreutils |
| `declare` | Zsh reserved word | — | — |
| `df` | External | `/bin/df` | uutils/coreutils |
| `dirname` | External | `/bin/dirname` | uutils/coreutils |
| `dirs` | Zsh builtin | — | — |
| `disable` | Zsh builtin | — | — |
| `disown` | Zsh builtin | — | — |
| `du` | External | `/bin/du` | uutils/coreutils |
| `echo` | Zsh builtin | `/bin/echo` | uutils/coreutils |
| `echotc` | Zsh builtin | — | — |
| `echoti` | Zsh builtin | — | — |
| `emulate` | Zsh builtin | — | — |
| `enable` | Zsh builtin | — | — |
| `eval` | Zsh builtin | — | — |
| `exec` | Zsh builtin | — | — |
| `exit` | Zsh builtin | — | — |
| `export` | Zsh reserved word | — | — |
| `false` | Zsh builtin | — | — |
| `fc` | Zsh builtin | — | — |
| `fg` | Zsh builtin | — | — |
| `find` | External | `/bin/find` | uutils/findutils |
| `float` | Zsh reserved word | — | — |
| `functions` | Zsh builtin | — | — |
| `getln` | Zsh builtin | — | — |
| `getopts` | Zsh builtin | — | — |
| `grep` | External | `/bin/grep` | uutils/grep |
| `hash` | Zsh builtin | — | — |
| `head` | External | `/bin/head` | uutils/coreutils |
| `help` | External | `/bin/help` | Capybara (Go) |
| `history` | Zsh builtin | — | — |
| `id` | External | `/bin/id` | uutils/coreutils |
| `integer` | Zsh reserved word | — | — |
| `jobs` | Zsh builtin | — | — |
| `kill` | Zsh builtin | — | — |
| `let` | Zsh builtin | — | — |
| `limit` | Zsh builtin | — | — |
| `local` | Zsh reserved word | — | — |
| `logout` | Zsh builtin | — | — |
| `ls` | External | `/bin/ls` | uutils/coreutils |
| `mkdir` | External | `/bin/mkdir` | uutils/coreutils |
| `mola` | External | `/bin/mola` | Capybara (Go), Mola guest launcher |
| `mv` | External | `/bin/mv` | uutils/coreutils |
| `noglob` | Zsh builtin | — | — |
| `paste` | External | `/bin/paste` | uutils/coreutils |
| `popd` | Zsh builtin | — | — |
| `print` | Zsh builtin | — | — |
| `printenv` | External | `/bin/printenv` | uutils/coreutils |
| `printf` | Zsh builtin | `/bin/printf` | uutils/coreutils |
| `pushd` | Zsh builtin | — | — |
| `pushln` | Zsh builtin | — | — |
| `pwd` | Zsh builtin | `/bin/pwd` | uutils/coreutils |
| `r` | Zsh builtin | — | — |
| `read` | Zsh builtin | — | — |
| `readlink` | External | `/bin/readlink` | uutils/coreutils |
| `readonly` | Zsh reserved word | — | — |
| `realpath` | External | `/bin/realpath` | uutils/coreutils |
| `rehash` | Zsh builtin | — | — |
| `return` | Zsh builtin | — | — |
| `rm` | External | `/bin/rm` | uutils/coreutils |
| `rmdir` | External | `/bin/rmdir` | uutils/coreutils |
| `sched` | Zsh builtin | — | — |
| `sed` | External | `/bin/sed` | uutils/sed |
| `set` | Zsh builtin | — | — |
| `setopt` | Zsh builtin | — | — |
| `sha256sum` | External | `/bin/sha256sum` | uutils/coreutils |
| `shift` | Zsh builtin | — | — |
| `sort` | External | `/bin/sort` | uutils/coreutils |
| `source` | Zsh builtin | — | — |
| `stat` | External | `/bin/stat` | uutils/coreutils |
| `suspend` | Zsh builtin | — | — |
| `system` | External | `/bin/system` | Capybara (Go) |
| `tail` | External | `/bin/tail` | uutils/coreutils |
| `tar` | External | `/bin/tar` | uutils/tar |
| `tee` | External | `/bin/tee` | uutils/coreutils |
| `test` | Zsh builtin | — | — |
| `times` | Zsh builtin | — | — |
| `timmy` | External | `/bin/timmy` | Capybara (Go), Timmy container launcher |
| `touch` | External | `/bin/touch` | uutils/coreutils |
| `tr` | External | `/bin/tr` | uutils/coreutils |
| `trap` | Zsh builtin | — | — |
| `true` | Zsh builtin | — | — |
| `ttyctl` | Zsh builtin | — | — |
| `type` | Zsh builtin | — | — |
| `typeset` | Zsh reserved word | — | — |
| `ulimit` | Zsh builtin | — | — |
| `umask` | Zsh builtin | — | — |
| `unalias` | Zsh builtin | — | — |
| `uname` | External | `/bin/uname` | uutils/coreutils |
| `unfunction` | Zsh builtin | — | — |
| `unhash` | Zsh builtin | — | — |
| `uniq` | External | `/bin/uniq` | uutils/coreutils |
| `unlimit` | Zsh builtin | — | — |
| `unset` | Zsh builtin | — | — |
| `unsetopt` | Zsh builtin | — | — |
| `vared` | Zsh builtin | — | — |
| `wait` | Zsh builtin | — | — |
| `wc` | External | `/bin/wc` | uutils/coreutils |
| `whence` | Zsh builtin | — | — |
| `where` | Zsh builtin | — | — |
| `which` | Zsh builtin | — | — |
| `whoami` | External | `/bin/whoami` | uutils/coreutils |
| `xargs` | External | `/bin/xargs` | uutils/findutils |
| `zcompile` | Zsh builtin | — | — |
| `zformat` | Zsh builtin | — | — |
| `zle` | Zsh builtin | — | — |
| `zmodload` | Zsh builtin | — | — |
| `zparseopts` | Zsh builtin | — | — |
| `zregexparse` | Zsh builtin | — | — |
| `zsh` | External | `/bin/zsh` | Zsh 5.9.3 |
| `zstyle` | Zsh builtin | — | — |

All 34 coreutils applets share one static executable. `coreutils --list` reports the selected names. `find` and `xargs` have separate binaries. Other Zsh language tokens such as `if`, `for`, `[[` and `while` are syntax. Guest filesystems have their own command sets.

## Guest commands

Run these launchers in Zsh, locally or over SSH. Press Ctrl-T to detach. See [running guests](host-shell.md#run-a-guest) for details.

| Command | Provider and scope |
| --- | --- |
| `mola` | Bundled Mola launcher for Debian |
| `timmy`, `timmy help`, `timmy run`, `timmy exec`, `timmy port` | Bundled Timmy launcher and host port manager |
| `timmy login`, `timmy logout`, `timmy registry login`, `timmy registry logout` | Timmy registry credentials |
| `timmy volume create`, `timmy volume ls`, `timmy volume list`, `timmy volume rm` | Timmy named volumes |
| `timmy compose` followed by `config`, `up`, `down`, `stop`, `run`, `exec`, `ps`, `logs`, `port`, `login` or `logout` | Timmy Compose |

## System commands

The Go [management program](../guest/manager.go) runs as `/bin/system`. Use `system help`, `system -h` or `system --help` for the summary. For rows with JSON support, put `--json` after the command name, as in `system disk --json`.

| Command | Purpose | JSON |
| --- | --- | --- |
| `system disk` | Physical devices, labels, mount paths and UUIDs | Yes |
| `system volume` | Named volumes and free space | Yes |
| `system net` | DHCP address, routes, DNS and network counters | Yes |
| `system ssh`, `system ssh on`, `system ssh off` | Show or change SSH and SFTP. Stopping SSH disconnects all remote sessions | No |
| `system nfs`, `system nfs on`, `system nfs off` | Show, start or stop [NFSv4.2](nfs.md). Starts without exports. Stopping clears the list | No |
| `system nfs add NAME PATH CLIENT`, `system nfs remove NAME` | Grant or revoke a read-write export. Use an IPv4 address, CIDR or `'*'` for the client | No |
| `system nfs add / CLIENT` | Shorthand for `system nfs add / / CLIENT`. Share the ordinary host tree and mounted disks | No |
| `system web`, `system web on`, `system web off` | Show or change the [web console](machines.md#use-the-web-console) | No |
| `system update`, `system update check` | Show boot slots or verify a staged update | Status only |
| `system logs`, `system logs -n COUNT` | Show the current boot's system events in order, optionally limited to the last COUNT entries | No |
| `system machine` | Host inventory | Yes |
| `system guests` | Running and saved guests | Yes |
| `system ps` | Processes | No |
| `system mem` | Memory | No |
| `system temp` | Board temperature, fan and power warnings | No |
| `system date` | UTC clock and time source | No |
| `system keyboard` | Physical keyboard layout and attached USB devices | No |
| `system wifi`, `system wifi scan` | Adapter status and the last scan on [Pi images with Wi-Fi](raspberry-pi.md#wi-fi) | No |

## Management console

Press F2 on the yellow overview, press Ctrl-] in local Zsh, or use `ssh -t root@HOST console` to enter the [Go recovery console](../internal/shell/shell.go). Operations that change disks, manage guests or restart the machine remain available there. A command typed at the Zsh prompt follows the first table. For example, `kill` there is a shell builtin and `date` is a uutils command.

| Console commands | Provider and scope |
| --- | --- |
| `help`, `clear`, `pwd`, `cd`, `ls`, `cat`, `df`, `touch`, `mkdir`, `mv`, `rm`, `write`, `append` | Go shell. The last two write literal text without adding a newline |
| `exit` | Leave an SSH recovery session. With `ssh console@HOST`, return to the yellow overview |
| `zsh` | Start Zsh from the physical console on a card with host tools |
| `net`, `ping`, `nslookup`, `wget` | Go network status and network utility |
| `machine`, `guests`, `ps`, `mem`, `temp`, `usb` | Go host inventory, process and board status |
| `date`, `date sync`, `keyboard`, `keyboard us`, `keyboard uk`, `keyboard de`, `keyboard ch` | Go clock and keyboard setup |
| `wifi`, `wifi scan`, `wifi join [NAME]`, `wifi forget` | Optional Pi Wi-Fi. Join and forget are local only. Remote scans use cached results |
| `password`, `ssh`, `ssh on`, `ssh off`, `web`, `web on`, `web off` | Go password setup, SSH and web console supervisor. Choose the password locally |
| `nfs`, `nfs on`, `nfs off`, `nfs add`, `nfs remove` | Manage [NFSv4.2 exports](nfs.md) with the same arguments as `system nfs` |
| `disk`, `disk label`, `disk mount`, `disk unmount`, `disk test`, `disk test ram`, `disk format` | Go disk manager and storage tests |
| `volume`, `volume create`, `volume clone`, `volume rm`, `volume format` | Go WFS2 volume manager |
| `volume export`, `volume import`, `image import` | Go SSH stream handlers. Run as a direct SSH command without a PTY |
| `start`, `attach`, `log`, `kill` | Go guest manager |
| `logs` | Go recovery console, latest 50 system events. Use `log NAME` for a single guest |
| `update`, `update check`, `update switch`, `reboot`, `poweroff` | Go boot-slot and power management |

The original console accepts `--json` after `machine`, `guests`, `disk`, `volume` and `update`. Its separate diagnostic crash hook is reserved for integration tests.

### Direct SSH commands

`ssh root@HOST 'system disk --json'` runs Zsh and the new status program. The original one-shot SSH protocol still handles lines starting with `disk`, `volume`, `update`, `machine`, `guests`, `ssh`, `nfs`, `web`, `keyboard`, `wifi`, `password`, `start`, `attach`, `kill`, `log`, `logs`, `ps`, `mem`, `temp`, `usb`, `net`, `ping`, `nslookup`, `wget`, `reboot`, `poweroff`, `clear`, `write` or `append`. `mola` and `timmy` run through Zsh on cards with host tools. The SSH service handles binary transfers first. Use `system` in pipelines, for example `ssh root@HOST 'system ps | grep sshd'`. See the [SSH dispatcher](../internal/sshd/native.go).
