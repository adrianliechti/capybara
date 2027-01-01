# Kernel notes

## Architecture

This diagram covers the QEMU targets. The [Raspberry Pi 4 and 5](raspberry-pi.md) run the same kernel with their own startup code and drivers, and add a screen and USB keyboards.

Capybara owns the virtual hardware. Its built-in shell runs in the kernel. The kernel lends the console to one user program at a time while others keep running. Arrows point from a caller to the component it uses.

```mermaid
flowchart TD
    subgraph guest["Optional Linux guest"]
        apps["Debian Bash or a container"]
        linux["WebAssembly Linux kernel · files in memory or on a volume"]
        apps --> linux
    end
    subgraph user["Capybara user mode · EL0 or ring 3"]
        roomette["Roomette VMM"]
        translator["ARM64 and AMD64 translators"]
        backend["accel/capybara"]
        tool["Network utility · Go DNS, HTTP and TLS"]
    end
    subgraph kernel["Capybara kernel · EL1 or ring 0"]
        shadow["Shadow page tables"]
        abi["System calls · virtual memory · threads"]
        shell["capybara:/> shell"]
        fs["WFS2 files"]
        net["IPv4 · TCP · UDP · ICMP"]
        drivers["UART, timer, interrupts and VirtIO drivers"]
        shell --> fs --> drivers
        abi --> net --> drivers
        abi --> drivers
    end
    linux --> roomette --> abi
    roomette -->|MMU=software or other architecture| translator
    roomette -.->|matching architecture, MMU=shadow| backend
    backend -->|private syscall| shadow
    shadow --> abi
    tool --> abi
    drivers --> machine["QEMU virt · ARM64 or microvm · AMD64"]
    machine --> disk["data.img · persistent Capybara files"]
    machine --> nat["QEMU user networking · host and Internet"]
```

For example, `write note hello` stays in the kernel and goes straight to the filesystem. `wget https://example.com note` starts the user utility. It opens sockets through Capybara and sends the response back on stdout. The kernel writes it to the disk as it arrives, and the file appears only on success. A Debian `curl` takes a third path through Linux and Roomette before reaching those same Capybara sockets.

## Boot

The [Makefile](../Makefile) sets `GOOS=linux` and `GOARCH=arm64` or `amd64` for Go's ELF format and calling convention. It compiles the kernel packages with `go tool compile`, assembles the target's entry and interrupt code, and links [the local runtime](../kernel/runtime) with `go tool link`. The kernel runs on the virtual hardware.

**ARM64** uses QEMU's `virt` board. QEMU loads the ELF and enters [`_start`](../kernel/boot_arm64.s) at EL1 by default. With `EL2=on`, each CPU sets up [hypervisor vectors](../kernel/hyp_arm64.s) at EL2 before dropping to EL1. The code sets up the kernel stack, Go's `g` register, exception vectors and floating-point access. [Interrupt handling](../kernel/interrupt_arm64.go) uses GICv2 on the Cortex-A72 software CPU and GICv3 with Apple's Hypervisor framework or the EL2 test machine. The UART, the network device and the virtual timer each raise their own interrupt. The idle CPU waits for them in WFI.

**AMD64** uses QEMU's [`microvm` machine](https://www.qemu.org/docs/master/system/i386/microvm.html). QEMU stages the ELF with its generic loader. The [reset ROM](../kernel/amd64/reset.S) starts in real mode, establishes a temporary identity map, enables long mode, NX and write protection, then jumps to [the Go kernel entry](../kernel/boot_amd64.s). [The ROM packager](../cmd/bootrom/main.go) reads that address from the linked ELF. The kernel installs its own page tables, GDT, TSS, IDT and SYSCALL entry. The [interrupt code](../kernel/interrupt_amd64.go) calibrates the timestamp counter against the PIT once at boot. After that the PIC and PIT stay off. COM1 and VirtIO reach the CPU through the two I/O APICs of the machine, and the local APIC timer fires once per deadline. It uses TSC-deadline mode where the CPU has it. The idle CPU waits in HLT.

The direct [QEMU loader](../Makefile) passes the machine size in MiB. The kernel uses that size even on an ARM64 `virt` machine with less than 1 GiB. The boot information ends 32 MiB above address `0x40000000`. On AMD64, where RAM starts at zero, those fields alone require 1,056 MiB of addressable RAM. The launcher and running programs need additional space. [Unpacking the host tools](../kernel/programs.go) must fit both the compressed bytes and the expanded programs below the end of RAM. A bundle that cannot expand leaves the built-in console available.

### Device accesses

Under a hypervisor every access to a device register leaves the virtual machine, which costs thousands of instructions. The kernel therefore reads a device only after its [interrupt](../kernel/irq.go), sets the timer once per slice, and writes the console in FIFO-sized batches. An interrupt that arrives before the current deadline resumes the same thread. Run `task bench` or `ARCH=amd64 task bench` to count instructions and device accesses in QEMU. The counts repeat from run to run. The wall times depend on the machine.

The kernel has a fixed stack, static buffers and bounds checks. It has no Go heap, garbage collector, package initialization runner or goroutine scheduler. Keep kernel code allocation-free and initialize state explicitly. Compiler calls that require unsupported runtime services usually fail to link. A failed stack guard or bounds check reaches the diagnostic exception vector. Use `go tool nm build/kernel.elf` and `go tool objdump build/kernel.elf` to locate a reported PC and the calls below it. Use `build/amd64/kernel.elf` for x86-64. The [runtime memory operations](../kernel/runtime/memory.go) use aligned word transfers for copies, comparisons and clearing, with byte transfers for unaligned buffers and tails. They also run before the ARM MMU is enabled. The runtime relies on Go's internal ABI, so repeat the boot tests after a toolchain upgrade.

## Address space and devices

Both targets use up to eight CPUs and four levels of page tables. User pages and the kernel image use 4 KiB mappings. Kernel text is read-only and executable. The stack, data and devices are execute-never. The kernel also maps physical RAM for its own use at `0xffff000000000000` on ARM64 and `0xffff800000000000` on AMD64.

The table shows the linked layout. On [ARM64 servers](#startup-through-uefi) the kernel still runs at these virtual addresses, wherever UEFI found space. The kernel adds the displacement to get physical addresses for page tables, DMA and starting other CPUs. It reads the optional launcher through the direct map at its actual physical address.

| Linked address | Purpose |
| --- | --- |
| `0x40000000` | Start of kernel RAM, text at `0x40020000` on AMD64 or `0x40021000` on ARM64 |
| `0x402c0000` | Kernel translation tables, followed by a 128 KiB transmit queue for the serial console |
| `0x40300000` | Record of the last run, which a reset leaves alone. On a Raspberry Pi at `0x0b000000` |
| `0x40400000` | Unmapped stack guard |
| `0x40600000` | State of CPU 0, and its kernel stack growing down from `0x40800000` |
| `0x40800000` | State of every page of RAM |
| `0x41000000` | Optional network utility ELF |
| `0x41fff000` | Boot parameters, see [`memory.go`](../kernel/memory.go) and [`uefi.go`](../kernel/uefi.go) |
| `0x42000000` | Optional launcher of the guests, Mola and Timmy, up to 288 MiB |
| All other RAM | Processes, their pages and translation tables, stacks of other CPUs |

The [start of the page tables](../internal/bootlayout/layout.go) sets the upper bound for the kernel's loaded segments, including zero-filled data. The build checks `runtime.end` against that address. Keep the ELF symbol table for diagnostics and for the [Pi image builder](../cmd/piimage/card.go), which looks up `piStart`. The Pi and EFI packers copy only loadable kernel segments. Stripping ELF symbols saves no space in this region.

| Device | ARM64 | AMD64 |
| --- | --- | --- |
| Console | PL011 at `0x09000000` | COM1 at port `0x3f8`, on a PC also the screen |
| Time | PL031 at `0x09010000` and virtual counter | RTC ports `0x70–0x71`, TSC and local APIC timer |
| Interrupts | GIC at `0x08000000` | I/O APICs at `0xfec00000` and `0xfec10000`, local APIC at `0xfee00000` |
| VirtIO MMIO | `0x0a000000`, 32 slots | `0xfeb00000`, up to 24 slots |
| Power control | PSCI via HVC at EL1, SMC when Capybara owns EL2 | [ACPI GED](https://github.com/qemu/qemu/blob/master/include/hw/acpi/generic_event_device.h) at `0xfea00200` |

User executable segments occupy virtual addresses between 64 KiB and 128 MiB, or between 256 MiB and 1 GiB for the large CLI bundle. The gap keeps user mappings clear of device registers. Anonymous user mappings begin at 4 GiB.

## Processes and CPUs

[The page allocator](../internal/vm/frames.go) hands out all free RAM in pages, 2 MiB blocks and runs of blocks. It records the state of each page, so a double release stops the machine instead of corrupting it. Every process has a limit, its own page tables, a console with a 16 KiB log, sockets and volumes. All of that returns when the process ends.

The [native read cache](../kernel/readcache.go) borrows at most 1,024 free 2 MiB blocks across mounts. There is no RAM reservation for the data. Loans start at the tail of the free list, opposite ordinary allocations. Allocating any part of a block revokes its loan. A read faults in its destination before checking the loan, owner, file number, region and page bitmap. A write calculates its checksum change while the old pages are available and checks the loan again after I/O.

Page-sized reads can skip headers shorter than a sector and still qualify as sequential. A sequential miss can fetch up to 256 KiB of full pages from VirtIO, clipped to the file length. If that fails, the kernel retries just the requested bytes. Replacing a whole region on every small random miss would quickly discard useful data. A hit therefore raises the region’s priority for half the current cache capacity, measured in pages accessed or filled. The allocator can reclaim those pages immediately at any priority.

One private mount can leave clean pages for its next opener. Reuse requires the same main VirtIO disk, mount generation, volume slot, size and device revision. Every attempted disk write, including a raw sector write, and every driver reset advance the revision. The driver lock protects that check. If identity is uncertain or writeback failed, the mount cannot pass on its pages. [The reopen test](../test/native_test.go) replaces a volume with a clone at the same slot and checks the contents.

[A process has as many CPUs](../kernel/cpu.go) as its configuration asks for, from start to end. The kernel picks those with the fewest guests. Threads of one process run in parallel on them. One of these CPUs is the home of the process: it wakes blocked threads and removes the process, after all others have left its address space. When a mapping goes away, ARM64 invalidates it on every CPU with one instruction. AMD64 interrupts the CPUs that run the same process and waits until they have entered the kernel.

The [scheduler](../kernel/process.go) scans through the highest occupied slot, up to 63 processes. Each process gets a native address space identifier. The [shadow MMU](../kernel/shadow.go) reserves groups of 16 more identifiers on demand for up to 12 launchers. Identifier 0 belongs to the kernel. These limits fit an eight-bit identifier space and keep the four hardware VM identifiers per process on ARM64.

A [ticket lock](../kernel/cpu.go) protects scheduling, mappings, allocation and descriptor changes. Each CPU waits for its full 32-bit ticket on one of eight separate cache lines. Releasing the lock updates only the next ticket’s line. Calls that only need the running thread's identity can return directly. Selected descriptor and clock queries, updates to descriptor and open file status flags and short [pipe transfers](../kernel/pipe.go) can share read access to kernel tables. A waiting writer takes priority. Before using the tables, a reader announces itself on its CPU and rechecks the ticket queue. The writer waits for announced readers to finish. A CPU serving a sequence of short calls returns to the scheduler on an interrupt, a fault or after at most 255 direct completions. Roomette's Linux traps always return to the guest kernel.

With a single process, a voluntary yield or a futex wait can hand the CPU directly to another runnable thread. A timed wait qualifies only when the current timer will fire by the deadline. The scheduler checks devices and waiters again after at most 48 turns. It stops starting new turns after 64 µs or on an earlier timer, interrupt or pending signal.

A [futex wake](../kernel/syscall.go) filters the thread slots by a short tag and checks the full key, wait state and bit mask on every match. Requeue updates the tag. When a single private wake repeatedly selects the same peer in a lone process, the peer can run immediately on the caller’s CPU. On a multiprocessor assignment the timer brings that CPU back within 1 ms if the peer keeps running. Directed handoffs leave the round-robin cursor alone so unrelated threads still get their turn. [The scaling tests](../test/native/scale.go) exercise colliding tags and a third runnable thread alongside a busy pair.

Threads share a [file creation mask](../kernel/info.go). Both paths through `umask` exchange the low nine permission bits in one atomic operation and return the previous mask. The direct path can do this without acquiring the ticket lock. AMD64 uses `XCHG`. Each ARM64 CPU checks for LSE at startup and uses `SWPAL` when available. Older CPUs use an exclusive load and store loop. File, directory and Unix socket creation each read the mask once. [Fork](../kernel/fork.go) stops the other threads before copying it into the child.

A transfer holds the individual pipe's lock while changing its contents. The ordinary dispatcher handles faults, short transfers, waits, closed ends, epoll notifications and pipes being used by a disk transfer. This keeps the shared section bounded to one transfer of at most 4 KiB. [The scaling tests](native.md#process-and-system-call-benchmarks) cover these paths and report timings separately.

CPU 0 receives the device interrupts and runs the shell, network utility and management service. It wakes another CPU with an interrupt when input or network data arrives for one of its processes.

The lock is not held while [the disk works for a process](../kernel/disk.go), which can take a tenth of a second on an SD card. The data goes through a buffer of the CPU. Reads, and writes to space that a volume has for itself, may overlap. What changes the volume store takes turns. Whoever closes or clones a volume, discards a range or replaces a shared chunk first waits for the requests on that volume. `make test-processes` has threads do all of this at once and checks that a system call stays fast beside a slow disk. The shell's own files and the loading of a guest's image still hold the lock.

A [USB or SATA disk](../kernel/units.go) can take many seconds for a request, or never answer because it was pulled or is broken. So nobody ever holds the lock while waiting for one. The [USB driver](../kernel/pi/xhci.go) has a lock of its own, which is also free while a CPU waits. CPU 0 still looks after the keyboard, console and network then. When a disk is gone, all requests fail at once. As soon as the last one has returned, CPU 0 closes its volumes and forgets it. A process that had one open gets errors for that descriptor.

## Startup through UEFI

[`efi.c`](../kernel/efi/efi.c) is a UEFI program that contains the kernel and the network utility. [`cmd/efiimage`](../cmd/efiimage/main.go) builds it without a linker. The loader reserves RAM for the kernel, copies the image there, records the memory map and ACPI address, and leaves the firmware. On x86-64 it reserves the memory at 1 GiB. It starts from a USB stick, or from a slot of a [disk with two versions](#updates). [The kernel](../kernel/pc_amd64.go) finds the other CPUs, the PCI configuration space, the power-off registers and a timer in the ACPI tables.

**On an ARM64 server** the [loader](../kernel/efi/start_arm64_ram.h) looks for the lowest 32 MiB boundary where the image fits in one range of conventional memory. It needs 32 MiB for the base image or 320 MiB with the launcher and room to unpack its programs. The range must end within the first 132 GiB of physical address space covered by the frame table. If UEFI refuses a candidate, the loader tries the next one. If none fits, it reports the error before leaving the firmware.

The [loader](../kernel/efi/start_arm64.h) copies the ACPI tables that the kernel needs and enters the kernel at its physical address. If that differs from the linked address, [each CPU](../kernel/boot_arm64.s) briefly maps the first 32 MiB of the image at both addresses to turn on the MMU. [The permanent tables](../kernel/server_arm64.go) preserve the kernel's page permissions and stack guard in the direct map too. The allocator takes usable RAM from the final UEFI map, excluding the image and its unpacked programs.

ARM64 servers share the PCI drivers for NVMe, SATA, VirtIO SCSI, networking and USB with x86-64. For networking, ARM64 tries VirtIO first and falls back to [Intel and Realtek controllers](../kernel/nic_pci.go). [`uefi.go`](../kernel/uefi.go) and [`devices_pci.go`](../kernel/devices_pci.go) are for both CPUs. There is no driver yet for the messages of the GICv3's ITS, so the kernel polls the network controller.

**The screen** is a picture in memory, whose address and size `efi.c` gets from UEFI's graphics protocol. [The console](../kernel/display.go) draws characters there, with the code that a Raspberry Pi uses for HDMI. It comes first, so that a problem with anything later is visible. The memory is mapped so that writes combine, or a full screen would take long. Output to COM1 waits in [a queue](../kernel/serial.go), because the line is slow. A PC without the port does without. If the firmware leaves no picture and the graphics card is VirtIO's, [its driver](../kernel/gpu.go) has the card copy the lines that changed from the kernel's own memory.

[**PCI**](../kernel/pci.go) is scanned once, on all buses that the ACPI tables name, so it does not matter which bridge a device is behind or whether there are several root buses. The firmware has given out the addresses, also above 4 GiB, and the kernel keeps them. A device without one is left out. Network controllers send message-signaled interrupts (MSI) to CPU 0. The kernel polls one that cannot, and all disks and USB controllers.

**Every disk driver only moves sectors.** [`block.Span`](../internal/block/span.go) checks the bounds and leaves out boot files in front, for NVMe, SATA, SCSI, USB, VirtIO and the SD card alike. [`units.go`](../kernel/units.go) has the names and slots of the disks that are not part of the machine.

**SATA disks** are behind [the AHCI driver](../kernel/ahci.go), which only moves commands and data. [`internal/sata`](../internal/sata/sata.go) knows how a disk starts, and what to do when a command fails: an error of the link gets a reset and another try, a sector that the disk cannot read does not. After a request without an answer for 30 seconds, a reset and another 10 seconds, all requests to the disk fail at once. The kernel does not reset the controller, which would lose the firmware's settings. Before the power goes, the disks empty their caches and park.

**USB** uses [the driver](../kernel/pi/xhci.go) of the Raspberry Pi for [all controllers](../kernel/usb_pci.go) of the kind xHCI. The firmware of a PC uses them for its own keyboard and has to let go first.

**Network controllers** are in [one list](../kernel/nic_pci.go) with the drivers for [Intel](../kernel/e1000.go) and [Realtek](../kernel/r8169.go). [The guide](machines.md#run-on-a-pc) tells which of them an emulator has confirmed.

## Recovery

Nobody looks after the machine, so it has to go on by itself. [`recovery.go`](../kernel/recovery.go) is the kernel's part. What needs no hardware is in [`internal/recovery`](../internal/recovery/recovery.go), with its tests.

**A crash** is a kernel panic or exception. The kernel prints the registers and the calls, puts them with the last 4 KiB of the console into a record in memory, waits 5 seconds and resets the machine. It never writes to the disk any more, because its own state may be wrong. The next start finds the record by a magic number and a checksum, shows the message, and adds it to the file `crash.log` once the disk is there.

**A hang** needs a watchdog. The kernel starts it right after the console and feeds it once a second, for 15 seconds each. This happens in CPU 0's main loop, and only if every other CPU had the kernel's lock since the last time. All of them come by a hundred times a second, whatever their guests do. An interrupt handler would prove nothing. A CPU that stays away for ten seconds is a kernel panic, which says more than the watchdog and works without one. While CPU 0 has a long job, such as reading a guest's image, every finished request to the disk feeds the watchdog, for ten minutes at most. The record is brought up to date every second, so after a hang there are the last lines of the console too.

| Machine | Watchdog | Memory after a reset |
| --- | --- | --- |
| Raspberry Pi 4 and 5 | [The block for power management](../kernel/watchdog_arm64.go) | Not tested on a board, see [below](raspberry-pi.md#recovery) |
| PC with an Intel chipset up to the ninth series, QEMU's `q35` | [TCO](../kernel/watchdog_amd64.go) | Stays in QEMU. The firmware of a PC may clear it |
| Other PCs | None | The same |
| QEMU's `virt` and `microvm` | None | Stays |

If the memory does not survive, the machine still starts again, but without a message, and nobody counts the crashes.

**Crashes in a row** each come within five minutes from a start. After three, guests do not start by themselves until the next `reboot`. The shell and the management service work. If the machine crashes even then, it waits 60 seconds instead of 5.

`crash panic`, `crash exception` and `crash hang` provoke all this, each with the number of a CPU if it is not 0. `crash` alone shows the state. The command is not in `help`. The management service runs it for whoever has the password, who can switch the machine off or erase its volumes anyway.

Call `working()` in a long job on CPU 0 that does not use the disk. Change the magic number of `recovery.Record` along with its layout, since the version before may read it.

**The fan of a Raspberry Pi 5** depends on the same signs of life. [`cool`](../kernel/health_arm64.go) sets its speed whenever the kernel feeds the watchdog. If the kernel hangs, the board starts again within 15 seconds, before it gets hot. Without a watchdog, and after a crash, the fan stays at full speed. The same goes for a sensor that fails. No temperature ever ends a guest or the machine. The firmware slows the CPU down at 80 °C and protects the chip by itself. [`internal/health`](../internal/health/health.go) has the steps of the fan, the presses of the power button and the warnings, with their tests.

A guest that ends is the subject of [`revive.go`](../kernel/revive.go). Roomette's launcher passes on how its Linux ended: 0 after `poweroff`, 1 after `halt` or an error, 3 after `reboot`, and 253 after a kernel panic. 2 is a crash of Roomette, because Go's runtime uses that number, and 128 an end by Capybara's kernel, for a bad access or without memory.

## Updates

[`internal/update`](../internal/update) has the rules, the layout and the tests, with a loss of power at every write. [`kernel/update.go`](../kernel/update.go) finds the disk and decides about a version on trial. [How to use it](machines.md#update-capybara) is in the guide.

The disk that a machine starts from has four partitions, on a Raspberry Pi and on a PC:

| Partition | Size | Content |
| --- | --- | --- |
| 1 | 36 MiB | FAT32 with `autoboot.txt`, and on a PC the loader |
| 2, 3 | 110 MiB each | Slots A and B, each with a complete version. On a Pi a FAT32 file system with the firmware, `config.txt` and the kernel, on a PC a UEFI program |
| 4 | The rest | Files and volumes, unless they are on another disk |

**One sector decides which slot starts**, the only one of `autoboot.txt`. A Pi's bootloader reads it as [its documentation](https://www.raspberrypi.com/documentation/computers/config_txt.html#autoboot-txt) describes. Its first line is for Capybara and the PC's loader. Everything that decides is one write of this sector, so a loss of power leaves the old or the new state. The kernel knows no FAT. It checks that the file is still where the image had it, and refuses updates if another computer has moved it.

An explicit `reboot` checks [the staged file](../internal/update/file.go) at `/update/capybara.update`. Automatic recovery and `update switch` bypass it. A temporary upload with a different name cannot trigger an update.

The update job pins the package and its path while reading it. Each step handles one chunk, then yields to the scheduler. SSH can answer keepalives and `update --json` reports `busy` while the job runs. Other sessions may write unrelated files. Another update, a reboot or a shutdown command must wait until it finishes.

1. The kernel checks the [header](../internal/update/layout.go), machine type, length and CRC-32 of the whole package without changing either slot. `update check` stops here.
2. The kernel invalidates the inactive slot's header, holds its first sectors in memory and writes the rest in 64 KiB blocks. The working slot remains bootable.
3. It flushes the disk and removes the staged file to prevent a failed trial from reinstalling itself. It reads back the new slot, checks the checksum and writes the first sectors, with the header last.
4. It arms a one-time trial in the boot decision sector and restarts.

**The trial happens once.** On a Pi, the kernel sets the firmware's flag `tryboot` right before the reset. It is gone after the next start or without power. On a PC, the sector says `once`, and [the loader](../kernel/efi/choose.c) removes that before it starts the new version. If it cannot, it starts the old one. So whatever ends the trial, the next start is the old version.

**The new version keeps itself** after a minute without a gap in which CPU 0 was in its main loop, the files were mounted and writable and, if SSH is enabled, the network had an address and the SSH process was listening on TCP port 22. If it does not get there within five minutes, it writes down what was missing and restarts into the old version. During a trial the file `crash.stop` does not count. A version that runs without being on trial, because the firmware found nothing else, keeps itself after a minute too.

**The old version tells why it is back.** The [record](#recovery) of a crash also has the slot of the version that wrote it. So the reason is a crash with its message, a hang, a restart before the minute was over, or that the new version did not get as far as its kernel. Without a record, it says that the power was lost or the kernel did not start. It never takes this for a success.

**The watchdog** also covers the time before the kernel's own start. On a Pi, the [first instructions](../kernel/pi_arm64.s) start it. On a PC, the loader does if there is a TCO. A PC without one stays off after a hang until somebody switches it off and on, and then starts the old version.

**The disk that the machine started from** need not be the one with the files. The kernel has a stamp with its slot and the checksum, which `kernel8.img` contains and the PC's loader passes on. The disk with the same version in this slot is the one. For an NVMe drive in a PC, the loader also passes on where PCI has it. If two have it, updates are refused.

The loader of a PC and the bootloader of a Pi are not part of an update.

## Guest memory and execution

For a whole machine, a trusted native VMM with `hypervisor=on` can open [`/dev/kvm`](linux.md#the-kernel-interface). The VMM supplies guest RAM and devices. On ARM64, Capybara runs the guest kernel at EL1 and its applications at EL0 with a second stage of address translation at EL2. On AMD64, it selects [AMD SVM with NPT](../kernel/svm_amd64.go) or [Intel VMX with EPT](../kernel/vmx_amd64.go) according to CPU features and firmware policy. The [Linux demo](linux.md) uses the Linux headers directly on both architectures. The following sections describe the separate Linux application path through Roomette.

[Capybara's memory manager](../kernel/memory.go) always uses the virtual CPU's MMU, including in the default mode. QEMU's `ACCEL` setting determines how that CPU executes. Under HVF or KVM, the host hypervisor owns the outer mapping into host memory. Under TCG, QEMU emulates the CPU and its MMU.

Roomette runs a WebAssembly Linux kernel in the user process. Linux owns its own four-level page tables in the VMM's linear memory. Linux applications can contain ARM64 or x86-64 instructions. In `MMU=software` mode, Roomette translates those instructions and caches guest addresses in software. ARM64 reports [CPU capabilities](https://docs.kernel.org/arch/arm64/elf_hwcaps.html) in the ELF auxiliary vector and through `/proc/self/auxv`. AMD64 uses CPUID and, where available, enables XSAVE for x87, SSE and AVX.

### Shadow page tables

Both modes build the same [launcher](../guest/main.go) from the sibling Go module and leave `cfg.Accelerator` unset. Roomette then looks for the private Capybara syscall itself, with `capybara.Open` from `github.com/adrianliechti/roomette/accel/capybara`. The QEMU loader enables that syscall only for `MMU=shadow`, and the [UEFI loader](../kernel/efi/efi.c) always. Without it Roomette translates every program, as it does with `ROOMETTE_ACCEL=off`. `ROOMETTE_ACCEL=on` has it report an error instead.

The shadow MMU belongs to one guest per launcher process. Each run identifies the CPU and register frames by offset inside that guest’s RAM. A second open returns `EBUSY` until the launcher unmaps the first guest’s whole RAM reservation. In a Compose project, other services can run at the same time using Roomette’s translators. Separate launcher processes each have their own shadow MMU.

Roomette opens a VM for the guest and creates a vCPU on a locked OS thread. The VM describes the supported CPU features and the shared linear memory. Each call to `VCPU.Run` names the current Linux address space, register frame and instruction budget. The backend returns an exit reason, and Roomette updates Linux's CPU state. VirtIO carries device traffic independently of CPU execution.

1. The private syscall is `0x4342`. Its five operations report the ABI version, open an empty MMU for a range of the VMM's RAM, run user code, report whether CPUID faults and leave the CPU's counter to programs. Each run names the byte offsets of Linux's CPU and register frames, Linux's clock and the mappings that changed since the last run. [The kernel](../kernel/shadow.go) validates those ranges and copies the user registers into a kernel-owned frame. It supplies its own privileged stack, selectors and interrupt state. See the [ARM64](../kernel/shadow_arm64.go) and [AMD64](../kernel/shadow_amd64.go) conversions.
2. Capybara switches to a separate page table for Linux application code. An application fault invokes a [checked walk](../internal/vm/shadow.go) of Linux's tables. A page number selects an offset in the VMM's RAM. Capybara resolves the backing page through the VMM's own mappings and installs only permitted accesses. It maps the accessible neighbors within 16 pages at the same time. ARM64 ignores the top byte of an application's addresses, as Linux has it. The shadow root shares privileged kernel RAM and omits the VMM's user pages and device mappings, so the kernel handles these faults without switching back.
3. A system call returns to Linux through Roomette. Roomette rechecks faults against Linux's page tables. Linux handles missing pages, writes to clean pages and copy-on-write. The next run maps the page that Linux provided before it enters the application. The interpreter handles unsupported instructions and collisions with the kernel's address range. A program for the other CPU continues through Roomette's translator. Switching back to direct execution invalidates translated code that direct stores could change.
4. Applications read the clock with `CNTVCT_EL0` or `RDTSC`. On ARM64 that traps. The kernel answers in nanoseconds, counting on from the value that Roomette passed with the run, and the [exception handler](../kernel/user_arm64.s) does so itself, without saving the thread. On AMD64 the trap takes several times as long as the rest of a clock call, so programs read the CPU's counter themselves. Capybara's clock is that counter times a constant, which it gives to Roomette, and Linux's vDSO does the same arithmetic. With a version of Roomette that does not ask for the constant, `RDTSC` traps [as well](../kernel/user_amd64.s). Reads of the cache type (`CTR_EL0`) trap too and get the value that translated programs see. That lets Roomette change an ARM64 program between its translator and direct execution while it runs. It does so where the CPU has every feature that the translator needs, as Apple silicon does under HVF and the emulated Cortex-A72 does not. Shadow page tables are the default with HVF or KVM. On AMD64, CPUID faults in user mode where the CPU or KVM offers that. Roomette’s interpreter then answers it as its translator does, so a program can change sides there too. The kernel answers a CPUID of its own programs with that of the machine. Where CPUID cannot fault, as under TCG, AMD64 programs always run directly.
5. Capybara caches the tables of 16 Linux address spaces, so a context switch between them keeps their translations. Linux reports every page whose access it takes away, including those of a process that is not running. A range removes only the affected entries. A longer range clears the tables of that address space, and a global flush clears all of them. So does releasing a VMM page that an application could still map. The least recently used space makes room when the slots or the table pool run out. ARM64 gives each space its own identifier (ASID). AMD64 does too (PCID), but has no instruction that invalidates the translations of other CPUs. Each CPU keeps a [note](../kernel/mmu_amd64.go) of the spaces whose translations it still has and may use. Whoever takes a page away deletes the note on the others and interrupts those that run the space at the time. A CPU that switches to a space without a note drops what it had of it. A CPU without PCID drops everything on every switch.

ARM64 programs see the [CPU features](../internal/vm/cpu.go) that Capybara reads from the ID registers, so a guest on a Cortex-A72 uses exclusive loads and stores instead of trapping on each atomic instruction.

The VMM itself reads the time through a [vDSO page](../kernel/clock.go) that the kernel maps into every process. Its code and the `clock_gettime` system call share one conversion, so their results compare. Monotonic time comes from the CPU's counter alone. The wall clock adds one 64-bit number of nanoseconds. To correct the time, the kernel writes this one word to the page of every process, so a program on another CPU sees the old or the new time and nothing between. Roomette notices the change within a second and has Linux follow.

Capybara was the first Roomette backend. Roomette's `accel/kvm` runs the same guests on a Linux host. Today's `ACCEL=kvm` and `ACCEL=hvf` options belong to QEMU.

Direct execution is limited to a single virtual CPU and trusted guest builds. It charges timer slices against Linux's run budget, so the instruction count is approximate. Single-step execution uses the interpreter. ARM64 direct mode advertises no SVE. AMD64 direct mode targets 64-bit user code and preserves vector state through AVX. This prototype does not reproduce every optional instruction, debug facility or feature register of the translated CPU.

Run `make test-mmu` or `ARCH=amd64 make test-mmu` to execute the same two [Linux probes](../test/mmu/probe.go) in both modes. With shadow page tables they run once with changes between translation and direct execution and once without, beside a program that rewrites its own code. The checks cover breakpoint delivery, syscall routing, private and shared mappings, atomic copy-on-write, protected memory, fixed-address replacement, clocks, timers and a memory checksum. Twenty processes also take turns while Linux replaces pages that they share. A separate boot disables the shadow syscall and checks that a request for direct execution reports an error. Elapsed times are observations, never pass criteria.

## Storage

[`kernel/virtio.go`](../kernel/virtio.go) negotiates modern VirtIO and sets up split queues. The disk and entropy devices each own a DMA buffer and issue one synchronous request at a time. Ordinary transfers use up to 64 KiB. The VirtIO disk transfers up to 256 KiB in either direction using a stable kernel buffer. Each request uses a single data segment. The [block layer](../internal/block/span.go) checks the whole range, then splits requests at the device’s [`VIRTIO_BLK_F_SIZE_MAX` limit](https://docs.oasis-open.org/virtio/virtio/v1.2/virtio-v1.2.html), rounded down to a multiple of 512 bytes. A failure stops the transfer. A read-only disk or one without flush support mounts read-only.

[Removable filesystems](external-disks.md) use the same block interface. The [USB driver](../internal/usb/disk.go) translates larger logical sectors and serializes read-modify-write on partial transfers. [Partition discovery](../internal/media/parts.go) checks disk bounds and overlaps in device units, then converts offsets to 512-byte sectors. A [mounted volume](../kernel/media.go) owns one 2 MiB frame with a bounded cache, work areas and transfer buffers. The main WFS2 volume, its volume store and the VirtIO network packet buffers occupy separate ranges in one I/O frame. The device queues receive the physical addresses of these buffers.

[External edits](../internal/media/io.go) pin changed pages and record an ordering phase for each 512-byte sector. A failed plan discards the staged pages. A successful plan groups adjacent writes within each phase and flushes the drive between phases. exFAT, NTFS and ext4 set a persistent dirty marker first. [APFS](../internal/media/apfs_publish.go) publishes a copy-on-write checkpoint last. No driver replays journals. SFTP passes a mount instance with each open external file, so an unplugged disk's handle cannot follow its name onto a replacement.

The main disk uses [WFS2](../internal/fs/node.go). It has blocks of 4 KiB, and all fields are little-endian. The first 8 MiB of the disk are its home:

| Sectors | Content |
| --- | --- |
| 0, 8 | Two copies of the WFS2 superblock with the secondary disk flag, UUID and label |
| 16–12,287 | File data in the home area |
| 12,288, 14,336 | Two copies of the table, with 2,048 sectors each |

[Filesystem identity](../internal/fs/identity.go) lives in the two superblocks. A writable older filesystem gets a UUID on mount. The [mount lookup](../kernel/hostfiles.go) resolves `/` to the main disk, `/mnt/NAME` to a secondary disk and `/mnt/by-uuid/UUID` to any prepared disk. It rejects missing or ambiguous selectors before looking up a file. The controller and chain of USB ports identify a physical socket separately for raw disk passthrough. Each terminal supplies its [own working directory](../internal/shell/path.go). The shell resolves `.` and `..` before looking up a mount.

A sector of the table has a CRC-32, a generation and two nodes of 240 bytes. A node is a file or a directory with its name, the directory that it is in, its size, the CRC-32 of its contents and up to 20 extents. More extents go to other nodes. A hidden volume in the store below lets files share space with volumes. As a file grows beyond 64 KiB the allocator normally prefers this store. On a private native VirtIO mount, a new file or full replacement can use existing gaps for up to 1 MiB in its first draft. Short-lived journal files can then avoid initializing a whole store chunk and publishing a new map. Later appends use the usual placement.

**Every change ends with the write of one sector, to the older of its two copies.** [New data](../internal/fs/write.go) goes to free blocks first and is flushed. A second flush completes the commit. An append writes only what is new, and the last sector again if it was not full. After a power loss a file has its old or its new contents, and a new or renamed one is there or not. Nothing on the disk lists the free blocks. [Mount](../internal/fs/mount.go) finds them out from the nodes, which also cleans up after an unfinished change.

[Positioned writes](../internal/fs/replace.go) retain the unaffected blocks and assemble the changed range in fresh blocks. A partial edge keeps the bytes outside the write. The difference between the old and new checksums, advanced past the unchanged suffix, updates the original IEEE CRC-32. New continuation records are private until commit. The writer batches adjacent table sectors in the same copy and can reuse an unchanged tail of the old chain at matching node boundaries. If the table lacks room for extra records, a complete copy can compact the file. Truncation checksums the retained prefix and commits the shorter length before releasing the tail. [Tests](../internal/fs/replace_test.go) interrupt individual sectors and flushes and measure how many bytes the driver transfers.

On a private native VirtIO mount, a successful overwrite can leave up to three empty 1 MiB chunks mapped within the same files volume. A subsequent allocation can reuse them without initializing another whole chunk or updating the store map. The allocator checks the live block map first. These blocks count as free and any file can use them. Mounting the store again drops any empty mappings. The [reuse tests](../internal/fs/reuse_test.go) fill the filesystem and cut power during reuse.

The [native write buffer](../kernel/writeback.go) normally starts in the mount’s existing transfer buffer. When allocation maps leave less than 256 KiB for transfers, the first write can borrow the same frame used for growth. An invalid source address or oversized request releases an unused frame before taking the ordinary path. The store tracks at most four contiguous ranges by mount and file number. A single stream can grow into one pinned 2 MiB frame. Interleaved files share the frame in 512 KiB slices. Borrowing it requires at least 96 MiB of free memory, 4 MiB free in the inner store and 8 MiB in the outer store. Sharing checks for additional disk space. The last commit returns the frame, including after an error.

A write holds the store lock while checking the file, offset, flags and available space, and while copying bytes from the application. The first write sets the deadline. An append uses the greater of committed length and the pending end, even through a different open description. Reads and file syncs drain the matching range. A read of another file can free the transfer buffer by moving pending data into the pinned frame. Operations such as a clone, metadata change, snapshot or unmount drain all pending writes. The [scheduler](../kernel/process.go) tracks the earliest deadline. It can run the commit while the writer sleeps.

The commit still goes through WFS2. A stable append can submit the middle sectors directly on a batch-capable device. Staging merges partial sectors at the ends. Smaller devices retain their existing request limits. The on-disk format is unchanged. See [durability and limits](native.md#buffered-writes).

The [checksum routines](../internal/checksum) share code for WFS2’s IEEE CRC and ext4’s Castagnoli CRC. With Go 1.27 the kernel builds with [Go SIMD intrinsics](https://pkg.go.dev/simd/archsimd) by default. Use `SIMD=off` to disable them. ARM64 uses Neon and checks PMULL before folding CRCs. AMD64 requires enabled AVX state and checks the PCLMULQDQ bit separately. The vector path also handles APFS Fletcher sums, scans for zero or fully allocated bytes, allocation counts and TCP and UDP payload checksums. Short tails use scalar code. See the [throughput measurements](disk-performance.md) for the effect on each filesystem.

[File replacement](../internal/fs/host.go) over SFTP and virtio-fs uses a draft when the destination already exists. The source and destination can occupy different sectors of the file table. WFS2 verifies the copy against the source checksum, publishes the destination, then removes the temporary file in a second commit. A crash between commits can leave both names. An interrupted replacement always leaves a complete destination. This operation is limited to regular files on the same filesystem.

`cat` checks the CRC-32 of a file up to 64 KiB, and `go run ./cmd/disk check` that of all files. If both copies of a sector are damaged, the disk mounts read-only and without the files in it. After an ambiguous write or flush error, Capybara disables further changes until the next mount. The design assumes that a disk writes a sector completely or not at all, and that it honors flush requests. The shell does not expose permissions, timestamps, links or secure erase.

[Private application volumes](native.md#install-and-run) also accept an extended WFS2 node. The high bit of the name length selects it. The remaining seven bits allow a name of up to 127 bytes. Access and change times start at offsets 160 and 168, alongside the modification time at 24. Eight inline extents start at 176, with the same continuation nodes as shell files. Mode bits and flags at offset 4 distinguish symlinks, socket names and entries that await the last close. Older kernels cannot read the extended layout.

A [private disk](../kernel/appdisk.go) holds the store lock across a filesystem operation. Its device buffers live in the kernel. Each physical transfer lets go of the kernel lock, including when a worker reads a complete executable for `execve`. On a slow SD card that read can take longer than a watchdog interval. CPU 0 can still service devices and supervise the other CPUs.

[The tests](../internal/fs/fs_test.go) cut the power after random requests of random changes, and at each step of a change to a file with many extents. They then compare all files with what they should be.

[The volume store](../internal/fs/store.go) uses the disk from 8 MiB on. A table of volumes has two checksummed copies. From 9 MiB on, the disk is divided into chunks of 1 MiB. Each volume has a map with 4 bytes for each MiB of its size, which name the chunk with the data. The map is in chunks itself, and the table names those.

A volume takes a chunk on the first write to it and returns it when the guest discards the range. A new chunk still has data of an earlier owner. The store remembers how far the volume has filled it, and reads the rest as zeros. A file that is written in order therefore goes to the disk once, and only what stays empty gets zeros. A flush first commits the data and then the sectors of the maps that changed, so after a power loss a volume has everything that the guest flushed.

**A clone is a copy of the map.** The store flushes everything, copies the map and then writes the table, which makes the new volume appear at once or not at all. The first write to a chunk that is in several maps copies the chunk and changes the map of that volume, again with one sector.

Nothing on the disk counts the users of a chunk. Mount reads all maps and counts them, in 2 bytes of memory for each chunk, so a power loss can neither lose a chunk nor free one too early. While it runs, the store counts a volume as a user of both the old and the new chunk until the map with the new one is durable. Until then nobody writes to the old chunk or gets it for something else. An error while a volume is created or cloned can leave some space in use until the next mount.

Discarding a part of a shared chunk would need space for a copy. `fallocate` then returns `EBUSY`, and Roomette leaves the data as it is. Volumes have no checksums of their data. A process can open only the volumes that its configuration names, and only one process at a time can open a volume.

[The tests](../internal/fs/store_test.go) cut the power after random requests, or let one fail, while several generations of clones are written, discarded and removed. They compare every sector with what it may be, and the counts with all maps.

## Networking

The [VirtIO network driver](../kernel/network.go) requests 128 descriptors each for receive and transmit, with fallbacks to 64 and 32 on each queue independently. During a socket write or a pass over received frames, the driver publishes each outgoing descriptor immediately. It notifies the device after 32 descriptors or half the ring, whichever comes first. It also notifies the device before waiting for space and at the end of the write or receive pass. A full transmit ring can mean two peers are waiting for each other to receive. The driver waits at most one millisecond for a slot. If there is input to handle, it returns immediately. A failed send counts as a dropped frame and leaves the controller running. The UART loop and scheduler drain received packets and advance retransmission timers. During sustained receive bursts on VirtIO MMIO the driver can mask receive interrupts and poll at most 50 µs apart. It restores interrupts after 250 µs of quiet or a return to small, isolated batches. Two packets at least 50 µs after the previous batch can be a short request and its acknowledgment. It checks the ring again after enabling interrupts. The kernel's lock serializes all calls into [the Go network stack](../internal/netstack).

On [VirtIO 1.2](https://docs.oasis-open.org/virtio/virtio/v1.2/virtio-v1.2.html) the driver negotiates TCPv4 segmentation together with the two checksum features. This requires support in both directions, at least 256 MiB free and a contiguous 16 MiB DMA allocation. Otherwise the driver stays at the ordinary MTU. Each large receive buffer can hold a full IPv4 packet, Ethernet header and 12-byte VirtIO header. The [receive path](../internal/netstack/virtio.go) checks packet lengths, protocol, checksum offsets and the partial TCP checksum seed. A local guest cannot supply a VirtIO header through the switch. Outgoing groups require a resolved unicast route outside the local switch. Retransmissions stay at or below MSS. The transmit queue reuses completed buffers by descriptor ID, including out-of-order completions.

On ordinary links the TCP receiver normally acknowledges every second full segment already in a batch. On a short, scaled, receive-only VirtIO MMIO path without segmentation it can acknowledge up to 16 consecutive full segments together. This is a deliberate exception to the [every-second-segment recommendation](https://www.rfc-editor.org/rfc/rfc5681.html#section-4.2) to reduce emulated I/O. It only applies to packets already available. A push on that stream, a gap, a tight window or the end of the batch triggers an acknowledgment. No timer waits for more packets.

For [PCI devices without a usable interrupt](../kernel/devices_pci.go), the scheduler checks for another frame after 50 µs during bursts. As the link goes quiet, it [increases the interval](../internal/netstack/stack.go) to one tenth of the time since the last frame, capped at 1 ms. This keeps ACKs moving during a transfer without adding a full millisecond to short gaps between requests.

The [Intel driver](../kernel/e1000.go) uses 512 receive descriptors on multiqueue controllers and 128 on the others. It returns descriptors to the device in groups of 32 and publishes the final partial group at the end of each pass. Its 64-entry transmit ring leaves one entry free so a wrapped tail cannot look empty. See the [82574 controller manual](https://www.mouser.com/pdfdocs/82574datasheet.pdf#page=161). The [Realtek driver](../kernel/r8169.go) uses 64 entries in each ring, the limit for the [RTL8139C+](https://people.freebsd.org/~wpaul/RealTek/spec-8139cp%28160%29.pdf#page=66), and 256 to receive on gigabit controllers. It resets a gigabit controller that has a cable but does not send a frame for two seconds, or that reports no free descriptor while it has them all. `net` counts these restarts. Both drivers group TCP acknowledgments for the frames processed together and notify the card after 32 sends, before waiting for a slot, or at the end of a batch. A lone send outside a batch triggers an immediate notification. The rings and buffers still fit in one 2 MiB DMA allocation.

On the ThinkCentre M75q, the RTL8111EP (XID `0502`) reported completed frames with empty Ethernet headers. The driver sets the receive mode [before reset, as Linux does](https://github.com/torvalds/linux/blob/4282ca8931bb8199f569bb2bb46752b22b6b31f4/drivers/net/ethernet/realtek/r8169_main.c#L6891-L6897), then again after enabling the controller. It waits for the transmit queue to empty during takeover, flushes the first cache line of each receive buffer during setup and reads back a register after writing the ring addresses. The M75q received a DHCP lease and answered pings with the usual 2 MiB allocation above 4 GiB. In that case `net` shows `DMA >4G yes`.

The Raspberry Pi drivers split their 2 MiB buffer area equally between transmit and receive. [GENET](../kernel/genet_arm64.go) on the Pi 4 uses 256 descriptors in each direction. [Cadence GEM](../kernel/gem_arm64.go) on the Pi 5 uses 512. A single poll on the Pi 5 can drain up to 256 frames before yielding to other work. On either board `net` shows the link speed and duplex mode set by the driver.

Bursts of data and the ACKs for outgoing traffic can both exhaust the receive ring. On the RTL8139C+ and the Pi 5 Ethernet controller, TCP connections to peers directly on the wire share a budget in each direction of 64 KiB and 512 KiB respectively. Their advertised windows start at 4 KiB and 32 KiB and grow as data arrives. On VirtIO the ordinary budget is 1 KiB per descriptor in the shorter ring, normally 128 KiB. A short, scaled path with TCP segmentation and buffer space can instead use 16 KiB per descriptor, with a maximum of 2 MiB per ring. This keeps a burst from several senders within the queue even when both ends are sending. If another connection opens, the receiver honors space it has already advertised. Connections between guests on the same machine bypass this limit. On a short path, routed traffic and Wi-Fi also use the full socket buffers. The `net` command reports frames missed by GEM or the RTL8139C+ separately from drops in the stack.

All targets get their address by DHCP. ARP resolves local destinations and the default gateway. The stack handles ICMP echo, UDP datagrams, and TCP with flow control, retransmission, half-close and optional [keepalive probes](../internal/netstack/keepalive.go). The [TCP receiver](../internal/netstack/receive.go) buffers up to eight out-of-order ranges and delivers contiguous bytes in order. Three duplicate acknowledgments can trigger a fast retransmit. A segment for a connection that does not exist gets a reset. A SYN to a closed port gets no answer. Each of the 128 socket slots on the main host starts with 128 KiB of receive buffering and 32 KiB of TCP transmit buffering. The MTU is 1,500 bytes. IPv6 egress and IP fragment reassembly are unsupported.

Each [host](../kernel/address.go) also has one 88 KiB transmit ring in space left in its last memory block. A TCP sender can use it when the congestion window has reached 32 KiB, the peer offers more space, and no other TCP socket on that host has data queued. The move preserves unacknowledged bytes in order, even across a ring wrap. The sender returns to its own buffer when the queue drains. An application closing its descriptor does not release bytes still needed for retransmission.

[Larger TCP windows](../internal/netstack/window.go) are available on scaled, segmented short links and on delayed paths with scaling and an unretransmitted handshake of at least 4 ms and less than 500 ms. Connections on the same machine stay on the fixed rings. On a delayed path, the sender measures delivery across active streams and uses the minimum observed round trip to estimate the data that can be in flight. It paces batches of at most 16 segments and limits them to half a share of the controller budget where one applies. If data has arrived on the return path in the last 1.5 ms, ACKs may be arriving in bunches. The sender halves the weight of a rising delivery sample and cuts the extra pacing allowance across streams from 48 KiB to 24 KiB per round trip. A busy reader can grow the receive ring when it consumes half the ring within two round trips.

Each ring can grow to 2 MiB. Extra storage is limited to 16 MiB per host and 32 MiB across the machine, including space needed while moving a ring. The [allocator](../kernel/address.go) keeps 32 MiB free for other work. A failed allocation leaves the current queue intact. An empty send queue returns the memory. The receiver keeps its larger ring for the remaining life of the connection so it can honor space already offered to the peer.

The [TCP sender](../internal/netstack/tcp.go) records how many bytes were outstanding when a loss was detected. A [partial ACK](https://www.rfc-editor.org/rfc/rfc6582.html#section-3.2) advances to the next gap and triggers one repair within that range. If both peers negotiate [selective acknowledgments](https://www.rfc-editor.org/rfc/rfc2018.html), a receiver can report up to four out-of-order ranges on a pure ACK. The most recent range goes first.

Three duplicate ACKs still trigger the first repair. During recovery the [sender](../internal/netstack/sack.go) can fill more of the leading gap as the peer reports new contiguous bytes beyond it. Each advancing report allows at most one more segment. The sender keeps all unacknowledged bytes until the cumulative ACK advances and discards the reports on timeout. It does not track a full map of outstanding gaps. A peer without this option uses the partial ACK and timeout paths.

Above the slow-start threshold, the congestion window grows by at most one segment per window of acknowledged data. If another loss occurs within 500 ms, growth slows to one segment per eight windows until 500 ms have passed without loss. [Zero-window probes](https://www.rfc-editor.org/rfc/rfc9293.html#section-3.8.6.1) let a responsive peer pause delivery without being treated as a lost connection.

The sender times the last byte of one batch per flight. Any retransmission cancels that sample. It uses [smoothed round-trip time and its variation](https://www.rfc-editor.org/rfc/rfc6298.html#section-2) to set the retransmission timer. A queue can grow quickly during slow start, so the timer also allows twice the last sample. Capybara keeps its existing bounds of 500 ms to four seconds, including exponential backoff. Retransmission timers use milliseconds. Round-trip measurements and pacing deadlines use microseconds.

A listener can defer acceptance until the peer sends data, closes its end or reaches the requested timeout. The same test drives both poll and accept. Pending connections still use backlog slots. The [TCP status query](../internal/netstack/tcpinfo.go) reports connection state, queue sizes, retransmissions, round-trip estimates and window information. The [network benchmarks](network-performance.md) exercise the stack in memory and through each controller.

A user program with Capybara's address can listen externally on the ports that its configuration forwards. One listener takes at most half of the sockets. [Loopback](../internal/netstack/loopback.go) stays within one application and its descendants, including with `NETWORK=off`. [Unix sockets](../kernel/unix.go) use the same buffers without occupying an IP port. With no controller the kernel reserves up to 32 socket slots. Blocking sockets park the calling thread. Nonblocking sockets work with poll and edge-triggered epoll.

**A guest with [an address of its own](machines.md#give-a-guest-its-own-address) has its own network stack**, with its MAC, DHCP lease, ARP cache and 127 sockets in 20 MiB of memory. [A small switch](../internal/netstack/switch.go) connects these stacks and Capybara's with the one network controller. It passes a received frame to the stack with that MAC, and a broadcast to all. Frames between two stacks wait in a queue of 1,024 and never get to the wire. [A process](../kernel/address.go) can only name sockets of its own stack, which is what separates the guests.

The launcher [serves every port](../guest/ports.go) of such a guest with two sockets. The option `IP_TRANSPARENT` makes a socket the one for all ports that have no other. A TCP connection that arrives there gets no answer until the launcher reads from it. It asks the guest first, and closes the connection if the guest refuses, which resets it. A UDP datagram comes with its port in front.

The controller has to accept the MACs of the guests. VirtIO in QEMU filters nothing until a driver asks for it. The 82574L has 15 addresses, and GENET on a Pi 4 has 17. The Cadence GEM on a Pi 5 has four, so Capybara lets it receive everything while such a guest runs, as Linux does. It does the same with Realtek's and with those in Intel's chipsets.

The [socket ABI](../kernel/socket.go) implements the nonblocking operations used by Go, including readiness through [epoll](../kernel/poll.go). UDP senders need `SO_BROADCAST` for a limited or subnet broadcast. On Unix sockets [control messages](../kernel/rights.go) carry credentials and references to open files. A queued reference survives a close by the sender. The kernel releases it on receipt, truncation or shutdown of the receiving end.

The [network utility](../guest/nettool.go) runs in user mode with the normal Go runtime. It uses Go's resolver and TLS verifier with public roots embedded at build time. The kernel supplies [read-only process files](../kernel/info.go), including `/etc/resolv.conf` when the NIC is present. The shell stages the text of up to 64 KiB and filters control characters for direct terminal output.

The machine's own clock is read once, at boot. After that the kernel [asks a time server](../kernel/time.go), without a user program, so this also works on an image without the network utility. [The client](../internal/netstack/sntp.go) speaks SNTP. Its request has a random number in place of the time, and only an answer from the same address with the same number counts. It turns down servers that refuse to answer, that have no source or an error of over 5 seconds themselves, and times from before the build. NTP's 32-bit seconds start again in 2036. The client reads them as a time from 1970 to 2104. The scheduler looks for the answer on CPU 0, so nothing waits for it, and a boot without a network takes no longer. The kernel sets the clock and does not adjust the rate of the counter.

## Management service

[The SSH service](../guest/ssh.go) runs as a Go process on CPU 0. The kernel [supervises it](../kernel/remote.go) when the machine has a password, a network address and SSH enabled. It listens on TCP port 22. The Ed25519 host key persists on the main filesystem. [Authentication](../internal/sshd/auth.go) accepts the machine password or an option-free public key listed in `/.ssh/authorized_keys`. The file is read for each key authentication. The service throttles wrong passwords by source address.

The [password prompt](../internal/password/ask.go) runs as a separate user process on the physical or serial console. The kernel [starts it](../kernel/setup.go) before the first shell and tells it with Ctrl-L when a keyboard comes or goes. The [USB driver](../internal/usb/hid.go) handles layouts. Resetting the password terminates the SSH process, closing all its sessions. The supervisor starts a new one if enabled.

The service uses a [private system call](../guest/manager.go) to submit a command, exchange guest console data and manage disks. Each [terminal session](../internal/console) supplies its own working directory. The [status formatter](../internal/status) converts the kernel's [machine and volume snapshots](../kernel/state.go) into tables and JSON. The local status tool can read inventory and settings through that call. Kernel checks restrict the other operations to each caller's role.

[SFTP](../internal/sshd/sftp.go) uses [checked host paths](../kernel/hostfiles.go), including after UUID resolution. An upload of a saved guest configuration is buffered until close and validated as a whole. Renaming a temporary file to a guest configuration runs the same parser. The kernel protects host credentials from SFTP, and also keeps administrative directories and guest files out of container shares.

[Volume transfers](../internal/sshd/volumes.go) use SSH exec channels without a terminal. An import reserves a private slot in the [volume table](../internal/fs/store.go). The on-disk name length stays zero until the transfer is complete and flushed. A live export uses a private copy-on-write snapshot. Closing the descriptor or ending the service releases any unpublished slot. After a power loss, mounting the store reclaims such slots.

The service admits up to eight connections and sixteen concurrent channels in total. It has four volume descriptors for transfers. Direct TCP channels can connect only to a numeric loopback address. The kernel checks that a guest explicitly published the requested port on loopback.

## Roomette

The optional build cross-compiles [the launcher](../guest/main.go) as a static Go Linux executable for the selected CPU using the sibling Roomette checkout. QEMU stages the bytes in guest RAM. Capybara validates the ELF and loads its pages, constructs the initial user stack and auxiliary vector, and enters the process at EL0 or ring 3. The process runs its own normal Go runtime. Roomette compiles its embedded WebAssembly Linux kernel and boots the compressed Debian root from Mola, or the Alpine root with `crun` from Timmy.

One launcher holds [Mola](../guest/mola.go) and [Timmy](../guest/timmy.go), which share Roomette and its Linux kernel. The boot parameters say which of them it has, and the kernel passes the choice of a guest on with its settings. Timmy's launcher downloads the layers of an image itself, checks their digests and streams them over vsock into `tar` in its Linux. A file that it writes last marks the container on the volume as complete, so an interrupted download starts over.

[Compose](../guest/compose.go) loads and validates the project in the bundled user process. The kernel checks its complete port and disk request before named volumes are created. One [supervisor](../guest/services.go) starts a Roomette instance per service and waits for dependencies using health and exit notifications on a private control channel. A separate [exec session](../kernel/container_exec.go) names a live process by identity, so a replacement that reuses its slot cannot receive those commands.

The launcher reads a registry credential for the requested host only when the kernel permits it. [Registry sessions](../kernel/registry.go) live in a kernel table in host RAM, independent of the lifetime of each launcher and SSH session. Each [host bind](../kernel/bind.go) is restricted to its source subtree and access mode. The launcher exposes it to Linux with [virtiofs](../guest/share.go). Named block volumes retain their own Linux filesystem.

Capybara implements a small subset of the Linux syscall ABI for its processes. [AMD64 syscall numbers](../kernel/process_amd64.go) map to the [common dispatcher](../kernel/syscall.go). It schedules up to 128 threads for each process, saves general and SIMD registers, and handles anonymous memory mappings, page faults, futexes, timer waits, eventfds and independent epoll sets, serial I/O and entropy. The CPU's own timer preempts user threads. Sparse reservations let Roomette reserve a large address range while backing only the pages in use. Where Roomette asks for huge pages with `madvise`, for Linux's memory and for compiled code, one fault backs 2 MiB and takes one entry of the CPU's translation cache. Releasing or protecting a part of such a block splits it into pages.

[Native dynamic linking](native.md#dynamic-linking) uses the executable's `PT_INTERP` path. The [ELF loader](../internal/vm/elf.go) validates both objects before `execve` replaces the current image. The interpreter runs first with its own load bias in `AT_BASE` and the program's original entry in `AT_ENTRY`. The [vDSO](../kernel/clock.go) advertises the architecture's versioned clock symbol. The interpreter opens dependencies through the application's private filesystem. [File mappings](../kernel/filemap.go) hold immutable snapshots across close, unlink and fork. Mappings of a subrange can reuse an existing snapshot until WFS2 invalidates its handles. Small snapshots use consecutive 4 KiB pages from the frame allocator. Read-only mappings can borrow whole pages of their snapshot. A distinct software bit tells `mprotect` to drop the mapping before permitting writes, so the next fault makes a private copy.

[Fork](../kernel/fork.go) stops peers in the same address space, duplicates the page tables and makes resident private mappings read-only on both sides. It invalidates the parent's cached translations even if the copy fails. [Copy-on-write](../kernel/cow.go) tracks additional owners by physical frame. A page of counters covers 16 MiB of RAM and returns to the allocator when the last shared frame in that range has one owner. The family pays for a frame once, while each process counts its resident mappings.

A user store or a kernel write into a user buffer first checks current permissions. The sole owner can recover write access in place. A writer sharing a 2 MiB block splits its own mapping and copies just the affected 4 KiB page. `mprotect` preserves private ownership across later permission changes. Immutable file snapshots keep their own references.

For [shared anonymous memory](../kernel/shared.go), all descendants reach the same sparse tree of physical pages. A software bit in the page table distinguishes borrowed pages from pages owned by that address space. Each mapping fragment holds a reference to the tree, and the last reference releases its storage. Shared futex keys identify an offset in that object, so a new mapping at the same address gets different keys.

With networking enabled, Roomette gives Linux its own virtual NIC. The Roomette gateway answers DNS queries and forwards connections by opening Capybara sockets. For Linux to have the address in the user's network itself, Roomette would have to hand the Ethernet frames of that NIC to its caller instead of its gateway.

[Native applications](native.md) have a private filesystem, pipes, subprocesses and Linux signal frames. The [terminal](../kernel/tty.go) shares input mode, window size and the foreground process group among related processes. [File transfers](../kernel/transfer.go) keep both open descriptions alive while waiting for a pipe or socket. A blocking call parks its thread while other threads and devices make progress.

This is an experimental environment for trusted builds. Native Go programs can use asynchronous preemption. Bundled launchers still disable Go's signal-based preemption and can install handlers for faults in generated code. Roomette requires writable and executable user memory for that code. Unhandled faults end the process. See the [compatibility notes](native.md#linux-abi-coverage) before relying on a Linux API.
